package heavy

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/schedule"
)

// deadline is how long a test waits for something that must happen; quiet is
// how long it watches for something that must not.
const (
	deadline = 10 * time.Second
	quiet    = 40 * time.Millisecond
)

type flag struct{ v atomic.Bool }

func (f *flag) get() bool  { return f.v.Load() }
func (f *flag) set(v bool) { f.v.Store(v) }

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// local is a time of day in November 2026 in the server's zone; the 2nd is a
// Monday.
func local(day, h, m int) time.Time { return time.Date(2026, 11, day, h, m, 0, 0, time.Local) }

func await(t *testing.T, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(deadline)
	for !cond() {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func recv[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(deadline):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// bench is a scheduler under test with the flag that says someone watches. A
// slot stays reserved for an hour: a test ends a reservation itself.
type bench struct {
	t    *testing.T
	s    *Scheduler
	busy flag
}

func newBench(t *testing.T) *bench {
	b := &bench{t: t}
	b.s = &Scheduler{Busy: b.busy.get, Poll: time.Millisecond, Settle: time.Hour, UrgentEvery: time.Hour}
	return b
}

type answer struct {
	turn Turn
	err  error
}

type offer struct {
	b  *bench
	ch chan answer
}

func (b *bench) waiting(j Job) int {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	n := 0
	for _, w := range b.s.bids {
		if w.job.Task == j.Task {
			n++
		}
	}
	return n
}

// bid asks for a turn in the background and returns once the bid is in the
// queue or already answered.
func (b *bench) bid(j Job) *offer {
	b.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	b.t.Cleanup(cancel)
	o := &offer{b: b, ch: make(chan answer, 1)}
	before := b.waiting(j)
	go func() {
		turn, err := b.s.Acquire(ctx, j)
		o.ch <- answer{turn, err}
	}()
	await(b.t, "the bid of "+j.Task, func() bool { return len(o.ch) > 0 || b.waiting(j) > before })
	return o
}

func (o *offer) granted() Turn {
	o.b.t.Helper()
	a := recv(o.b.t, "a turn", o.ch)
	if a.err != nil {
		o.b.t.Fatalf("Acquire: %v", a.err)
	}
	return a.turn
}

func (o *offer) waits(what string) {
	o.b.t.Helper()
	select {
	case a := <-o.ch:
		o.b.t.Fatalf("%s: answered (%v), want it waiting", what, a.err)
	case <-time.After(quiet):
	}
}

// runNow presses «Run Now» of a task during a pass of it.
func (b *bench) runNow(task string) {
	b.s.Pass(task)
	b.s.RunNow(task)
}

// take is a bid that must be granted.
func (b *bench) take(j Job) Turn {
	b.t.Helper()
	return b.bid(j).granted()
}

// end releases a turn and ends its task's pass, so that the slot is free.
func (b *bench) end(turn Turn, task string) {
	turn.Release()
	b.s.Pass(task)()
}

func fresh(task string, ago time.Duration) Job {
	return Job{Task: task, Added: time.Now().Add(-ago)}
}

func old(task string, ago time.Duration) Job {
	return Job{Task: task, Added: time.Now().Add(-FreshFor - ago)}
}

var night = schedule.Schedule{Mode: "windows", Windows: []schedule.Window{
	{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "22:00", To: "06:00"}}}

func TestRank(t *testing.T) {
	c := &clock{t: local(2, 12, 0)}
	players := &Players{Now: c.now, Next: func(context.Context, int64) (int64, bool, error) { return 8, true, nil }}
	players.Touch(7)
	players.looks.Wait()
	s := &Scheduler{Players: players, Now: c.now}
	now := c.now()
	newAt, oldAt := now.Add(-47*time.Hour), now.Add(-49*time.Hour)
	for name, tc := range map[string]struct {
		j    Job
		want Class
	}{
		"added under 48 h ago":             {Job{Task: Loudness, Added: newAt}, Fresh},
		"added before":                     {Job{Task: Loudness, Added: oldAt}, Backlog},
		"nothing known":                    {Job{Task: Loudness}, Backlog},
		"a person asked":                   {Job{Task: Loudness, Added: oldAt, Asked: oldAt}, Fresh},
		"previews of the playing title":    {Job{Task: Trickplay, Item: 7, Added: oldAt}, Viewer},
		"voice-over of the next episode":   {Job{Task: Voclean, Item: 8, Added: oldAt}, Viewer},
		"fit of the playing title":         {Job{Task: Vofit, Item: 7}, Viewer},
		"loudness of the playing title":    {Job{Task: Loudness, Item: 7, Added: oldAt}, Backlog},
		"previews of another title":        {Job{Task: Trickplay, Item: 9, Added: oldAt}, Backlog},
		"previews of no item":              {Job{Task: Trickplay, Added: oldAt}, Backlog},
		"whole library, a new file":        {Job{Task: Optimize, Added: newAt, Bulk: true}, Backlog},
		"whole library, but playing":       {Job{Task: Voclean, Item: 7, Bulk: true}, Viewer},
		"compression of the playing title": {Job{Task: Optimize, Item: 7, Added: oldAt}, Backlog},
	} {
		if got, _ := s.Rank(tc.j); got != tc.want {
			t.Errorf("%s: class %d, want %d", name, got, tc.want)
		}
	}
	defer s.Pass(Optimize)()
	s.RunNow(Optimize)
	if got, _ := s.Rank(Job{Task: Optimize, Added: oldAt, Bulk: true}); got != Hurried {
		t.Errorf("run now beats the whole library: class %d", got)
	}
	if got, _ := s.Rank(Job{Task: Loudness, Added: oldAt}); got != Backlog {
		t.Errorf("run now of one task changed another: class %d", got)
	}
	s.Return(Optimize)
	if got, _ := s.Rank(Job{Task: Optimize, Added: oldAt, Bulk: true}); got != Backlog {
		t.Errorf("after Return: class %d", got)
	}
	defer s.Pass(Trickplay)()
	s.RunNow(Trickplay)
	if got, _ := s.Rank(Job{Task: Trickplay, Item: 7, Added: oldAt}); got != Viewer {
		t.Errorf("the playing title under run now: class %d", got)
	}
	if _, stamp := s.Rank(Job{Task: Loudness, Added: oldAt, Asked: newAt}); !stamp.Equal(newAt) {
		t.Errorf("stamp %v, want the later of added and asked %v", stamp, newAt)
	}
	if _, stamp := s.Rank(Job{Task: Loudness, Added: newAt, Asked: oldAt}); !stamp.Equal(newAt) {
		t.Errorf("stamp %v, want %v", stamp, newAt)
	}
	a := Job{Task: Loudness, Added: newAt}
	b := Job{Task: Segments, Added: now.Add(-time.Hour)}
	z := Job{Task: Segments, Added: oldAt}
	list := []Job{z, a, b}
	Sort(s, list, func(j Job) Job { return j })
	if got := []string{list[0].Task + list[0].Added.String(), list[1].Task + list[1].Added.String(), list[2].Task + list[2].Added.String()}; !slices.Equal(got,
		[]string{b.Task + b.Added.String(), a.Task + a.Added.String(), z.Task + z.Added.String()}) {
		t.Errorf("Sort: class ascending, then the newest first: %v", got)
	}
}

// Putting many jobs in order looks at what plays once and asks each element
// for its job once; equals keep their places.
func TestSortLooksOnce(t *testing.T) {
	at := local(2, 12, 0)
	var looks atomic.Int32
	players := &Players{Now: func() time.Time { looks.Add(1); return at }}
	players.Touch(7)
	s := &Scheduler{Players: players, Now: func() time.Time { return at }}
	type file struct {
		name string
		jobs []Job
	}
	one := func(name string, item int64, ago time.Duration) file {
		return file{name, []Job{{Task: Trickplay, Item: item, Added: at.Add(-ago)}}}
	}
	list := []file{
		one("old", 1, 100*time.Hour), one("older", 2, 200*time.Hour), one("new", 3, 2*time.Hour),
		one("twin a", 4, 5*time.Hour), one("playing", 7, 300*time.Hour), one("twin b", 5, 5*time.Hour),
		one("newest", 6, time.Hour),
	}
	names := func(list []file) (out []string) {
		for _, f := range list {
			out = append(out, f.name)
		}
		return out
	}
	asked := 0
	looks.Store(0)
	Sort(s, list, func(f file) Job { asked++; return f.jobs[0] })
	want := []string{"playing", "newest", "new", "twin a", "twin b", "old", "older"}
	if got := names(list); !slices.Equal(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
	if n := looks.Load(); n != 1 || asked != len(list) {
		t.Errorf("%d looks at what plays, %d jobs asked for %d elements", n, asked, len(list))
	}

	// an element of several jobs stands where the best of them does
	both := func(name string, a, b file) file { return file{name, []Job{a.jobs[0], b.jobs[0]}} }
	groups := []file{
		both("old and new", one("", 1, 100*time.Hour), one("", 3, 2*time.Hour)),
		both("older and playing", one("", 2, 200*time.Hour), one("", 7, 300*time.Hour)),
		both("newest twice", one("", 6, time.Hour), one("", 6, time.Hour)),
	}
	looks.Store(0)
	best := SortBest(s, groups, func(f file) []Job { return f.jobs })
	if got, want := names(groups), []string{"older and playing", "newest twice", "old and new"}; !slices.Equal(got, want) {
		t.Errorf("groups %v, want %v", got, want)
	}
	if len(best) != 3 || best[0].Item != 7 || best[1].Item != 6 || best[2].Item != 3 {
		t.Errorf("best %+v", best)
	}
	if n := looks.Load(); n != 1 {
		t.Errorf("%d looks at what plays", n)
	}

	// without a queue the jobs' own facts order them
	ago := func(d time.Duration) time.Duration { return at.Sub(time.Now().Add(-d)) }
	plain := []file{one("old", 1, ago(100*time.Hour)), one("new", 7, ago(time.Hour))}
	Sort(Free(nil), plain, func(f file) Job { return f.jobs[0] })
	if got := names(plain); !slices.Equal(got, []string{"new", "old"}) {
		t.Errorf("without a queue %v", got)
	}
}

func TestOneTurnAtATime(t *testing.T) {
	b := newBench(t)
	a := b.take(fresh(Loudness, time.Hour))
	second := b.bid(fresh(Segments, 2*time.Hour))
	second.waits("a second job")
	if a.Hold() {
		t.Fatal("the running job is held")
	}
	b.end(a, Loudness)
	second.granted()
}

func TestFreshBeforeBacklogNewestFirst(t *testing.T) {
	b := newBench(t)
	b.busy.set(true)
	jobs := []Job{
		old(Loudness, 50*time.Hour),
		fresh(Segments, 10*time.Hour),
		old(Voclean, time.Hour),
		fresh(Vofit, time.Hour),
	}
	order := make(chan string, len(jobs))
	for _, j := range jobs {
		o := b.bid(j)
		go func() {
			a := <-o.ch
			if a.err != nil {
				return
			}
			order <- j.Task
			b.end(a.turn, j.Task)
		}()
	}
	select {
	case task := <-order:
		t.Fatalf("%s granted while someone watches", task)
	case <-time.After(quiet):
	}
	b.busy.set(false)
	var got []string
	for range jobs {
		got = append(got, recv(t, "the next turn", order))
	}
	if want := []string{Vofit, Segments, Voclean, Loudness}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

func TestViewerSkipsQueueAndHoldsOthers(t *testing.T) {
	b := newBench(t)
	b.s.Players = &Players{}
	b.s.Players.Touch(7)
	running := b.take(fresh(Loudness, time.Hour))
	b.busy.set(true) // someone watches: the viewer's job starts all the same
	viewer := b.take(Job{Task: Trickplay, Item: 7})
	if viewer.Class() != Viewer || viewer.Hold() {
		t.Fatalf("viewer: class %d held %v", viewer.Class(), viewer.Hold())
	}
	b.busy.set(false)
	if !running.Hold() {
		t.Fatal("a queued job goes on beside the viewer's")
	}
	next := b.bid(fresh(Segments, time.Minute))
	next.waits("a bid beside the viewer's job")
	viewer.Release()
	if running.Hold() {
		t.Fatal("still held after the viewer's job")
	}
	next.waits("the slot is taken")
}

func TestBacklogWaitsForWindow(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 21, 0)}
	b.s.Now = c.now
	b.s.SetWindow(night)
	oldJob := Job{Task: Loudness, Added: local(1, 0, 0).Add(-FreshFor)}
	backlog := b.bid(oldJob)
	backlog.waits("an old file before the window")
	b.end(b.take(Job{Task: Segments, Added: local(2, 20, 0)}), Segments) // new files: any time
	c.set(local(2, 22, 0))
	b.end(backlog.granted(), Loudness)

	long := oldJob
	long.Task, long.Need = Optimize, 9*time.Hour
	tooLong := b.bid(long)
	tooLong.waits("a job longer than what is left of the window")
	short := oldJob
	short.Task, short.Need = Voclean, 8*time.Hour
	b.end(b.take(short), Voclean)
	c.set(local(3, 6, 0))
	late := b.bid(oldJob)
	late.waits("an old file after the window")
}

// A job with a window of its own waits for that one, not the shared one: any
// time nobody watches (mode now), or its own hours, whatever the shared window
// says; the viewers still stop it.
func TestJobWindowReplacesTheSharedOne(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 12, 0)}
	b.s.Now = c.now
	b.s.SetWindow(night)
	oldFile := local(1, 0, 0).Add(-FreshFor)
	anytime := schedule.Schedule{Mode: "now", Windows: []schedule.Window{}}
	afternoon := schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "14:00", To: "16:00"}}}

	// the shared window is shut at noon: an old job without a window of its own waits
	b.bid(Job{Task: Loudness, Added: oldFile}).waits("an old job under the shared window")
	// mode now: it goes at noon, and its turn is not expired by the shared window's end
	turn := b.take(Job{Task: Optimize, Added: oldFile, Window: &anytime, Yields: true})
	if turn.Class() != Backlog || turn.Expired() {
		t.Fatalf("class %d expired %v", turn.Class(), turn.Expired())
	}
	// nobody watching is still the guard
	b.busy.set(true)
	if !turn.Hold() {
		t.Fatal("not held while someone watches")
	}
	b.busy.set(false)
	b.end(turn, Optimize)

	// its own hours: waits for them, says so in the task's state, goes in them, expires after them
	own := Job{Task: Optimize, Added: oldFile, Window: &afternoon, Yields: true}
	waiting := b.bid(own)
	waiting.waits("a job before its own window")
	if st := b.s.State(Optimize); st.State != "window" || st.StartsAt != "14:00" {
		t.Fatalf("state %+v, want window opening at 14:00", st)
	}
	c.set(local(2, 15, 0))
	turn = waiting.granted()
	if turn.Expired() {
		t.Fatal("expired inside its window")
	}
	c.set(local(2, 16, 30))
	if !turn.Expired() || turn.Hold() {
		t.Fatalf("after its window: expired %v held %v", turn.Expired(), turn.Hold())
	}
	b.end(turn, Optimize)
	// the shared window is open at night but the job's own is shut: it waits
	c.set(local(2, 23, 0))
	b.bid(own).waits("a job at night, outside its own window")
}

func TestWindowEndExpiresButDoesNotHold(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 23, 0)}
	b.s.Now = c.now
	b.s.SetWindow(night)
	backlog := b.take(Job{Task: Loudness, Added: local(1, 0, 0).Add(-FreshFor)})
	if backlog.Expired() {
		t.Fatal("expired inside the window")
	}
	c.set(local(3, 6, 0))
	if !backlog.Expired() || backlog.Hold() || backlog.Context().Err() != nil {
		t.Fatalf("after the window: expired %v held %v %v", backlog.Expired(), backlog.Hold(), backlog.Context().Err())
	}
	b.end(backlog, Loudness)
	if f := b.take(Job{Task: Segments, Added: local(3, 5, 0)}); f.Expired() {
		t.Fatal("a new file's job expired")
	}
}

// A job that started as new stays so while it runs: growing old does not put
// it under the window.
func TestRunningJobDoesNotGrowOld(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 12, 0)}
	b.s.Now = c.now
	b.s.SetWindow(night)
	turn := b.take(Job{Task: Loudness, Added: local(2, 12, 30).Add(-FreshFor)})
	c.set(local(2, 13, 0))
	if turn.Class() != Fresh || turn.Expired() {
		t.Fatalf("class %d expired %v", turn.Class(), turn.Expired())
	}
}

func TestPlaybackHoldsAndResumes(t *testing.T) {
	b := newBench(t)
	turn := b.take(fresh(Loudness, time.Hour))
	if turn.Hold() {
		t.Fatal("held with nobody watching")
	}
	b.busy.set(true)
	if !turn.Hold() {
		t.Fatal("not held while someone watches")
	}
	waited := make(chan error, 1)
	go func() { waited <- turn.Wait(context.Background()) }()
	select {
	case err := <-waited:
		t.Fatalf("Wait returned while someone watches: %v", err)
	case <-time.After(quiet):
	}
	other := b.bid(fresh(Segments, time.Minute))
	b.busy.set(false)
	if err := recv(t, "Wait", waited); err != nil {
		t.Fatal(err)
	}
	if turn.Hold() {
		t.Fatal("held after the quiet")
	}
	other.waits("the slot is still taken")
	b.busy.set(true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := turn.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait of a cancelled context: %v", err)
	}
	turn.Release()
	turn.Release()
	if turn.Hold() || turn.Context().Err() == nil {
		t.Fatal("a released turn is over")
	}
	if err := turn.Wait(context.Background()); err == nil {
		t.Fatal("Wait of a released turn said go on")
	}
}

func TestRunNowAndReturn(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 12, 0)}
	b.s.Now = c.now
	b.s.SetWindow(night)
	j := Job{Task: Loudness, Added: local(1, 0, 0).Add(-FreshFor)}
	o := b.bid(j)
	o.waits("by day")
	b.runNow(Loudness)
	turn := o.granted()
	if turn.Class() != Hurried || turn.Expired() {
		t.Fatalf("run now: class %d expired %v", turn.Class(), turn.Expired())
	}
	b.s.Return(Loudness)
	if turn.Class() != Backlog || !turn.Expired() {
		t.Fatalf("returned: class %d expired %v", turn.Class(), turn.Expired())
	}
	turn.Release()

	// a pass's end ends «Run Now»
	done := b.s.Pass(Loudness)
	b.s.RunNow(Loudness)
	if !b.s.State(Loudness).Urgent {
		t.Fatal("not urgent")
	}
	done()
	if b.s.State(Loudness).Urgent {
		t.Fatal("urgent after the pass")
	}
	b.bid(j).waits("after the pass, by day")
}

// «Run Now» of a task with no pass under way is ignored: kept, it would send
// the next pass past the window and beside playback.
func TestRunNowWithoutAPassIsIgnored(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 12, 0)}
	b.s.Now = c.now
	b.s.SetWindow(night)
	j := Job{Task: Loudness, Added: local(1, 0, 0).Add(-FreshFor)}
	for _, when := range []string{"before the first pass", "between two passes"} {
		b.s.RunNow(Loudness)
		done := b.s.Pass(Loudness)
		if b.s.State(Loudness).Urgent {
			t.Fatalf("%s: kept for the next pass", when)
		}
		b.bid(j).waits(when + ", by day")
		done()
		done() // more than once is allowed
	}
	defer b.s.Pass(Loudness)()
	b.s.RunNow(Loudness)
	if !b.s.State(Loudness).Urgent {
		t.Fatal("ignored while a pass is under way")
	}
}

// «Run Now» is pressed on a page whose own loading holds the background work
// (Busy) though nobody plays anything (Watching): the job goes on with what it
// has done. Playback sets it aside, to start again with one thread.
func TestRunNowWhileBrowsingKeepsTheJob(t *testing.T) {
	b := newBench(t)
	var watching flag
	b.s.Watching = watching.get
	turn := b.take(fresh(Trickplay, time.Hour))
	b.busy.set(true) // a page loads
	if !turn.Hold() {
		t.Fatal("not held while a page loads")
	}
	b.runNow(Trickplay)
	if turn.Hold() {
		t.Fatal("«Run Now» is held by its own page")
	}
	if cause := context.Cause(turn.Context()); cause != nil {
		t.Fatalf("set aside for a page load: %v", cause)
	}
	watching.set(true) // someone plays
	turn.Hold()
	if cause := context.Cause(turn.Context()); !errors.Is(cause, ErrPreempted) {
		t.Fatalf("beside playback with all threads: %v", cause)
	}
}

// A page load holds the work for a moment but is nobody watching, and «Tasks»
// does not say someone is.
func TestStatesWhileBrowsing(t *testing.T) {
	b := newBench(t)
	var watching flag
	b.s.Watching = watching.get
	turn := b.take(fresh(Segments, time.Minute))
	b.bid(fresh(Voclean, time.Hour))
	check := func(task, want string) {
		t.Helper()
		if got := b.s.State(task); got.State != want {
			t.Fatalf("%s: state %+v, want %q", task, got, want)
		}
	}
	b.busy.set(true)
	if !turn.Hold() {
		t.Fatal("not held while a page loads")
	}
	check(Segments, "running")
	check(Voclean, "queued")
	watching.set(true)
	check(Segments, "playback")
	check(Voclean, "playback")
}

func TestYieldingViewerStandsWhileWatched(t *testing.T) {
	b := newBench(t)
	b.runNow(Optimize)
	b.busy.set(true)
	o := b.bid(Job{Task: Optimize, Yields: true})
	o.waits("compression while someone watches")
	if got := b.s.State(Optimize).State; got != "playback" {
		t.Fatalf("state %q", got)
	}
	b.busy.set(false)
	turn := o.granted()
	if turn.Class() != Hurried || turn.Hold() {
		t.Fatalf("class %d held %v", turn.Class(), turn.Hold())
	}
	b.bid(fresh(Loudness, time.Minute)).waits("beside compression run now")
	b.busy.set(true)
	if !turn.Hold() {
		t.Fatal("compression goes on while someone watches")
	}
}

func TestPreemptsOwnHeldTurn(t *testing.T) {
	b := newBench(t)
	var asked atomic.Int32
	var urgent flag
	j := fresh(Trickplay, time.Hour)
	j.Urgent = func(ctx context.Context) bool {
		asked.Add(1)
		return urgent.get() && ctx.Err() == nil
	}
	turn := b.take(j)
	for range 3 {
		turn.Hold()
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("asked %d times while not held", n)
	}
	b.busy.set(true)
	for range 5 {
		if !turn.Hold() {
			t.Fatal("not held")
		}
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("asked %d times in one interval", n)
	}
	if turn.Context().Err() != nil {
		t.Fatal("cancelled with nothing urgent")
	}

	b.s.mu.Lock()
	b.s.UrgentEvery = time.Millisecond
	b.s.mu.Unlock()
	urgent.set(true)
	waited := make(chan error, 1)
	go func() { waited <- turn.Wait(context.Background()) }()
	if err := recv(t, "the turn to be set aside", waited); !errors.Is(err, ErrPreempted) {
		t.Fatalf("Wait: %v", err)
	}
	if cause := context.Cause(turn.Context()); cause != ErrPreempted {
		t.Fatalf("cause %v", cause)
	}
	if turn.Hold() {
		t.Fatal("a set-aside turn is held: its process must go on to die")
	}
	turn.Release()
	if cause := context.Cause(turn.Context()); cause != ErrPreempted {
		t.Fatalf("cause after Release %v", cause)
	}

	// the viewer's own job is never asked
	b.s.Players = &Players{}
	b.s.Players.Touch(7)
	b.busy.set(false)
	before := asked.Load()
	v := b.take(Job{Task: Trickplay, Item: 7, Yields: true, Urgent: j.Urgent})
	b.busy.set(true)
	if !v.Hold() || asked.Load() != before || v.Context().Err() != nil {
		t.Fatalf("viewer: asked %d more, %v", asked.Load()-before, v.Context().Err())
	}
}

func TestFreshHoldsBacklog(t *testing.T) {
	b := newBench(t)
	backlog := b.take(old(Optimize, time.Hour))
	b.bid(old(Loudness, time.Minute)).waits("a newer old file does not interrupt")
	if backlog.Hold() {
		t.Fatal("held with nothing newer")
	}
	f := b.take(fresh(Segments, 2*time.Hour))
	if !backlog.Hold() || backlog.Context().Err() != nil {
		t.Fatalf("backlog beside new work: held %v, %v", backlog.Hold(), backlog.Context().Err())
	}
	if f.Hold() || f.Class() != Fresh {
		t.Fatal("the new work is held")
	}
	if got := b.s.State(Optimize).State; got != "queued" {
		t.Fatalf("held backlog: state %q", got)
	}
	if got := b.s.State(Segments).State; got != "running" {
		t.Fatalf("new work: state %q", got)
	}
	b.bid(fresh(Voclean, time.Minute)).waits("new work does not interrupt new work")
	if f.Hold() {
		t.Fatal("interrupted inside its class")
	}
}

// As soon as someone stops watching, the new work waiting goes first: the old
// job does not start up again for the moment in between.
func TestFreshBidHoldsBacklogAfterPlayback(t *testing.T) {
	b := newBench(t)
	backlog := b.take(old(Optimize, time.Hour))
	b.busy.set(true)
	o := b.bid(fresh(Segments, time.Hour))
	o.waits("while someone watches")
	for range 50 {
		b.busy.set(true)
		time.Sleep(time.Millisecond)
		b.busy.set(false)
		if !backlog.Hold() {
			t.Fatal("the old job went on although new work waits")
		}
	}
	o.granted()
}

func TestHeldBacklogResumes(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 23, 0)}
	b.s.Now = c.now
	b.s.SetWindow(night)
	oldFile := func(task string, h int) Job {
		return Job{Task: task, Added: local(2, h, 0).Add(-2 * FreshFor)}
	}
	newFile := func(task string, h int) Job { return Job{Task: task, Added: local(2, h, 0)} }

	backlog := b.take(oldFile(Optimize, 1))
	first := b.take(newFile(Segments, 10))
	second := b.bid(newFile(Loudness, 9))
	if !backlog.Hold() {
		t.Fatal("not held")
	}
	b.end(first, Segments)
	turn := second.granted()
	if !backlog.Hold() {
		t.Fatal("resumed while new work was waiting")
	}
	// between two jobs of one task the slot stays with it
	turn.Release()
	if !backlog.Hold() {
		t.Fatal("resumed between two new files of one task")
	}
	turn = b.take(newFile(Loudness, 8))
	if !backlog.Hold() {
		t.Fatal("not held beside the task's next new file")
	}
	newer := b.bid(oldFile(Voclean, 20))
	turn.Release()
	b.s.Pass(Loudness)()
	await(t, "the held job to resume", func() bool { return !backlog.Hold() })
	newer.waits("a newer old file does not pass the job under way")
	if backlog.Context().Err() != nil || backlog.Class() != Backlog {
		t.Fatalf("resumed: class %d, %v", backlog.Class(), backlog.Context().Err())
	}

	// the window's end still reaches a held job, and new work still runs
	f := b.take(newFile(Segments, 11))
	c.set(local(3, 7, 0))
	if !backlog.Hold() || !backlog.Expired() {
		t.Fatalf("held past the window: held %v expired %v", backlog.Hold(), backlog.Expired())
	}
	b.end(f, Segments)
	if backlog.Hold() {
		t.Fatal("the job under way does not finish")
	}
	backlog.Release()
	newer.waits("an old file after the window")
}

// The task's next job being old ends its claim on the slot: the job under way
// goes first.
func TestHeldBacklogResumesBeforeTheReleasersOldFile(t *testing.T) {
	b := newBench(t)
	backlog := b.take(old(Optimize, 50*time.Hour))
	f := b.take(fresh(Segments, time.Hour))
	f.Release()
	if !backlog.Hold() {
		t.Fatal("resumed inside the releaser's pause")
	}
	next := b.bid(old(Segments, time.Minute))
	if backlog.Hold() {
		t.Fatal("still held")
	}
	next.waits("the releaser's old file")
}

// A held job whose slot another holds can still be set aside for the viewer.
func TestHeldBacklogCanBeSetAside(t *testing.T) {
	b := newBench(t)
	j := old(Trickplay, time.Hour)
	j.Urgent = func(context.Context) bool { return true }
	backlog := b.take(j)
	f := b.take(fresh(Segments, time.Hour))
	backlog.Hold()
	if context.Cause(backlog.Context()) != ErrPreempted {
		t.Fatalf("cause %v", context.Cause(backlog.Context()))
	}
	// the set-aside job does not stand in the way of the next old file
	b.end(f, Segments)
	b.take(old(Loudness, time.Hour))
}

func TestReleaseKeepsSlotForSameTask(t *testing.T) {
	b := newBench(t)
	a := b.take(fresh(Trickplay, 5*time.Hour))
	lower := b.bid(fresh(Loudness, 20*time.Hour))
	a.Release()
	lower.waits("between two jobs of one task")
	a = b.take(fresh(Trickplay, 6*time.Hour)) // the releaser's next job wins
	lower.waits("while the releaser's next job runs")
	a.Release()
	lower.waits("after it, too")
	higher := b.take(fresh(Segments, time.Hour)) // ranks before the reserved job
	b.end(higher, Segments)
	lower.granted()

	// the claim ends with the pass, or by itself after Settle
	c := &clock{t: time.Now()}
	b = newBench(t)
	b.s.Now, b.s.Settle = c.now, 10*time.Second
	a = b.take(fresh(Trickplay, time.Hour))
	lower = b.bid(old(Loudness, time.Hour))
	a.Release()
	lower.waits("inside Settle")
	c.set(c.now().Add(11 * time.Second))
	lower.granted()
}

func TestChangedEndsAcquire(t *testing.T) {
	b := newBench(t)
	b.busy.set(true)
	var changed flag
	j := fresh(Loudness, time.Hour)
	j.Changed = changed.get
	o := b.bid(j)
	o.waits("before the change")
	changed.set(true)
	if a := recv(t, "Acquire to end", o.ch); !errors.Is(a.err, ErrAgain) || a.turn != nil {
		t.Fatalf("answer: %v %v", a.turn, a.err)
	}
	if n := b.waiting(j); n != 0 {
		t.Fatalf("%d bids left", n)
	}
	// a job that can start does so: the change is for the waiting one
	b.busy.set(false)
	b.end(b.take(j), Loudness)

	b.busy.set(true)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := b.s.Acquire(ctx, fresh(Segments, time.Hour))
		done <- err
	}()
	await(t, "the bid", func() bool { return b.waiting(Job{Task: Segments}) == 1 })
	cancel()
	if err := recv(t, "Acquire to end", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	if got := b.s.State(Segments); got.State != "" {
		t.Fatalf("state after the cancel: %+v", got)
	}
}

func TestStates(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 12, 0)}
	b.s.Now = c.now
	b.s.SetWindow(schedule.Schedule{Mode: "windows", Windows: []schedule.Window{
		{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "01:00", To: "07:00"}}})
	check := func(task, want string) State {
		t.Helper()
		got := b.s.State(task)
		if got.State != want {
			t.Fatalf("%s: state %+v, want %q", task, got, want)
		}
		return got
	}
	if got := check(Loudness, ""); got != (State{}) {
		t.Fatalf("idle: %+v", got)
	}
	oldFile := local(1, 0, 0).Add(-FreshFor)
	newFile := local(2, 11, 0)
	b.bid(Job{Task: Loudness, Added: oldFile})
	if got := check(Loudness, "window"); got.StartsAt != "01:00" || got.StartsDay != nil || got.Urgent {
		t.Fatalf("window: %+v", got)
	}
	run := b.take(Job{Task: Segments, Added: newFile})
	check(Segments, "running")
	b.bid(Job{Task: Voclean, Added: newFile.Add(-time.Hour)})
	check(Voclean, "queued")
	b.busy.set(true)
	check(Segments, "playback")
	check(Voclean, "playback")
	check(Loudness, "window")
	b.busy.set(false)

	b.runNow(Trickplay)
	if got := check(Trickplay, ""); !got.Urgent {
		t.Fatalf("urgent with nothing to do: %+v", got)
	}
	viewer := b.take(Job{Task: Trickplay})
	check(Trickplay, "running")
	check(Segments, "queued") // held, nobody watching
	viewer.Release()
	run.Release()

	// more than a day away: the weekday is named
	b.s.SetWindow(schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{4}, From: "01:00", To: "07:00"}}})
	if got := check(Loudness, "window"); got.StartsAt != "01:00" || got.StartsDay == nil || *got.StartsDay != int(time.Thursday) {
		t.Fatalf("days away: %+v", got)
	}
}

// State only looks: it never takes the slot or asks whether to set a job
// aside.
func TestStateHasNoSideEffects(t *testing.T) {
	b := newBench(t)
	a := b.take(fresh(Segments, time.Hour))
	b.runNow(Trickplay)
	var asked atomic.Int32
	j := fresh(Trickplay, time.Hour)
	j.Urgent = func(context.Context) bool { asked.Add(1); return false }
	v := b.take(j)
	b.s.Return(Trickplay)
	b.end(a, Segments)
	for range 3 {
		b.s.State(Trickplay)
	}
	b.s.mu.Lock()
	owner := b.s.slots[CPU]
	b.s.mu.Unlock()
	if owner != nil {
		t.Fatal("State took the slot")
	}
	b.busy.set(true)
	b.s.State(Trickplay)
	if asked.Load() != 0 {
		t.Fatal("State asked Urgent")
	}
	v.Release()
}

func TestDowngradedViewerWaitsForSlot(t *testing.T) {
	b := newBench(t)
	running := b.take(fresh(Segments, time.Hour))
	b.runNow(Trickplay)
	viewer := b.take(fresh(Trickplay, 2*time.Hour))
	if viewer.Hold() || !running.Hold() {
		t.Fatal("the viewer's job runs, the queued one stands")
	}
	b.s.Return(Trickplay)
	if viewer.Class() != Fresh || !viewer.Hold() {
		t.Fatalf("returned beside the running one: class %d held %v", viewer.Class(), viewer.Hold())
	}
	if running.Hold() {
		t.Fatal("the slot's owner is still held")
	}
	next := b.bid(fresh(Loudness, time.Minute))
	b.end(running, Segments)
	next.waits("a bid beside a job under way without the slot")
	if viewer.Hold() {
		t.Fatal("held with the slot free")
	}
	next.waits("the downgraded job took the slot")
	b.end(viewer, Trickplay)
	next.granted()
}

// A downgraded job of a new file does not wait behind an old one.
func TestDowngradedFreshTakesSlotFromBacklog(t *testing.T) {
	b := newBench(t)
	backlog := b.take(old(Segments, time.Hour))
	b.runNow(Trickplay)
	viewer := b.take(fresh(Trickplay, time.Hour))
	b.s.Return(Trickplay)
	if viewer.Hold() {
		t.Fatal("new work held behind old")
	}
	if !backlog.Hold() {
		t.Fatal("old work goes on beside new")
	}
	viewer.Release()
	b.s.Pass(Trickplay)()
	if backlog.Hold() {
		t.Fatal("the old job did not resume")
	}
}

// A queued job whose title starts playing, or whose task is run now, may
// have ffmpeg at all its threads: while someone watches it is set aside, to
// start again as the viewer's with one.
func TestQueuedJobTurnedViewerStartsAgain(t *testing.T) {
	for name, c := range map[string]struct {
		becomes func(*bench)
		class   Class
	}{
		"its title starts playing": {func(b *bench) { b.s.Players.Touch(7) }, Viewer},
		"run now":                  {func(b *bench) { b.runNow(Trickplay) }, Hurried},
	} {
		becomes := c.becomes
		for _, held := range []bool{true, false} {
			for age, job := range map[string]func(string, time.Duration) Job{"new": fresh, "old": old} {
				what := map[bool]string{true: "held", false: "running"}[held]
				t.Run(name+", "+age+" and "+what, func(t *testing.T) {
					b := newBench(t)
					b.s.Players = &Players{}
					j := job(Trickplay, time.Hour)
					j.Item = 7
					turn := b.take(j)
					if held {
						b.busy.set(true)
						if !turn.Hold() {
							t.Fatal("not held while someone watches")
						}
						becomes(b)
					} else {
						becomes(b)
						// nobody watches: all the threads are fine
						if turn.Hold() || turn.Context().Err() != nil {
							t.Fatalf("with nobody watching: %v", context.Cause(turn.Context()))
						}
						b.busy.set(true)
					}
					if turn.Hold() {
						t.Fatal("held: the set-aside process must go on to die")
					}
					if cause := context.Cause(turn.Context()); cause != ErrPreempted {
						t.Fatalf("goes on beside someone watching: cause %v", cause)
					}
					turn.Release()
					again := b.take(j) // at once, while watched
					if again.Class() != c.class || again.Hold() || again.Context().Err() != nil {
						t.Fatalf("the new turn: class %d, %v", again.Class(), context.Cause(again.Context()))
					}
				})
			}
		}
	}
}

// A job that only ran as the viewer's has one thread already: it goes on
// after a pause of the film. Once it was asked for its threads in between,
// ffmpeg may have started with all of them.
func TestViewerJobAfterAPause(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 12, 0)}
	b.s.Now = c.now
	b.s.Players = &Players{Now: c.now}
	play := func() { b.s.Players.Touch(7) }
	pause := func() { c.set(c.now().Add(PlayingFor)) }
	b.busy.set(true)
	play()
	turn := b.take(Job{Task: Trickplay, Item: 7, Added: c.now()})
	if turn.Class() != Viewer {
		t.Fatalf("class %d", turn.Class())
	}
	pause()
	if !turn.Hold() {
		t.Fatal("no longer the viewer's, yet not held")
	}
	play()
	if turn.Hold() || turn.Context().Err() != nil {
		t.Fatalf("the viewer's job after a pause: held or ended (%v)", context.Cause(turn.Context()))
	}
	pause()
	if turn.OneThread() { // a command started now has all threads
		t.Fatal("one thread for a job no longer the viewer's")
	}
	play()
	turn.Hold()
	if cause := context.Cause(turn.Context()); cause != ErrPreempted {
		t.Fatalf("cause %v", cause)
	}
}

// «Run Now» with nobody watching runs ffmpeg with all its threads; playback
// then sets the job aside, to start again with one.
func TestRunNowUsesAllThreadsUntilSomeoneWatches(t *testing.T) {
	b := newBench(t)
	var watching flag
	b.s.Watching = watching.get
	b.runNow(Trickplay)
	j := old(Trickplay, time.Hour)
	turn := b.take(j)
	if turn.OneThread() || turn.Class() != Hurried {
		t.Fatalf("nobody watches: one thread, class %d", turn.Class())
	}
	b.busy.set(true) // a page loads
	if turn.OneThread() || turn.Hold() || turn.Context().Err() != nil {
		t.Fatalf("a page load: %v", context.Cause(turn.Context()))
	}
	watching.set(true) // someone plays
	if turn.Hold() {
		t.Fatal("held: the set-aside process must go on to die")
	}
	if cause := context.Cause(turn.Context()); cause != ErrPreempted {
		t.Fatalf("beside playback with all threads: cause %v", cause)
	}
	turn.Release()
	again := b.take(j)
	if !again.OneThread() || again.Hold() || again.Context().Err() != nil {
		t.Fatalf("beside playback: %v", context.Cause(again.Context()))
	}
	watching.set(false)
	b.busy.set(false)
	if again.OneThread() {
		t.Fatal("one thread after the film")
	}
}

// A title that plays is watched before its first media read: its job starts
// with one thread and is not set aside when the reads begin.
func TestPlayingTitleStartsWithOneThread(t *testing.T) {
	b := newBench(t)
	var watching flag
	b.s.Watching = watching.get
	b.s.Players = &Players{}
	b.s.Players.Touch(7)
	turn := b.take(Job{Task: Trickplay, Item: 7})
	if !turn.OneThread() {
		t.Fatal("all threads for the playing title")
	}
	watching.set(true)
	b.busy.set(true)
	if turn.Hold() || turn.Context().Err() != nil {
		t.Fatalf("set aside as the reads began: %v", context.Cause(turn.Context()))
	}
}

// «Run Now» with nobody watching runs with all its threads, and no queued job
// goes on or starts beside it: never both at once on a small server.
func TestRunNowHoldsOthersWhileNobodyWatches(t *testing.T) {
	b := newBench(t)
	running := b.take(old(Optimize, time.Hour))
	b.runNow(Trickplay)
	hurried := b.take(old(Trickplay, time.Hour))
	if hurried.OneThread() || hurried.Hold() {
		t.Fatal("nobody watches: «Run Now» goes on with all its threads")
	}
	if !running.Hold() {
		t.Fatal("a queued job goes on beside «Run Now»")
	}
	next := b.bid(fresh(Segments, time.Minute))
	next.waits("new work beside «Run Now»")
	b.end(hurried, Trickplay)
	b.end(next.granted(), Segments)
	if running.Hold() {
		t.Fatal("still held after «Run Now»")
	}

	// a queued job hurried itself keeps the others waiting too, until it is
	// back in the schedule
	b.runNow(Optimize)
	later := b.bid(fresh(Loudness, time.Minute))
	later.waits("beside a hurried job")
	b.s.Return(Optimize)
	later.granted()
	if !running.Hold() {
		t.Fatal("old work goes on beside new")
	}
}

// Compression stands while watched whatever its class: there is nothing to
// start again.
func TestYieldingJobTurnedViewerIsKept(t *testing.T) {
	b := newBench(t)
	j := old(Optimize, time.Hour)
	j.Yields = true
	turn := b.take(j)
	b.busy.set(true)
	b.runNow(Optimize)
	if !turn.Hold() || turn.Context().Err() != nil {
		t.Fatalf("compression run now while watched: %v", context.Cause(turn.Context()))
	}
	b.busy.set(false)
	if turn.Hold() || turn.Context().Err() != nil {
		t.Fatalf("after the quiet: %v", context.Cause(turn.Context()))
	}
}

// Many jobs of every class, someone starting and stopping to watch: never
// two queued jobs go on at once, and all of them finish.
func TestNoDeadlockUnderLoad(t *testing.T) {
	var busy flag
	s := &Scheduler{Busy: busy.get, Poll: time.Millisecond, Settle: 2 * time.Millisecond, UrgentEvery: time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	var wg sync.WaitGroup
	for n, task := range Tasks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer s.Pass(task)()
			for i := range 20 {
				j := fresh(task, time.Duration(i)*time.Minute)
				if (i+n)%2 == 0 {
					j = old(task, time.Duration(i)*time.Minute)
				}
				turn, err := s.Acquire(ctx, j)
				if err != nil {
					t.Errorf("%s: %v", task, err)
					return
				}
				for range 3 {
					if err := turn.Wait(ctx); err != nil {
						if !errors.Is(err, ErrPreempted) {
							t.Errorf("%s: %v", task, err)
						}
						break
					}
					time.Sleep(100 * time.Microsecond)
				}
				turn.Release()
			}
		}()
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for tick := 0; ; tick++ {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Microsecond):
			}
			if tick%20 == 0 {
				busy.set(!busy.get())
			}
			switch tick % 50 {
			case 0:
				s.RunNow(Vofit)
			case 10:
				s.RunNow(Loudness)
			case 20:
				s.RunNow(Optimize)
			case 25:
				s.Return(Vofit)
			case 40:
				s.Return(Loudness)
			}
			s.State(Tasks[tick%len(Tasks)])
			v := s.look()
			s.mu.Lock()
			going := 0
			for _, turn := range s.turns {
				if s.classOf(turn, v) != Viewer && turn.ctx.Err() == nil && !s.heldLocked(turn, CPU, v) {
					going++
				}
			}
			s.mu.Unlock()
			if going > 1 {
				t.Errorf("%d queued jobs go on at once", going)
				return
			}
		}
	}()
	wg.Wait()
	close(stop)
	<-stopped
}

// A viewer's job that yields (the speech model for what plays) stands while
// someone watches, keeps no other waiting meanwhile, and goes on with all
// threads after, never set aside.
func TestYieldingViewerKeepsNobodyWaiting(t *testing.T) {
	b := newBench(t)
	b.s.Players = &Players{}
	b.s.Players.Touch(7)
	turn := b.take(Job{Task: Voclean, Item: 7, Yields: true})
	if turn.Class() != Viewer || turn.OneThread() || turn.Hold() {
		t.Fatalf("class %d one thread %v held %v", turn.Class(), turn.OneThread(), turn.Hold())
	}
	b.busy.set(true)
	if !turn.Hold() || turn.Context().Err() != nil {
		t.Fatal("goes on beside the viewer")
	}
	b.runNow(Loudness)
	other := b.take(old(Loudness, time.Hour))
	if other.Hold() {
		t.Fatal("«Run Now» waits for work that stands")
	}
	b.end(other, Loudness)
	b.busy.set(false)
	if turn.Hold() || turn.Context().Err() != nil || turn.OneThread() {
		t.Fatal("does not go on after")
	}
}

// A short read of the old library is not held for hours while newer work of
// other tasks keeps the slot: its worker could start nothing else meanwhile.
func TestHeldTooLongIsSetAside(t *testing.T) {
	b := newBench(t)
	at := local(2, 12, 0)
	c := &clock{t: at}
	b.s.Now = c.now
	turn := b.take(Job{Task: Segments, Added: at.Add(-90 * 24 * time.Hour), HoldFor: 10 * time.Minute})
	b.busy.set(true)
	for _, m := range []int{0, 9} {
		c.set(at.Add(time.Duration(m) * time.Minute))
		if !turn.Hold() || turn.Context().Err() != nil {
			t.Fatalf("after %d min: not held, or set aside already", m)
		}
	}
	b.busy.set(false) // it goes on a moment: the time starts afresh
	if turn.Hold() {
		t.Fatal("held with nothing in its way")
	}
	b.busy.set(true)
	for _, m := range []int{10, 19} {
		c.set(at.Add(time.Duration(m) * time.Minute))
		if !turn.Hold() || turn.Context().Err() != nil {
			t.Fatalf("after %d min: not held, or set aside already", m)
		}
	}
	c.set(at.Add(20 * time.Minute))
	if turn.Hold() {
		t.Fatal("a set-aside turn is held: its process must go on to die")
	}
	if cause := context.Cause(turn.Context()); cause != ErrPreempted {
		t.Fatalf("cause %v", cause)
	}
}
