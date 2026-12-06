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
// completion deletes it. So a member on a phone and the Family on the TV
// reporting in turn leave the row at the last report and the mark at the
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
	if role.family {
		members, err := ids(ctx, tx, `SELECT user_id FROM family_members WHERE family_id=? ORDER BY user_id`, userID)
		if err != nil {
			return 0, err
		}
		for _, m := range members {
			if _, err := apply(m, userID); err != nil {
				return 0, err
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
// the mark, even a write too old for the row; a write that won the row and
// finished the item (the member's own completion) deletes it.
func writeOwn(ctx context.Context, tx *sql.Tx, userID, itemID int64, ts string, own ownRow, n int64) error {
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

// unwatchOwn: a member's own «unwatched» (as of ts) takes its mark of the
// item away, and the series pointer to it. A mark newer than ts stays.
func unwatchOwn(ctx context.Context, tx *sql.Tx, userID, itemID int64, ts string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM progress_own WHERE user_id=? AND item_id=? AND updated_at<=?`, userID, itemID, ts); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM progress_own_last WHERE user_id=? AND item_id=? AND updated_at<=?`, userID, itemID, ts)
	return err
}

// unwatchFanned: the Family's «unwatched» takes back the rows of the item
// it wrote into its members' progress (via_family = family). A row whose
// member has an own mark goes back to the mark, as the member's own (time:
// now), and the mark is spent; a row with none is deleted. No tombstone is
// left with a member: its own next report is not refused.
func unwatchFanned(ctx context.Context, tx *sql.Tx, familyID, itemID int64, now string) error {
	users, err := ids(ctx, tx, `SELECT user_id FROM progress WHERE item_id=? AND via_family=? ORDER BY user_id`, itemID, familyID)
	if err != nil {
		return err
	}
	for _, u := range users {
		restored, err := restoreFromMark(ctx, tx, u, itemID, now)
		if err != nil {
			return err
		}
		if !restored {
			if _, err := tx.ExecContext(ctx, `DELETE FROM progress WHERE user_id=? AND item_id=?`, u, itemID); err != nil {
				return err
			}
		}
	}
	return nil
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

func ids(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]int64, error) {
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
// ErrNotFound for no such item.
func seriesOfItem(ctx context.Context, q querier, itemID int64) (int64, error) {
	var series int64
	err := q.QueryRowContext(ctx, `SELECT COALESCE(CASE i.kind WHEN 'episode' THEN se.parent_id WHEN 'season' THEN i.parent_id
	  WHEN 'comic_volume' THEN i.parent_id WHEN 'series' THEN i.id WHEN 'comic' THEN i.id END, 0)
	  FROM items i LEFT JOIN items se ON se.id=i.parent_id WHERE i.id=?`, itemID).Scan(&series)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return series, err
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

// OwnFor is the member's own place to offer going back to in an item: for
// a movie (or a book, an episode, a volume) its mark of that item; for a
// series, a season or a comic the mark of its own last episode (volume) of
// the series. ok is false when there is nothing to go back to: no mark, or
// the row is the member's own (not written by a Family) or the same as the
// mark; for a series, no row of it that a Family wrote after the mark.
func (s *Store) OwnFor(ctx context.Context, userID, itemID int64) (OwnMark, bool, error) {
	series, err := seriesOfItem(ctx, s.db, itemID)
	if errors.Is(err, ErrNotFound) {
		return OwnMark{}, false, nil
	}
	if err != nil {
		return OwnMark{}, false, err
	}
	var kind string
	if err := s.db.QueryRowContext(ctx, `SELECT kind FROM items WHERE id=?`, itemID).Scan(&kind); err != nil {
		return OwnMark{}, false, err
	}
	if series == 0 || kind == "episode" || kind == "comic_volume" {
		m, ok, err := readMark(ctx, s.db, userID, itemID)
		if err != nil || !ok {
			return OwnMark{}, false, err
		}
		row, via, had, err := rowOf(ctx, s.db, userID, itemID)
		if err != nil || !had || via == 0 {
			return OwnMark{}, false, err
		}
		if row.PositionMs == m.PositionMs && row.DurationMs == m.DurationMs && row.Locator == m.Locator && row.Played == m.Played {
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
	var later bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM progress WHERE user_id=?2 AND via_family<>0 AND updated_at>?3
	  AND item_id IN (`+seriesItemsSQL+`))`, series, userID, m.UpdatedAt.UTC().Format(tsLayout)).Scan(&later); err != nil {
		return OwnMark{}, false, err
	}
	if !later {
		return OwnMark{}, false, nil
	}
	return m, true, nil
}

// RestoreOwn takes the member back to its own place in an item: a movie (a
// book) or, for an episode, a season or a series, the whole series (comic).
// Each of its rows there that a Family wrote goes back to its own mark (as
// its own, as of now) or, with no mark, is deleted (without a tombstone);
// the marks and the series pointer are spent. Returns the row of the place
// (the movie, the series' own last episode). OnWatchedChange is called for
// every item whose «watched» changed: the member's own change, which
// outside lists have to learn. ErrNotFound when there is no mark.
func (s *Store) RestoreOwn(ctx context.Context, userID, itemID int64) (Entry, error) {
	series, err := seriesOfItem(ctx, s.db, itemID)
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
	var changed []int64
	if series == 0 {
		m, ok, err := readMark(ctx, tx, userID, itemID)
		if err != nil {
			return Entry{}, err
		}
		if !ok {
			return Entry{}, ErrNotFound
		}
		row, via, had, err := rowOf(ctx, tx, userID, itemID)
		if err != nil {
			return Entry{}, err
		}
		if had && via != 0 {
			if _, err := restoreFromMark(ctx, tx, userID, itemID, now); err != nil {
				return Entry{}, err
			}
			if row.Played != m.Played {
				changed = append(changed, itemID)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM progress_own WHERE user_id=? AND item_id=?`, userID, itemID); err != nil {
			return Entry{}, err
		}
	} else {
		err := tx.QueryRowContext(ctx, `SELECT item_id FROM progress_own_last WHERE user_id=? AND series_id=?`, userID, series).Scan(&place)
		if errors.Is(err, sql.ErrNoRows) {
			return Entry{}, ErrNotFound
		}
		if err != nil {
			return Entry{}, err
		}
		type fanned struct {
			item          int64
			fin           bool
			marked, mPlay bool
		}
		rows, err := tx.QueryContext(ctx, `SELECT p.item_id, p.finished, o.item_id IS NOT NULL, COALESCE(o.played, 0)
		  FROM progress p LEFT JOIN progress_own o ON o.user_id=p.user_id AND o.item_id=p.item_id
		  WHERE p.user_id=?2 AND p.via_family<>0 AND p.item_id IN (`+seriesItemsSQL+`) ORDER BY p.item_id`, series, userID)
		if err != nil {
			return Entry{}, err
		}
		var list []fanned
		for rows.Next() {
			var f fanned
			if err := rows.Scan(&f.item, &f.fin, &f.marked, &f.mPlay); err != nil {
				rows.Close()
				return Entry{}, err
			}
			list = append(list, f)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return Entry{}, err
		}
		for _, f := range list {
			if f.marked {
				if _, err := restoreFromMark(ctx, tx, userID, f.item, now); err != nil {
					return Entry{}, err
				}
			} else if _, err := tx.ExecContext(ctx, `DELETE FROM progress WHERE user_id=? AND item_id=?`, userID, f.item); err != nil {
				return Entry{}, err
			}
			if f.fin != (f.marked && f.mPlay) {
				changed = append(changed, f.item)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM progress_own WHERE user_id=?2 AND item_id IN (`+seriesItemsSQL+`)`, series, userID); err != nil {
			return Entry{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM progress_own_last WHERE user_id=? AND series_id=?`, userID, series); err != nil {
			return Entry{}, err
		}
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
