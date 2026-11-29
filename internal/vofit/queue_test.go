package vofit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/heavy/heavytest"
	"github.com/antresol-app/antresol/internal/schedule"
)

// patience is how long a test waits for the worker before it gives up.
const patience = 20 * time.Second

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(patience); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("gave up waiting for %s", what)
		}
	}
}

func (fx *wfix) exec(q string, args ...any) {
	fx.t.Helper()
	if _, err := fx.d.Exec(q, args...); err != nil {
		fx.t.Fatalf("%s: %v", q, err)
	}
}

// start runs one pass in the background; the test's end stops it.
func (fx *wfix) start(t *testing.T) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	gone := make(chan struct{})
	go func() { done <- fx.w.Pass(ctx); close(gone) }()
	t.Cleanup(func() { cancel(); <-gone })
	return done
}

func ended(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(patience):
		t.Fatal("the pass did not end")
	}
}

func running(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("the pass ended: %v", err)
	default:
	}
}

// fitted are the tracks measured so far.
func (fx *wfix) fitted() []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return slices.Clone(fx.fits)
}

func (fx *wfix) single(name string) bool {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.oneThread[name]
}

func (fx *wfix) item(id int64) (item int64) {
	fx.t.Helper()
	if err := fx.d.QueryRow(`SELECT item_id FROM files WHERE id=?`, id).Scan(&item); err != nil {
		fx.t.Fatal(err)
	}
	return item
}

// oldVideo is a video added a month ago.
func (fx *wfix) oldVideo(name string) (int64, string) {
	id, p := fx.video(name)
	fx.exec(`UPDATE files SET added_at=? WHERE id=?`, time.Now().Add(-30*24*time.Hour).UTC().Format(time.RFC3339), id)
	return id, p
}

// retry puts a track whose fit failed and is due again beside the video.
func (fx *wfix) retry(id int64, video, tag string) string {
	fx.t.Helper()
	p := fx.queue(id, video, tag, "en")
	fx.exec(`UPDATE external_audio_fit SET state=?, fails=1, retry_at='2026-01-01T00:00:00Z' WHERE path=?`, StateFailed, p)
	return p
}

func (fx *wfix) row(path string) (state string, fails int) {
	fx.t.Helper()
	if err := fx.d.QueryRow(`SELECT state, fails FROM external_audio_fit WHERE path=?`, path).Scan(&state, &fails); err != nil {
		fx.t.Fatal(err)
	}
	return state, fails
}

// closedNow is a window that is shut for at least the next hour.
func closedNow() schedule.Schedule {
	h := time.Now().Hour()
	return schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{0, 1, 2, 3, 4, 5, 6},
		From: fmt.Sprintf("%02d:00", (h+2)%24), To: fmt.Sprintf("%02d:00", (h+3)%24)}}}
}

func quickScheduler() *heavy.Scheduler {
	return &heavy.Scheduler{Poll: time.Millisecond, Settle: time.Millisecond, UrgentEvery: time.Millisecond}
}

// A track takes one turn, asked for before it is read: a pending or stale
// one is asked for since its row's time, a retry by nobody. A track not
// placed yet takes none.
func TestWorkerAsksTheQueue(t *testing.T) {
	fx := newWFix(t)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue = gate
	now := time.Now().UTC().Truncate(time.Second)
	month := now.Add(-30 * 24 * time.Hour)
	var items []int64
	var paths []string
	for _, name := range []string{"Pending", "Retry", "Stale"} {
		id, v := fx.video(name)
		fx.exec(`UPDATE files SET added_at=? WHERE id=?`, month.Format(time.RFC3339), id)
		items = append(items, fx.item(id))
		switch name {
		case "Retry":
			paths = append(paths, fx.retry(id, v, ".ru.A.ac3"))
		default:
			paths = append(paths, fx.queue(id, v, ".ru.A.ac3", "en"))
		}
	}
	fx.exec(`UPDATE external_audio_fit SET updated_at=? WHERE path=?`, now.Add(-time.Hour).Format(time.RFC3339), paths[0])
	// fitted two hours ago, the video replaced since
	fx.exec(`UPDATE external_audio_fit SET state=?, updated_at=? WHERE path=?`, StateOK, now.Add(-2*time.Hour).Format(time.RFC3339), paths[2])
	id, v := fx.video("Unplaced")
	if err := Queue(context.Background(), fx.d, strings.TrimSuffix(v, ".mkv")+".ru.A.ac3", id, "en"); err != nil {
		t.Fatal(err)
	}
	done := fx.start(t)
	for i, want := range []struct {
		item  int64
		asked time.Time
	}{
		{items[0], now.Add(-time.Hour)},
		{items[2], now.Add(-2 * time.Hour)},
		{items[1], time.Time{}},
	} {
		var j heavy.Job
		waitFor(t, fmt.Sprintf("job %d", i), func() bool {
			seen := gate.Seen()
			if len(seen) != i+1 {
				return false
			}
			j = seen[i]
			return true
		})
		if n := len(fx.fitted()); n != i {
			t.Fatalf("job %d: read before the grant: %v", i, fx.fitted())
		}
		if j.Task != heavy.Vofit || j.Item != want.item || !j.Added.Equal(month) || !j.Asked.Equal(want.asked) {
			t.Fatalf("job %d: %+v", i, j)
		}
		if j.Bulk || j.Yields || j.Need != 0 || j.Changed == nil || j.Urgent == nil {
			t.Fatalf("job %d: %+v", i, j)
		}
		if p := fx.w.Progress.Snapshot(); !p.Running || p.Done != i || p.Total != 4 {
			t.Fatalf("job %d: progress %+v", i, p)
		}
		select {
		case gate.Grant <- struct{}{}:
		case <-time.After(patience):
			t.Fatal("no job waits for a turn")
		}
	}
	ended(t, done)
	if p := fx.w.Progress.Snapshot(); p.Running || p.Done != 3 || p.Total != 4 || p.LastRun.IsZero() {
		t.Fatalf("progress %+v", p)
	}
	if n := len(gate.Seen()); n != 3 || !fx.w.again {
		t.Fatalf("%d jobs, again %v", n, fx.w.again)
	}
}

// A pending track waits while someone watches something else.
func TestWorkerPendingWaitsWhileWatched(t *testing.T) {
	fx := newWFix(t)
	var busy atomic.Bool
	var asked atomic.Int32
	busy.Store(true)
	fx.w.Busy = func() bool { asked.Add(1); return busy.Load() }
	id, v := fx.video("Film")
	p := fx.queue(id, v, ".ru.LostFilm.ac3", "en")
	done := fx.start(t)
	waitFor(t, "the worker to stand still", func() bool { return asked.Load() >= 3 })
	if got := fx.fitted(); len(got) != 0 {
		t.Fatalf("read while watched: %v", got)
	}
	busy.Store(false)
	ended(t, done)
	if f, _ := fx.fit(p); !f.Offered() {
		t.Fatalf("%+v", f)
	}
}

// The playing title's track is fitted while it plays, with one thread; the
// others wait.
func TestWorkerPlayingTitleFitsWhileWatched(t *testing.T) {
	fx := newWFix(t)
	var busy atomic.Bool
	busy.Store(true)
	players := &heavy.Players{}
	sched := quickScheduler()
	sched.Busy, sched.Players = busy.Load, players
	fx.w.Queue = sched
	other, ov := fx.video("A")
	fx.queue(other, ov, ".ru.X.ac3", "en")
	id, v := fx.video("B")
	p := fx.queue(id, v, ".ru.X.ac3", "en")
	players.Touch(fx.item(id))
	done := fx.start(t)
	waitFor(t, "the other track to wait", func() bool {
		return len(fx.fitted()) == 1 && sched.State(heavy.Vofit).State == "playback"
	})
	if f, _ := fx.fit(p); !f.Offered() || !fx.single("B.ru.X.ac3") {
		t.Fatalf("playing: %+v, one thread %v", f, fx.oneThread)
	}
	busy.Store(false)
	ended(t, done)
	if got := fx.fitted(); len(got) != 2 || fx.single("A.ru.X.ac3") {
		t.Fatalf("after playback: %v, one thread %v", got, fx.oneThread)
	}
}

// A film that starts while a paused fit is held gets its own track fitted at
// once; the set aside one is no failure and is fitted afterwards.
func TestWorkerPlayingTitleSetsAsideHeldFit(t *testing.T) {
	fx := newWFix(t)
	var busy atomic.Bool
	players := &heavy.Players{}
	sched := quickScheduler()
	sched.Busy, sched.Players = busy.Load, players
	fx.w.Queue = sched
	old, ov := fx.oldVideo("Old")
	held := fx.retry(old, ov, ".ru.X.ac3")
	id, v := fx.oldVideo("Playing")
	p := fx.retry(id, v, ".ru.X.ac3")
	// the held one goes first
	fx.exec(`UPDATE files SET added_at=? WHERE id=?`, time.Now().Add(-10*24*time.Hour).UTC().Format(time.RFC3339), old)
	var once sync.Once
	fit := fx.w.Fit
	fx.w.Fit = func(ctx context.Context, in Input) (Result, error) {
		if in.Track == held {
			once.Do(func() {
				busy.Store(true)
				players.Touch(fx.item(id))
				for ctx.Err() == nil && in.Busy() {
					time.Sleep(time.Millisecond)
				}
			})
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
		}
		return fit(ctx, in)
	}
	done := fx.start(t)
	waitFor(t, "the old track to wait again", func() bool {
		return len(fx.fitted()) == 1 && sched.State(heavy.Vofit).State == "playback"
	})
	if f, _ := fx.fit(p); !f.Offered() {
		t.Fatalf("playing: %+v", f)
	}
	if st, fails := fx.row(held); st != StateFailed || fails != 1 {
		t.Fatalf("set aside, yet %s %d", st, fails)
	}
	busy.Store(false)
	ended(t, done)
	if st, fails := fx.row(held); st != StateOK || fails != 0 {
		t.Fatalf("after playback %s %d", st, fails)
	}
}

// «Run Now» with nobody watching fits with every thread; while someone
// watches, with one.
func TestWorkerRunNowThreads(t *testing.T) {
	for name, watched := range map[string]bool{"nobody watches": false, "someone watches": true} {
		t.Run(name, func(t *testing.T) {
			fx := newWFix(t)
			id, v := fx.oldVideo("Old")
			fx.retry(id, v, ".ru.X.ac3")
			sched := quickScheduler()
			sched.Busy = func() bool { return watched }
			sched.Pass(heavy.Vofit) // «Run Now» is pressed while a pass is under way
			sched.RunNow(heavy.Vofit)
			fx.w.Queue = sched
			fx.pass()
			if len(fx.fitted()) != 1 || fx.single("Old.ru.X.ac3") != watched {
				t.Fatalf("fitted, one thread %v, want %v", fx.oneThread, watched)
			}
		})
	}
}

// An old retry waits for the window; a track found meanwhile is fitted at
// once, and the cleaned voice-overs hear of it while the pass still waits.
func TestWorkerOldRetryWaitsForWindow(t *testing.T) {
	fx := newWFix(t)
	sched := quickScheduler()
	sched.SetWindow(closedNow())
	fx.w.Queue = sched
	var kicks atomic.Int32
	fx.w.Fitted = func() { kicks.Add(1) }
	old, ov := fx.oldVideo("Old")
	waits := fx.retry(old, ov, ".ru.X.ac3")
	done := fx.start(t)
	waitFor(t, "the retry to wait", func() bool { return sched.State(heavy.Vofit).State == "window" })
	if got := fx.fitted(); len(got) != 0 {
		t.Fatalf("read outside the window: %v", got)
	}
	id, v := fx.oldVideo("New")
	p := fx.queue(id, v, ".ru.X.ac3", "en")
	fx.w.Kick()
	waitFor(t, "the new track", func() bool {
		return kicks.Load() == 1 && sched.State(heavy.Vofit).State == "window"
	})
	if f, _ := fx.fit(p); !f.Offered() {
		t.Fatalf("new: %+v", f)
	}
	if st, _ := fx.row(waits); st != StateFailed {
		t.Fatalf("the old one: %s", st)
	}
	running(t, done)
}

// A track whose link is made while the pass waits for the window is looked at
// again soon, without a kick.
func TestWorkerTrackPlacedWhileWaiting(t *testing.T) {
	defer func(d time.Duration) { soonRetry = d }(soonRetry)
	soonRetry = 10 * time.Millisecond
	fx := newWFix(t)
	sched := quickScheduler()
	sched.SetWindow(closedNow())
	fx.w.Queue = sched
	old, ov := fx.oldVideo("Old")
	fx.retry(old, ov, ".ru.X.ac3")
	id, v := fx.oldVideo("New")
	p := strings.TrimSuffix(v, ".mkv") + ".ru.X.ac3"
	if err := Queue(context.Background(), fx.d, p, id, "en"); err != nil {
		t.Fatal(err)
	}
	fx.start(t)
	waitFor(t, "the retry to wait", func() bool { return sched.State(heavy.Vofit).State == "window" })
	fx.track(v, ".ru.X.ac3")
	waitFor(t, "the placed track", func() bool { return len(fx.fitted()) == 1 })
	if got := fx.fitted(); got[0] != "New.ru.X.ac3/2" {
		t.Fatalf("%v", got)
	}
}

// A track found while old ones are fitted goes next.
func TestWorkerNewTrackBetweenTracks(t *testing.T) {
	fx := newWFix(t)
	a, av := fx.oldVideo("A")
	fx.retry(a, av, ".ru.X.ac3")
	b, bv := fx.oldVideo("B")
	fx.retry(b, bv, ".ru.X.ac3")
	var once sync.Once
	fit := fx.w.Fit
	fx.w.Fit = func(ctx context.Context, in Input) (Result, error) {
		once.Do(func() {
			id, v := fx.video("New")
			fx.queue(id, v, ".ru.X.ac3", "en")
			fx.w.Kick()
		})
		return fit(ctx, in)
	}
	fx.pass()
	if got := fx.fitted(); len(got) != 3 || got[1] != "New.ru.X.ac3/2" {
		t.Fatalf("%v", got)
	}
}

// A track that stays stale after its fit (still being written) does not keep
// the pass going round.
func TestWorkerStaleAgainWaitsForTheNextPass(t *testing.T) {
	fx := newWFix(t)
	id, v := fx.video("Film")
	p := fx.queue(id, v, ".ru.X.ac3", "en")
	fit := fx.w.Fit
	fx.w.Fit = func(ctx context.Context, in Input) (Result, error) {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return Result{}, err
		}
		defer f.Close()
		if _, err := f.WriteString("more"); err != nil {
			return Result{}, err
		}
		fx.w.Kick()
		return fit(ctx, in)
	}
	ended(t, fx.start(t))
	if n := len(fx.fitted()); n < 1 || n > 2 {
		t.Fatalf("fitted %d times", n)
	}
}

// The wait may have lasted all night: a track gone meanwhile is no failure.
func TestWorkerLooksAgainAfterWaiting(t *testing.T) {
	fx := newWFix(t)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue = gate
	id, v := fx.video("Film")
	p := fx.retry(id, v, ".ru.X.ac3")
	done := fx.start(t)
	waitFor(t, "the job", func() bool { return len(gate.Seen()) == 1 })
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	select {
	case gate.Grant <- struct{}{}:
	case <-time.After(patience):
		t.Fatal("no job waits for a turn")
	}
	ended(t, done)
	if got := fx.fitted(); len(got) != 0 {
		t.Fatalf("read: %v", got)
	}
}

// Only a track the pass would really fit next sets a held one aside.
func TestWorkerUrgentOnlyDueRows(t *testing.T) {
	fx := newWFix(t)
	ctx := context.Background()
	cur, cv := fx.video("Current")
	current := fx.queue(cur, cv, ".ru.X.ac3", "en")
	id, v := fx.video("Playing")
	gate := &heavytest.Gate{}
	tried := map[string]bool{}
	ask := func(playing ...int64) bool {
		gate.Items = nil
		for _, file := range playing {
			gate.Items = append(gate.Items, fx.item(file))
		}
		return fx.w.urgent(gate, current, tried)(ctx)
	}
	check := func(what string, got, want bool) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: urgent %v", what, got)
		}
	}
	check("nothing plays", ask(), false)
	check("it is the job itself", ask(cur), false)
	check("no track", ask(id), false)
	p := strings.TrimSuffix(v, ".mkv") + ".ru.X.ac3"
	if err := Queue(ctx, fx.d, p, id, "en"); err != nil {
		t.Fatal(err)
	}
	check("not placed yet", ask(id), false)
	fx.track(v, ".ru.X.ac3")
	check("pending", ask(id), true)
	fx.exec(`UPDATE files SET probe_json='' WHERE id=?`, id)
	check("not probed", ask(id), false)
	fx.exec(`UPDATE files SET probe_json=? WHERE id=?`, probeRuEn, id)
	list, err := fx.w.due(ctx, fx.item(id))
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	tried[list[0].key()] = true
	check("tried this pass", ask(id), false)
	clear(tried)
	fx.exec(`UPDATE external_audio_fit SET state=?, retry_at='2099-01-01T00:00:00Z' WHERE path=?`, StateFailed, p)
	check("failed and waiting", ask(id), false)
}

// The real ffmpeg takes the one-thread arguments of a viewer's turn.
func TestFFmpegInAViewersTurn(t *testing.T) {
	ff := needFFmpeg(t)
	shortWindows(t)
	video, track := fixture(t, "")
	fx := newWFix(t)
	r, err := fx.d.Exec(`INSERT INTO items(kind, title) VALUES('movie','Film')`)
	if err != nil {
		t.Fatal(err)
	}
	item, _ := r.LastInsertId()
	r, err = fx.d.Exec(`INSERT INTO files(item_id, path, size, mtime, duration_ms, probe_json) VALUES(?,?,1,1,?,?)`,
		item, video, fixtureMs, `{"audio":[{"index":0,"codec":"flac","lang":"eng"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := r.LastInsertId()
	if err := Queue(context.Background(), fx.d, track, id, "en"); err != nil {
		t.Fatal(err)
	}
	sched := &heavy.Scheduler{Poll: time.Millisecond}
	sched.Pass(heavy.Vofit) // «Run Now» is pressed while a pass is under way
	sched.RunNow(heavy.Vofit)
	fx.w.Queue, fx.w.FFmpeg, fx.w.Fit = sched, ff, nil
	fx.pass()
	if f, _ := fx.fit(track); f.State != StateOK {
		var why string
		_ = fx.d.QueryRow(`SELECT measure_json FROM external_audio_fit WHERE path=?`, track).Scan(&why)
		t.Fatalf("%+v %s", f, why)
	}
}

// A fit that failed on its own still counts.
func TestWorkerFailureInATurnCounts(t *testing.T) {
	fx := newWFix(t)
	fx.w.Queue = &heavytest.Gate{}
	id, v := fx.video("Film")
	p := fx.queue(id, v, ".ru.X.ac3", "en")
	fx.fail = errors.New("ffmpeg: broken")
	fx.pass()
	if st, fails := fx.row(p); st != StateFailed || fails != 1 {
		t.Fatalf("%s %d", st, fails)
	}
}

// Stored fits say when they were made.
func TestStoredUpdatedAt(t *testing.T) {
	fx := newWFix(t)
	id, v := fx.video("Film")
	p := fx.queue(id, v, ".ru.X.ac3", "en")
	fx.pass()
	at := time.Date(2026, 11, 2, 3, 4, 5, 0, time.UTC)
	fx.exec(`UPDATE external_audio_fit SET updated_at=? WHERE path=?`, at.Format(time.RFC3339), p)
	if f, _ := fx.fit(p); !f.UpdatedAt.Equal(at) {
		t.Fatalf("ForFile: %v", f.UpdatedAt)
	}
	all, err := Fitted(context.Background(), fx.d)
	if err != nil || len(all[id]) != 1 || !all[id][0].UpdatedAt.Equal(at) {
		t.Fatalf("Fitted: %+v %v", all, err)
	}
	if of, err := Fitted(context.Background(), fx.d, fx.item(id)+1); err != nil || len(of) != 0 {
		t.Fatalf("of another item: %+v %v", of, err)
	}
	if of, err := Fitted(context.Background(), fx.d, fx.item(id)); err != nil || len(of[id]) != 1 {
		t.Fatalf("of its item: %+v %v", of, err)
	}
}
