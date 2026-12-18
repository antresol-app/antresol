// Package together keeps the sessions of «Смотреть вместе»: who watches which
// title, who is invited, where the picture stands (for a late comer or a
// client that reconnects), and the tokens that let a profile into the voice
// room. It holds no media and no WebRTC: the core only decides who may come.
package together

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"
)

const (
	// MaxMembers is how many profiles one session holds at a time.
	MaxMembers = 4
	// InviteTTL is how long an invitation waits to be taken.
	InviteTTL = 30 * time.Minute
	// EmptyGrace is how long a session with nobody joined waits for someone
	// to come back (a network blink) before it ends.
	EmptyGrace = 2 * time.Minute
	// IdleLimit ends a session nobody touched for this long, however many
	// are joined: a browser closed without leaving must not keep it alive.
	IdleLimit = 12 * time.Hour
	// endedKeep is how long an ended session stays readable (the events
	// that tell its members are built from it).
	endedKeep = 24 * time.Hour
	// maxSeqJump is how far above the held one a State's Seq may be: the
	// clients count their changes one by one, and a Seq of a clock would
	// shut every later change out for the life of the session.
	maxSeqJump = 1_000_000
)

// The statuses of a member.
const (
	StatusInvited  = "invited"
	StatusJoined   = "joined"
	StatusLeft     = "left"
	StatusDeclined = "declined"
)

var (
	ErrNotFound  = errors.New("together: no such session")
	ErrNotMember = errors.New("together: not a member of the session")
	ErrFull      = errors.New("together: the session is full")
	ErrStale     = errors.New("together: a newer state is already there")
	ErrInvalid   = errors.New("together: invalid value")
	ErrExpired   = errors.New("together: the invitation is no longer valid")
)

// State is where the picture stands: Position seconds into the whole title
// (not into a part or a transcode session) at AtMs on the server's clock,
// moving at Rate when Playing. Seq grows with every change; the greatest wins.
type State struct {
	ItemID   int64   `json:"itemId"`
	Position float64 `json:"position"`
	Rate     float64 `json:"rate"`
	Playing  bool    `json:"playing"`
	AtMs     int64   `json:"atMs"`
	By       int64   `json:"by"`
	Seq      int64   `json:"seq"`
}

// Member is a profile in a session.
type Member struct {
	UserID    int64
	Status    string
	InvitedBy int64     // 0: unknown (the inviter's profile is gone)
	InvitedAt time.Time // when the invitation was made
	JoinedAt  time.Time // when it last came in; zero: never
}

// Session is a session and its members, host first. ItemID is the title now
// playing (the next episode moves it). Ended sessions can still be read
// (Ended), but nothing changes in them.
type Session struct {
	ID, HostID, ItemID int64
	State              State
	Members            []Member
	Room               string
	Ended              bool
}

// Store keeps the sessions in the database. Now is the clock (nil: the
// system's).
type Store struct {
	DB  *sql.DB
	Now func() time.Time
}

// Clock is the store's time now (Now, or the system's).
func (s *Store) Clock() time.Time { return s.now() }

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func ms(t time.Time) int64 { return t.UnixMilli() }

// live is the SQL of the members who hold a seat: joined, or invited and not
// yet expired (the argument is the oldest invited_at that still counts).
const live = `(status='joined' OR (status='invited' AND invited_at>?))`

// Create opens a session of hostID's on item, hostID joined at once and the
// invite list invited. More than MaxMembers in all: ErrFull. The position
// starts at 0, paused: the host's client puts the real one right away.
func (s *Store) Create(ctx context.Context, hostID, itemID int64, invite []int64) (Session, error) {
	if hostID <= 0 || itemID <= 0 {
		return Session{}, ErrInvalid
	}
	others := distinct(invite, hostID)
	if len(others)+1 > MaxMembers {
		return Session{}, ErrFull
	}
	now := s.now()
	st, err := json.Marshal(State{ItemID: itemID, Rate: 1, AtMs: ms(now), By: hostID})
	if err != nil {
		return Session{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO together_sessions(host_id,item_id,state_json,created_at,updated_at) VALUES(?,?,?,?,?)`,
		hostID, itemID, string(st), ms(now), ms(now))
	if err != nil {
		return Session{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Session{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO together_members(session_id,user_id,status,invited_by,invited_at,joined_at) VALUES(?,?,?,?,?,?)`,
		id, hostID, StatusJoined, hostID, ms(now), ms(now)); err != nil {
		return Session{}, err
	}
	for _, u := range others {
		if _, err := tx.ExecContext(ctx, `INSERT INTO together_members(session_id,user_id,status,invited_by,invited_at) VALUES(?,?,?,?,?)`,
			id, u, StatusInvited, hostID, ms(now)); err != nil {
			return Session{}, err
		}
	}
	out, err := load(ctx, tx, id)
	if err != nil {
		return Session{}, err
	}
	return out, tx.Commit()
}

// Get is the session id (ended ones too: see Session.Ended); ErrNotFound
// when there is none.
func (s *Store) Get(ctx context.Context, id int64) (Session, error) {
	return load(ctx, s.DB, id)
}

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func load(ctx context.Context, q queryer, id int64) (Session, error) {
	var out Session
	var raw string
	var ended sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT id,host_id,item_id,state_json,ended_at FROM together_sessions WHERE id=?`, id).
		Scan(&out.ID, &out.HostID, &out.ItemID, &raw, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	if err := json.Unmarshal([]byte(raw), &out.State); err != nil {
		return Session{}, err
	}
	out.Ended = ended.Valid
	out.Room = "t" + strconv.FormatInt(out.ID, 10)
	rows, err := q.QueryContext(ctx, `SELECT user_id,status,invited_by,invited_at,joined_at FROM together_members WHERE session_id=? ORDER BY rowid`, id)
	if err != nil {
		return Session{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var m Member
		var by, joined sql.NullInt64
		var at int64
		if err := rows.Scan(&m.UserID, &m.Status, &by, &at, &joined); err != nil {
			return Session{}, err
		}
		m.InvitedBy = by.Int64
		m.InvitedAt = time.UnixMilli(at).UTC()
		if joined.Valid {
			m.JoinedAt = time.UnixMilli(joined.Int64).UTC()
		}
		out.Members = append(out.Members, m)
	}
	return out, rows.Err()
}

// open reads session id for a change: ErrNotFound when it is missing or ended.
func open(ctx context.Context, tx *sql.Tx, id int64) (Session, error) {
	cur, err := load(ctx, tx, id)
	if err != nil {
		return Session{}, err
	}
	if cur.Ended {
		return Session{}, ErrNotFound
	}
	return cur, nil
}

func (s *Store) touch(ctx context.Context, tx *sql.Tx, id int64, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE together_sessions SET updated_at=? WHERE id=?`, ms(now), id)
	return err
}

// seats counts the members holding a seat in session id, not counting
// except (0: all).
func (s *Store) seats(ctx context.Context, tx *sql.Tx, id, except int64, now time.Time) (int, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM together_members WHERE session_id=? AND user_id<>? AND `+live,
		id, except, ms(now.Add(-InviteTTL))).Scan(&n)
	return n, err
}

func fresh(m Member, now time.Time) bool {
	return m.Status == StatusJoined || (m.Status == StatusInvited && m.InvitedAt.After(now.Add(-InviteTTL)))
}

// Seated are the members of sess who hold a seat now: joined, or asked and
// not yet out of date.
func (s *Store) Seated(sess Session) []Member {
	now := s.now()
	var out []Member
	for _, m := range sess.Members {
		if fresh(m, now) {
			out = append(out, m)
		}
	}
	return out
}

func find(s Session, user int64) (Member, bool) {
	for _, m := range s.Members {
		if m.UserID == user {
			return m, true
		}
	}
	return Member{}, false
}

// Invite adds users to session id, invited by one of its joined members, and
// returns the ones it really added. Whoever left or declined is invited
// again; whoever holds a seat already is left alone (and is not returned).
// Over MaxMembers in all: ErrFull, and nobody is added.
func (s *Store) Invite(ctx context.Context, id, by int64, users []int64) ([]int64, error) {
	now := s.now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	cur, err := open(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if m, ok := find(cur, by); !ok || m.Status != StatusJoined {
		return nil, ErrNotMember
	}
	var add []int64
	for _, u := range distinct(users, by) {
		if m, ok := find(cur, u); ok && fresh(m, now) {
			continue
		}
		add = append(add, u)
	}
	if len(add) == 0 {
		return nil, nil
	}
	held, err := s.seats(ctx, tx, id, 0, now)
	if err != nil {
		return nil, err
	}
	// A member to be invited again holds no seat now (left, declined or an
	// old invitation), so the seats taken and the new ones just add up.
	if held+len(add) > MaxMembers {
		return nil, ErrFull
	}
	for _, u := range add {
		if _, err := tx.ExecContext(ctx, `INSERT INTO together_members(session_id,user_id,status,invited_by,invited_at) VALUES(?,?,?,?,?)
			ON CONFLICT(session_id,user_id) DO UPDATE SET status=excluded.status, invited_by=excluded.invited_by, invited_at=excluded.invited_at, joined_at=NULL`,
			id, u, StatusInvited, by, ms(now)); err != nil {
			return nil, err
		}
	}
	if err := s.touch(ctx, tx, id, now); err != nil {
		return nil, err
	}
	return add, tx.Commit()
}

// SetStatus moves userID to joined, left or declined. Joining needs a seat
// (a member who holds one, as a reconnect does, always has it; one who left
// finds it taken: ErrFull) and a valid invitation (an old or declined one:
// ErrExpired). Not a member: ErrNotMember. Only a member who was in can be
// «left» (and come back as long as the session lives and has a seat): one
// who never came in, or has declined, has declined however it says it, so
// that the time of an invitation cannot be got round.
func (s *Store) SetStatus(ctx context.Context, id, userID int64, status string) error {
	switch status {
	case StatusJoined, StatusLeft, StatusDeclined:
	default:
		return ErrInvalid
	}
	now := s.now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cur, err := open(ctx, tx, id)
	if err != nil {
		return err
	}
	m, ok := find(cur, userID)
	if !ok {
		return ErrNotMember
	}
	if status == StatusLeft && m.Status != StatusJoined && m.Status != StatusLeft {
		status = StatusDeclined
	}
	if status == StatusJoined && !fresh(m, now) {
		if m.Status != StatusLeft {
			return ErrExpired
		}
		held, err := s.seats(ctx, tx, id, userID, now)
		if err != nil {
			return err
		}
		if held >= MaxMembers {
			return ErrFull
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE together_members SET status=?, joined_at=CASE WHEN ?='joined' AND status<>'joined' THEN ? ELSE joined_at END
		WHERE session_id=? AND user_id=?`, status, status, ms(now), id, userID); err != nil {
		return err
	}
	if err := s.touch(ctx, tx, id, now); err != nil {
		return err
	}
	return tx.Commit()
}

// PutState stores st as the session's state when its Seq is above the
// stored one, and returns what is stored (By is userID whatever st says; a
// zero Rate is 1, a zero ItemID the session's). A Seq not above: the stored
// state and ErrStale; a Seq more than maxSeqJump above it: ErrInvalid. Only a
// joined member puts a state. A different ItemID moves the session to that
// title (the next episode: whether it may is for the caller to decide).
func (s *Store) PutState(ctx context.Context, id, userID int64, st State) (State, error) {
	if st.Rate == 0 {
		st.Rate = 1
	}
	if math.IsNaN(st.Position) || math.IsInf(st.Position, 0) || st.Position < 0 ||
		math.IsNaN(st.Rate) || st.Rate < 0.25 || st.Rate > 4 || st.AtMs < 0 || st.ItemID < 0 {
		return State{}, ErrInvalid
	}
	now := s.now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return State{}, err
	}
	defer tx.Rollback()
	cur, err := open(ctx, tx, id)
	if err != nil {
		return State{}, err
	}
	if m, ok := find(cur, userID); !ok || m.Status != StatusJoined {
		return State{}, ErrNotMember
	}
	if st.Seq <= cur.State.Seq {
		return cur.State, ErrStale
	}
	if st.Seq-cur.State.Seq > maxSeqJump {
		return State{}, ErrInvalid
	}
	st.By = userID
	if st.ItemID == 0 {
		st.ItemID = cur.ItemID
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return State{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE together_sessions SET state_json=?, item_id=?, updated_at=? WHERE id=?`,
		string(raw), st.ItemID, ms(now), id); err != nil {
		return State{}, err
	}
	return st, tx.Commit()
}

// Active is the sessions userID is in: joined, or invited within InviteTTL.
func (s *Store) Active(ctx context.Context, userID int64) ([]Session, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.id FROM together_sessions s JOIN together_members m ON m.session_id=s.id
		WHERE m.user_id=? AND s.ended_at IS NULL AND `+live+` ORDER BY s.id`,
		userID, ms(s.now().Add(-InviteTTL)))
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []Session{}
	for _, id := range ids {
		cur, err := s.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, cur)
	}
	return out, nil
}

// Present is the live sessions with somebody joined, for the check of who is
// really in the voice room.
func (s *Store) Present(ctx context.Context) ([]Session, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT s.id FROM together_sessions s WHERE s.ended_at IS NULL
		AND EXISTS (SELECT 1 FROM together_members m WHERE m.session_id=s.id AND m.status='joined') ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Session
	for _, id := range ids {
		cur, err := s.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, cur)
	}
	return out, nil
}

// Depart marks users of session id left, as their own leave would, when they
// are still joined and came in no later than since (one who came back after
// the check began stays). When nobody joined remains the session ends at
// once (ended): its members have been away long enough already. It returns
// the users it marked left; a missing or ended session: ErrNotFound.
func (s *Store) Depart(ctx context.Context, id int64, users []int64, since time.Time) (left []int64, ended bool, err error) {
	now := s.now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	cur, err := open(ctx, tx, id)
	if err != nil {
		return nil, false, err
	}
	for _, u := range distinct(users, 0) {
		m, ok := find(cur, u)
		if !ok || m.Status != StatusJoined || m.JoinedAt.After(since) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE together_members SET status=? WHERE session_id=? AND user_id=? AND status='joined'`,
			StatusLeft, id, u); err != nil {
			return nil, false, err
		}
		left = append(left, u)
	}
	if len(left) == 0 {
		return nil, false, nil
	}
	if err := s.touch(ctx, tx, id, now); err != nil {
		return nil, false, err
	}
	var joined int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM together_members WHERE session_id=? AND status='joined'`, id).Scan(&joined); err != nil {
		return nil, false, err
	}
	if joined == 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE together_sessions SET ended_at=? WHERE id=?`, ms(now), id); err != nil {
			return nil, false, err
		}
		ended = true
	}
	return left, ended, tx.Commit()
}

// Sweep drops the invitations older than InviteTTL, ends the sessions with
// nobody joined for EmptyGrace and those untouched for IdleLimit, forgets
// the ones that ended endedKeep ago, and returns the sessions it ended now.
func (s *Store) Sweep(ctx context.Context) (ended []int64, err error) {
	now := s.now()
	// Most rounds find nothing: a read tells so without the write lock, which
	// a long writer (a scan, an import) would make the round wait for.
	var due bool
	if err := s.DB.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM together_members m JOIN together_sessions s ON s.id=m.session_id
			WHERE m.status='invited' AND m.invited_at<=? AND s.ended_at IS NULL)
		OR EXISTS(SELECT 1 FROM together_sessions s WHERE s.ended_at IS NULL AND (
			s.updated_at<=? OR (s.updated_at<=? AND NOT EXISTS (SELECT 1 FROM together_members m WHERE m.session_id=s.id AND m.status='joined'))))
		OR EXISTS(SELECT 1 FROM together_sessions WHERE ended_at IS NOT NULL AND ended_at<=?)`,
		ms(now.Add(-InviteTTL)), ms(now.Add(-IdleLimit)), ms(now.Add(-EmptyGrace)), ms(now.Add(-endedKeep))).Scan(&due); err != nil {
		return nil, err
	}
	if !due {
		return nil, nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM together_members WHERE status='invited' AND invited_at<=?
		AND session_id IN (SELECT id FROM together_sessions WHERE ended_at IS NULL)`, ms(now.Add(-InviteTTL))); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT s.id FROM together_sessions s WHERE s.ended_at IS NULL AND (
		s.updated_at<=? OR (s.updated_at<=? AND NOT EXISTS (SELECT 1 FROM together_members m WHERE m.session_id=s.id AND m.status='joined')))
		ORDER BY s.id`, ms(now.Add(-IdleLimit)), ms(now.Add(-EmptyGrace)))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ended = append(ended, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range ended {
		if _, err := tx.ExecContext(ctx, `UPDATE together_sessions SET ended_at=? WHERE id=?`, ms(now), id); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM together_sessions WHERE ended_at IS NOT NULL AND ended_at<=?`, ms(now.Add(-endedKeep))); err != nil {
		return nil, err
	}
	return ended, tx.Commit()
}

// distinct is ids once each, in order, without skip.
func distinct(ids []int64, skip int64) []int64 {
	var out []int64
	seen := map[int64]bool{skip: true}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
