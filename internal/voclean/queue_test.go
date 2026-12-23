package voclean

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/heavy/heavytest"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/progress"
	"github.com/antresol-app/antresol/internal/schedule"
)

// patience is how long a test waits for the worker before it gives up.
const patience = 20 * time.Second

const month = 30 * 24 * time.Hour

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

// called are the calls so far, without taking them.
func (fx *wfix) called() []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return slices.Clone(fx.calls)
}

func (fx *wfix) single(name string) bool {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.oneThread[name]
}

// temps are the half-written cleaned tracks.
func (fx *wfix) temps(t *testing.T) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(fx.w.DataDir, "audio", "*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (fx *wfix) path(t *testing.T, name string) string {
	t.Helper()
	var p string
	if err := fx.d.QueryRow(`SELECT path FROM files WHERE id=?`, fx.files[name]).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

// oldFile adds a film with a voice-over to clean, added age ago.
func (fx *wfix) oldFile(name string, age time.Duration) int64 {
	item := fx.itemAt("movie", 0, name, fx.now.Add(-age), 0, 0)
	fx.file(name, item, probeOf(lfEng, "eng:"))
	return item
}

func stubProbe(context.Context, string) (media.AudioStream, error) {
	return media.AudioStream{Codec: "eac3", Channels: 6, SampleRate: 48000}, nil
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

func (fx *wfix) waitState(t *testing.T, s *heavy.Scheduler, state string, calls int) {
	t.Helper()
	waitFor(t, fmt.Sprintf("state %q after %d calls", state, calls), func() bool {
		return len(fx.called()) == calls && s.State(heavy.Voclean).State == state
	})
}

// A file takes one turn, asked for before it is read: it says whose it is,
// how old, and who asked (the title is being watched, or its voice-over was
// just found; both lapse after two days).
func TestWorkerAsksTheQueue(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue, fx.w.ProbeTrack = gate, stubProbe
	old := fx.oldFile("old", month+48*time.Hour)
	lapsed := fx.oldFile("lapsed", month)
	watched := fx.oldFile("watched", month)
	fresh := fx.oldFile("fresh", time.Hour)
	found := fx.itemAt("movie", 0, "Found", fx.now.Add(-month), 0, 0)
	fx.file("found", found, probeOf("eng::2"))
	track := fx.fitTrack("found", ".ru.LostFilm.mka", "ok", 0, 1)
	fx.exec(`UPDATE external_audio_fit SET updated_at=? WHERE path=?`, fx.now.Add(-2*time.Hour).Format(time.RFC3339), track)
	fx.progress(1, watched, false, fx.now.Add(-30*time.Minute))
	fx.progress(1, lapsed, false, fx.now.Add(-72*time.Hour))
	done := fx.start(t)
	for i, want := range []struct {
		name         string
		item         int64
		added, asked time.Time
	}{
		{"watched", watched, fx.now.Add(-month), fx.now.Add(-30 * time.Minute)},
		{"fresh", fresh, fx.now.Add(-time.Hour), time.Time{}},
		{"found", found, fx.now.Add(-month), fx.now.Add(-2 * time.Hour)},
		{"lapsed", lapsed, fx.now.Add(-month), time.Time{}},
		{"old", old, fx.now.Add(-month - 48*time.Hour), time.Time{}},
	} {
		j := waitJob(t, gate, want.item)
		if c := fx.called(); len(c) != 2*i {
			t.Fatalf("%s: read before the grant: %v", want.name, c)
		}
		if j.Task != heavy.Voclean || !j.Added.Equal(want.added) || !j.Asked.Equal(want.asked) {
			t.Fatalf("%s: job %s added %v asked %v", want.name, j.Task, j.Added, j.Asked)
		}
		if j.Bulk || j.Yields || j.Need != 0 || j.Changed == nil || j.Urgent == nil {
			t.Fatalf("%s: job %+v", want.name, j)
		}
		grant(t, gate)
	}
	ended(t, done)
}

// The episode after the one a profile watches is asked for too; a file's own
// age counts before its title's.
func TestWorkerAskedForTheNextEpisode(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue = gate
	show := fx.itemAt("series", 0, "S", fx.now.Add(-month), 0, 0)
	s1 := fx.itemAt("season", show, "S1", fx.now.Add(-month), 1, 0)
	e1 := fx.itemAt("episode", s1, "E1", fx.now.Add(-month), 1, 1)
	e2 := fx.itemAt("episode", s1, "E2", fx.now.Add(-month), 1, 2)
	fx.file("e1", e1, probeOf("eng:")) // nothing of its own to clean
	fx.file("e2", e2, probeOf(lfEng, "eng:"))
	added := fx.now.Add(-month + time.Hour)
	fx.exec(`UPDATE files SET added_at=? WHERE id=?`, added.Format(time.RFC3339), fx.files["e2"])
	asked := fx.now.Add(-time.Hour)
	fx.progress(1, e1, false, asked)
	fx.start(t)
	if j := waitJob(t, gate, e2); !j.Asked.Equal(asked) || !j.Added.Equal(added) {
		t.Fatalf("added %v asked %v", j.Added, j.Asked)
	}
}

// «Обработать всю медиатеку» asks for every old file: it is new work to the
// queue, in its place by age; a later request keeps its own time.
func TestWorkerBackfillAsksForOldFiles(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue = gate
	fx.w.Backfill = func(context.Context) bool { return true }
	watched := fx.oldFile("watched", month)
	old := fx.oldFile("old", month)
	asked := fx.now.Add(-time.Hour)
	fx.progress(1, watched, false, asked)
	fx.start(t)
	if j := waitJob(t, gate, watched); !j.Asked.Equal(asked) {
		t.Fatalf("watched: asked %v", j.Asked)
	}
	grant(t, gate)
	j := waitJob(t, gate, old)
	if !j.Asked.Equal(j.Added) || j.Bulk {
		t.Fatalf("old: %+v", j)
	}
	if class, stamp := gate.Rank(j); class != heavy.Fresh || !stamp.Equal(fx.now.Add(-month)) {
		t.Fatalf("old: class %d, stamp %v", class, stamp)
	}
}

// While someone watches, only the voice-overs of the playing title and of
// the episode after it are cleaned, with one thread; then new files, then
// the old library.
func TestWorkerOrderByClass(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	show := fx.itemAt("series", 0, "S", fx.now.Add(-month), 0, 0)
	s1 := fx.itemAt("season", show, "S1", fx.now.Add(-month), 1, 0)
	e1 := fx.itemAt("episode", s1, "E1", fx.now.Add(-month), 1, 1)
	e2 := fx.itemAt("episode", s1, "E2", fx.now.Add(-month), 1, 2)
	fx.file("e1", e1, probeOf(lfEng, "eng:"))
	fx.file("e2", e2, probeOf(lfEng, "eng:"))
	fx.oldFile("old", month)
	fx.oldFile("fresh", time.Hour)
	var busy atomic.Bool
	busy.Store(true)
	players := &heavy.Players{Next: progress.New(fx.d).EpisodeAfter}
	sched := quickScheduler()
	sched.Busy, sched.Players = busy.Load, players
	fx.w.Queue = sched
	players.Touch(e1)
	waitFor(t, "the next episode", func() bool { return len(players.Items()) == 2 })
	done := fx.start(t)
	fx.waitState(t, sched, "playback", 4)
	if got, want := fx.takeCalls(), []string{"measure e1/1", "clean e1/1", "measure e2/1", "clean e2/1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("while watched %v, want %v", got, want)
	}
	if !fx.single("e1") || !fx.single("e2") {
		t.Fatalf("more than one thread beside the viewer: %v", fx.oneThread)
	}
	busy.Store(false)
	ended(t, done)
	if got, want := fx.takeCalls(), []string{"measure fresh/1", "clean fresh/1", "measure old/1", "clean old/1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("quiet %v, want %v", got, want)
	}
	if fx.single("fresh") || fx.single("old") {
		t.Fatalf("one thread with nobody watching: %v", fx.oneThread)
	}
}

// «Run Now» with nobody watching measures and cleans with every thread;
// while someone watches, with one.
func TestWorkerRunNowThreads(t *testing.T) {
	t.Parallel()
	for name, watched := range map[string]bool{"nobody watches": false, "someone watches": true} {
		t.Run(name, func(t *testing.T) {
			fx := newWFix(t)
			fx.oldFile("old", month)
			sched := quickScheduler()
			sched.Busy = func() bool { return watched }
			sched.Pass(heavy.Voclean) // «Run Now» is pressed while a pass is under way
			sched.RunNow(heavy.Voclean)
			fx.w.Queue = sched
			var got []bool // one thread, by step
			measure, clean := fx.w.Eligible, fx.w.Clean
			fx.w.Eligible = func(ctx context.Context, in Input, pairs []Pair) ([]Measure, error) {
				got = append(got, in.OneThread)
				return measure(ctx, in, pairs)
			}
			fx.w.Clean = func(ctx context.Context, in Input, jobs []Job) []error {
				got = append(got, in.OneThread)
				return clean(ctx, in, jobs)
			}
			fx.pass()
			if want := []bool{watched, watched}; !reflect.DeepEqual(got, want) {
				t.Fatalf("one thread %v, want %v", got, want)
			}
		})
	}
}

// The old library is cleaned in the window; with «Обработать всю медиатеку»
// whenever nobody watches. Never beside a viewer.
func TestWorkerBackfillTakesOldFilesOutOfTheWindow(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	sched := quickScheduler()
	sched.SetWindow(closedNow())
	var busy, on atomic.Bool
	sched.Busy = busy.Load
	fx.w.Queue = sched
	fx.w.Backfill = func(context.Context) bool { return on.Load() }
	fx.oldFile("old", month)
	done := fx.start(t)
	fx.waitState(t, sched, "window", 0)
	if st, err := fx.w.Status(context.Background()); err != nil || st.Queued != 1 {
		t.Fatalf("waiting for the window, still due: %+v %v", st, err)
	}
	busy.Store(true)
	on.Store(true)
	fx.w.Kick() // the setting was saved
	fx.waitState(t, sched, "playback", 0)
	busy.Store(false)
	ended(t, done) // although the window is shut
	if got, want := fx.takeCalls(), []string{"measure old/1", "clean old/1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
}

// A film that starts while its worker holds a paused old file gets its
// voice-over cleaned at once; the old file is set aside, no failure counted
// and nothing half-written left, and cleaned once it is quiet again.
func TestWorkerPlayingTitleSetsAsideBacklog(t *testing.T) {
	t.Parallel()
	for _, during := range []string{"measurement", "cleaning"} {
		t.Run(during, func(t *testing.T) {
			fx := newWFix(t)
			playing := fx.oldFile("playing", month+48*time.Hour)
			fx.oldFile("old", month)
			var busy atomic.Bool
			players := &heavy.Players{}
			sched := quickScheduler()
			sched.Busy, sched.Players = busy.Load, players
			fx.w.Queue = sched
			var once sync.Once
			// film starts a film while the old file is read, after half has
			// been done: the read stands still as the decoder's does, until
			// the turn ends or goes on
			film := func(ctx context.Context, in Input, half func()) {
				once.Do(func() {
					half()
					busy.Store(true)
					players.Touch(playing)
					for ctx.Err() == nil && in.Busy() {
						time.Sleep(time.Millisecond)
					}
				})
			}
			oldPath := fx.path(t, "old")
			measure, clean := fx.w.Eligible, fx.w.Clean
			fx.w.Eligible = func(ctx context.Context, in Input, pairs []Pair) ([]Measure, error) {
				if during == "measurement" && in.Path == oldPath {
					film(ctx, in, func() {})
					if err := ctx.Err(); err != nil {
						return nil, err
					}
				}
				return measure(ctx, in, pairs)
			}
			fx.w.Clean = func(ctx context.Context, in Input, jobs []Job) []error {
				if during == "cleaning" && in.Path == oldPath {
					film(ctx, in, func() {
						for _, j := range jobs {
							if err := os.WriteFile(j.Out+".tmp", []byte("half"), 0o644); err != nil {
								t.Error(err)
							}
							if err := os.WriteFile(j.Out, []byte("not recorded"), 0o644); err != nil {
								t.Error(err)
							}
						}
					})
					if err := ctx.Err(); err != nil {
						errs := make([]error, len(jobs))
						for i := range errs {
							errs[i] = err
						}
						return errs
					}
				}
				return clean(ctx, in, jobs)
			}
			done := fx.start(t)
			waitFor(t, "the old file to wait again", func() bool {
				return slices.Contains(fx.called(), "clean playing/1") && sched.State(heavy.Voclean).State == "playback"
			})
			if !fx.single("playing") {
				t.Fatal("more than one thread beside the viewer")
			}
			if st, fails, retry := fx.state("old", 1); st != "queued" || fails != 0 || retry.Valid {
				t.Fatalf("set aside, yet %q fails %d retry %v", st, fails, retry)
			}
			if m, _ := filepath.Glob(filepath.Join(fx.w.DataDir, "audio", fmt.Sprintf("%d-*", fx.files["old"]))); len(m) != 0 {
				t.Fatalf("left %v", m)
			}
			busy.Store(false)
			ended(t, done)
			if st, _, _ := fx.state("old", 1); st != "done" {
				t.Fatalf("after playback %q", st)
			}
			if got := fx.temps(t); len(got) != 0 {
				t.Fatalf("left %v", got)
			}
		})
	}
}

// A file that arrives while the worker waits for the window with an old one
// is cleaned now.
func TestWorkerNewFileWhileWaitingForWindow(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	sched := quickScheduler()
	sched.SetWindow(closedNow())
	fx.w.Queue = sched
	fx.oldFile("old", month)
	done := fx.start(t)
	fx.waitState(t, sched, "window", 0)
	fx.oldFile("new", time.Hour)
	fx.w.Kick()
	fx.waitState(t, sched, "window", 2)
	if got, want := fx.called(), []string{"measure new/1", "clean new/1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	select {
	case err := <-done:
		t.Fatalf("the pass ended: %v", err)
	default:
	}
}

// A voice-over found for a file the pass has cleaned already is cleaned in
// the same pass, while the old library waits.
func TestWorkerNewVoiceOverWhileWaitingForWindow(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	sched := quickScheduler()
	sched.SetWindow(closedNow())
	fx.w.Queue, fx.w.ProbeTrack = sched, stubProbe
	fx.oldFile("old", month)
	fx.oldFile("new", time.Hour)
	done := fx.start(t)
	fx.waitState(t, sched, "window", 2)
	track := fx.fitTrack("new", ".ru.AlexFilm.mka", "ok", 0, 1)
	fx.w.Kick()
	fx.waitState(t, sched, "window", 4)
	idx := ExternalIndex(track)
	if got, want := fx.called()[2:], []string{fmt.Sprintf("measure new/%d", idx), fmt.Sprintf("clean new/%d", idx)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	select {
	case err := <-done:
		t.Fatalf("the pass ended: %v", err)
	default:
	}
}

// The wait may have lasted all night: a file gone meanwhile or a disk that
// filled up is no failure.
func TestWorkerLooksAgainAfterWaiting(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"the file went", "the disk filled up"} {
		t.Run(what, func(t *testing.T) {
			fx := newWFix(t)
			gate := &heavytest.Gate{Grant: make(chan struct{})}
			fx.w.Queue = gate
			item := fx.oldFile("m", month)
			var full atomic.Bool
			fx.w.Disk = func() bool { return !full.Load() }
			done := fx.start(t)
			waitJob(t, gate, item)
			if what == "the file went" {
				if err := os.Remove(fx.path(t, "m")); err != nil {
					t.Fatal(err)
				}
			} else {
				full.Store(true)
			}
			grant(t, gate)
			ended(t, done)
			if c := fx.called(); len(c) != 0 {
				t.Fatalf("read: %v", c)
			}
			if st, _, _ := fx.state("m", 1); st != "" {
				t.Fatalf("state %q", st)
			}
		})
	}
}

// A job that failed is not set aside again and again: only work the pass
// would really bid next does it.
func TestWorkerUrgentOnlyDueFiles(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	items := map[string]int64{"current": fx.oldFile("current", month)}
	// the favourite studio's track comes first for the pass, second in the file
	fx.w.Studios = func(context.Context) ([]string, error) { return []string{"AlexFilm"}, nil }
	items["playing"] = fx.itemAt("movie", 0, "Playing", fx.now.Add(-month), 0, 0)
	fx.file("playing", items["playing"], probeOf(lfEng, "eng:", "rus:AlexFilm"))
	items["english"] = fx.itemAt("movie", 0, "English", fx.now.Add(-month), 0, 0)
	fx.file("english", items["english"], probeOf("eng:"))
	items["external"] = fx.itemAt("movie", 0, "External", fx.now.Add(-month), 0, 0)
	fx.file("external", items["external"], probeOf("eng::2"))
	var probes atomic.Int32
	var broken atomic.Bool
	fx.w.ProbeTrack = func(ctx context.Context, p string) (media.AudioStream, error) {
		probes.Add(1)
		if broken.Load() {
			return media.AudioStream{}, fmt.Errorf("no audio stream")
		}
		return stubProbe(ctx, p)
	}
	fx.w.init()
	if err := os.MkdirAll(fx.w.dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	gate := &heavytest.Gate{}
	tried := map[string]bool{}
	ask := func(playing ...string) bool {
		gate.Items = nil
		for _, name := range playing {
			gate.Items = append(gate.Items, items[name])
		}
		return fx.w.urgent(gate, fx.files["current"], tried)(ctx)
	}
	check := func(what string, got, want bool) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: urgent %v", what, got)
		}
	}
	check("nothing plays", ask(), false)
	check("a playing file is due", ask("playing"), true)
	check("it is the job itself", ask("current"), false)
	check("nothing to clean", ask("english"), false)
	check("no fit yet", ask("external"), false)
	fx.fitTrack("external", ".ru.LostFilm.mka", "ok", 0, 1)
	check("a fitted voice-over", ask("external"), true)
	if probes.Load() != 0 {
		t.Fatal("Urgent probed a file")
	}
	broken.Store(true)
	if _, err := fx.w.queue(ctx, gate); err != nil {
		t.Fatal(err)
	}
	check("a voice-over the pass could not probe", ask("external"), false)
	broken.Store(false)
	list, err := fx.w.queue(ctx, gate)
	if err != nil {
		t.Fatal(err)
	}
	check("and can again", ask("external"), true)
	for _, j := range list {
		if j.itemID == items["playing"] {
			tried[j.key()] = true
		}
	}
	check("tried this pass", ask("playing"), false)
	clear(tried)
	fx.w.Disk = func() bool { return false }
	check("disk full", ask("playing"), false)
	fx.w.Disk = nil
	queues := fx.w.queues
	check("due again", ask("playing"), true)
	if fx.w.queues != queues {
		t.Fatal("Urgent read the queue as a pass does")
	}
	p := fx.path(t, "playing")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	check("not on disk", ask("playing"), false)
	if err := os.WriteFile(p, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	fx.cleanErr["playing/1"] = fmt.Errorf("boom")
	fx.pass()
	check("failed and waiting", ask("playing"), false)
	check("done", ask("external"), false)
}

// A read held for a viewer stops with the server.
func TestHeldReadStopsWithTheContext(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	orig := original51(5*sr, 25)
	path := muxTracks(t, ff, voiceOver51(orig, 0), orig)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var asked atomic.Int32
	out := filepath.Join(t.TempDir(), "o.mka")
	got := make(chan error, 1)
	clean := func() {
		asked.Store(0)
		got <- Clean(ctx, ff, Input{Path: path, DurationMs: 5000, Busy: func() bool { asked.Add(1); return true }},
			[]Job{{Pair: pair(6, 6), Out: out}})[0]
	}
	go clean()
	waitFor(t, "the held read", func() bool {
		select {
		case err := <-got: // on a loaded machine this short read may end before it is held: again
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(out); err != nil {
				t.Fatal(err)
			}
			go clean()
		default:
		}
		return asked.Load() > 1
	})
	cancel()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(patience):
		t.Fatal("the held read did not stop")
	}
	if m, _ := filepath.Glob(filepath.Dir(out) + "/*"); len(m) != 0 {
		t.Fatalf("left: %v", m)
	}
}

// The real ffmpeg takes the one-thread arguments of a viewer's turn, for the
// reads and the encoder.
func TestFFmpegInAViewersTurn(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("no ffprobe")
	}
	orig := original51(testSeconds*sr, 1)
	path := muxTracks(t, ff, voiceOver51(orig, 0), orig)
	fx := newWFix(t)
	item := fx.itemAt("movie", 0, "M", fx.now.Add(-month), 0, 0)
	probe, err := json.Marshal(media.ProbeResult{Container: "matroska", DurationMs: testSeconds * 1000,
		Video: &media.VideoStream{Codec: "h264"}, Audio: []media.AudioStream{stream(0, 6, "rus"), stream(1, 6, "eng")}})
	if err != nil {
		t.Fatal(err)
	}
	id := fx.file("m", item, string(probe))
	fx.exec(`UPDATE files SET path=?, duration_ms=? WHERE id=?`, path, testSeconds*1000, id)
	sched := &heavy.Scheduler{Poll: time.Millisecond}
	sched.Pass(heavy.Voclean) // «Run Now» is pressed while a pass is under way
	sched.RunNow(heavy.Voclean)
	fx.w.Queue, fx.w.FFmpeg, fx.w.FFprobe = sched, ff, ffprobe
	fx.w.Eligible, fx.w.Clean, fx.w.StartOf = nil, nil, nil
	fx.pass()
	if st, _, _ := fx.state("m", 0); st != "done" {
		var m string
		_ = fx.d.QueryRow(`SELECT measure_json FROM cleaned_audio WHERE file_id=?`, id).Scan(&m)
		t.Fatalf("state %q: %s", st, m)
	}
}
