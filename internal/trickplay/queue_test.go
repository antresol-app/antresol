package trickplay

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/heavy/heavytest"
	"github.com/antresol-app/antresol/internal/media"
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

// waitJob waits until the latest job that asked for a turn is the item's.
func waitJob(t *testing.T, g *heavytest.Gate, item int64) (j heavy.Job) {
	t.Helper()
	waitFor(t, fmt.Sprintf("the job of item %d", item), func() bool {
		seen := g.Seen()
		if len(seen) == 0 || seen[len(seen)-1].Item != item {
			return false
		}
		j = seen[len(seen)-1]
		return true
	})
	return j
}

func grant(t *testing.T, g *heavytest.Gate) {
	t.Helper()
	select {
	case g.Grant <- struct{}{}:
	case <-time.After(patience):
		t.Fatal("no job waits for a turn")
	}
}

// made says whether title has previews.
func (fx *wfix) made(title string) bool {
	_, ok := fx.w.store().Index(fx.paths[title], 100, 1)
	return ok
}

// left lists the half-made previews and failure notes (but the one of the film
// without a picture).
func (fx *wfix) left(t *testing.T) []string {
	t.Helper()
	tmp, err := filepath.Glob(filepath.Join(fx.dir, "*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	fail, err := filepath.Glob(filepath.Join(fx.dir, "*.fail"))
	if err != nil {
		t.Fatal(err)
	}
	blind := fx.w.failPath(Key(fx.paths["NoPicture"], 100, 1))
	return slices.DeleteFunc(append(tmp, fail...), func(p string) bool { return p == blind })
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

func TestWorkerAsksTheQueue(t *testing.T) {
	fx := newWorkerFixture(t)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue = gate
	now := time.Now().UTC().Truncate(time.Second)
	fx.w.Now = func() time.Time { return now }
	fx.watch(t, "Watching", now.Add(-time.Hour))
	var indexed atomic.Int32 // the index read touches the disk too
	fx.w.KeyIndex = func(string) error { indexed.Add(1); return nil }
	fx.w.Want(fx.ids["Old"]) // a play here
	done := fx.start(t)
	day := func(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, time.UTC) }
	for i, want := range []struct {
		title        string
		added, asked time.Time
	}{
		{"Old", day(1), now},
		{"Watching", day(3), now.Add(-time.Hour)},
		{"Newest", day(4), time.Time{}},
	} {
		j := waitJob(t, gate, fx.item(t, want.title))
		if n := len(fx.order()); n != i || int(indexed.Load()) != i {
			t.Fatalf("%s: read before the grant: %v, %d indexes", want.title, fx.order(), indexed.Load())
		}
		if j.Task != heavy.Trickplay || !j.Added.Equal(want.added) || !j.Asked.Equal(want.asked) {
			t.Fatalf("%s: job %s added %v asked %v", want.title, j.Task, j.Added, j.Asked)
		}
		if j.Bulk || j.Yields || j.Need != 0 || j.Changed == nil || j.Urgent == nil {
			t.Fatalf("%s: job %+v", want.title, j)
		}
		grant(t, gate)
	}
	ended(t, done)
}

// A file's own age counts before its title's.
func TestWorkerJobAgeIsTheFiles(t *testing.T) {
	fx := newWorkerFixture(t)
	at := time.Date(2026, 3, 9, 0, 0, 0, 0, time.UTC)
	fx.exec(t, `UPDATE files SET added_at=? WHERE id=?`, at.Format(time.RFC3339), fx.ids["Old"])
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue = gate
	fx.exec(t, `DELETE FROM progress`)
	fx.start(t)
	if j := waitJob(t, gate, fx.item(t, "Old")); !j.Added.Equal(at) {
		t.Fatalf("added %v, want the file's %v", j.Added, at)
	}
}

// A film that starts while its worker holds a paused old file gets its
// previews at once; the old file is set aside, no failure noted and nothing
// half-made left, and made once it is quiet again.
func TestWorkerPlayingFileSetsAsideBacklog(t *testing.T) {
	for _, held := range []string{"an old film", "a part someone asked for"} {
		t.Run(held, func(t *testing.T) {
			fx := newWorkerFixture(t)
			fx.exec(t, `DELETE FROM progress`)
			first := "Newest"
			if held != "an old film" {
				// asked for and never played: it must stay asked for
				fx.addPart(t, "Newest", "Newest.part2")
				fx.w.Want(fx.ids["Newest.part2"])
				first = "Newest.part2"
			}
			var busy atomic.Bool
			players := &heavy.Players{}
			sched := quickScheduler()
			sched.Busy, sched.Players = busy.Load, players
			fx.w.Queue = sched
			playing := fx.item(t, "Old")
			frame := fx.w.Frame
			var once sync.Once
			fx.w.Frame = func(ctx context.Context, path string, at float64, w, h int) ([]byte, error) {
				if path == fx.paths[first] {
					once.Do(func() { busy.Store(true); players.Touch(playing) })
				}
				return frame(ctx, path, at, w, h)
			}
			done := fx.start(t)
			waitFor(t, "the old file to wait again", func() bool {
				return fx.made("Old") && sched.State(heavy.Trickplay).State == "playback"
			})
			if got, want := fx.order(), []string{first, "Old"}; !eq(got, want) {
				t.Fatalf("read %v, want %v", got, want)
			}
			if got := fx.left(t); len(got) != 0 {
				t.Fatalf("left %v", got)
			}
			if fx.made(first) {
				t.Fatalf("%s finished beside playback", first)
			}
			busy.Store(false)
			ended(t, done)
			if got := fx.order(); len(got) < 3 || got[2] != first || !fx.made(first) {
				t.Fatalf("after playback read %v", got)
			}
			if got := fx.left(t); len(got) != 0 {
				t.Fatalf("left %v", got)
			}
		})
	}
}

// Only work the pass would really bid next sets a held file aside: else it
// would be redone for nothing, over and over.
func TestWorkerUrgentOnlyDueFiles(t *testing.T) {
	fx := newWorkerFixture(t)
	ctx := context.Background()
	fx.addPart(t, "Newest", "Newest.part2")
	gate := &heavytest.Gate{}
	fx.w.init()
	if err := os.MkdirAll(fx.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fx.w.scanUsage()
	tried := map[int64]bool{}
	ask := func(current string, playing ...string) bool {
		gate.Items = nil
		for _, title := range playing {
			gate.Items = append(gate.Items, fx.item(t, title))
		}
		return fx.w.urgent(gate, fx.ids[current], tried)(ctx)
	}
	check := func(what string, got, want bool) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: urgent %v", what, got)
		}
	}
	check("nothing plays", ask("Old"), false)
	check("a playing file is due", ask("Old", "Watching"), true)
	check("it is the job itself", ask("Watching", "Watching"), false)
	check("too short for previews", ask("Old", "Short"), false)
	check("no picture", ask("Old", "NoPicture"), false)
	check("parts nobody asked for", ask("Old", "Newest"), false)
	fx.w.Want(fx.ids["Newest.part2"])
	check("a part asked for", ask("Old", "Newest"), true)
	check("which keeps the other requests", ask("Old", "Watching"), true)
	if len(fx.w.want) != 1 {
		t.Fatalf("wants %v", fx.w.want)
	}
	tried[fx.ids["Watching"]] = true
	check("tried this pass", ask("Old", "Watching"), false)
	delete(tried, fx.ids["Watching"])
	key := Key(fx.paths["Watching"], 100, 1)
	fx.w.failed(key, false)
	check("failed and waiting", ask("Old", "Watching"), false)
	os.Remove(fx.w.failPath(key))
	fx.w.usage[key] = used{bytes: 1}
	check("made", ask("Old", "Watching"), false)
	delete(fx.w.usage, key)
	os.Remove(fx.paths["Watching"])
	check("not on disk", ask("Old", "Watching"), false)
}

// A file that arrives while the worker waits for the window with an old one is
// made now.
func TestWorkerNewFileWhileWaitingForWindow(t *testing.T) {
	fx := newWorkerFixture(t)
	fx.exec(t, `DELETE FROM progress`)
	sched := quickScheduler()
	sched.SetWindow(closedNow())
	fx.w.Queue = sched
	fx.start(t)
	waiting := func() bool { return sched.State(heavy.Trickplay).State == "window" }
	waitFor(t, "the old files to wait for the window", waiting)
	if len(fx.order()) != 0 {
		t.Fatalf("outside the window read %v", fx.order())
	}
	fx.add(t, "Arrived", 600_000, `{"Container":"matroska","DurationMs":600000,"Video":{"Codec":"h264","Width":1920,"Height":800}}`)
	fx.w.Kick() // the scan
	waitFor(t, "the new file", func() bool { return fx.made("Arrived") && waiting() })
	if got := fx.order(); !eq(got, []string{"Arrived"}) {
		t.Fatalf("read %v", got)
	}
}

// «Run Now» goes ahead of the window, not past the budget.
func TestWorkerBudgetStillAppliesUnderRunNow(t *testing.T) {
	fx := newWorkerFixture(t)
	fx.w.Settings = func(context.Context) (bool, int64) { return true, 1 }
	sched := quickScheduler()
	sched.SetWindow(closedNow())
	sched.Pass(heavy.Trickplay) // «Run Now» is pressed while a pass is under way
	sched.RunNow(heavy.Trickplay)
	fx.w.Queue = sched
	ended(t, fx.start(t))
	if got := fx.order(); !eq(got, []string{"Watching"}) {
		t.Fatalf("over budget, read %v", got)
	}
	if sched.State(heavy.Trickplay).Urgent {
		t.Fatal("«Run Now» outlived the pass")
	}
}

// «Run Now» waiting in line behind another task's does not keep the previews of
// what starts playing waiting.
func TestRunNowInLineStillMakesWhatPlaysAtOnce(t *testing.T) {
	fx := newWorkerFixture(t)
	sched := quickScheduler()
	sched.Players = &heavy.Players{OnChange: fx.w.Kick} // as the server wires it
	endFirst := sched.Pass(heavy.Loudness)
	sched.RunNow(heavy.Loudness)
	first, err := sched.Acquire(context.Background(), heavy.Job{Task: heavy.Loudness})
	if err != nil {
		t.Fatal(err)
	}
	sched.Pass(heavy.Trickplay)
	sched.RunNow(heavy.Trickplay)
	fx.w.Queue = sched
	done := fx.start(t)
	queued := func() bool { return sched.State(heavy.Trickplay).State == "queued" }
	waitFor(t, "the previews to wait in line", queued)
	sched.Players.Touch(fx.item(t, "Old"))
	waitFor(t, "the playing title's previews", func() bool { return fx.made("Old") && queued() })
	if got := fx.order(); !eq(got, []string{"Old"}) {
		t.Fatalf("beside the first «Run Now», read %v", got)
	}
	first.Release()
	endFirst()
	ended(t, done)
	if got := fx.order(); !eq(got, []string{"Old", "Watching", "Newest"}) {
		t.Fatalf("read %v", got)
	}
}

// A file «Run Now» is making is set aside for the previews of what starts
// playing, and made again afterwards.
func TestRunNowSetsAFileAsideForWhatPlays(t *testing.T) {
	fx := newWorkerFixture(t)
	sched := quickScheduler()
	sched.Players = &heavy.Players{}
	playing, frame := fx.item(t, "Old"), fx.w.Frame
	var once sync.Once
	fx.w.Frame = func(ctx context.Context, path string, at float64, w, h int) ([]byte, error) {
		if path == fx.paths["Watching"] {
			once.Do(func() { sched.Players.Touch(playing) })
		}
		time.Sleep(2 * time.Millisecond) // longer than UrgentEvery
		return frame(ctx, path, at, w, h)
	}
	sched.Pass(heavy.Trickplay) // «Run Now» is pressed while a pass is under way
	sched.RunNow(heavy.Trickplay)
	fx.w.Queue = sched
	ended(t, fx.start(t))
	if got := fx.order(); !eq(got, []string{"Watching", "Old", "Watching", "Newest"}) {
		t.Fatalf("read %v", got)
	}
	if got := fx.left(t); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
}

// What plays makes room for itself, as what was asked for does.
func TestWorkerBudgetSparesWhatPlays(t *testing.T) {
	fx := newWorkerFixture(t)
	fx.w.Settings = func(context.Context) (bool, int64) { return true, 1 }
	if err := fx.w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	fx.reads = nil
	fx.w.Queue = &heavytest.Gate{Items: []int64{fx.item(t, "Old")}}
	if err := fx.w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := fx.order(); !eq(got, []string{"Old"}) {
		t.Fatalf("playing Old, read %v", got)
	}
}

// The wait for a turn may last all night: what changed meanwhile is looked at
// before the file is read, and is no failure of the file.
func TestWorkerLooksAgainAfterWaiting(t *testing.T) {
	for _, change := range []string{"previews turned off", "the space cut", "the file gone", "the disk away"} {
		t.Run(change, func(t *testing.T) {
			fx := newWorkerFixture(t)
			var off, away atomic.Bool
			var budget atomic.Int64
			fx.w.Settings = func(context.Context) (bool, int64) { return !off.Load(), budget.Load() }
			// previews of a file already made take the space once it is cut
			if change == "the space cut" {
				fx.exec(t, `DELETE FROM progress`)
				if err := os.MkdirAll(filepath.Join(fx.dir, Key(fx.paths["Old"], 100, 1)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fx.dir, Key(fx.paths["Old"], 100, 1), "index.json"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			fx.w.Offline = func() string {
				if away.Load() {
					return "away"
				}
				return ""
			}
			gate := &heavytest.Gate{Grant: make(chan struct{})}
			fx.w.Queue = gate
			done := fx.start(t)
			first := "Watching"
			if change == "the space cut" {
				first = "Newest"
			}
			waitJob(t, gate, fx.item(t, first))
			switch change {
			case "previews turned off":
				off.Store(true)
			case "the space cut":
				budget.Store(1)
			case "the file gone":
				if err := os.Remove(fx.paths["Watching"]); err != nil {
					t.Fatal(err)
				}
			case "the disk away":
				away.Store(true)
			}
			grant(t, gate)
			if change == "the file gone" {
				waitJob(t, gate, fx.item(t, "Newest")) // on to the next
			} else {
				ended(t, done)
			}
			if len(fx.order()) != 0 {
				t.Fatalf("read %v", fx.order())
			}
			if got := fx.left(t); len(got) != 0 {
				t.Fatalf("left %v", got)
			}
		})
	}
}

// A file set aside in the one pass over it (no index to seek by) is no failure
// either, and read again.
func TestWorkerSetAsideLinearRead(t *testing.T) {
	fx := newWorkerFixture(t)
	gate := &aside{}
	fx.w.Queue = gate
	fx.w.KeyIndex = func(path string) error {
		if path == fx.paths["Watching"] {
			return fmt.Errorf("%w: matroska without Cues", media.ErrNoKeyIndex)
		}
		return nil
	}
	reads := 0
	fx.w.Linear = func(ctx context.Context, dir, key string, dur float64, w, h int, path string) (Index, error) {
		reads++
		s, err := newSheets(dir, key, dur, w, h)
		if err != nil {
			return Index{}, err
		}
		if reads == 1 {
			gate.setAside()
			return Index{}, ctx.Err()
		}
		for i := range s.ix.Count {
			s.put(i, solid(w, h, 9))
		}
		return s.finish()
	}
	if err := fx.w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reads != 2 || !fx.made("Watching") {
		t.Fatalf("%d reads, made %v", reads, fx.made("Watching"))
	}
	if got := fx.left(t); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
}

// aside is a gate whose current turn the test sets aside, as the queue does for
// the viewer's work.
type aside struct {
	heavytest.Gate
	cancel context.CancelCauseFunc
}

func (g *aside) Acquire(ctx context.Context, j heavy.Job) (heavy.Turn, error) {
	t, err := g.Gate.Acquire(ctx, j)
	if err != nil {
		return nil, err
	}
	own, cancel := context.WithCancelCause(t.Context())
	g.cancel = cancel
	return asideTurn{t, own}, nil
}

func (g *aside) setAside() { g.cancel(heavy.ErrPreempted) }

type asideTurn struct {
	heavy.Turn
	ctx context.Context
}

func (t asideTurn) Context() context.Context { return t.ctx }

// The real ffmpeg runs in a viewer's turn too, there with one thread: a frame
// at a time, and in one pass over a file without an index.
func TestFFmpegInAViewersTurn(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	fx := newWorkerFixture(t)
	clip := filepath.Join(t.TempDir(), "clip.mkv")
	if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=192x80:rate=1",
		"-t", "600", "-c:v", "libx264", "-preset", "ultrafast", "-g", "10", clip).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot make a test clip: %v %s", err, out)
	}
	b, err := os.ReadFile(clip)
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Old", "Watching", "Newest"} {
		if err := os.WriteFile(fx.paths[title], b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sched := quickScheduler()
	sched.Pass(heavy.Trickplay) // «Run Now» is pressed while a pass is under way
	sched.RunNow(heavy.Trickplay)
	fx.w.Queue, fx.w.FFmpeg, fx.w.Frame = sched, ff, nil
	fx.w.KeyIndex = func(path string) error {
		if path == fx.paths["Newest"] {
			return fmt.Errorf("%w: matroska without Cues", media.ErrNoKeyIndex)
		}
		return nil
	}
	if err := fx.w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"Old", "Watching", "Newest"} {
		if !fx.made(title) {
			t.Fatalf("%s: no previews", title)
		}
	}
}
