package auth

import (
	"context"
	"database/sql"
	"errors"
)

// Family profiles: one profile of the household (users.family = 1) that
// everyone may watch under, and the profiles it is shared with, set by an
// admin (family_members; none by default). What the Family watches is
// carried to its members' own progress by internal/progress; here are the
// profile, its members, and what has to be true of both.

var (
	// ErrNotFamily: the profile is not a Family profile (a person, a service
	// or a managed account).
	ErrNotFamily = errors.New("auth: not a family profile")
	// ErrBadMember: the profile cannot be a member of a Family: another
	// Family profile (or the same one) and a managed account. A kid's profile
	// and a service profile can.
	ErrBadMember = errors.New("auth: cannot be a family member")
)

// FamilyMembers lists the members of the Family profile familyID (their
// ids, in order; empty, never nil, for a Family with none or no Family).
func (s *Store) FamilyMembers(ctx context.Context, familyID int64) ([]int64, error) {
	return s.ids(ctx, `SELECT user_id FROM family_members WHERE family_id=? ORDER BY user_id`, familyID)
}

// FamiliesOf lists the Family profiles userID is a member of (their ids, in
// order; empty, never nil, for none).
func (s *Store) FamiliesOf(ctx context.Context, userID int64) ([]int64, error) {
	return s.ids(ctx, `SELECT family_id FROM family_members WHERE user_id=? ORDER BY family_id`, userID)
}

func (s *Store) ids(ctx context.Context, q string, arg int64) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, q, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AnyFamily reports whether the server has a Family profile at all.
func (s *Store) AnyFamily(ctx context.Context) (bool, error) {
	var has bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE family=1)`).Scan(&has)
	return has, err
}

// IsFamilyMember reports whether userID is a member of the Family profile
// familyID (false for any id that is not one).
func (s *Store) IsFamilyMember(ctx context.Context, familyID, userID int64) (bool, error) {
	var is bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM family_members WHERE family_id=? AND user_id=?)`, familyID, userID).Scan(&is)
	return is, err
}

// FamilyHintSeen reports whether the one-time «create a Family» hint was
// shown to userID (users.family_hint_seen). ErrNotFound for a profile that is
// not there.
func (s *Store) FamilyHintSeen(ctx context.Context, userID int64) (bool, error) {
	var seen bool
	err := s.db.QueryRowContext(ctx, `SELECT family_hint_seen FROM users WHERE id=?`, userID).Scan(&seen)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	return seen, err
}

// MarkFamilyHintSeen records that the hint was shown to userID. Marking
// twice is no error; ErrNotFound for a profile that is not there.
func (s *Store) MarkFamilyHintSeen(ctx context.Context, userID int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET family_hint_seen=1 WHERE id=?`, userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// FillFamilies sets Families of every profile in list in one query.
func (s *Store) FillFamilies(ctx context.Context, list []User) error {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, family_id FROM family_members ORDER BY family_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	of := map[int64][]int64{}
	for rows.Next() {
		var user, family int64
		if err := rows.Scan(&user, &family); err != nil {
			return err
		}
		of[user] = append(of[user], family)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range list {
		list[i].Families = of[list[i].ID]
	}
	return nil
}

// SetFamilyMember adds userID to the members of the Family profile
// familyID, or removes it (member false). Adding twice, and removing a
// non-member, are no errors. ErrNotFound for a profile that is not there,
// ErrNotFamily when familyID is not a Family profile, ErrBadMember when
// userID cannot be a member (adding only: a member is always removable).
//
// A profile that joins has the places it watched by itself kept as its own
// marks (progress_own, progress_own_last), from its progress rows that no
// Family wrote: the Family writes no marks, so without these its first
// report would replace the place the profile had, with nothing to return to.
// A mark it has already, newer than the row, is kept.
func (s *Store) SetFamilyMember(ctx context.Context, familyID, userID int64, member bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var family, owner sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT family, owner_id FROM users WHERE id=?`, familyID).Scan(&family, &owner); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if family.Int64 == 0 || owner.Valid {
		return ErrNotFamily
	}
	if !member {
		if _, err := tx.ExecContext(ctx, `DELETE FROM family_members WHERE family_id=? AND user_id=?`, familyID, userID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err := tx.QueryRowContext(ctx, `SELECT family, owner_id FROM users WHERE id=?`, userID).Scan(&family, &owner); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if family.Int64 != 0 || owner.Valid {
		return ErrBadMember
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO family_members(family_id, user_id) VALUES(?,?)`, familyID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		if err := seedOwnMarks(ctx, tx, userID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// seedOwnMarks copies userID's own progress rows (via_family = 0) into
// progress_own and, for the episodes and comic volumes among them, the
// last one of each series into progress_own_last. A mark the profile has
// already stays unless the row is newer.
func seedOwnMarks(ctx context.Context, tx *sql.Tx, userID int64) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO progress_own(user_id, item_id, position_ms, duration_ms, locator, played, updated_at)
		SELECT user_id, item_id, position_ms, duration_ms, locator, finished, updated_at FROM progress WHERE user_id=? AND via_family=0
		ON CONFLICT(user_id, item_id) DO UPDATE SET position_ms=excluded.position_ms, duration_ms=excluded.duration_ms,
		  locator=excluded.locator, played=excluded.played, updated_at=excluded.updated_at
		WHERE excluded.updated_at > progress_own.updated_at`, userID); err != nil {
		return err
	}
	// the series of an episode is its season's parent, of a volume its parent
	_, err := tx.ExecContext(ctx, `INSERT INTO progress_own_last(user_id, series_id, item_id, updated_at)
		SELECT user_id, series_id, item_id, updated_at FROM (
		  SELECT user_id, series_id, item_id, updated_at,
		    ROW_NUMBER() OVER (PARTITION BY series_id ORDER BY updated_at DESC, rid DESC) AS n
		  FROM (
		    SELECT p.user_id AS user_id, CASE i.kind WHEN 'episode' THEN se.parent_id ELSE i.parent_id END AS series_id,
		      p.item_id AS item_id, p.updated_at AS updated_at, p.rowid AS rid
		    FROM progress p JOIN items i ON i.id = p.item_id LEFT JOIN items se ON se.id = i.parent_id
		    WHERE p.user_id=? AND p.via_family=0 AND i.kind IN ('episode', 'comic_volume')
		  ) WHERE series_id IS NOT NULL
		) WHERE n = 1
		ON CONFLICT(user_id, series_id) DO UPDATE SET item_id=excluded.item_id, updated_at=excluded.updated_at
		WHERE excluded.updated_at > progress_own_last.updated_at`, userID)
	return err
}

// releaseFamily is what becomes of the rows a Family profile wrote into its
// members' progress once it is deleted: they stay, as the members' own
// (via_family 0), except that a row the member has an own mark for goes back
// to the mark (with the mark's time), and the mark, which has been returned
// to, is spent. Rows with no mark are the Family's only record of the place:
// they are kept. A member's series pointers (progress_own_last) of series
// the Family wrote into, and no other Family did, are stale and dropped.
// A Family's «unwatched» left the marks of its members with no row, to be
// restored; with the Family gone nothing is left to restore them from, and
// the member must not lose its own place or «watched»: each such mark is
// written back as the member's own row (its position, «watched» and time),
// and then removed, together with the series pointers to them. Not for a
// member of another Family as well (it may be that one's «unwatched»).
// The memberships go with the profile (ON DELETE CASCADE).
func releaseFamily(ctx context.Context, tx *sql.Tx, familyID int64) error {
	// the members of the Family that are in no other
	const onlyMembers = `SELECT m.user_id FROM family_members m WHERE m.family_id=?1
	  AND NOT EXISTS (SELECT 1 FROM family_members o WHERE o.user_id=m.user_id AND o.family_id<>?1)`

	for _, q := range []string{
		`UPDATE progress SET position_ms=o.position_ms, duration_ms=o.duration_ms, finished=o.played, locator=o.locator, updated_at=o.updated_at
		   FROM progress_own o WHERE progress.via_family=?1 AND o.user_id=progress.user_id AND o.item_id=progress.item_id`,
		`DELETE FROM progress_own WHERE EXISTS (SELECT 1 FROM progress p
		   WHERE p.via_family=?1 AND p.user_id=progress_own.user_id AND p.item_id=progress_own.item_id)`,
		// a member's own last episode of a series the Family wrote into
		// pointed at the place to go back to from the Family's rows; with
		// them released it is stale (unless another Family wrote there too)
		`DELETE FROM progress_own_last WHERE EXISTS (SELECT 1 FROM progress p JOIN items i ON i.id = p.item_id LEFT JOIN items se ON se.id = i.parent_id
		   WHERE p.via_family=?1 AND p.user_id=progress_own_last.user_id
		     AND progress_own_last.series_id = CASE i.kind WHEN 'episode' THEN se.parent_id WHEN 'comic_volume' THEN i.parent_id END)
		 AND NOT EXISTS (SELECT 1 FROM progress p JOIN items i ON i.id = p.item_id LEFT JOIN items se ON se.id = i.parent_id
		   WHERE p.via_family NOT IN (0, ?1) AND p.user_id=progress_own_last.user_id
		     AND progress_own_last.series_id = CASE i.kind WHEN 'episode' THEN se.parent_id WHEN 'comic_volume' THEN i.parent_id END)`,
		`UPDATE progress SET via_family=0 WHERE via_family=?1`,
		// the members' marks with no row: the pointers of series that have
		// one (the marks follow, below)
		`DELETE FROM progress_own_last WHERE user_id IN (` + onlyMembers + `) AND EXISTS (SELECT 1 FROM progress_own o
		   JOIN items i ON i.id = o.item_id LEFT JOIN items se ON se.id = i.parent_id
		   WHERE o.user_id=progress_own_last.user_id
		     AND progress_own_last.series_id = CASE i.kind WHEN 'episode' THEN se.parent_id WHEN 'comic_volume' THEN i.parent_id END
		     AND NOT EXISTS (SELECT 1 FROM progress p WHERE p.user_id=o.user_id AND p.item_id=o.item_id))`,
	} {
		if _, err := tx.ExecContext(ctx, q, familyID); err != nil {
			return err
		}
	}
	// the marks with no row become the members' own rows
	rows, err := tx.QueryContext(ctx, `SELECT user_id, item_id FROM progress_own WHERE user_id IN (`+onlyMembers+`)
	  AND NOT EXISTS (SELECT 1 FROM progress p WHERE p.user_id=progress_own.user_id AND p.item_id=progress_own.item_id)`, familyID)
	if err != nil {
		return err
	}
	var orphans [][2]int64
	for rows.Next() {
		var o [2]int64
		if err := rows.Scan(&o[0], &o[1]); err != nil {
			rows.Close()
			return err
		}
		orphans = append(orphans, o)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, o := range orphans {
		if _, err := tx.ExecContext(ctx, `INSERT INTO progress(user_id, item_id, position_ms, duration_ms, finished, updated_at, locator, via_family)
		  SELECT user_id, item_id, position_ms, duration_ms, played, updated_at, locator, 0 FROM progress_own WHERE user_id=?1 AND item_id=?2`, o[0], o[1]); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM progress_own WHERE user_id=?1 AND item_id=?2`, o[0], o[1]); err != nil {
			return err
		}
	}
	// explicit, so that it never depends on the foreign_keys pragma
	_, err = tx.ExecContext(ctx, `DELETE FROM family_members WHERE family_id=?1 OR user_id=?1`, familyID)
	return err
}
