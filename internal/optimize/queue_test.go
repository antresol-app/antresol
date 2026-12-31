package optimize

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/bgtask"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/heavy/heavytest"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/schedule"
)

// patience is how long a test waits for the worker before it gives up.
const patience = 20 * time.Second

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(patience); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", what)
		}
	}
}

// watched is the test's view of the worker's queue: it counts the turns not
// yet released and can set the latest one aside.
type watched struct {
	heavy.Gate
	mu            sync.Mutex
	granted, held int
	cancel        context.CancelCauseFunc
}

func (g *watched) Acquire(ctx context.Context, j heavy.Job) (heavy.Turn, error) {
	turn, err := g.Gate.Acquire(ctx, j)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	tctx, cancel := context.WithCancelCause(turn.Context())
	g.granted, g.held, g.cancel = g.granted+1, g.held+1, cancel
	return &watchedTurn{Turn: turn, g: g, ctx: tctx}, nil
}

func (g *watched) turns() (granted, held int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.granted, g.held
}

func (g *watched) setAside() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cancel(heavy.ErrPreempted)
}

type watchedTurn struct {
	heavy.Turn
	g    *watched
	ctx  context.Context
	once sync.Once
}

func (t *watchedTurn) Context() context.Context { return t.ctx }

func (t *watchedTurn) Release() {
	t.once.Do(func() {
		t.g.mu.Lock()
		t.g.held--
		t.g.mu.Unlock()
	})
	t.Turn.Release()
}

// at is a time of day on Monday 30 November 2026, in the server's zone.
// filmNeed is what a two-hour 1080p film needs of a window: its encode at 8x
// and its probes (the scans, five rounds of 60 s and the lift refs' 20 s,
// at 1.2).
const filmNeed = 15*time.Minute + 15*time.Minute + 384*time.Second

func at(hour, min int) time.Time { return time.Date(2026, 11, 30, hour, min, 0, 0, time.Local) }

// nightly is a window open every day from one time to another.
func nightly(from, to string) schedule.Window {
	return schedule.Window{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: from, To: to}
}

// queue gives the worker a gate the test watches; the service's Kick wakes
// the worker, as in the server.
func (x *wfx) queue(g heavy.Gate) *watched {
	q := &watched{Gate: g}
	x.w.Queue = q
	x.svc.Kick = x.w.Kick
	x.svc.Abort = x.w.Abort
	x.w.init()
	return q
}

// scheduler gives the worker the server's queue over the test's clock and
// playback, with the window (none: mode now).
func (x *wfx) scheduler(now time.Time, windows ...schedule.Window) (*heavy.Scheduler, *watched) {
	x.setNow(now)
	x.svc.Store.Now = x.clock
	s := &heavy.Scheduler{Now: x.clock, Busy: x.busy.Load, Poll: 5 * time.Millisecond, Settle: time.Millisecond}
	if len(windows) > 0 {
		s.SetWindow(schedule.Schedule{Mode: "windows", Windows: windows})
	}
	return s, x.queue(s)
}

// start runs one pass in the background; stop ends it as a server stop does.
func (x *wfx) start() (stop context.CancelFunc, done <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	gone := make(chan struct{})
	go func() { x.w.cycle(ctx); close(gone) }()
	x.t.Cleanup(func() { cancel(); <-gone })
	return cancel, gone
}

func ended(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(patience):
		t.Fatal("the pass did not end")
	}
}

// add is a film of the length added age ago, and its queued job.
func (x *wfx) add(name, source string, age, length time.Duration, now bool) (int64, Job) {
	x.t.Helper()
	id, _ := x.video(name, filmSize, length)
	x.age(id, age)
	if n, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{id}}, nil, source, now); err != nil || n != 1 {
		x.t.Fatalf("enqueue %d %v", n, err)
	}
	// in any state: a waiting worker takes the job as soon as it is queued
	jobs, err := x.svc.Store.List(context.Background(), "", []int64{id}, 0, 1)
	if err != nil || len(jobs) != 1 {
		x.t.Fatalf("queued %v %v", jobs, err)
	}
	return id, jobs[0]
}

// age says when the file came into the library, counted back from the test's
// clock.
func (x *wfx) age(fileID int64, age time.Duration) {
	x.exec(`UPDATE files SET added_at=? WHERE id=?`, fmtTime(x.clock().Add(-age)), fileID)
}

// hang makes the encode one that only a stop ends. It gets nowhere (no frame,
// no byte, no media time), so no speed is measured from it, however slow this
// machine is.
// chosen gives the job the choice of earlier probes, so its run encodes at
// once and needs of a window what its encode does (the window accounting of
// an encode, without the probes' share).
func (x *wfx) chosen(id int64) {
	x.exec(`UPDATE optimize_jobs SET quality_json=? WHERE id=?`, `{"tier":"balanced","mode":"crf","value":28,"windows":1,"encoder":"cpu||crf","probeWindows":[{"startMs":0,"durMs":8000,"bytes":1000,"kind":"normal"}]}`, id)
}

func (x *wfx) hang() {
	b, _ := json.Marshal(map[string]any{"size": gib, "sleepMs": (10 * time.Minute).Milliseconds(), "moves": []string{"out_time_us"}})
	x.fakeFile("encode.json", string(b))
}

// crawl makes the encode one that only a stop ends and that does next to
// nothing: a speed taken from it would say it never fits a window.
func (x *wfx) crawl() {
	b, _ := json.Marshal(map[string]any{"size": gib, "sleepMs": (10 * time.Minute).Milliseconds(), "durUs": 6000})
	x.fakeFile("encode.json", string(b))
}

// stopped waits until the job's encode is over.
func (x *wfx) stopped(id int64) {
	x.t.Helper()
	waitFor(x.t, "the encode to be stopped", func() bool { return x.job(id).State != StateRunning })
}

// stick makes the encode a hung one: it goes on reporting, and not one of its
// figures changes.
func (x *wfx) stick() {
	b, _ := json.Marshal(map[string]any{"size": gib, "sleepMs": (10 * time.Minute).Milliseconds(), "moves": []string{}})
	x.fakeFile("encode.json", string(b))
}

// moving makes the encode one that takes long and then succeeds, of whose
// progress figures only the moves change (nil: all).
func (x *wfx) moving(long time.Duration, moves []string) {
	b, _ := json.Marshal(map[string]any{"size": gib, "sleepMs": long.Milliseconds(), "durUs": x.probe.DurationMs * 1000, "moves": moves})
	x.fakeFile("encode.json", string(b))
}

// step is how far the fake encode has come (0: not started).
func (x *wfx) step() int {
	b, _ := os.ReadFile(x.fakePath("step"))
	n, _ := strconv.Atoi(string(b))
	return n
}

// encoding waits until the n-th encode is under way.
func (x *wfx) encoding(n, step int) {
	x.t.Helper()
	waitFor(x.t, "the encode", func() bool { return x.encodes() == n && x.step() >= step })
}

// stands waits until the fake encode makes no more progress.
func (x *wfx) stands() {
	x.t.Helper()
	waitFor(x.t, "the encode to stand still", func() bool {
		before := x.step()
		time.Sleep(500 * time.Millisecond)
		return before > 0 && x.step() == before
	})
}

func (x *wfx) waitState(s *heavy.Scheduler, state string) {
	x.t.Helper()
	waitFor(x.t, "the queue state "+state, func() bool { return s.State(heavy.Optimize).State == state })
}

func (x *wfx) waitJob(id int64, state string) {
	x.t.Helper()
	waitFor(x.t, "the job to be "+state, func() bool { return x.job(id).State == state })
}

// requeued fails unless the job is back in the queue as before it ran, its
// temp file removed and nothing recorded against the file.
func (x *wfx) requeued(id int64) Job {
	x.t.Helper()
	j := x.job(id)
	if j.State != StateQueued || j.TmpPath != "" || j.StartedAt != nil || j.Reason != "" || j.Error != "" || j.FinishedAt != nil {
		x.t.Fatalf("job %+v; log %s", j, x.log)
	}
	if r := x.skipReason(j.FileID); r != "" {
		x.t.Errorf("skip %q", r)
	}
	x.untouched(j.FileID, j.SrcPath, j.ID)
	return j
}

func released(t *testing.T, q *watched) {
	t.Helper()
	if _, held := q.turns(); held != 0 {
		t.Errorf("%d turns not released", held)
	}
}

// Every job takes one turn, asked for before it is looked at: it says whose
// file it is, how old, who asked, and how much of the window it needs. They
// bid new work first, the newest first, and of equals the greater saving.
func TestWorkerAsksTheQueue(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.setNow(time.Now().Truncate(time.Second))
	now := x.clock()
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	q := x.queue(gate)
	enqueue := func(name, source string, age time.Duration, created time.Time, hot bool, size int64) (int64, Job) {
		x.svc.Store.Now = func() time.Time { return created }
		id, _ := x.video(name, size, 2*time.Hour)
		x.age(id, age)
		if n, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{id}}, nil, source, hot); err != nil || n != 1 {
			t.Fatalf("enqueue %d %v", n, err)
		}
		jobs, _ := x.svc.Store.List(context.Background(), StateQueued, []int64{id}, 0, 1)
		return id, jobs[0]
	}
	const day = 24 * time.Hour
	// an upgraded row: no age of its own, the item's counts
	older, olderJob := enqueue("older.mp4", "auto", 0, now, false, filmSize)
	x.exec(`UPDATE files SET added_at=NULL WHERE id=?`, older)
	x.exec(`UPDATE items SET added_at=? WHERE id=(SELECT item_id FROM files WHERE id=?)`, fmtTime(now.Add(-40*day)), older)
	x.exec(`UPDATE optimize_jobs SET encode_ms=12345 WHERE id=?`, olderJob.ID)
	small, _ := enqueue("small.mp4", "pass", 30*day, now, false, filmSize)
	big, _ := enqueue("big.mp4", "pass", 30*day, now, false, 2*filmSize)
	// a pass is the old library however new the file
	bulk, _ := enqueue("bulk.mp4", "pass", time.Minute, now, false, filmSize)
	hot, _ := enqueue("hot.mp4", "pass", 30*day, now.Add(-3*time.Hour), true, filmSize)
	picked, _ := enqueue("picked.mp4", "manual", 30*day, now.Add(-2*time.Hour), false, filmSize)
	fresh, _ := enqueue("fresh.mp4", "auto", time.Hour, now, false, filmSize)

	_, done := x.start()
	for i, want := range []struct {
		name         string
		file         int64
		added, asked time.Time
		bulk         bool
		need         time.Duration
	}{
		{"fresh", fresh, now.Add(-time.Hour), time.Time{}, false, 0},
		{"picked", picked, now.Add(-30 * day), now.Add(-2 * time.Hour), false, 0},
		{"hot", hot, now.Add(-30 * day), now.Add(-3 * time.Hour), false, 0},
		{"bulk", bulk, now.Add(-time.Minute), time.Time{}, true, filmNeed},
		{"big", big, now.Add(-30 * day), time.Time{}, true, filmNeed},
		{"small", small, now.Add(-30 * day), time.Time{}, true, filmNeed},
		{"older", older, now.Add(-40 * day), time.Time{}, false, 12345 * time.Millisecond},
	} {
		var item int64
		if err := x.db.QueryRow(`SELECT item_id FROM files WHERE id=?`, want.file).Scan(&item); err != nil {
			t.Fatal(err)
		}
		var j heavy.Job
		waitFor(t, "the job of "+want.name, func() bool {
			seen := gate.Seen()
			if len(seen) <= i {
				return false
			}
			j = seen[i]
			return true
		})
		if j.Task != heavy.Optimize || j.Item != item || !j.Added.Equal(want.added) || !j.Asked.Equal(want.asked) || j.Bulk != want.bulk {
			t.Fatalf("bid %d, want %s: %+v (item %d)", i, want.name, j, item)
		}
		if !j.Yields || j.Changed == nil || j.Urgent != nil {
			t.Fatalf("%s: %+v", want.name, j)
		}
		// the estimate of a two-hour film is about a quarter of an hour, and
		// its probes
		slack := time.Duration(0)
		if want.need == filmNeed {
			slack = time.Minute
		}
		if diff := j.Need - want.need; diff < -slack || diff > slack {
			t.Fatalf("%s: need %v, want %v", want.name, j.Need, want.need)
		}
		if n := x.encodes(); n != i {
			t.Fatalf("%s: %d encodes before the grant, want %d", want.name, n, i)
		}
		select {
		case gate.Grant <- struct{}{}:
		case <-time.After(patience):
			t.Fatal("no job waits for a turn")
		}
	}
	ended(t, done)
	if n := x.encodes(); n != 7 {
		t.Errorf("%d encodes", n)
	}
	released(t, q)
}

// The window closes during the encode of an old file: ffmpeg is killed, the
// temp file removed, and the job waits for the next window.
func TestWorkerWindowCloseRequeues(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(3, 0), nightly("01:00", "04:00"))
	// estimated at 1 s, and still not done after 1.2 s of running
	x.probe.DurationMs = 8000
	x.hang()
	_, _, j := x.film("pass")
	x.chosen(j.ID)
	stop, done := x.start()
	x.encoding(1, 12)
	x.setNow(at(4, 0).Add(time.Second))
	x.waitState(s, "window")
	got := x.requeued(j.ID)
	if got.Kills != 1 || x.encodes() != 1 {
		t.Errorf("kills %d, %d encodes", got.Kills, x.encodes())
	}
	if st := s.State(heavy.Optimize); st.StartsAt != "01:00" {
		t.Errorf("state %+v", st)
	}
	stop()
	ended(t, done)
	released(t, q)
}

// A film that takes longer than the longest window can never be encoded: it
// is skipped, not tried every night. The cached probe says so before a turn
// is asked for, the fresh one after it.
func TestWorkerWindowTooShort(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		cached  time.Duration
		granted int
	}{
		"the cached probe": {2 * time.Hour, 0},
		"the fresh probe":  {10 * time.Minute, 1},
	} {
		t.Run(name, func(t *testing.T) {
			x := newWfx(t)
			x.settings(nil)
			_, q := x.scheduler(at(1, 0), nightly("01:00", "01:10"))
			// the film plays two hours: a quarter of an hour of encoding
			id, j := x.add("Long.mp4", "pass", time.Hour, c.cached, false)
			_, done := x.start()
			ended(t, done)
			got := x.job(j.ID)
			if got.State != StateSkipped || got.Reason != "window_too_short" {
				t.Fatalf("job %+v", got)
			}
			if r := x.skipReason(id); r != "window_too_short" {
				t.Errorf("skip %q", r)
			}
			if x.encodes() != 0 {
				t.Errorf("encoded")
			}
			if n, _ := q.turns(); n != c.granted {
				t.Errorf("%d turns, want %d", n, c.granted)
			}
			x.untouched(id, got.SrcPath, got.ID)
			released(t, q)
		})
	}
}

// While the window is shut only the first old job is looked at: the rest of
// the queue is not estimated every time the worker comes by.
func TestWorkerShutWindowLooksAtTheFirstJobOnly(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(12, 0), nightly("01:00", "01:10"))
	x.probe.DurationMs = (10 * time.Minute).Milliseconds() // the fresh probe of the first
	_, first := x.add("first.mp4", "pass", 72*time.Hour, 10*time.Minute, false)
	// older, and two hours long: no window holds it, which only its estimate
	// tells
	_, later := x.add("later.mp4", "pass", 96*time.Hour, 2*time.Hour, false)
	stop, done := x.start()
	x.waitState(s, "window")
	for _, id := range []int64{first.ID, later.ID} {
		if got := x.job(id); got.State != StateQueued {
			t.Fatalf("job %+v", got)
		}
	}
	// the window opens: now it is looked at
	x.setNow(at(1, 0).AddDate(0, 0, 1))
	x.waitJob(first.ID, StateDone)
	x.waitJob(later.ID, StateSkipped)
	stop()
	ended(t, done)
	released(t, q)
}

// An encode that makes no progress for as long as only a hung one does is
// killed and failed like any broken encode, and the slot is free again.
func TestWorkerStalledEncodeFails(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.w.stall = 3 * time.Second // the probes before the encode have to fit in it, on a busy machine too
	_, q := x.scheduler(at(12, 0))
	x.stick()
	id, src, j := x.film("manual")
	_, done := x.start()
	ended(t, done)
	got := x.job(j.ID)
	if got.State != StateFailed || got.Reason != reasonFFmpeg || !strings.Contains(got.Error, "no progress") {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	if r := x.skipReason(id); r != reasonFFmpeg {
		t.Errorf("skip %q", r)
	}
	x.untouched(id, src, j.ID)
	released(t, q)
}

// The time an encode is held stopped is not time without progress.
func TestWorkerHeldEncodeIsNotStalled(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.w.stall = time.Second
	var held atomic.Bool
	held.Store(true)
	q := x.queue(&heavytest.Gate{HoldFunc: held.Load})
	x.stick()
	_, _, j := x.film("manual")
	_, done := x.start()
	x.waitJob(j.ID, StateRunning)
	time.Sleep(2 * x.w.stall)
	if got := x.job(j.ID); got.State != StateRunning {
		t.Fatalf("held, yet %+v; log %s", got, x.log)
	}
	held.Store(false)
	ended(t, done)
	if got := x.job(j.ID); got.State != StateFailed || got.Reason != reasonFFmpeg {
		t.Fatalf("going on without progress: %+v; log %s", got, x.log)
	}
	released(t, q)
}

// An encode that gets anywhere runs as long as it needs, far past the limit,
// whichever of ffmpeg's figures shows it: with a sparse subtitle track ffmpeg
// 7.1 leaves out_time_us where it is while the video goes on.
func TestWorkerSlowEncodeIsNotStalled(t *testing.T) {
	t.Parallel()
	for name, moves := range map[string][]string{
		"every figure":     nil,
		"the frames alone": {"frame"},
		"the size alone":   {"total_size"},
		"the time alone":   {"out_time_us"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newWfx(t)
			x.settings(nil)
			x.w.stall = 2 * time.Second
			_, q := x.scheduler(at(12, 0))
			x.moving(4*time.Second, moves)
			_, _, j := x.film("manual")
			_, done := x.start()
			ended(t, done)
			if got := x.job(j.ID); got.State != StateDone {
				t.Fatalf("job %+v; log %s", got, x.log)
			}
			released(t, q)
		})
	}
}

// A decode check of the result that hangs is stopped too.
func TestWorkerHungDecodeCheckFails(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.w.stall = 3 * time.Second
	_, q := x.scheduler(at(12, 0))
	x.fakeFile("decode-sleep", "600000")
	id, src, j := x.film("manual")
	_, done := x.start()
	ended(t, done)
	got := x.job(j.ID)
	if got.State != StateFailed || got.Reason != reasonVerify || !strings.Contains(got.Error, "time limit") {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	x.untouched(id, src, j.ID)
	released(t, q)
}

// So is an ffprobe of the result check that hangs, whichever of them it is.
func TestWorkerHungProbeOfTheResultFails(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ hangs, reason string }{
		"of the source":          {"probe-src.json", reasonVerify},
		"of the result":          {"probe-part.json", reasonVerify},
		"of the first HDR frame": {"frames-part.json", reasonHDRLost},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newWfx(t)
			x.settings(nil)
			x.w.stall = 3 * time.Second
			_, q := x.scheduler(at(12, 0))
			x.hdr()
			x.fakeFile(c.hangs+".sleep", "600000")
			id, src, j := x.film("manual")
			_, done := x.start()
			ended(t, done)
			got := x.job(j.ID)
			if got.State != StateFailed || got.Reason != c.reason || !strings.Contains(got.Error, "time limit") {
				t.Fatalf("job %+v; log %s", got, x.log)
			}
			x.untouched(id, src, j.ID)
			released(t, q)
		})
	}
}

// A closed window leaves the queue alone; the job runs once it opens.
func TestWorkerWindowClosedWaits(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(12, 0), nightly("01:00", "05:00"))
	_, _, j := x.film("pass")
	_, done := x.start()
	x.waitState(s, "window")
	if st := s.State(heavy.Optimize); st.StartsAt != "01:00" {
		t.Errorf("state %+v", st)
	}
	if got := x.job(j.ID); got.State != StateQueued || x.encodes() != 0 {
		t.Fatalf("job %+v, %d encodes", got, x.encodes())
	}
	if p := x.w.Progress.Snapshot(); p.State != "" || p.Now != "" {
		t.Errorf("progress %+v: the queue says why it waits", p)
	}
	x.setNow(at(1, 0).AddDate(0, 0, 1))
	ended(t, done)
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	released(t, q)
}

// Of the old files the one that fits what is left of the window goes first;
// the one that does not waits for the next.
func TestWorkerTakesWhatFitsTheWindow(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(3, 0), nightly("01:00", "04:00"))
	_, big := x.add("big.mp4", "pass", 72*time.Hour, 10*time.Hour, false) // 75 minutes
	_, small := x.add("small.mp4", "pass", 96*time.Hour, 2*time.Hour, false)
	_, done := x.start()
	x.waitJob(small.ID, StateDone)
	x.waitState(s, "window")
	if got := x.job(big.ID); got.State != StateQueued || x.encodes() != 1 {
		t.Fatalf("job %+v, %d encodes", got, x.encodes())
	}
	x.setNow(at(1, 0).AddDate(0, 0, 1))
	ended(t, done)
	if got := x.job(big.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	released(t, q)
}

// A job asked for by hand does not wait for the window, and the window's end
// does not stop it.
func TestWorkerManualRunsOutsideWindow(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ start, later time.Time }{
		"outside the window": {at(12, 0), at(13, 0)},
		"past its end":       {at(4, 59), at(5, 1)},
	} {
		t.Run(name, func(t *testing.T) {
			x := newWfx(t)
			x.settings(nil)
			_, q := x.scheduler(c.start, nightly("01:00", "05:00"))
			x.encode(gib, 2*time.Second, false)
			_, _, j := x.film("manual")
			_, done := x.start()
			x.encoding(1, 1)
			x.setNow(c.later)
			ended(t, done)
			if got := x.job(j.ID); got.State != StateDone || got.Kills != 0 || x.encodes() != 1 {
				t.Fatalf("job %+v, %d encodes; log %s", got, x.encodes(), x.log)
			}
			released(t, q)
		})
	}
}

// A pass waits for the window even for a file just added; a pass started
// «now» is a person's request and does not.
func TestWorkerPassWaitsForWindow(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(12, 0), nightly("01:00", "05:00"))
	_, plain := x.add("plain.mp4", "pass", time.Minute, 2*time.Hour, false)
	_, hot := x.add("hot.mp4", "pass", 720*time.Hour, 2*time.Hour, true)
	stop, done := x.start()
	x.waitJob(hot.ID, StateDone)
	x.waitState(s, "window")
	if got := x.job(plain.ID); got.State != StateQueued || x.encodes() != 1 {
		t.Fatalf("job %+v, %d encodes", got, x.encodes())
	}
	stop()
	ended(t, done)
	released(t, q)
}

// «Когда» of the settings: the library's work waits for the shared window
// (inherit, the default), goes at any time nobody watches (now), or waits for
// the windows of its own, whatever the shared window says.
func TestWorkerWhenModes(t *testing.T) {
	t.Parallel()
	shared := nightly("01:00", "05:00")
	for name, c := range map[string]struct {
		when     When
		start    time.Time
		runsNow  bool      // the job goes at once
		opensAt  string    // else: the queue says when the window opens
		later    time.Time // and then it goes
		sharedAt []schedule.Window
	}{
		"inherit: the shared window, shut at noon": {When{Mode: WhenInherit}, at(12, 0), false, "01:00", at(1, 0).AddDate(0, 0, 1), []schedule.Window{shared}},
		"inherit: the shared window, open at 2":    {When{Mode: WhenInherit, Windows: []schedule.Window{nightly("14:00", "16:00")}}, at(2, 0), true, "", time.Time{}, []schedule.Window{shared}},
		"now: any time, with the shared one shut":  {When{Mode: WhenNow}, at(12, 0), true, "", time.Time{}, []schedule.Window{shared}},
		"windows: its own, the shared one open":    {When{Mode: WhenWindows, Windows: []schedule.Window{nightly("14:00", "16:00")}}, at(2, 0), false, "14:00", at(15, 0), []schedule.Window{shared}},
		"windows: its own, open at 3 pm":           {When{Mode: WhenWindows, Windows: []schedule.Window{nightly("14:00", "16:00")}}, at(15, 0), true, "", time.Time{}, []schedule.Window{shared}},
	} {
		t.Run(name, func(t *testing.T) {
			x := newWfx(t)
			x.settings(func(s *Settings) { s.When = c.when })
			s, q := x.scheduler(c.start, c.sharedAt...)
			_, _, j := x.film("pass")
			_, done := x.start()
			if c.runsNow {
				ended(t, done)
				if got := x.job(j.ID); got.State != StateDone {
					t.Fatalf("job %+v; log %s", got, x.log)
				}
				released(t, q)
				return
			}
			x.waitState(s, "window")
			if st := s.State(heavy.Optimize); st.StartsAt != c.opensAt {
				t.Errorf("state %+v, want the window to open at %s", st, c.opensAt)
			}
			if got := x.job(j.ID); got.State != StateQueued || x.encodes() != 0 {
				t.Fatalf("job %+v, %d encodes", got, x.encodes())
			}
			x.setNow(c.later)
			ended(t, done)
			if got := x.job(j.ID); got.State != StateDone {
				t.Fatalf("job %+v; log %s", got, x.log)
			}
			released(t, q)
		})
	}
}

// Nobody watching is the guard in every mode: at any time (now) the encode
// stands while someone watches and goes on after.
func TestWorkerWhenNowStillWaitsForViewers(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(func(s *Settings) { s.When = When{Mode: WhenNow} })
	s, q := x.scheduler(at(12, 0), nightly("01:00", "05:00"))
	x.busy.Store(true)
	_, _, j := x.film("pass")
	_, done := x.start()
	x.waitState(s, "playback")
	if got := x.job(j.ID); got.State != StateQueued || x.encodes() != 0 {
		t.Fatalf("job %+v, %d encodes", got, x.encodes())
	}
	x.busy.Store(false)
	ended(t, done)
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	released(t, q)
}

// A job asked for by hand is not held to the optimizer's windows either.
func TestWorkerManualIgnoresTheOwnWindows(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(func(s *Settings) {
		s.When = When{Mode: WhenWindows, Windows: []schedule.Window{nightly("01:00", "05:00")}}
	})
	_, q := x.scheduler(at(12, 0))
	_, _, j := x.film("manual")
	_, done := x.start()
	ended(t, done)
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	released(t, q)
}

// An old encode that does not fit the longest window of its own is skipped,
// as one that does not fit the shared window is.
func TestWorkerOwnWindowTooShort(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(func(s *Settings) {
		s.When = When{Mode: WhenWindows, Windows: []schedule.Window{nightly("01:00", "01:10")}}
	})
	// the shared window is the night; the job's own is ten minutes, for a film that needs a quarter of an hour
	_, q := x.scheduler(at(1, 0), nightly("00:00", "23:59"))
	id, j := x.add("Long.mp4", "pass", time.Hour, 2*time.Hour, false)
	_, done := x.start()
	ended(t, done)
	if got := x.job(j.ID); got.State != StateSkipped || got.Reason != "window_too_short" || x.encodes() != 0 {
		t.Fatalf("job %+v, %d encodes; log %s", got, x.encodes(), x.log)
	}
	_ = id
	released(t, q)
}

// While the worker waits for the night with an old file, new work is done at
// once: a hand pick, and a file the auto mode finds.
func TestWorkerManualJobWhileWaitingForWindow(t *testing.T) {
	t.Parallel()
	for name, arrive := range map[string]func(x *wfx) int64{
		"a hand pick": func(x *wfx) int64 {
			_, j := x.add("picked.mp4", "manual", 720*time.Hour, 2*time.Hour, false)
			return j.FileID
		},
		"an auto file": func(x *wfx) int64 {
			id, _ := x.video("new.mp4", filmSize, 2*time.Hour)
			x.age(id, 0)
			x.w.Kick() // the end of a scan
			return id
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newWfx(t)
			s, q := x.scheduler(at(12, 0), nightly("01:00", "05:00"))
			x.settings(nil)
			_, _, old := x.film("pass")
			x.settings(func(s *Settings) { s.Auto = true }) // for the files after it
			stop, done := x.start()
			x.waitState(s, "window")
			file := arrive(x)
			waitFor(t, "the new file's job", func() bool {
				jobs, err := x.svc.Store.List(context.Background(), StateDone, []int64{file}, 0, 1)
				return err == nil && len(jobs) == 1
			})
			x.waitState(s, "window")
			if got := x.job(old.ID); got.State != StateQueued || x.encodes() != 1 {
				t.Fatalf("job %+v, %d encodes", got, x.encodes())
			}
			stop()
			ended(t, done)
			released(t, q)
		})
	}
}

// «Run Now» does not wait for the window, but the encode still stands while
// someone watches, with all the threads it had.
func TestWorkerRunNowIgnoresWindowButPausesWhileWatched(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(12, 0), nightly("01:00", "05:00"))
	x.encode(gib, 3*time.Second, false)
	_, _, j := x.film("pass")
	_, done := x.start()
	x.waitState(s, "window")
	x.busy.Store(true)
	s.RunNow(heavy.Optimize)
	x.waitState(s, "playback")
	time.Sleep(200 * time.Millisecond)
	if x.encodes() != 0 {
		t.Fatal("started while someone watches")
	}
	x.busy.Store(false)
	x.encoding(1, 1)
	x.busy.Store(true)
	x.stands()
	if st := s.State(heavy.Optimize); st.State != "playback" || !st.Urgent {
		t.Errorf("state %+v", st)
	}
	if got := x.job(j.ID); got.State != StateRunning {
		t.Fatalf("job %+v", got)
	}
	x.busy.Store(false)
	ended(t, done)
	if got := x.job(j.ID); got.State != StateDone || got.Kills != 0 || x.encodes() != 1 {
		t.Fatalf("job %+v, %d encodes; log %s", got, x.encodes(), x.log)
	}
	for _, r := range x.runs() {
		if strings.Contains(r, "-filter_threads") {
			t.Errorf("one thread: %s", r)
		}
	}
	if st := s.State(heavy.Optimize); st.Urgent {
		t.Errorf("«Run Now» outlived the pass: %+v", st)
	}
	released(t, q)
}

// «Back to Schedule» outside the window stops the encode; that is not the
// window's end killing it.
func TestWorkerReturnedToScheduleWaits(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(12, 0), nightly("01:00", "05:00"))
	x.hang()
	_, _, j := x.film("pass")
	s.Pass(heavy.Optimize) // «Run Now» is pressed while a pass is under way
	s.RunNow(heavy.Optimize)
	stop, done := x.start()
	x.encoding(1, 2)
	s.Return(heavy.Optimize)
	x.waitState(s, "window")
	if got := x.requeued(j.ID); got.Kills != 0 || got.EncodeMs != 0 {
		t.Errorf("counted against the file: %+v", got)
	}
	stop()
	ended(t, done)
	released(t, q)
}

// Playback that starts during the encode holds it stopped; it goes on
// afterwards where it was, never started again.
func TestWorkerPausesWhenBusy(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(12, 0))
	x.encode(gib, 3*time.Second, false)
	_, src, j := x.film("manual")
	_, done := x.start()
	x.encoding(1, 1)
	x.busy.Store(true)
	x.stands()
	x.waitState(s, "playback")
	if got := x.job(j.ID); got.State != StateRunning || !exists(got.SrcPath) || exists(origName(src, j.ID)) {
		t.Fatalf("while busy: %+v", got)
	}
	x.busy.Store(false)
	ended(t, done)
	if got := x.job(j.ID); got.State != StateDone || x.encodes() != 1 {
		t.Fatalf("after: %+v, %d encodes", got, x.encodes())
	}
	released(t, q)
}

// New work of another task takes the slot from an old encode, which stands
// until that work is done.
func TestWorkerHeldForNewWork(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(2, 0), nightly("01:00", "05:00"))
	x.encode(gib, 3*time.Second, false)
	_, _, j := x.film("pass")
	_, done := x.start()
	x.encoding(1, 1)
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	other, err := s.Acquire(ctx, heavy.Job{Task: heavy.Loudness, Added: x.clock()})
	if err != nil {
		t.Fatal(err)
	}
	x.stands()
	x.waitState(s, "queued")
	if got := x.job(j.ID); got.State != StateRunning {
		t.Fatalf("job %+v", got)
	}
	other.Release()
	// the slot stays a moment with the task that released it
	x.setNow(at(2, 1))
	ended(t, done)
	if got := x.job(j.ID); got.State != StateDone || x.encodes() != 1 {
		t.Fatalf("after: %+v, %d encodes", got, x.encodes())
	}
	released(t, q)
}

// The window's end stops an encode that stands for playback too. It did not
// run as long as it needs, so neither a kill nor a speed is held against the
// file.
func TestWorkerWindowEndsWhilePaused(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(3, 0), nightly("01:00", "04:00"))
	x.crawl()
	_, _, j := x.film("pass")
	stop, done := x.start()
	x.encoding(1, 2)
	x.busy.Store(true)
	x.stands()
	x.setNow(at(4, 0).Add(time.Second))
	x.stopped(j.ID)
	if got := x.requeued(j.ID); got.Kills != 0 || got.EncodeMs != 0 {
		t.Errorf("counted against the file: kills %d, encode %d ms", got.Kills, got.EncodeMs)
	}
	x.waitState(s, "window")
	stop()
	ended(t, done)
	released(t, q)
}

// New work of another task holds an old encode for the rest of window after
// window: however often the end kills it, the file stays queued and is done
// in a night it has to itself.
func TestWorkerHeldWholeWindowsStaysQueued(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(1, 0), nightly("01:00", "04:00"))
	x.crawl()
	_, _, j := x.film("pass")
	_, done := x.start()
	for night := range maxWindowKills {
		x.encoding(night+1, 2)
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		other, err := s.Acquire(ctx, heavy.Job{Task: heavy.Loudness, Added: x.clock()})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		x.stands()
		x.setNow(at(4, 0).AddDate(0, 0, night).Add(time.Second))
		x.stopped(j.ID)
		if got := x.requeued(j.ID); got.Kills != 0 || got.EncodeMs != 0 {
			t.Fatalf("night %d: kills %d, encode %d ms", night+1, got.Kills, got.EncodeMs)
		}
		x.waitState(s, "window")
		other.Release()
		if night == maxWindowKills-1 {
			x.encode(gib, 0, false)
		}
		if err := os.Remove(x.fakePath("step")); err != nil {
			t.Fatal(err)
		}
		x.setNow(at(1, 0).AddDate(0, 0, night+1))
	}
	ended(t, done)
	if got := x.job(j.ID); got.State != StateDone || x.encodes() != maxWindowKills+1 {
		t.Fatalf("job %+v, %d encodes; log %s", got, x.encodes(), x.log)
	}
	released(t, q)
}

// A cancel while the job waits for its turn ends the wait; a cancel the
// worker has not seen yet is found by the claim, and the turn goes back.
func TestWorkerCancelWhileWaiting(t *testing.T) {
	t.Parallel()
	t.Run("kicked", func(t *testing.T) {
		x := newWfx(t)
		x.settings(nil)
		s, q := x.scheduler(at(12, 0), nightly("01:00", "05:00"))
		fileID, src, j := x.film("pass")
		_, done := x.start()
		x.waitState(s, "window")
		if err := x.svc.Cancel(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		ended(t, done)
		if got := x.job(j.ID); got.State != StateCancelled || x.encodes() != 0 {
			t.Fatalf("job %+v, %d encodes", got, x.encodes())
		}
		if n, _ := q.turns(); n != 0 {
			t.Errorf("%d turns", n)
		}
		if st := s.State(heavy.Optimize); st.State != "" {
			t.Errorf("state %+v", st)
		}
		x.untouched(fileID, src, j.ID)
	})
	t.Run("found by the claim", func(t *testing.T) {
		x := newWfx(t)
		x.settings(nil)
		gate := &heavytest.Gate{Grant: make(chan struct{})}
		q := x.queue(gate)
		x.setNow(time.Now())
		_, first := x.add("first.mp4", "manual", time.Hour, 2*time.Hour, false)
		_, second := x.add("second.mp4", "auto", 720*time.Hour, 2*time.Hour, false)
		x.svc.Kick = nil
		select { // the kicks of the queueing
		case <-x.w.kick:
		default:
		}
		_, done := x.start()
		waitFor(t, "the first bid", func() bool { return len(gate.Seen()) == 1 })
		if err := x.svc.Cancel(context.Background(), first.ID); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			select {
			case gate.Grant <- struct{}{}:
			case <-time.After(patience):
				t.Fatal("no job waits for a turn")
			}
		}
		ended(t, done)
		if a, b := x.job(first.ID), x.job(second.ID); a.State != StateCancelled || b.State != StateDone || x.encodes() != 1 {
			t.Fatalf("jobs %+v %+v, %d encodes", a, b, x.encodes())
		}
		released(t, q)
	})
}

// The server stops while ffmpeg is held stopped: the pass ends, the job goes
// back to the queue and leaves nothing behind.
func TestWorkerStopWhilePausedRequeues(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(12, 0))
	x.hang()
	_, _, j := x.film("manual")
	stop, done := x.start()
	x.encoding(1, 1)
	x.busy.Store(true)
	x.stands()
	stop()
	ended(t, done)
	x.requeued(j.ID)
	released(t, q)
	if st := s.State(heavy.Optimize); st.State != "" {
		t.Errorf("state %+v", st)
	}
}

// A job the queue sets aside is not a failure: the encode goes, nothing is
// recorded, and the same pass does it again.
func TestWorkerSetAsideRequeues(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(12, 0))
	x.hang()
	_, _, j := x.film("manual")
	_, done := x.start()
	x.encoding(1, 1)
	x.busy.Store(true) // the next turn waits, so the job can be looked at
	x.stands()
	q.setAside()
	x.waitJob(j.ID, StateQueued)
	x.waitState(s, "playback")
	x.requeued(j.ID)
	x.encode(gib, 0, false)
	x.busy.Store(false)
	ended(t, done)
	if got := x.job(j.ID); got.State != StateDone || x.encodes() != 2 {
		t.Fatalf("job %+v, %d encodes; log %s", got, x.encodes(), x.log)
	}
	released(t, q)
}

// The checks of the result decode the file: they stand still when the turn
// says so.
func TestWorkerDecodeChecksStandStill(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	var held, hold atomic.Bool
	hold.Store(true)
	q := x.queue(&heavytest.Gate{HoldFunc: held.Load})
	x.fakeFile("decode-sleep", "500")
	command := x.w.Command
	x.w.Command = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if i := slices.Index(args, "null"); i > 0 && args[i-1] == "-f" && hold.Load() {
			held.Store(true)
		}
		return command(ctx, name, args...)
	}
	_, _, j := x.film("manual")
	_, done := x.start()
	waitFor(t, "the first check", held.Load)
	time.Sleep(2500 * time.Millisecond) // the three checks take 1.5 s when they run
	if got := x.job(j.ID); got.State != StateRunning {
		t.Fatalf("checked while held: %+v", got)
	}
	hold.Store(false)
	held.Store(false)
	ended(t, done)
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	released(t, q)
}

// The space is looked at again once the turn comes: the wait may have lasted
// all night.
func TestWorkerSpaceLookedAtAfterWaiting(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	var free atomic.Uint64
	free.Store(1 << 50)
	x.w.FreeSpace = func(string) (uint64, uint64, error) { return free.Load(), uint64(100 * gib), nil }
	s, q := x.scheduler(at(12, 0), nightly("01:00", "05:00"))
	_, _, j := x.film("pass")
	_, done := x.start()
	x.waitState(s, "window")
	free.Store(uint64(filmSize))
	x.setNow(at(1, 0).AddDate(0, 0, 1))
	ended(t, done)
	if got := x.job(j.ID); got.State != StateQueued || x.encodes() != 0 {
		t.Fatalf("job %+v, %d encodes", got, x.encodes())
	}
	if p := x.w.Progress.Snapshot(); p.State != bgtask.StateFull || p.Running {
		t.Errorf("progress %+v", p)
	}
	released(t, q)
}

// An encode slower than the estimate is measured when the window's end kills
// it: it waits for a window with that much left, and one that fits none, or
// that was killed maxWindowKills times, is skipped instead of taking every
// night's window.
func TestWorkerSlowEncodeNotRetriedForever(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T, durUs int64, kills int) (*wfx, *heavy.Scheduler, int64, Job) {
		x := newWfx(t)
		x.settings(nil)
		s, _ := x.scheduler(at(1, 0), nightly("01:00", "04:00"))
		// the 8 s film is estimated at 1 s; the fake takes 60 steps of 0.1 s
		x.probe.DurationMs = 8000
		b, _ := json.Marshal(map[string]any{"size": gib, "sleepMs": 6000, "durUs": durUs})
		x.fakeFile("encode.json", string(b))
		fileID, _, j := x.film("pass")
		x.chosen(j.ID)
		if kills > 0 {
			x.exec(`UPDATE optimize_jobs SET kills=? WHERE id=?`, kills, j.ID)
		}
		return x, s, fileID, j
	}
	// kill starts the pass and closes the window during the encode
	kill := func(x *wfx) (stop context.CancelFunc, done <-chan struct{}) {
		stop, done = x.start()
		x.encoding(1, 12) // 1.2 s of running: more than the second it needs
		x.setNow(at(4, 0).Add(time.Second))
		return stop, done
	}
	t.Run("measured, waits for a window it fits", func(t *testing.T) {
		// 8 s of film in about 6 s or more of encoding
		x, s, _, j := setup(t, 8_000_000, 0)
		stop, done := kill(x)
		x.waitState(s, "window")
		got := x.requeued(j.ID)
		if got.Kills != 1 || got.EncodeMs <= 3000 {
			t.Fatalf("job %+v", got)
		}
		// 2 s left: more than the estimate, less than the measured time
		x.encode(gib, 0, false)
		x.setNow(at(4, 0).AddDate(0, 0, 1).Add(-2 * time.Second))
		time.Sleep(300 * time.Millisecond)
		if n := x.encodes(); n != 1 {
			t.Errorf("%d encodes: the measured time should keep it out of what is left", n)
		}
		x.setNow(at(1, 0).AddDate(0, 0, 2))
		ended(t, done)
		if got := x.job(j.ID); got.State != StateDone {
			t.Errorf("job %+v", got)
		}
		stop()
	})
	t.Run("longer than any window", func(t *testing.T) {
		// a few microseconds of film in seconds: hours of encoding
		x, _, fileID, j := setup(t, 60, 0)
		_, done := kill(x)
		ended(t, done)
		got := x.job(j.ID)
		if got.State != StateSkipped || got.Reason != "window_too_short" || got.EncodeMs <= (3*time.Hour).Milliseconds() {
			t.Fatalf("job %+v", got)
		}
		if r := x.skipReason(fileID); r != "window_too_short" {
			t.Errorf("skip %q", r)
		}
	})
	t.Run("killed too often", func(t *testing.T) {
		// no progress at all, so nothing is measured; the third kill ends it
		x, _, fileID, j := setup(t, 0, maxWindowKills-1)
		b, _ := json.Marshal(map[string]any{"size": gib, "sleepMs": 6000, "moves": []string{"out_time_us"}})
		x.fakeFile("encode.json", string(b))
		_, done := kill(x)
		ended(t, done)
		got := x.job(j.ID)
		if got.State != StateSkipped || got.Reason != "window_too_short" || got.Kills != maxWindowKills {
			t.Fatalf("job %+v", got)
		}
		if r := x.skipReason(fileID); r != "window_too_short" {
			t.Errorf("skip %q", r)
		}
	})
}

// nightKill starts a pass over one old film of 8 s (estimated at 1 s) whose
// encode goes on frame by frame while its media time says still, and closes the
// window during it. kills are counted against the job already.
func nightKill(t *testing.T, rate float64, still string, kills int) (*wfx, *watched, *heavy.Scheduler, Job, context.CancelFunc, <-chan struct{}) {
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(1, 0), nightly("01:00", "04:00"))
	x.probe.DurationMs = 8000
	x.probe.Video.FrameRate = rate
	b, _ := json.Marshal(map[string]any{"size": gib, "sleepMs": 6000, "moves": []string{"frame", "total_size"}, "stillTime": still})
	x.fakeFile("encode.json", string(b))
	_, _, j := x.film("pass")
	x.chosen(j.ID)
	if kills > 0 {
		x.exec(`UPDATE optimize_jobs SET kills=? WHERE id=?`, kills, j.ID)
	}
	stop, done := x.start()
	x.encoding(1, 12) // 1.2 s of running: more than the second it needs
	x.setNow(at(4, 0).Add(time.Second))
	return x, q, s, j, stop, done
}

// stillTimes: a media time that stands still from the start, and none at all.
var stillTimes = map[string]string{"the time stands still": "60", "no time": "N/A"}

// A killed encode whose media time says nothing is measured by its frames: 60
// µs of film in a second would be hours of encoding, and the file given up.
func TestWorkerWindowKillMeasuredByFrames(t *testing.T) {
	t.Parallel()
	for name, still := range stillTimes {
		t.Run(name, func(t *testing.T) {
			x, q, s, j, stop, done := nightKill(t, 25, still, 0)
			x.waitState(s, "window")
			got := x.requeued(j.ID)
			// 8 s of film at 25 frames a second, a frame every tenth of a second
			// or slower: 20 s or more
			if got.Kills != 1 || got.EncodeMs < 15_000 || got.EncodeMs > time.Hour.Milliseconds() {
				t.Fatalf("kills %d, encode %d ms; log %s", got.Kills, got.EncodeMs, x.log)
			}
			stop()
			ended(t, done)
			released(t, q)
		})
	}
}

// Where nothing says how far it came, nothing is learned and no kill counted:
// the file is not given up on a guess.
func TestWorkerWindowKillOfUnknownProgress(t *testing.T) {
	t.Parallel()
	for name, still := range stillTimes {
		t.Run(name, func(t *testing.T) {
			x, q, s, j, stop, done := nightKill(t, 0, still, maxWindowKills-1)
			x.waitState(s, "window")
			got := x.requeued(j.ID)
			if got.Kills != maxWindowKills-1 || got.EncodeMs != 0 {
				t.Fatalf("kills %d, encode %d ms; log %s", got.Kills, got.EncodeMs, x.log)
			}
			stop()
			ended(t, done)
			released(t, q)
		})
	}
}

// An encode the window's end killed while another job ran beside it (the
// fast pace) ran at a shared machine's speed: nothing is learned of the file
// and no kill counted, so it is not given up for a speed that is not its own.
func TestWorkerWindowKillOfASharedRun(t *testing.T) {
	t.Parallel()
	x, q, s, j, stop, done := nightKillShared(t)
	x.waitState(s, "window")
	got := x.requeued(j.ID)
	if got.Kills != maxWindowKills-1 || got.EncodeMs != 0 {
		t.Fatalf("kills %d, encode %d ms; log %s", got.Kills, got.EncodeMs, x.log)
	}
	stop()
	ended(t, done)
	released(t, q)
}

// nightKillShared is nightKill (frames say how far it came) with another run
// registered beside the job's before the window closes.
func nightKillShared(t *testing.T) (*wfx, *watched, *heavy.Scheduler, Job, context.CancelFunc, <-chan struct{}) {
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(1, 0), nightly("01:00", "04:00"))
	x.probe.DurationMs = 8000
	x.probe.Video.FrameRate = 25
	b, _ := json.Marshal(map[string]any{"size": gib, "sleepMs": 6000, "moves": []string{"frame", "total_size"}, "stillTime": "60"})
	x.fakeFile("encode.json", string(b))
	_, _, j := x.film("pass")
	x.chosen(j.ID)
	x.exec(`UPDATE optimize_jobs SET kills=? WHERE id=?`, maxWindowKills-1, j.ID)
	stop, done := x.start()
	x.encoding(1, 12)
	x.w.startRun(-1, nil, 1)
	t.Cleanup(func() { x.w.endRun(-1) })
	x.setNow(at(4, 0).Add(time.Second))
	return x, q, s, j, stop, done
}

// The probe of the source before the encode is bounded like those of the
// check: it runs in the job's turn. One that answers only once the limit has
// passed has failed too: its look at the HDR metadata may be what hung.
func TestWorkerHungProbeOfTheSourceFails(t *testing.T) {
	t.Parallel()
	for name, answers := range map[string]bool{"it fails": false, "it answers late": true} {
		t.Run(name, func(t *testing.T) {
			x := newWfx(t)
			x.settings(nil)
			x.w.stall = 500 * time.Millisecond
			_, q := x.scheduler(at(12, 0))
			x.w.Probe = func(ctx context.Context, path string) (media.ProbeResult, error) {
				<-ctx.Done()
				if answers {
					return x.probe, nil
				}
				return media.ProbeResult{}, ctx.Err()
			}
			id, src, j := x.film("manual")
			_, done := x.start()
			ended(t, done)
			got := x.job(j.ID)
			if got.State != StateFailed || got.Reason != reasonProbe || !strings.Contains(got.Error, "time limit") || x.encodes() != 0 {
				t.Fatalf("job %+v, %d encodes; log %s", got, x.encodes(), x.log)
			}
			x.untouched(id, src, j.ID)
			released(t, q)
		})
	}
}

// The window of «Когда» closing while an encode runs puts the job back, as the
// shared window's end does: the job's own window is the one it keeps to.
func TestWorkerOwnWindowClosesMidEncode(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(func(s *Settings) {
		s.When = When{Mode: WhenWindows, Windows: []schedule.Window{nightly("01:00", "04:00")}}
	})
	// the shared window stays open all day: only the job's own one can end the encode
	s, q := x.scheduler(at(3, 0), nightly("00:00", "23:59"))
	x.probe.DurationMs = 8000
	x.hang()
	_, _, j := x.film("pass")
	x.chosen(j.ID)
	stop, done := x.start()
	x.encoding(1, 12)
	x.setNow(at(4, 0).Add(time.Second))
	x.waitState(s, "window")
	got := x.requeued(j.ID)
	if got.Kills != 1 || x.encodes() != 1 {
		t.Errorf("kills %d, %d encodes", got.Kills, x.encodes())
	}
	stop()
	ended(t, done)
	released(t, q)
}

// The queue as the API lists it is the order the worker takes the jobs in:
// the same ranking, not a copy of it. A hand pick queued after a library pass
// is next to run, so it is first on the list.
func TestWorkerOrderIsTheOrderItTakes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x := newWfx(t)
	x.settings(nil)
	_, q := x.scheduler(at(3, 0), nightly("00:00", "23:59"))
	var pass []int64
	for i := range 3 {
		_, j := x.add(fmt.Sprintf("pass%d.mp4", i), "pass", time.Hour, 2*time.Hour, false)
		pass = append(pass, j.ID)
	}
	_, hand := x.add("hand.mp4", "manual", time.Hour, 2*time.Hour, false)
	list, err := x.w.Order(ctx)
	if err != nil || len(list) != 4 {
		t.Fatalf("order: %+v %v", list, err)
	}
	if list[0].ID != hand.ID {
		t.Errorf("the hand pick is %d on the list: %v", slices.Index(jobIDs(list), hand.ID), jobIDs(list))
	}
	next, _, ok, err := x.w.next(ctx, q, map[int64]bool{})
	if err != nil || !ok || next.ID != list[0].ID {
		t.Errorf("the worker takes %d (%v %v), the list starts with %d", next.ID, ok, err, list[0].ID)
	}
	// the service lists it so, the running one first
	x.svc.Order = x.w.Order
	run, _ := x.svc.Store.Get(ctx, pass[2])
	run.State = StateRunning
	if err := x.svc.Store.Set(ctx, run); err != nil {
		t.Fatal(err)
	}
	active, err := x.svc.Active(ctx, 0, 0)
	if err != nil || len(active) != 4 || active[0].ID != pass[2] || active[1].ID != hand.ID {
		t.Fatalf("active: %v %v", jobIDs(active), err)
	}
	if page, _ := x.svc.Active(ctx, 1, 2); !slices.Equal(jobIDs(page), jobIDs(active[1:3])) {
		t.Errorf("a page: %v", jobIDs(page))
	}
}

func jobIDs(jobs []Job) []int64 {
	out := make([]int64, len(jobs))
	for i, j := range jobs {
		out[i] = j.ID
	}
	return out
}
