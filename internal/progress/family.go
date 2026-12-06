package progress

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// «Семья». What a Family profile (users.family = 1) watches is written into
// the progress of each of its members (family_members) as well, tagged with
// the Family (progress.via_family): the household watched it together. A
// member's own place is never lost to it: progress_own keeps the member's
// latest place in an item from the member's own watching only, and
// progress_own_last its latest episode (or volume) of a series (or comic),
// so that the member can go back to them (OwnFor, RestoreOwn).
//
// The rule of the own mark: only the member's own writes touch it. Of
// those, the newest by its time is kept, even when the write itself is too
// old to change the row (an offline queue replayed after the Family's
// report). It is taken away only when the member really moves on: its write
// wins the row (the mark is then the row, and is not offered), and its own
// completion deletes it (the row is then the record of it). The mark never
// goes back in time: an own write older than the member's own row (a late
// report of its other device after it finished) writes no mark. When the
// Family writes over a member's own row, that row (a completion too) is
// kept as the mark first. The Family's «unwatched» takes back the rows it
// wrote and leaves the marks, so going back to the mark brings the
// member's own «watched» back. So a member on a phone and the Family on the
// TV reporting in turn leave the row at the last report and the mark at the
// member's last own position.
//
// Not carried to members: played time, OnWatchedChange, OnTouched and
// OnPlayed (they stay the writer's own). Managed accounts of members are
// neither written nor read.

// OwnMark is a member's own place in an item.
type OwnMark struct {
	ItemID     int64     `json:"itemId"`
	PositionMs int64     `json:"positionMs"`
	DurationMs int64     `json:"durationMs"`
	Locator    string    `json:"locator"`
	Played     bool      `json:"played"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// famRole is what a writer is in a Family: a Family profile, a member of
// one (or neither).
type famRole struct{ family, member bool }

func roleOf(ctx context.Context, q querier, userID int64) (famRole, error) {
	var fam, mem int
	err := q.QueryRowContext(ctx, `SELECT COALESCE((SELECT family FROM users WHERE id=?1), 0),
	  EXISTS(SELECT 1 FROM family_members WHERE user_id=?1)`, userID).Scan(&fam, &mem)
	return famRole{family: fam != 0, member: mem != 0}, err
}

// ownRow is a writer's row as its own mark: the position (with its
// duration and locator) and whether the item is watched by it. watched is a
// «watched» mark, which has no position of its own: the mark's duration is.
type ownRow struct {
	pos, dur int64
	locator  string
	played   int
	watched  bool
}

// fanWrite is one write of userID's row in a Family: apply(userID, 0)
// writes the row (rows changed: 0 for a stale write); a member's own mark
// follows it (writeOwn); a Family's write is applied to each member's row
// too, tagged with the Family (apply(member, family)). The rows changed of
// the writer's own row.
//
// A Family's write reaches a member only when it is newer than the
// member's row (apply's stale-write rule), its tombstones and its
// progress_family_cleared time (the Family's «unwatched» took the row back,
// or the member went back to its own place). A write stale for the Family
// itself reaches no member: the members' rows were written with the
// Family's own, so it is stale for them too (a late report after the
// Family's «unwatched» does not bring their rows back).
func fanWrite(ctx context.Context, tx *sql.Tx, role famRole, userID, itemID int64, ts string, own ownRow, apply func(uid, via int64) (int64, error)) (int64, error) {
	n, err := apply(userID, 0)
	if err != nil {
		return 0, err
	}
	if role.member {
		if err := writeOwn(ctx, tx, userID, itemID, ts, own, n); err != nil {
			return 0, err
		}
	}
	if role.family && n > 0 {
		// the members with no later tombstone against the Family's writes
		members, err := queryIDs(ctx, tx, `SELECT m.user_id FROM family_members m WHERE m.family_id=?1
		  AND NOT EXISTS (SELECT 1 FROM progress_family_cleared c WHERE c.user_id=m.user_id AND c.item_id=?2 AND c.cleared_at>=?3)
		  ORDER BY m.user_id`, userID, itemID, ts)
		if err != nil {
			return 0, err
		}
		for _, m := range members {
			row, via, had, err := rowOf(ctx, tx, m, itemID)
			if err != nil {
				return 0, err
			}
			n, err := apply(m, userID)
			if err != nil {
				return 0, err
			}
			if n > 0 && had && via == 0 {
				// the member's own row (its completion too) is its place
				if err := keepOwnRow(ctx, tx, m, row); err != nil {
					return 0, err
				}
			}
		}
	}
	return n, nil
}

// The mark and the series pointer of a member's own write: newer ones only,
// and none from before the item's «unwatched» mark.
const (
	ownSQL = `INSERT INTO progress_own(user_id,item_id,position_ms,duration_ms,locator,played,updated_at)
	  SELECT ?1,?2,?3,?4,?5,?6,?7 WHERE NOT EXISTS (SELECT 1 FROM progress_cleared WHERE user_id=?1 AND item_id=?2 AND cleared_at>=?7)
	  ON CONFLICT(user_id,item_id) DO UPDATE SET position_ms=excluded.position_ms, duration_ms=excluded.duration_ms,
	  locator=excluded.locator, played=excluded.played, updated_at=excluded.updated_at
	  WHERE excluded.updated_at > progress_own.updated_at`
	ownWatchedSQL = `INSERT INTO progress_own(user_id,item_id,position_ms,duration_ms,locator,played,updated_at)
	  SELECT ?1,?2,0,0,'',1,?3 WHERE NOT EXISTS (SELECT 1 FROM progress_cleared WHERE user_id=?1 AND item_id=?2 AND cleared_at>=?3)
	  ON CONFLICT(user_id,item_id) DO UPDATE SET position_ms=progress_own.duration_ms, played=1, updated_at=excluded.updated_at
	  WHERE excluded.updated_at > progress_own.updated_at`
	// the series of an episode is its season's parent, of a volume its parent
	ownLastSQL = `INSERT INTO progress_own_last(user_id,series_id,item_id,updated_at)
	  SELECT ?1, CASE i.kind WHEN 'episode' THEN se.parent_id ELSE i.parent_id END, i.id, ?3
	  FROM items i LEFT JOIN items se ON se.id=i.parent_id
	  WHERE i.id=?2 AND i.kind IN ('episode','comic_volume')
	    AND (CASE i.kind WHEN 'episode' THEN se.parent_id ELSE i.parent_id END) IS NOT NULL
	    AND NOT EXISTS (SELECT 1 FROM progress_cleared WHERE user_id=?1 AND item_id=?2 AND cleared_at>=?3)
	  ON CONFLICT(user_id,series_id) DO UPDATE SET item_id=excluded.item_id, updated_at=excluded.updated_at
	  WHERE excluded.updated_at > progress_own_last.updated_at`
)

// writeOwn records a member's own write in its mark, n being the rows its
// write of the row changed. The mark takes the write when it is newer than
// the mark, even a write too old for the row a Family wrote (not one older
// than the member's own row); a write that won the row and finished the
// item (the member's own completion) deletes it.
func writeOwn(ctx context.Context, tx *sql.Tx, userID, itemID int64, ts string, own ownRow, n int64) error {
	if n == 0 {
		// a stale write: when the row is the member's own, it is newer
		// (or the item is unwatched since): the mark stays as it is
		var via int64
		err := tx.QueryRowContext(ctx, `SELECT via_family FROM progress WHERE user_id=? AND item_id=?`, userID, itemID).Scan(&via)
		if err == nil && via == 0 {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	var err error
	if own.watched {
		_, err = tx.ExecContext(ctx, ownWatchedSQL, userID, itemID, ts)
	} else {
		_, err = tx.ExecContext(ctx, ownSQL, userID, itemID, own.pos, own.dur, own.locator, own.played, ts)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, ownLastSQL, userID, itemID, ts); err != nil {
		return err
	}
	if n > 0 && own.played != 0 {
		_, err = tx.ExecContext(ctx, `DELETE FROM progress_own WHERE user_id=? AND item_id=?`, userID, itemID)
	}
	return err
}

// keepOwnRow keeps a member's own row, which a Family's write is replacing,
// as its mark (unless the mark is newer).
func keepOwnRow(ctx context.Context, tx *sql.Tx, userID int64, row OwnMark) error {
	played := 0
	if row.Played {
		played = 1
	}
	_, err := tx.ExecContext(ctx, ownSQL, userID, row.ItemID, row.PositionMs, row.DurationMs, row.Locator, played, row.UpdatedAt.UTC().Format(tsLayout))
	return err
}

// unwatchOwn: a member's own «unwatched» (as of ts) takes its mark of the
// item away, and the series pointer to it. A mark newer than ts stays.
func unwatchOwn(ctx context.Context, tx *sql.Tx, userID, itemID int64, ts string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM progress_own WHERE user_id=? AND item_id=? AND updated_at<=?`, userID, itemID, ts); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM progress_own_last WHERE user_id=? AND item_id=? AND updated_at<=?`, userID, itemID, ts)
	return err
}

// unwatchFanned: the Family's «unwatched» (as of ts) takes back the rows of
// the item it wrote into its members' progress (via_family = family): they
// are deleted, unless a row is newer than ts (an «unwatched» replayed late
// does not take what the Family reported after it, as it does not take the
// Family's own row). The members' own marks are left as they are (going back
// to one, RestoreOwn, brings the member's own place or «watched» back), and
// no tombstone is left with a member: its own next report is not refused.
//
// The members whose rows it takes get a tombstone against the Family's
// writes only (progress_family_cleared): a Family's report older than ts
// that arrives later is not carried to them again.
func unwatchFanned(ctx context.Context, tx *sql.Tx, familyID, itemID int64, ts string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO progress_family_cleared(user_id,item_id,cleared_at)
	  SELECT user_id, item_id, ?3 FROM progress WHERE item_id=?1 AND via_family=?2 AND updated_at<=?3
	  ON CONFLICT(user_id,item_id) DO UPDATE SET cleared_at=excluded.cleared_at WHERE progress_family_cleared.cleared_at < excluded.cleared_at`,
		itemID, familyID, ts); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM progress WHERE item_id=? AND via_family=? AND updated_at<=?`, itemID, familyID, ts)
	return err
}

// familyCleared records the member's tombstone against the Family's writes
// of the item as of ts (see unwatchFanned).
func familyCleared(ctx context.Context, tx *sql.Tx, userID, itemID int64, ts string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO progress_family_cleared(user_id,item_id,cleared_at) VALUES(?,?,?)
	  ON CONFLICT(user_id,item_id) DO UPDATE SET cleared_at=excluded.cleared_at WHERE progress_family_cleared.cleared_at < excluded.cleared_at`,
		userID, itemID, ts)
	return err
}

// rowFromMark writes the user's row of the item back from its own mark, as
// its own, as of now, where the row is gone (a Family's «unwatched» took
// it); false when there was a row or no mark.
func rowFromMark(ctx context.Context, tx *sql.Tx, userID, itemID int64, now string) (bool, error) {
	res, err := tx.ExecContext(ctx, `INSERT INTO progress(user_id,item_id,position_ms,duration_ms,finished,updated_at,locator,via_family)
	  SELECT user_id, item_id, position_ms, duration_ms, played, ?3, locator, 0 FROM progress_own WHERE user_id=?1 AND item_id=?2
	  ON CONFLICT(user_id,item_id) DO NOTHING`, userID, itemID, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// restoreFromMark overwrites the user's row of the item with its own mark
// (its own again, as of now) and spends the mark; false when there is none.
func restoreFromMark(ctx context.Context, tx *sql.Tx, userID, itemID int64, now string) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE progress SET position_ms=o.position_ms, duration_ms=o.duration_ms, finished=o.played,
	  locator=o.locator, updated_at=?3, via_family=0
	  FROM progress_own o WHERE progress.user_id=?1 AND progress.item_id=?2 AND o.user_id=?1 AND o.item_id=?2`, userID, itemID, now)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM progress_own WHERE user_id=? AND item_id=?`, userID, itemID)
	return true, err
}

func queryIDs(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// seriesItemsSQL lists the episodes of the series (or the volumes of the
// comic) ?1.
const seriesItemsSQL = `SELECT e.id FROM items e JOIN items se ON se.id=e.parent_id WHERE e.kind='episode' AND se.parent_id=?1
  UNION ALL SELECT id FROM items WHERE kind='comic_volume' AND parent_id=?1`

// seriesOfItem is the series (or comic) whose own place itemID is part of:
// the series of an episode, a season or a series, the comic of a volume or
// a comic; 0 for anything else (a movie, a book: the item is its own place).
// With it, the item's kind. ErrNotFound for no such item.
func seriesOfItem(ctx context.Context, q querier, itemID int64) (int64, string, error) {
	var series int64
	var kind string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(CASE i.kind WHEN 'episode' THEN se.parent_id WHEN 'season' THEN i.parent_id
	  WHEN 'comic_volume' THEN i.parent_id WHEN 'series' THEN i.id WHEN 'comic' THEN i.id END, 0), i.kind
	  FROM items i LEFT JOIN items se ON se.id=i.parent_id WHERE i.id=?`, itemID).Scan(&series, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	return series, kind, err
}

func readMark(ctx context.Context, q querier, userID, itemID int64) (OwnMark, bool, error) {
	m := OwnMark{ItemID: itemID}
	var played int
	var ts string
	err := q.QueryRowContext(ctx, `SELECT position_ms, duration_ms, locator, played, updated_at FROM progress_own WHERE user_id=? AND item_id=?`,
		userID, itemID).Scan(&m.PositionMs, &m.DurationMs, &m.Locator, &played, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	m.Played = played != 0
	m.UpdatedAt, err = parseTS(ts)
	return m, err == nil, err
}

// rowOf is the user's row of the item as a mark, with its via_family.
func rowOf(ctx context.Context, q querier, userID, itemID int64) (OwnMark, int64, bool, error) {
	m := OwnMark{ItemID: itemID}
	var fin int
	var via int64
	var ts string
	err := q.QueryRowContext(ctx, `SELECT position_ms, duration_ms, locator, finished, updated_at, via_family FROM progress WHERE user_id=? AND item_id=?`,
		userID, itemID).Scan(&m.PositionMs, &m.DurationMs, &m.Locator, &fin, &ts, &via)
	if errors.Is(err, sql.ErrNoRows) {
		return m, 0, false, nil
	}
	if err != nil {
		return m, 0, false, err
	}
	m.Played = fin != 0
	m.UpdatedAt, err = parseTS(ts)
	return m, via, err == nil, err
}

// ViaFamilyOf is the Family whose watching the user's place in an item
// comes from, 0 for the user's own: by the item's own row; for a series, a
// season or a comic by the newest row of its episodes (volumes), which is
// the place it resumes at.
func (s *Store) ViaFamilyOf(ctx context.Context, userID, itemID int64) (int64, error) {
	series, kind, err := seriesOfItem(ctx, s.db, itemID)
	if errors.Is(err, ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var via int64
	if series == 0 || kind == "episode" || kind == "comic_volume" {
		err = s.db.QueryRowContext(ctx, `SELECT via_family FROM progress WHERE user_id=? AND item_id=?`, userID, itemID).Scan(&via)
	} else {
		err = s.db.QueryRowContext(ctx, `SELECT via_family FROM progress WHERE user_id=?2 AND item_id IN (`+seriesItemsSQL+`)
		  ORDER BY updated_at DESC, rowid DESC LIMIT 1`, series, userID).Scan(&via)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return via, err
}

// OwnFor is the member's own place to offer going back to in an item: for
// a movie (or a book, an episode, a volume) its mark of that item; for a
// series, a season or a comic the mark of its own last episode (volume) of
// the series. ok is false when there is nothing to go back to: no mark, or
// the row is the member's own (not written by a Family) or the same as the
// mark; for a series, neither a row of it that a Family wrote after the
// mark nor a mark of it whose row a Family's «unwatched» took away.
func (s *Store) OwnFor(ctx context.Context, userID, itemID int64) (OwnMark, bool, error) {
	series, kind, err := seriesOfItem(ctx, s.db, itemID)
	if errors.Is(err, ErrNotFound) {
		return OwnMark{}, false, nil
	}
	if err != nil {
		return OwnMark{}, false, err
	}
	if series == 0 || kind == "episode" || kind == "comic_volume" {
		m, ok, err := readMark(ctx, s.db, userID, itemID)
		if err != nil || !ok {
			return OwnMark{}, false, err
		}
		row, via, had, err := rowOf(ctx, s.db, userID, itemID)
		if err != nil {
			return OwnMark{}, false, err
		}
		if !had { // a Family's «unwatched» took the row
			return m, true, nil
		}
		if via == 0 || row.PositionMs == m.PositionMs && row.DurationMs == m.DurationMs && row.Locator == m.Locator && row.Played == m.Played {
			return OwnMark{}, false, nil
		}
		return m, true, nil
	}
	var last int64
	err = s.db.QueryRowContext(ctx, `SELECT item_id FROM progress_own_last WHERE user_id=? AND series_id=?`, userID, series).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return OwnMark{}, false, nil
	}
	if err != nil {
		return OwnMark{}, false, err
	}
	m, ok, err := readMark(ctx, s.db, userID, last)
	if err != nil {
		return OwnMark{}, false, err
	}
	if !ok {
		// the member's own completion of it spent the mark: its own row
		// there is the place, while it is its own
		row, via, had, err := rowOf(ctx, s.db, userID, last)
		if err != nil || !had || via != 0 {
			return OwnMark{}, false, err
		}
		m = row
	}
	var offer bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM progress WHERE user_id=?2 AND via_family<>0 AND updated_at>?3
	    AND item_id IN (`+seriesItemsSQL+`))
	  OR EXISTS(SELECT 1 FROM progress_own o WHERE o.user_id=?2 AND o.item_id IN (`+seriesItemsSQL+`)
	    AND NOT EXISTS (SELECT 1 FROM progress p WHERE p.user_id=?2 AND p.item_id=o.item_id))`,
		series, userID, m.UpdatedAt.UTC().Format(tsLayout)).Scan(&offer); err != nil {
		return OwnMark{}, false, err
	}
	if !offer {
		return OwnMark{}, false, nil
	}
	return m, true, nil
}

// RestoreOwn takes the member back to its own place in an item: a movie (a
// book) or, for an episode, a season or a series, the whole series (comic).
// Each of its rows there that a Family wrote goes back to its own mark (as
// its own, as of now) or, with no mark, is deleted (with a tombstone
// against the Family's writes only, progress_family_cleared);
// a mark whose row a Family's «unwatched» took away writes the row back.
// The marks and the series pointer are spent. Returns the row of the place
// (the movie, the series' own last episode). OnWatchedChange is called for
// every item whose «watched» changed: the member's own change, which
// outside lists have to learn. ErrNotFound when there is no mark.
func (s *Store) RestoreOwn(ctx context.Context, userID, itemID int64) (Entry, error) {
	series, _, err := seriesOfItem(ctx, s.db, itemID)
	if err != nil {
		return Entry{}, err
	}
	now := s.ts()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, err
	}
	defer tx.Rollback()
	place := itemID
	var items []int64 // the items to go back in
	if series == 0 {
		if _, ok, err := readMark(ctx, tx, userID, itemID); err != nil {
			return Entry{}, err
		} else if !ok {
			return Entry{}, ErrNotFound
		}
		items = []int64{itemID}
	} else {
		err := tx.QueryRowContext(ctx, `SELECT item_id FROM progress_own_last WHERE user_id=? AND series_id=?`, userID, series).Scan(&place)
		if errors.Is(err, sql.ErrNoRows) {
			return Entry{}, ErrNotFound
		}
		if err != nil {
			return Entry{}, err
		}
		// the rows a Family wrote, and the marks with no row
		items, err = queryIDs(ctx, tx, `SELECT item_id FROM progress WHERE user_id=?2 AND via_family<>0 AND item_id IN (`+seriesItemsSQL+`)
		  UNION SELECT item_id FROM progress_own WHERE user_id=?2 AND item_id IN (`+seriesItemsSQL+`)`, series, userID)
		if err != nil {
			return Entry{}, err
		}
	}
	var changed []int64
	for _, it := range items {
		m, marked, err := readMark(ctx, tx, userID, it)
		if err != nil {
			return Entry{}, err
		}
		row, via, had, err := rowOf(ctx, tx, userID, it)
		if err != nil {
			return Entry{}, err
		}
		switch {
		case had && via == 0: // its own already
			continue
		case had && marked:
			if _, err := restoreFromMark(ctx, tx, userID, it, now); err != nil {
				return Entry{}, err
			}
		case had:
			if _, err := tx.ExecContext(ctx, `DELETE FROM progress WHERE user_id=? AND item_id=?`, userID, it); err != nil {
				return Entry{}, err
			}
			// a late report of the Family does not write it back
			if err := familyCleared(ctx, tx, userID, it, now); err != nil {
				return Entry{}, err
			}
		case marked:
			if _, err := rowFromMark(ctx, tx, userID, it, now); err != nil {
				return Entry{}, err
			}
		}
		if (had && row.Played) != (marked && m.Played) {
			changed = append(changed, it)
		}
	}
	if series == 0 {
		_, err = tx.ExecContext(ctx, `DELETE FROM progress_own WHERE user_id=? AND item_id=?`, userID, itemID)
	} else if _, err = tx.ExecContext(ctx, `DELETE FROM progress_own WHERE user_id=?2 AND item_id IN (`+seriesItemsSQL+`)`, series, userID); err == nil {
		_, err = tx.ExecContext(ctx, `DELETE FROM progress_own_last WHERE user_id=? AND series_id=?`, userID, series)
	}
	if err != nil {
		return Entry{}, err
	}
	if err := tx.Commit(); err != nil {
		return Entry{}, err
	}
	if s.OnWatchedChange != nil {
		for _, it := range changed {
			s.OnWatchedChange(ctx, userID, it)
		}
	}
	e, err := s.Get(ctx, userID, place)
	if errors.Is(err, ErrNotFound) {
		return Entry{UserID: userID, ItemID: place}, nil
	}
	return e, err
}
