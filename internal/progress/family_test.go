package progress

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
)

// famEnv: the Family profile F with members D (Anna) and P (Boris), and X
// (Clara), who is not a member.
type famEnv struct {
	*env
	f, d, p, x int64
	t0         time.Time
}

func newFamilyEnv(t *testing.T) *famEnv {
	t.Helper()
	e := newEnv(t)
	u, err := e.users.CreateUser(ctx, auth.NewUser{Name: "Family", Family: true})
	if err != nil {
		t.Fatal(err)
	}
	fe := &famEnv{env: e, f: u.ID, d: e.user("Anna"), p: e.user("Boris"), x: e.user("Clara"), t0: e.clock.Add(-24 * time.Hour)}
	for _, m := range []int64{fe.d, fe.p} {
		e.must(e.users.SetFamilyMember(ctx, fe.f, m, true))
	}
	return fe
}

// at is t0 plus sec seconds.
func (e *famEnv) at(sec int) time.Time { return e.t0.Add(time.Duration(sec) * time.Second) }

func (e *famEnv) get(user, item int64) Entry {
	e.t.Helper()
	g, err := e.s.Get(ctx, user, item)
	if err != nil {
		e.t.Fatalf("get %d/%d: %v", user, item, err)
	}
	return g
}

func (e *famEnv) none(user, item int64) {
	e.t.Helper()
	if g, err := e.s.Get(ctx, user, item); !errors.Is(err, ErrNotFound) {
		e.t.Fatalf("user %d has a row for %d: %+v %v", user, item, g, err)
	}
}

func (e *famEnv) own(user, item int64) (OwnMark, bool) {
	e.t.Helper()
	m, ok, err := e.s.OwnFor(ctx, user, item)
	e.must(err)
	return m, ok
}

// markPos is the stored own mark's position (-1: none), whatever OwnFor offers.
func (e *famEnv) markPos(user, item int64) int64 {
	e.t.Helper()
	var pos int64
	err := e.s.db.QueryRowContext(ctx, `SELECT position_ms FROM progress_own WHERE user_id=? AND item_id=?`, user, item).Scan(&pos)
	if errors.Is(err, sql.ErrNoRows) {
		return -1
	}
	e.must(err)
	return pos
}

func (e *famEnv) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	e.must(e.s.db.QueryRowContext(ctx, q, args...).Scan(&n))
	return n
}

func TestFamilyWriteReachesAllMembers(t *testing.T) {
	e := newFamilyEnv(t)
	m, ep := e.movie("Film"), e.ep("Show", 1, 1)
	e.must(e.s.SaveAt(ctx, e.f, m, 30_000, 100_000, e.at(0)))
	e.must(e.s.PlayedAt(ctx, e.f, ep, 50_000, 100_000, e.at(10)))
	for _, u := range []int64{e.d, e.p} {
		if g := e.get(u, m); g.PositionMs != 30_000 || g.ViaFamily != e.f || g.Finished {
			t.Fatalf("member %d movie: %+v", u, g)
		}
		if g := e.get(u, ep); g.PositionMs != 50_000 || g.ViaFamily != e.f {
			t.Fatalf("member %d episode: %+v", u, g)
		}
	}
	if g := e.get(e.f, m); g.ViaFamily != 0 {
		t.Fatalf("the Family's own row: %+v", g)
	}
	e.none(e.x, m)
	e.none(e.x, ep)
}

func TestFamilyNeverTouchesOwnMark(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.d, m, 43_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, m, 65_000, 100_000, e.at(10)))
	e.must(e.s.SaveAt(ctx, e.f, m, 90_000, 100_000, e.at(20)))
	if g := e.get(e.d, m); g.PositionMs != 90_000 || g.ViaFamily != e.f {
		t.Fatalf("Anna's row: %+v", g)
	}
	if o, ok := e.own(e.d, m); !ok || o.PositionMs != 43_000 || o.DurationMs != 100_000 || o.ItemID != m || o.Played || !o.UpdatedAt.Equal(e.at(0)) {
		t.Fatalf("Anna's mark: %+v %v", o, ok)
	}
	if o, ok := e.own(e.p, m); ok {
		t.Fatalf("Boris has a mark: %+v", o)
	}
	if e.markPos(e.p, m) != -1 {
		t.Fatal("the Family wrote Boris a mark")
	}
}

// Review Focus 1: Anna on her phone and the Family on the TV report the same
// movie in turn, 10 s apart.
func TestPingPongStable(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	var lastAnna int64 = -1
	for i := 0; i < 12; i++ {
		at := e.at(10 * i)
		var who, pos int64
		if i%2 == 0 {
			who, pos = e.d, int64(10_000+1_000*i) // the phone
		} else {
			who, pos = e.f, int64(500_000+1_000*i) // the TV
		}
		e.must(e.s.PlayedAt(ctx, who, m, pos, 6_000_000, at))
		if who == e.d {
			lastAnna = pos
		}
		g := e.get(e.d, m)
		if g.PositionMs != pos || !g.UpdatedAt.Equal(at) {
			t.Fatalf("step %d: row %+v, want the last write %d", i, g, pos)
		}
		if who == e.d && g.ViaFamily != 0 || who == e.f && g.ViaFamily != e.f {
			t.Fatalf("step %d: via %d", i, g.ViaFamily)
		}
		if p := e.markPos(e.d, m); p != lastAnna {
			t.Fatalf("step %d: mark %d, want Anna's last %d", i, p, lastAnna)
		}
		o, ok := e.own(e.d, m)
		if who == e.d && ok {
			t.Fatalf("step %d: the mark is offered while it is the row: %+v", i, o)
		}
		if who == e.f && (!ok || o.PositionMs != lastAnna) {
			t.Fatalf("step %d: offered %+v %v, want %d", i, o, ok, lastAnna)
		}
	}
	if o, ok := e.own(e.d, m); !ok || o.PositionMs != lastAnna {
		t.Fatalf("at the end: %+v %v, want Anna's last report %d", o, ok, lastAnna)
	}
}

// Review Focus 2: an offline report of Anna's arrives late.
func TestStaleOwnWriteKeepsMark(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.d, m, 43_000, 6_000_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, m, 650_000, 6_000_000, e.at(100)))
	// older than the row, newer than the mark
	e.must(e.s.PlayedAt(ctx, e.d, m, 50_000, 6_000_000, e.at(50)))
	if g := e.get(e.d, m); g.PositionMs != 650_000 || g.ViaFamily != e.f {
		t.Fatalf("the row went back: %+v", g)
	}
	if o, ok := e.own(e.d, m); !ok || o.PositionMs != 50_000 || !o.UpdatedAt.Equal(e.at(50)) {
		t.Fatalf("mark: %+v %v", o, ok)
	}
	// older than the mark: nothing
	e.must(e.s.SaveAt(ctx, e.d, m, 47_000, 6_000_000, e.at(20)))
	if o, ok := e.own(e.d, m); !ok || o.PositionMs != 50_000 || !o.UpdatedAt.Equal(e.at(50)) {
		t.Fatalf("an older report moved the mark: %+v %v", o, ok)
	}
	if g := e.get(e.d, m); g.PositionMs != 650_000 || g.ViaFamily != e.f {
		t.Fatalf("row: %+v", g)
	}
	// a stale finished report of Anna's does not take her mark away either
	e.must(e.s.SaveAt(ctx, e.d, m, 5_900_000, 6_000_000, e.at(60)))
	if o, ok := e.own(e.d, m); !ok || !o.Played || !o.UpdatedAt.Equal(e.at(60)) {
		t.Fatalf("a stale finish: %+v %v", o, ok)
	}
	// no played time for a stale report
	if n := e.count(`SELECT COUNT(*) FROM watch_time WHERE user_id=?`, e.d); n != 0 {
		t.Fatalf("%d watch_time rows", n)
	}
}

func TestOwnWriteWinningRowHidesMark(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.d, m, 43_000, 6_000_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, m, 650_000, 6_000_000, e.at(10)))
	e.must(e.s.SaveAt(ctx, e.d, m, 70_000, 6_000_000, e.at(20)))
	if g := e.get(e.d, m); g.PositionMs != 70_000 || g.ViaFamily != 0 {
		t.Fatalf("row: %+v", g)
	}
	if o, ok := e.own(e.d, m); ok {
		t.Fatalf("offered: %+v", o)
	}
	e.must(e.s.SaveAt(ctx, e.f, m, 700_000, 6_000_000, e.at(30)))
	if o, ok := e.own(e.d, m); !ok || o.PositionMs != 70_000 {
		t.Fatalf("after the Family again: %+v %v", o, ok)
	}
	// Boris was never written by himself: the Family's rows only
	if g := e.get(e.p, m); g.PositionMs != 700_000 || g.ViaFamily != e.f {
		t.Fatalf("Boris: %+v", g)
	}
}

func TestOwnCompletionDeletesMark(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.d, m, 43_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, m, 65_000, 100_000, e.at(10)))
	e.must(e.s.SaveAt(ctx, e.d, m, 95_000, 100_000, e.at(20)))
	if g := e.get(e.d, m); !g.Finished || g.ViaFamily != 0 {
		t.Fatalf("row: %+v", g)
	}
	if p := e.markPos(e.d, m); p != -1 {
		t.Fatalf("the mark is left: %d", p)
	}
	// the Family writing over her completion keeps it as her mark
	e.must(e.s.SaveAt(ctx, e.f, m, 10_000, 100_000, e.at(30)))
	if o, ok := e.own(e.d, m); !ok || !o.Played || o.PositionMs != 95_000 || !o.UpdatedAt.Equal(e.at(20)) {
		t.Fatalf("her completion as the mark: %+v %v", o, ok)
	}
}

// Review I1: a late report of Anna's other device, older than her own
// completion, writes no mark: the mark never goes back in time.
func TestLateOwnReportAfterOwnFinish(t *testing.T) {
	e := newFamilyEnv(t)
	m, ep1, ep2 := e.movie("Film"), e.ep("Show", 1, 1), e.ep("Show", 1, 2)
	series := e.seriesOf(ep1)
	e.must(e.s.SaveAt(ctx, e.d, m, 99_000, 100_000, e.at(100)))
	e.must(e.s.SaveAt(ctx, e.d, m, 80_000, 100_000, e.at(90)))
	e.must(e.s.MarkWatchedAt(ctx, e.d, m, true, e.at(95)))
	if p := e.markPos(e.d, m); p != -1 {
		t.Fatalf("a late report wrote a mark: %d", p)
	}
	e.must(e.s.SaveAt(ctx, e.f, m, 10_000, 100_000, e.at(200)))
	if o, ok := e.own(e.d, m); !ok || !o.Played || !o.UpdatedAt.Equal(e.at(100)) {
		t.Fatalf("offered %+v %v, want her completion at 100", o, ok)
	}
	// the series pointer does not go back either
	e.must(e.s.SaveAt(ctx, e.d, ep2, 40_000, 100_000, e.at(100)))
	e.must(e.s.SaveAt(ctx, e.d, ep1, 50_000, 100_000, e.at(90)))
	if n := e.count(`SELECT item_id FROM progress_own_last WHERE user_id=? AND series_id=?`, e.d, series); int64(n) != ep2 {
		t.Fatalf("pointer at %d, want %d", n, ep2)
	}
}

// Review I2: the Family rewatches what Anna finished herself, then marks it
// unwatched; going back to her mark makes it watched again.
func TestFamilyRewatchKeepsOwnCompletion(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.d, m, 99_000, 100_000, e.at(100)))
	e.must(e.s.SaveAt(ctx, e.f, m, 5_000, 100_000, e.at(200)))
	if g := e.get(e.d, m); g.Finished || g.ViaFamily != e.f || g.PositionMs != 5_000 {
		t.Fatalf("the row takes the Family's position: %+v", g)
	}
	// a late report of her second device changes nothing
	e.must(e.s.SaveAt(ctx, e.d, m, 30_000, 100_000, e.at(50)))
	if o, ok := e.own(e.d, m); !ok || !o.Played || o.PositionMs != 99_000 || !o.UpdatedAt.Equal(e.at(100)) {
		t.Fatalf("mark %+v %v", o, ok)
	}
	e.must(e.s.MarkWatched(ctx, e.f, m, false))
	e.none(e.d, m)
	if o, ok := e.own(e.d, m); !ok || !o.Played || !o.UpdatedAt.Equal(e.at(100)) {
		t.Fatalf("after the Family's unwatched: %+v %v", o, ok)
	}
	var watched [][2]int64
	e.s.OnWatchedChange = func(_ context.Context, u, i int64) { watched = append(watched, [2]int64{u, i}) }
	got, err := e.s.RestoreOwn(ctx, e.d, m)
	e.must(err)
	if !got.Finished || got.ViaFamily != 0 || got.PositionMs != 99_000 {
		t.Fatalf("restored %+v", got)
	}
	if len(watched) != 1 || watched[0] != [2]int64{e.d, m} {
		t.Fatalf("OnWatchedChange %v", watched)
	}
}

// Review I2 for a series: the Family rewatched an episode Anna finished;
// going back to her place keeps that episode watched.
func TestRestoreOwnSeriesKeepsOwnFinishedEpisode(t *testing.T) {
	e := newFamilyEnv(t)
	ep1, ep2, ep3 := e.ep("Show", 1, 1), e.ep("Show", 1, 2), e.ep("Show", 1, 3)
	series := e.seriesOf(ep1)
	e.must(e.s.SaveAt(ctx, e.d, ep1, 100_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.d, ep2, 43_000, 100_000, e.at(10)))
	e.must(e.s.SaveAt(ctx, e.f, ep1, 100_000, 100_000, e.at(100)))
	e.must(e.s.SaveAt(ctx, e.f, ep2, 100_000, 100_000, e.at(110)))
	e.must(e.s.SaveAt(ctx, e.f, ep3, 20_000, 100_000, e.at(120)))
	e.must(e.s.MarkWatched(ctx, e.f, ep1, false))
	if o, ok := e.own(e.d, series); !ok || o.ItemID != ep2 || o.PositionMs != 43_000 {
		t.Fatalf("series mark %+v %v", o, ok)
	}
	_, err := e.s.RestoreOwn(ctx, e.d, series)
	e.must(err)
	if g := e.get(e.d, ep1); !g.Finished || g.ViaFamily != 0 {
		t.Fatalf("E1: %+v", g)
	}
	if g := e.get(e.d, ep2); g.Finished || g.PositionMs != 43_000 || g.ViaFamily != 0 {
		t.Fatalf("E2: %+v", g)
	}
	e.none(e.d, ep3)
}

func TestFamilyFanOutCreditsNothingElse(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	var watched, touched [][2]int64
	played := 0
	e.s.OnWatchedChange = func(_ context.Context, u, i int64) { watched = append(watched, [2]int64{u, i}) }
	e.s.OnTouched = func(_ context.Context, u, i int64) { touched = append(touched, [2]int64{u, i}) }
	e.s.OnPlayed = func(int64) { played++ }
	now := e.clock
	reports := 0
	for pos := int64(10_000); pos <= 100_000; pos += 10_000 {
		e.must(e.s.PlayedAt(ctx, e.f, m, pos, 100_000, now.Add(time.Duration(pos)*time.Millisecond-110*time.Second)))
		reports++
	}
	e.must(e.s.MarkWatched(ctx, e.f, m, true))
	for _, u := range []int64{e.d, e.p} {
		if g := e.get(u, m); !g.Finished || g.ViaFamily != e.f {
			t.Fatalf("member %d: %+v", u, g)
		}
	}
	if n := e.count(`SELECT COUNT(*) FROM watch_time WHERE user_id<>?`, e.f); n != 0 {
		t.Fatalf("%d watch_time rows of members", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM watch_time WHERE user_id=?`, e.f); n == 0 {
		t.Fatal("the Family's own watching was not counted")
	}
	for _, w := range watched {
		if w[0] != e.f {
			t.Fatalf("OnWatchedChange for a member: %v", watched)
		}
	}
	if len(watched) != 2 { // reaching 92%, and the «watched» mark
		t.Fatalf("OnWatchedChange: %v", watched)
	}
	if len(touched) != reports {
		t.Fatalf("OnTouched: %v", touched)
	}
	for _, w := range touched {
		if w[0] != e.f {
			t.Fatalf("OnTouched for a member: %v", touched)
		}
	}
	if played != reports {
		t.Fatalf("OnPlayed %d times for %d reports", played, reports)
	}
}

// Review Focus 3: Anna was at S1E2 0:43 by herself; the Family went on
// through E2–E5. Anna goes back to her place in the series.
func TestRestoreOwnSeriesRewindsFamilyEpisodes(t *testing.T) {
	e := newFamilyEnv(t)
	eps := make([]int64, 6)
	for i := 1; i <= 5; i++ {
		eps[i] = e.ep("Show", 1, i)
	}
	series := e.seriesOf(eps[1])
	e.must(e.s.SaveAt(ctx, e.d, eps[1], 100_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.d, eps[2], 43_000, 100_000, e.at(10)))
	for i := 2; i <= 5; i++ {
		e.must(e.s.SaveAt(ctx, e.f, eps[i], 100_000, 100_000, e.at(100+10*i)))
	}
	if o, ok := e.own(e.d, series); !ok || o.ItemID != eps[2] || o.PositionMs != 43_000 {
		t.Fatalf("series mark: %+v %v", o, ok)
	}
	if o, ok := e.own(e.d, eps[2]); !ok || o.PositionMs != 43_000 {
		t.Fatalf("episode mark: %+v %v", o, ok)
	}
	season := e.count(`SELECT parent_id FROM items WHERE id=?`, eps[2])
	if o, ok := e.own(e.d, int64(season)); !ok || o.ItemID != eps[2] {
		t.Fatalf("season mark: %+v %v", o, ok)
	}
	if o, ok := e.own(e.p, series); ok {
		t.Fatalf("Boris has a series mark: %+v", o)
	}
	before := map[int64]Entry{}
	for i := 2; i <= 5; i++ {
		before[eps[i]] = e.get(e.p, eps[i])
	}
	var watched []int64
	e.s.OnWatchedChange = func(_ context.Context, u, i int64) {
		if u != e.d {
			t.Errorf("OnWatchedChange for %d", u)
		}
		watched = append(watched, i)
	}

	got, err := e.s.RestoreOwn(ctx, e.d, series)
	e.must(err)
	if got.ItemID != eps[2] || got.PositionMs != 43_000 || got.Finished || got.ViaFamily != 0 || got.SeriesID != series {
		t.Fatalf("returned %+v", got)
	}
	if g := e.get(e.d, eps[2]); g.PositionMs != 43_000 || g.Finished || g.ViaFamily != 0 {
		t.Fatalf("E2: %+v", g)
	}
	for i := 3; i <= 5; i++ {
		e.none(e.d, eps[i])
		if _, had, _ := e.s.ClearedAt(ctx, e.d, eps[i]); had {
			t.Fatalf("E%d has a tombstone", i)
		}
	}
	if g := e.get(e.d, eps[1]); !g.Finished || g.ViaFamily != 0 {
		t.Fatalf("E1, her own: %+v", g)
	}
	sort.Slice(watched, func(i, j int) bool { return watched[i] < watched[j] })
	want := []int64{eps[2], eps[3], eps[4], eps[5]} // E2 was watched (by the Family) too
	if len(watched) != len(want) {
		t.Fatalf("OnWatchedChange %v, want %v", watched, want)
	}
	for i := range want {
		if watched[i] != want[i] {
			t.Fatalf("OnWatchedChange %v, want %v", watched, want)
		}
	}
	for i := 2; i <= 5; i++ {
		if g := e.get(e.p, eps[i]); g != before[eps[i]] {
			t.Fatalf("Boris E%d changed: %+v -> %+v", i, before[eps[i]], g)
		}
	}
	if next, ok, _ := e.s.NextEpisode(ctx, e.d, series); !ok || next != eps[2] {
		t.Fatalf("next episode %d %v", next, ok)
	}
	if o, ok := e.own(e.d, series); ok {
		t.Fatalf("still offered: %+v", o)
	}
	if n := e.count(`SELECT COUNT(*) FROM progress_own_last WHERE user_id=?`, e.d) + e.count(`SELECT COUNT(*) FROM progress_own WHERE user_id=?`, e.d); n != 0 {
		t.Fatalf("%d marks left", n)
	}
	// a Family report older than the restore does not bring the row back
	e.must(e.s.SaveAt(ctx, e.f, eps[2], 99_000, 100_000, e.at(200)))
	if g := e.get(e.d, eps[2]); g.PositionMs != 43_000 {
		t.Fatalf("a stale Family report won: %+v", g)
	}
	if _, err := e.s.RestoreOwn(ctx, e.d, series); !errors.Is(err, ErrNotFound) {
		t.Fatalf("again: %v", err)
	}
}

func TestRestoreOwnMovieUnfinishes(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.d, m, 43_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, m, 95_000, 100_000, e.at(10)))
	if g := e.get(e.d, m); !g.Finished {
		t.Fatalf("%+v", g)
	}
	var watched [][2]int64
	e.s.OnWatchedChange = func(_ context.Context, u, i int64) { watched = append(watched, [2]int64{u, i}) }
	got, err := e.s.RestoreOwn(ctx, e.d, m)
	e.must(err)
	if got.PositionMs != 43_000 || got.Finished || got.ViaFamily != 0 || got.ItemID != m {
		t.Fatalf("returned %+v", got)
	}
	if g := e.get(e.d, m); g.PositionMs != 43_000 || g.Finished || g.ViaFamily != 0 || !g.UpdatedAt.After(e.at(10)) {
		t.Fatalf("row %+v", g)
	}
	if len(watched) != 1 || watched[0] != [2]int64{e.d, m} {
		t.Fatalf("OnWatchedChange %v", watched)
	}
	if o, ok := e.own(e.d, m); ok {
		t.Fatalf("offered: %+v", o)
	}
	if g := e.get(e.p, m); !g.Finished || g.ViaFamily != e.f {
		t.Fatalf("Boris: %+v", g)
	}
	if _, err := e.s.RestoreOwn(ctx, e.d, m); !errors.Is(err, ErrNotFound) {
		t.Fatalf("again: %v", err)
	}
	if _, err := e.s.RestoreOwn(ctx, e.p, m); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Boris has no mark: %v", err)
	}
}

func TestFamilyUnwatchDropsRowsKeepsMarks(t *testing.T) {
	e := newFamilyEnv(t)
	m, m2 := e.movie("Film"), e.movie("Other")
	e.must(e.s.SaveAt(ctx, e.d, m, 43_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, m, 95_000, 100_000, e.at(10)))
	// m2: Anna watched on after the Family: her own row
	e.must(e.s.SaveAt(ctx, e.f, m2, 30_000, 100_000, e.at(10)))
	e.must(e.s.SaveAt(ctx, e.d, m2, 60_000, 100_000, e.at(20)))
	var watched [][2]int64
	e.s.OnWatchedChange = func(_ context.Context, u, i int64) { watched = append(watched, [2]int64{u, i}) }

	e.must(e.s.MarkWatched(ctx, e.f, m, false))
	e.must(e.s.MarkWatched(ctx, e.f, m2, false))
	// the Family's rows are gone; Anna's mark stays, to go back to
	e.none(e.d, m)
	if o, ok := e.own(e.d, m); !ok || o.PositionMs != 43_000 || !o.UpdatedAt.Equal(e.at(0)) {
		t.Fatalf("Anna's mark: %+v %v", o, ok)
	}
	e.none(e.p, m)
	e.none(e.f, m)
	if g := e.get(e.d, m2); g.PositionMs != 60_000 || g.ViaFamily != 0 {
		t.Fatalf("Anna's own m2: %+v", g)
	}
	e.none(e.p, m2)
	for _, u := range []int64{e.d, e.p} {
		for _, it := range []int64{m, m2} {
			if _, had, _ := e.s.ClearedAt(ctx, u, it); had {
				t.Fatalf("member %d has a tombstone for %d", u, it)
			}
		}
	}
	if _, had, _ := e.s.ClearedAt(ctx, e.f, m); !had {
		t.Fatal("the Family's own tombstone is missing")
	}
	for _, w := range watched {
		if w[0] != e.f {
			t.Fatalf("OnWatchedChange for a member: %v", watched)
		}
	}
	// Boris's next own report is not stopped by a tombstone
	e.must(e.s.SaveAt(ctx, e.p, m, 5_000, 100_000, e.at(5)))
	if g := e.get(e.p, m); g.PositionMs != 5_000 {
		t.Fatalf("Boris: %+v", g)
	}
}

// A Family's «unwatched» that is older than what it wrote (an offline queue
// replayed late) takes back neither its own newer row nor the members' ones.
func TestStaleFamilyUnwatchKeepsNewerFannedRows(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.f, m, 20_000, 100_000, e.at(10)))
	e.must(e.s.SaveAt(ctx, e.f, m, 60_000, 100_000, e.at(40)))
	// the «unwatched» of t = 20 arrives after the report of t = 40
	e.must(e.s.MarkWatchedAt(ctx, e.f, m, false, e.at(20)))
	for _, u := range []int64{e.f, e.d, e.p} {
		if g := e.get(u, m); g.PositionMs != 60_000 {
			t.Fatalf("user %d lost the newer row: %+v", u, g)
		}
	}
	if g := e.get(e.d, m); g.ViaFamily != e.f {
		t.Fatalf("Anna's row is no longer the Family's: %+v", g)
	}
	// a later «unwatched» takes them all
	e.must(e.s.MarkWatchedAt(ctx, e.f, m, false, e.at(50)))
	for _, u := range []int64{e.f, e.d, e.p} {
		e.none(u, m)
	}
}

// Anna finished the film herself; the Family watched it again, then marked
// it unwatched (her row went, her mark stayed); the Family is deleted: Anna
// has watched it again, as her own, at the time she finished it.
func TestDeletedFamilyGivesBackOwnWatched(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.d, m, 99_000, 100_000, e.at(10)))
	if g := e.get(e.d, m); !g.Finished || g.ViaFamily != 0 {
		t.Fatalf("Anna did not finish: %+v", g)
	}
	e.must(e.s.SaveAt(ctx, e.f, m, 5_000, 100_000, e.at(20)))
	if g := e.get(e.d, m); g.Finished || g.ViaFamily != e.f {
		t.Fatalf("the rewatch: %+v", g)
	}
	e.must(e.s.MarkWatchedAt(ctx, e.f, m, false, e.at(30)))
	e.none(e.d, m)
	if o, ok := e.own(e.d, m); !ok || !o.Played {
		t.Fatalf("Anna's mark: %+v %v", o, ok)
	}

	e.must(e.users.Delete(ctx, e.f))

	g := e.get(e.d, m)
	if !g.Finished || g.ViaFamily != 0 || !g.UpdatedAt.Equal(e.at(10)) {
		t.Fatalf("Anna after: %+v", g)
	}
	if e.markPos(e.d, m) != -1 {
		t.Fatal("the mark is left")
	}
	if _, ok := e.own(e.d, m); ok {
		t.Fatal("something is still offered to go back to")
	}
	e.none(e.p, m) // Boris had nothing of his own
}

func TestOwnMarkWatchedIsOwnWrite(t *testing.T) {
	e := newFamilyEnv(t)
	m, m2 := e.movie("Film"), e.movie("Other")
	e.must(e.s.SaveAt(ctx, e.d, m, 43_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, m, 65_000, 100_000, e.at(10)))
	e.must(e.s.MarkWatched(ctx, e.d, m, true))
	if g := e.get(e.d, m); !g.Finished || g.ViaFamily != 0 {
		t.Fatalf("row %+v", g)
	}
	if p := e.markPos(e.d, m); p != -1 {
		t.Fatalf("the mark is left: %d", p)
	}

	e.must(e.s.SaveAt(ctx, e.d, m2, 43_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, m2, 65_000, 100_000, e.at(10)))
	e.must(e.s.MarkWatched(ctx, e.d, m2, false))
	if p := e.markPos(e.d, m2); p != -1 {
		t.Fatalf("unwatched, the mark is left: %d", p)
	}
	if o, ok := e.own(e.d, m2); ok {
		t.Fatalf("offered: %+v", o)
	}
	e.none(e.d, m2)
	// an offline report from before the «unwatched» brings no mark back
	e.must(e.s.SaveAt(ctx, e.d, m2, 50_000, 100_000, e.at(20)))
	if p := e.markPos(e.d, m2); p != -1 {
		t.Fatalf("a stale report wrote a mark: %d", p)
	}
}

func TestAdoptIsOwnWrite(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.d, m, 43_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, m, 65_000, 100_000, e.at(10)))
	e.must(e.s.SaveAt(ctx, e.x, m, 20_000, 100_000, e.at(5)))
	if ok, err := e.s.Adopt(ctx, e.x, e.d, m); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if g := e.get(e.d, m); g.PositionMs != 20_000 || g.ViaFamily != 0 {
		t.Fatalf("Anna: %+v", g)
	}
	if p := e.markPos(e.d, m); p != 20_000 {
		t.Fatalf("mark %d", p)
	}
	if o, ok := e.own(e.d, m); ok {
		t.Fatalf("offered: %+v", o)
	}
	if g := e.get(e.p, m); g.PositionMs != 65_000 {
		t.Fatalf("Boris: %+v", g)
	}

	e.must(e.s.SaveAt(ctx, e.x, m, 25_000, 100_000, e.at(30)))
	if ok, err := e.s.Adopt(ctx, e.x, e.f, m); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for _, u := range []int64{e.f, e.d, e.p} {
		if g := e.get(u, m); g.PositionMs != 25_000 {
			t.Fatalf("user %d: %+v", u, g)
		}
	}
	if g := e.get(e.d, m); g.ViaFamily != e.f {
		t.Fatalf("Anna: %+v", g)
	}
	if o, ok := e.own(e.d, m); !ok || o.PositionMs != 20_000 {
		t.Fatalf("Anna's mark: %+v %v", o, ok)
	}
	if e.markPos(e.p, m) != -1 {
		t.Fatal("Boris got a mark")
	}
}

func TestLocatorFanOut(t *testing.T) {
	e := newFamilyEnv(t)
	b := e.book("Book")
	e.must(e.s.SaveLocator(ctx, e.d, b, "epubcfi(/6/2)", 0.10, e.at(0)))
	e.must(e.s.SaveLocator(ctx, e.f, b, "epubcfi(/6/4!/4/2)", 0.34, e.at(10)))
	for _, u := range []int64{e.d, e.p} {
		if g := e.get(u, b); g.Locator != "epubcfi(/6/4!/4/2)" || g.PositionMs != 340_000 || g.DurationMs != FractionScale || g.ViaFamily != e.f {
			t.Fatalf("member %d: %+v", u, g)
		}
	}
	if o, ok := e.own(e.d, b); !ok || o.Locator != "epubcfi(/6/2)" || o.PositionMs != 100_000 {
		t.Fatalf("Anna's mark: %+v %v", o, ok)
	}
	got, err := e.s.RestoreOwn(ctx, e.d, b)
	e.must(err)
	if got.Locator != "epubcfi(/6/2)" || got.PositionMs != 100_000 || got.ViaFamily != 0 {
		t.Fatalf("restored %+v", got)
	}
}

func TestReadsSkipFanned(t *testing.T) {
	e := newFamilyEnv(t)
	m, m2 := e.movie("Film"), e.movie("Other")
	e.must(e.s.SaveAt(ctx, e.f, m, 30_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.d, m2, 20_000, 100_000, e.at(10)))
	since := e.t0.Add(-time.Hour)
	got, err := e.s.StartedBy(ctx, []int64{e.d, e.p}, []string{"movie"}, since, 0, true)
	e.must(err)
	if len(got) != 1 || got[0].UserID != e.d || got[0].ItemID != m2 {
		t.Fatalf("own only: %+v", got)
	}
	if all, _ := e.s.StartedBy(ctx, []int64{e.d, e.p}, []string{"movie"}, since, 0, false); len(all) != 3 {
		t.Fatalf("all: %+v", all)
	}
	if of, _ := e.s.Of(ctx, []int64{e.d, e.p}, []int64{m, m2}, true); len(of) != 1 || of[0].ItemID != m2 {
		t.Fatalf("Of own only: %+v", of)
	}
	if of, _ := e.s.Of(ctx, []int64{e.d, e.p}, []int64{m, m2}, false); len(of) != 3 {
		t.Fatalf("Of: %+v", of)
	}
	if cw, _ := e.s.ContinueWatching(ctx, e.d, 0, true); len(cw) != 1 || cw[0].ItemID != m2 {
		t.Fatalf("ContinueWatching own only: %+v", cw)
	}
	if cw, _ := e.s.ContinueWatching(ctx, e.d, 0, false); len(cw) != 2 {
		t.Fatalf("ContinueWatching: %+v", cw)
	}
}

func TestWriteAtFansOutWithoutCredit(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	touched, played := 0, 0
	e.s.OnTouched = func(context.Context, int64, int64) { touched++ }
	e.s.OnPlayed = func(int64) { played++ }
	e.must(e.s.WriteAt(ctx, e.f, m, 30_000, 100_000, e.clock))
	if g := e.get(e.d, m); g.PositionMs != 30_000 || g.ViaFamily != e.f {
		t.Fatalf("Anna: %+v", g)
	}
	e.must(e.s.WriteAt(ctx, e.d, m, 40_000, 100_000, e.clock.Add(time.Second)))
	if g := e.get(e.d, m); g.PositionMs != 40_000 || g.ViaFamily != 0 {
		t.Fatalf("Anna own: %+v", g)
	}
	if p := e.markPos(e.d, m); p != 40_000 {
		t.Fatalf("mark %d", p)
	}
	if touched != 0 || played != 0 || e.count(`SELECT COUNT(*) FROM watch_time`) != 0 {
		t.Fatalf("touched %d played %d", touched, played)
	}
}

// A member removed from the Family keeps the rows it wrote; their own next
// write takes the row back.
func TestRemovedMemberKeepsFamilyRows(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.f, m, 30_000, 100_000, e.at(0)))
	e.must(e.users.SetFamilyMember(ctx, e.f, e.p, false))
	if g := e.get(e.p, m); g.PositionMs != 30_000 || g.ViaFamily != e.f {
		t.Fatalf("Boris: %+v", g)
	}
	e.must(e.s.SaveAt(ctx, e.f, m, 50_000, 100_000, e.at(10)))
	if g := e.get(e.p, m); g.PositionMs != 30_000 {
		t.Fatalf("written after leaving: %+v", g)
	}
	e.must(e.s.SaveAt(ctx, e.p, m, 60_000, 100_000, e.at(20)))
	if g := e.get(e.p, m); g.PositionMs != 60_000 || g.ViaFamily != 0 {
		t.Fatalf("Boris own: %+v", g)
	}
	if e.markPos(e.p, m) != -1 {
		t.Fatal("a mark for a non-member")
	}
}

// Adopt takes a profile's own place only: a row a Family wrote into a member
// is the Family's, to adopt from the Family.
func TestAdoptSkipsFamilyRows(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.f, m, 65_000, 100_000, e.at(10))) // Boris's row is the Family's
	if g := e.get(e.p, m); g.ViaFamily != e.f {
		t.Fatalf("Boris: %+v", g)
	}
	if ok, err := e.s.Adopt(ctx, e.p, e.x, m); err != nil || ok {
		t.Fatalf("a carried row adopted: %v %v", ok, err)
	}
	e.none(e.x, m)
	// the Family's own row is adopted as before
	if ok, err := e.s.Adopt(ctx, e.f, e.x, m); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if g := e.get(e.x, m); g.PositionMs != 65_000 {
		t.Fatalf("Clara: %+v", g)
	}
	// Anna's own place after hers wins the row
	e.must(e.s.SaveAt(ctx, e.d, m, 43_000, 100_000, e.at(20)))
	if g := e.get(e.d, m); g.ViaFamily != 0 {
		t.Fatalf("Anna: %+v", g)
	}
	if ok, err := e.s.Adopt(ctx, e.d, e.x, m); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if g := e.get(e.x, m); g.PositionMs != 43_000 {
		t.Fatalf("Clara after Anna: %+v", g)
	}
}

// The Family reports at t = 40, marks the film unwatched at t = 50, and a
// report of t = 45 (an offline queue) arrives after: no row comes back, the
// Family's or a member's. The same for a late «watched» of t = 45.
func TestLateFamilyReportAfterUnwatch(t *testing.T) {
	e := newFamilyEnv(t)
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.f, m, 40_000, 100_000, e.at(40)))
	e.must(e.s.MarkWatchedAt(ctx, e.f, m, false, e.at(50)))
	e.must(e.s.SaveAt(ctx, e.f, m, 70_000, 100_000, e.at(45)))
	e.must(e.s.MarkWatchedAt(ctx, e.f, m, true, e.at(45)))
	for _, u := range []int64{e.f, e.d, e.p} {
		e.none(u, m)
	}
	// a newer report of the Family is carried again
	e.must(e.s.SaveAt(ctx, e.f, m, 80_000, 100_000, e.at(60)))
	for _, u := range []int64{e.f, e.d, e.p} {
		if g := e.get(u, m); g.PositionMs != 80_000 {
			t.Fatalf("user %d: %+v", u, g)
		}
	}
}

// Anna has her own place in episode 1; the Family watched episode 2 (Anna
// has no mark there). She goes back to her own place: episode 2's row is
// deleted. A Family report of episode 2 older than the restore arrives
// after it: Anna's row does not come back; Boris's row takes it, and the
// Family's next newer report reaches Anna again.
func TestLateFamilyReportAfterRestore(t *testing.T) {
	e := newFamilyEnv(t)
	ep1, ep2 := e.ep("Show", 1, 1), e.ep("Show", 1, 2)
	series := e.seriesOf(ep1)
	e.must(e.s.SaveAt(ctx, e.d, ep1, 30_000, 100_000, e.at(0)))
	e.must(e.s.SaveAt(ctx, e.f, ep2, 40_000, 100_000, e.at(40)))
	if _, err := e.s.RestoreOwn(ctx, e.d, series); err != nil {
		t.Fatal(err)
	}
	e.none(e.d, ep2)
	e.must(e.s.SaveAt(ctx, e.f, ep2, 70_000, 100_000, e.at(45)))
	e.must(e.s.MarkWatchedAt(ctx, e.f, ep2, true, e.at(46)))
	e.none(e.d, ep2)
	if g := e.get(e.p, ep2); !g.Finished || g.ViaFamily != e.f {
		t.Fatalf("Boris: %+v", g)
	}
	// Anna's own report is not refused by it
	e.must(e.s.SaveAt(ctx, e.d, ep2, 5_000, 100_000, e.at(47)))
	if g := e.get(e.d, ep2); g.PositionMs != 5_000 || g.ViaFamily != 0 {
		t.Fatalf("Anna's own: %+v", g)
	}
	// the Family's report after the restore is carried
	e.must(e.s.SaveAt(ctx, e.f, ep2, 20_000, 100_000, e.clock.Add(time.Minute)))
	if g := e.get(e.d, ep2); g.PositionMs != 20_000 || g.ViaFamily != e.f {
		t.Fatalf("Anna after a newer Family report: %+v", g)
	}
}

// A device's history merged into its person is the person's own watching: a
// row it takes over from a Family is the person's, and stays when the
// Family marks the item unwatched.
func TestMergeTakesTheRowFromTheFamily(t *testing.T) {
	e := newFamilyEnv(t)
	tv := e.user("TV")
	m := e.movie("Film")
	e.must(e.s.SaveAt(ctx, e.f, m, 100_000, 600_000, e.at(10)))
	e.must(e.s.SaveAt(ctx, tv, m, 300_000, 600_000, e.at(100)))
	e.must(e.s.MergeInto(ctx, tv, e.d))
	if g := e.get(e.d, m); g.PositionMs != 300_000 || g.ViaFamily != 0 {
		t.Fatalf("merged: %+v", g)
	}
	e.must(e.s.MarkWatchedAt(ctx, e.f, m, false, e.at(200)))
	if g := e.get(e.d, m); g.PositionMs != 300_000 {
		t.Fatalf("after the Family's «unwatched»: %+v", g)
	}
	e.none(e.p, m)
}

// The own marks of a member follow a merge as they follow its own writes: an
// older mark is not offered over the merged place, the merged place is kept
// where the Family has gone on since, and a merged «unwatched» takes the
// mark away.
func TestMergeMovesOwnMarks(t *testing.T) {
	e := newFamilyEnv(t)
	tv := e.user("TV")
	a, b, c, ep := e.movie("A"), e.movie("B"), e.movie("C"), e.ep("Show", 1, 1)
	for _, m := range []int64{a, b, c} {
		e.must(e.s.SaveAt(ctx, e.d, m, 50_000, 600_000, e.at(1)))
		e.must(e.s.SaveAt(ctx, e.f, m, 100_000, 600_000, e.at(10)))
	}
	e.must(e.s.SaveAt(ctx, tv, a, 300_000, 600_000, e.at(100)))
	e.must(e.s.SaveAt(ctx, tv, b, 300_000, 600_000, e.at(100)))
	e.must(e.s.SaveAt(ctx, e.f, b, 400_000, 600_000, e.at(200)))
	e.must(e.s.MarkWatchedAt(ctx, tv, c, false, e.at(100)))
	e.must(e.s.SaveAt(ctx, tv, ep, 70_000, 600_000, e.at(100)))
	e.must(e.s.MergeInto(ctx, tv, e.d))
	if m, ok := e.own(e.d, a); ok {
		t.Errorf("a: an older place is offered over the merged one: %+v", m)
	}
	e.must(e.s.SaveAt(ctx, e.f, a, 350_000, 600_000, e.at(300)))
	if m, ok := e.own(e.d, a); !ok || m.PositionMs != 300_000 {
		t.Errorf("a: own place after the Family went on: %+v %v", m, ok)
	}
	if m, ok := e.own(e.d, b); !ok || m.PositionMs != 300_000 {
		t.Errorf("b: own place %+v %v, want the merged 300000", m, ok)
	}
	if got := e.markPos(e.d, c); got != -1 {
		t.Errorf("c: a mark is left after a merged «unwatched»: %d", got)
	}
	if n := e.count(`SELECT COUNT(*) FROM progress_own_last WHERE user_id=? AND item_id=?`, e.d, ep); n != 1 {
		t.Errorf("the merged episode is not the member's last own one")
	}
}
