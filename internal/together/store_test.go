package together

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db/dbtest"
)

type env struct {
	s     *Store
	d     *sql.DB
	now   time.Time
	users []int64
}

func (e *env) advance(d time.Duration) { e.now = e.now.Add(d) }

// newEnv opens a database with six profiles; e.users holds their ids.
func newEnv(t *testing.T) *env {
	t.Helper()
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	e := &env{d: d, now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
	st := auth.NewStore(d)
	for _, n := range []string{"Мама", "Папа", "Саша", "Маша", "Бабушка", "Дед"} {
		u, err := st.CreateUser(context.Background(), auth.NewUser{Name: n})
		if err != nil {
			t.Fatal(err)
		}
		e.users = append(e.users, u.ID)
	}
	e.s = &Store{DB: d, Now: func() time.Time { return e.now }}
	return e
}

func statusOf(s Session, user int64) string {
	for _, m := range s.Members {
		if m.UserID == user {
			return m.Status
		}
	}
	return ""
}

func TestCreateLimitsToFour(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	s, err := e.s.Create(ctx, u[0], 77, []int64{u[1], u[2], u[3]})
	if err != nil {
		t.Fatal(err)
	}
	if s.HostID != u[0] || s.ItemID != 77 || s.Room != "t"+strconv.FormatInt(s.ID, 10) || len(s.Members) != 4 {
		t.Fatalf("%+v", s)
	}
	if statusOf(s, u[0]) != StatusJoined || statusOf(s, u[1]) != StatusInvited {
		t.Fatalf("%+v", s.Members)
	}
	if s.State.ItemID != 77 || s.State.Rate != 1 || s.State.Playing || s.State.Seq != 0 || s.State.By != u[0] {
		t.Fatalf("%+v", s.State)
	}
	// The host and a repeated profile count once.
	if _, err := e.s.Create(ctx, u[0], 77, []int64{u[0], u[1], u[1], u[2], u[3]}); err != nil {
		t.Fatalf("host and repeats counted twice: %v", err)
	}
	// A fifth profile does not fit, in Create and in Invite.
	if _, err := e.s.Create(ctx, u[0], 77, []int64{u[1], u[2], u[3], u[4]}); !errors.Is(err, ErrFull) {
		t.Fatalf("create with five: %v", err)
	}
	if _, err := e.s.Invite(ctx, s.ID, u[0], []int64{u[4]}); !errors.Is(err, ErrFull) {
		t.Fatalf("invite a fifth: %v", err)
	}
	// A seat that frees up is taken again.
	if err := e.s.SetStatus(ctx, s.ID, u[1], StatusDeclined); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Invite(ctx, s.ID, u[0], []int64{u[4]}); err != nil {
		t.Fatal(err)
	}
	// The declined one cannot come back into a full session.
	if _, err := e.s.Invite(ctx, s.ID, u[0], []int64{u[1]}); !errors.Is(err, ErrFull) {
		t.Fatalf("invite again into a full one: %v", err)
	}
	if _, err := e.s.Get(ctx, 9999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing: %v", err)
	}
}

func TestStateSeqMonotonic(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	s, err := e.s.Create(ctx, u[0], 5, []int64{u[1]})
	if err != nil {
		t.Fatal(err)
	}
	// Only a joined member puts a state.
	if _, err := e.s.PutState(ctx, s.ID, u[1], State{Position: 1, Seq: 1}); !errors.Is(err, ErrNotMember) {
		t.Fatalf("invited puts: %v", err)
	}
	if err := e.s.SetStatus(ctx, s.ID, u[1], StatusJoined); err != nil {
		t.Fatal(err)
	}
	got, err := e.s.PutState(ctx, s.ID, u[0], State{ItemID: 5, Position: 20, Rate: 1, Playing: true, AtMs: 1000, By: 999, Seq: 2})
	if err != nil || got.Seq != 2 || got.By != u[0] {
		t.Fatalf("seq 2: %+v %v", got, err) // By is who put it, not what the client says
	}
	cur, err := e.s.PutState(ctx, s.ID, u[1], State{ItemID: 5, Position: 3, Rate: 1, Seq: 1})
	if !errors.Is(err, ErrStale) || cur.Seq != 2 || cur.Position != 20 || !cur.Playing {
		t.Fatalf("seq 1 after 2: %+v %v", cur, err)
	}
	if _, err := e.s.PutState(ctx, s.ID, u[1], State{ItemID: 5, Position: 3, Rate: 1, Seq: 2}); !errors.Is(err, ErrStale) {
		t.Fatalf("the same seq twice: %v", err)
	}
	back, _ := e.s.Get(ctx, s.ID)
	if back.State.Seq != 2 || back.State.Position != 20 || back.State.AtMs != 1000 {
		t.Fatalf("stored %+v", back.State)
	}
	// The next episode moves the session to its title.
	if _, err := e.s.PutState(ctx, s.ID, u[1], State{ItemID: 6, Rate: 1, Seq: 3}); err != nil {
		t.Fatal(err)
	}
	if back, _ = e.s.Get(ctx, s.ID); back.ItemID != 6 || back.State.ItemID != 6 {
		t.Fatalf("item %d / %d", back.ItemID, back.State.ItemID)
	}
	for _, bad := range []State{{Position: -1, Seq: 9}, {Rate: 9, Seq: 9}, {Rate: -1, Seq: 9}} {
		if _, err := e.s.PutState(ctx, s.ID, u[0], bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestActiveHidesOldInvites(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	s, err := e.s.Create(ctx, u[0], 5, []int64{u[1], u[2]})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.SetStatus(ctx, s.ID, u[2], StatusDeclined); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		user int64
		want int
	}{{u[0], 1}, {u[1], 1}, {u[2], 0}, {u[3], 0}} {
		if got, err := e.s.Active(ctx, c.user); err != nil || len(got) != c.want {
			t.Fatalf("user %d: %d sessions, %v", c.user, len(got), err)
		}
	}
	e.advance(29 * time.Minute)
	if got, _ := e.s.Active(ctx, u[1]); len(got) != 1 {
		t.Fatal("a 29-minute invitation is gone")
	}
	e.advance(2 * time.Minute) // 31 min
	if got, _ := e.s.Active(ctx, u[1]); len(got) != 0 {
		t.Fatalf("a 31-minute invitation is still offered: %+v", got)
	}
	if got, _ := e.s.Active(ctx, u[0]); len(got) != 1 {
		t.Fatal("the host's own session is gone with the old invite")
	}
	// It cannot be accepted any more either.
	if err := e.s.SetStatus(ctx, s.ID, u[1], StatusJoined); !errors.Is(err, ErrExpired) {
		t.Fatalf("join on an old invite: %v", err)
	}
	// A fresh invitation brings it back.
	if _, err := e.s.Invite(ctx, s.ID, u[0], []int64{u[1]}); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.Active(ctx, u[1]); len(got) != 1 {
		t.Fatal("re-invited, still hidden")
	}
	if err := e.s.SetStatus(ctx, s.ID, u[1], StatusJoined); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour) // a joined member's session stays
	if got, _ := e.s.Active(ctx, u[1]); len(got) != 1 {
		t.Fatal("joined, hidden after an hour")
	}
}

func TestSweepEndsEmptySession(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	empty, _ := e.s.Create(ctx, u[0], 5, []int64{u[1]})
	busy, _ := e.s.Create(ctx, u[2], 5, []int64{u[3]})
	if err := e.s.SetStatus(ctx, empty.ID, u[0], StatusLeft); err != nil {
		t.Fatal(err)
	}
	e.advance(119 * time.Second)
	if ended, err := e.s.Sweep(ctx); err != nil || len(ended) != 0 {
		t.Fatalf("ended after 119 s: %v %v", ended, err)
	}
	e.advance(2 * time.Second) // 2 min 1 s with nobody joined
	ended, err := e.s.Sweep(ctx)
	if err != nil || !slices.Equal(ended, []int64{empty.ID}) {
		t.Fatalf("ended %v %v", ended, err)
	}
	got, err := e.s.Get(ctx, empty.ID)
	if err != nil || !got.Ended {
		t.Fatalf("%+v %v", got, err)
	}
	if a, _ := e.s.Active(ctx, u[1]); len(a) != 0 {
		t.Fatalf("an ended session is offered: %+v", a)
	}
	if err := e.s.SetStatus(ctx, empty.ID, u[1], StatusJoined); !errors.Is(err, ErrNotFound) {
		t.Fatalf("join an ended one: %v", err)
	}
	if _, err := e.s.PutState(ctx, empty.ID, u[0], State{Rate: 1, Seq: 5}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("state to an ended one: %v", err)
	}
	if ended, _ := e.s.Sweep(ctx); len(ended) != 0 {
		t.Fatalf("ended twice: %v", ended)
	}
	if b, _ := e.s.Get(ctx, busy.ID); b.Ended {
		t.Fatal("a session with a joined member ended")
	}
}

func TestSweepDropsOldInvitesAndForgottenSessions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	s, _ := e.s.Create(ctx, u[0], 5, []int64{u[1], u[2]})
	e.advance(20 * time.Minute)
	if err := e.s.SetStatus(ctx, s.ID, u[2], StatusJoined); err != nil {
		t.Fatal(err)
	}
	e.advance(11 * time.Minute) // u[1]'s invite is 31 min old, u[2] joined 11 min ago
	if _, err := e.s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := e.s.Get(ctx, s.ID)
	if statusOf(got, u[1]) != "" || statusOf(got, u[2]) != StatusJoined || got.Ended {
		t.Fatalf("%+v", got)
	}
	// The expired seat is free again.
	if _, err := e.s.Invite(ctx, s.ID, u[0], []int64{u[3], u[1]}); err != nil {
		t.Fatalf("seat of the expired invite: %v", err)
	}
	if _, err := e.s.Invite(ctx, s.ID, u[0], []int64{u[4]}); !errors.Is(err, ErrFull) {
		t.Fatalf("a fifth: %v", err)
	}
	// Nobody touched it for half a day (a browser closed without leaving).
	e.advance(13 * time.Hour)
	ended, err := e.s.Sweep(ctx)
	if err != nil || !slices.Equal(ended, []int64{s.ID}) {
		t.Fatalf("%v %v", ended, err)
	}
	// An ended session is forgotten after a day.
	e.advance(25 * time.Hour)
	if _, err := e.s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Get(ctx, s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

// A sweep with nothing to end or drop only reads: a writer that holds the
// database (a scan, an import) is not waited for, and so the sweep that runs
// all day on a server nobody watches together on never logs "database is
// locked". With something to do it writes, as before.
func TestSweepWithNothingToDoTakesNoWriteLock(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	// nothing at all
	hold, err := e.d.BeginTx(ctx, nil) // _txlock=immediate: the write lock
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	quick := func() ([]int64, error) {
		c, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		start := time.Now()
		ended, err := e.s.Sweep(c)
		if d := time.Since(start); d > 800*time.Millisecond {
			t.Errorf("the sweep waited %v for the writer", d)
		}
		return ended, err
	}
	if ended, err := quick(); err != nil || len(ended) != 0 {
		t.Fatalf("an empty database: %v %v", ended, err)
	}
	hold.Rollback()
	// a session in its first minutes, an invitation not yet old: nothing to do either
	s, err := e.s.Create(ctx, u[0], 5, []int64{u[1]})
	if err != nil {
		t.Fatal(err)
	}
	e.advance(time.Minute)
	if hold, err = e.d.BeginTx(ctx, nil); err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	if ended, err := quick(); err != nil || len(ended) != 0 {
		t.Fatalf("a fresh session: %v %v", ended, err)
	}
	hold.Rollback()
	// the work is not skipped: an old invitation goes, an idle session ends
	e.advance(31 * time.Minute)
	if _, err := e.s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.Get(ctx, s.ID); statusOf(got, u[1]) != "" {
		t.Fatalf("an old invitation stays: %+v", got)
	}
	e.advance(IdleLimit)
	if ended, err := e.s.Sweep(ctx); err != nil || !slices.Equal(ended, []int64{s.ID}) {
		t.Fatalf("an idle session: %v %v", ended, err)
	}
	e.advance(endedKeep + time.Minute)
	if _, err := e.s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Get(ctx, s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an ended session is kept: %v", err)
	}
}

func TestJoinNeedsASeat(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	s, _ := e.s.Create(ctx, u[0], 5, []int64{u[1], u[2], u[3]})
	for _, x := range u[1:4] {
		if err := e.s.SetStatus(ctx, s.ID, x, StatusJoined); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.s.SetStatus(ctx, s.ID, u[3], StatusLeft); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Invite(ctx, s.ID, u[0], []int64{u[4]}); err != nil {
		t.Fatal(err)
	}
	// u[3] left and the seat went to someone else.
	if err := e.s.SetStatus(ctx, s.ID, u[3], StatusJoined); !errors.Is(err, ErrFull) {
		t.Fatalf("%v", err)
	}
	// Joining again while holding the seat (a reconnect) is fine.
	if err := e.s.SetStatus(ctx, s.ID, u[1], StatusJoined); err != nil {
		t.Fatal(err)
	}
	// Not a member, and only a joined member invites.
	if err := e.s.SetStatus(ctx, s.ID, u[5], StatusJoined); !errors.Is(err, ErrNotMember) {
		t.Fatalf("%v", err)
	}
	if _, err := e.s.Invite(ctx, s.ID, u[3], []int64{u[5]}); !errors.Is(err, ErrNotMember) {
		t.Fatalf("a member who left invites: %v", err)
	}
	if err := e.s.SetStatus(ctx, s.ID, u[1], "gone"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
}

func TestCascadeOnUserDelete(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	s, _ := e.s.Create(ctx, u[0], 5, []int64{u[1], u[2]})
	if _, err := e.s.Invite(ctx, s.ID, u[0], []int64{u[3]}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Exec(`DELETE FROM users WHERE id=?`, u[1]); err != nil {
		t.Fatal(err)
	}
	got, err := e.s.Get(ctx, s.ID)
	if err != nil || statusOf(got, u[1]) != "" || len(got.Members) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	// An inviter who goes does not take the invited with them.
	if _, err := e.d.Exec(`UPDATE together_members SET invited_by=? WHERE session_id=? AND user_id=?`, u[2], s.ID, u[3]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Exec(`DELETE FROM users WHERE id=?`, u[2]); err != nil {
		t.Fatal(err)
	}
	if got, _ = e.s.Get(ctx, s.ID); statusOf(got, u[3]) != StatusInvited {
		t.Fatalf("%+v", got.Members)
	}
	// The host going takes the session and its members.
	if _, err := e.d.Exec(`DELETE FROM users WHERE id=?`, u[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Get(ctx, s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	var n int
	if err := e.d.QueryRow(`SELECT COUNT(*) FROM together_members`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d members left, %v", n, err)
	}
}

// Whoever never came in and «leaves» has declined: the 30 minutes of an
// invitation are not a way round by saying «left», which can come back any
// time while the session lives.
func TestLeaveBeforeJoiningDeclines(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	s, err := e.s.Create(ctx, u[0], 5, []int64{u[1], u[2], u[3]})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range u[1:3] {
		if err := e.s.SetStatus(ctx, s.ID, x, StatusLeft); err != nil {
			t.Fatal(err)
		}
	}
	// the one that said «Позже» and then «leaves» has still declined
	if err := e.s.SetStatus(ctx, s.ID, u[3], StatusDeclined); err != nil {
		t.Fatal(err)
	}
	if err := e.s.SetStatus(ctx, s.ID, u[3], StatusLeft); err != nil {
		t.Fatal(err)
	}
	got, _ := e.s.Get(ctx, s.ID)
	for _, x := range u[1:4] {
		if statusOf(got, x) != StatusDeclined {
			t.Errorf("%d is %s", x, statusOf(got, x))
		}
	}
	// the invitation was fresh a moment ago, and now is not: no late way in
	e.advance(InviteTTL + time.Minute)
	for _, x := range u[1:4] {
		if err := e.s.SetStatus(ctx, s.ID, x, StatusJoined); !errors.Is(err, ErrExpired) {
			t.Errorf("%d joins late: %v", x, err)
		}
	}
	// one who was in and left comes back as before
	if err := e.s.SetStatus(ctx, s.ID, u[0], StatusLeft); err != nil {
		t.Fatal(err)
	}
	if got, _ = e.s.Get(ctx, s.ID); statusOf(got, u[0]) != StatusLeft {
		t.Fatalf("a joined member leaves: %s", statusOf(got, u[0]))
	}
	if err := e.s.SetStatus(ctx, s.ID, u[0], StatusJoined); err != nil {
		t.Errorf("back after leaving: %v", err)
	}
}

// A seq far above the held one would make every later put 409 for the life
// of the session: it is refused, one a step away still goes.
func TestStateSeqJumpIsBounded(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	s, _ := e.s.Create(ctx, u[0], 5, nil)
	if _, err := e.s.PutState(ctx, s.ID, u[0], State{Rate: 1, Seq: 2}); err != nil {
		t.Fatal(err)
	}
	for _, seq := range []int64{2 + maxSeqJump + 1, 1_700_000_000_000, math.MaxInt64} {
		if _, err := e.s.PutState(ctx, s.ID, u[0], State{Rate: 1, Seq: seq}); !errors.Is(err, ErrInvalid) {
			t.Errorf("seq %d: %v", seq, err)
		}
	}
	if got, _ := e.s.Get(ctx, s.ID); got.State.Seq != 2 {
		t.Fatalf("a refused put changed the state: %+v", got.State)
	}
	if _, err := e.s.PutState(ctx, s.ID, u[0], State{Rate: 1, Seq: 2 + maxSeqJump}); err != nil {
		t.Errorf("the farthest seq allowed: %v", err)
	}
	if _, err := e.s.PutState(ctx, s.ID, u[0], State{Rate: 1, Seq: 2 + maxSeqJump + 1}); err != nil {
		t.Errorf("the one after it: %v", err)
	}
}

// Invite says who it really added: not a member in already, not one whose
// invitation still stands, but one who declined, left or let an invitation
// go out of date.
func TestInviteReturnsWhoWasAdded(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := e.users
	s, _ := e.s.Create(ctx, u[0], 5, []int64{u[1], u[2]})
	if err := e.s.SetStatus(ctx, s.ID, u[1], StatusJoined); err != nil {
		t.Fatal(err)
	}
	added, err := e.s.Invite(ctx, s.ID, u[0], []int64{u[0], u[1], u[2], u[3], u[3]})
	if err != nil || !slices.Equal(added, []int64{u[3]}) {
		t.Fatalf("added %v, %v", added, err)
	}
	if added, err = e.s.Invite(ctx, s.ID, u[0], []int64{u[1], u[2], u[3]}); err != nil || len(added) != 0 {
		t.Fatalf("nobody new: %v, %v", added, err)
	}
	if err := e.s.SetStatus(ctx, s.ID, u[2], StatusDeclined); err != nil {
		t.Fatal(err)
	}
	if added, err = e.s.Invite(ctx, s.ID, u[0], []int64{u[2], u[3]}); err != nil || !slices.Equal(added, []int64{u[2]}) {
		t.Fatalf("one who declined: %v, %v", added, err)
	}
	e.advance(InviteTTL + time.Minute)
	if added, err = e.s.Invite(ctx, s.ID, u[0], []int64{u[2], u[3]}); err != nil || !slices.Equal(added, []int64{u[2], u[3]}) {
		t.Fatalf("invitations out of date: %v, %v", added, err)
	}
	// nobody is added to a full session
	if added, err = e.s.Invite(ctx, s.ID, u[0], []int64{u[4], u[5]}); !errors.Is(err, ErrFull) || len(added) != 0 {
		t.Fatalf("a full session: %v, %v", added, err)
	}
}
