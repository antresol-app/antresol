package segments

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/heavy/heavytest"
	"github.com/antresol-app/antresol/internal/library"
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

// start runs one full pass in the background; the test's end stops it.
func (fx *fixture) start(t *testing.T) <-chan error {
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

// grantAll lets every job start until the pass ends.
func grantAll(t *testing.T, g *heavytest.Gate, done <-chan error) {
	t.Helper()
	deadline := time.After(patience)
	for {
		select {
		case g.Grant <- struct{}{}:
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		case <-deadline:
			t.Fatal("the pass did not end")
		}
	}
}

func grant(t *testing.T, g *heavytest.Gate) {
	t.Helper()
	select {
	case g.Grant <- struct{}{}:
	case <-time.After(patience):
		t.Fatal("no job waits for a turn")
	}
}

// calls are the reads so far: chapters, fingerprints, black runs.
func (fx *fixture) calls() (ch, fp, bl int) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.chCalls, fx.fpCalls, fx.blCalls
}

func (fx *fixture) readList() []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	var out []string
	for _, p := range fx.reads {
		out = append(out, filepath.Base(p))
	}
	return out
}

func (fx *fixture) asked(m map[string]int, key string) int {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return m[key]
}

func (fx *fixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := fx.w.Store.DB.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func (fx *fixture) count(t *testing.T, query string, args ...any) (n int) {
	t.Helper()
	if err := fx.w.Store.DB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (fx *fixture) file(t *testing.T, path string) library.File {
	t.Helper()
	f, err := fx.repo.FileByPath(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// age says when the file at path came into the library.
func (fx *fixture) age(t *testing.T, path string, at time.Time) {
	t.Helper()
	fx.exec(t, `UPDATE files SET added_at=? WHERE path=?`, at.UTC().Format(time.RFC3339), path)
}

func jan(day int) time.Time { return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC) }

// old makes the whole library old.
func (fx *fixture) old(t *testing.T) {
	t.Helper()
	fx.exec(t, `UPDATE files SET added_at=?`, jan(1).Format(time.RFC3339))
}

// episode adds an episode, new to the library.
func (fx *fixture) episode(t *testing.T, show string, tmdbID, number int) string {
	t.Helper()
	ctx := context.Background()
	p := filepath.Join(filepath.Dir(fx.eps[0]), fmt.Sprintf("%s.S01E%02d.mkv", show, number))
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.repo.UpsertEpisode(ctx, library.EpisodeInput{SeriesTitle: show, SeriesTmdbID: int64(tmdbID), Season: 1, Episode: number,
		File: library.FileInput{Path: p, Size: 100, Mtime: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := fx.repo.SetProbe(ctx, fx.file(t, p).ID, probeJSON, 1_300_000); err != nil {
		t.Fatal(err)
	}
	return p
}

// analysed says whether the analysis of the file at path is done.
func (fx *fixture) analysed(t *testing.T, path string) bool {
	t.Helper()
	return fx.count(t, `SELECT COUNT(*) FROM segment_status s JOIN files f ON f.id=s.file_id WHERE f.path=? AND s.analysis_v=?`,
		path, AnalysisVersion) == 1
}

func (fx *fixture) noFailures(t *testing.T) {
	t.Helper()
	if n := fx.count(t, `SELECT COUNT(*) FROM segment_status WHERE analysis_fails>0 OR analysis_retry>0`); n != 0 {
		t.Fatalf("%d files noted as failed", n)
	}
}

// closedNow is a window that is shut for at least the next hour.
func closedNow() schedule.Schedule {
	h := time.Now().Hour()
	return schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{0, 1, 2, 3, 4, 5, 6},
		From: fmt.Sprintf("%02d:00", (h+2)%24), To: fmt.Sprintf("%02d:00", (h+3)%24)}}}
}

// nightly is a queue whose window is shut.
func nightly() *heavy.Scheduler {
	s := &heavy.Scheduler{Poll: time.Millisecond, Settle: time.Millisecond}
	s.SetWindow(closedNow())
	return s
}

// counted counts the passes marked on a gate.
type counted struct {
	*heavytest.Gate
	passes, done atomic.Int32
}

func (c *counted) Pass(task string) func() {
	if task != heavy.Segments {
		panic(task)
	}
	c.passes.Add(1)
	return func() { c.done.Add(1) }
}

func TestWorkerAsksTheQueue(t *testing.T) {
	fx := newFixture(t)
	fx.age(t, fx.movie, jan(1))
	for i, p := range fx.eps {
		fx.age(t, p, jan(2+i))
	}
	now := time.Now().UTC().Truncate(time.Second)
	fx.w.Now = func() time.Time { return now }
	gate := &counted{Gate: &heavytest.Gate{Grant: make(chan struct{})}}
	fx.w.Queue = gate
	fx.play(t, fx.movie, true) // a play of a file never looked at: asked for
	done := fx.start(t)
	waitFor(t, "the first job", func() bool { return len(gate.Seen()) > 0 })
	if ch, fp, bl := fx.calls(); ch != 4 || fp != 0 || bl != 0 {
		t.Fatalf("before the grant: chapters %d, fingerprints %d, black %d", ch, fp, bl)
	}
	grantAll(t, gate.Gate, done)

	jobs := gate.Seen()
	reads := fx.readList()
	if len(jobs) != len(reads) || len(jobs) < 10 {
		t.Fatalf("%d jobs for %d reads %v: one turn for each", len(jobs), len(reads), reads)
	}
	item := map[string]int64{}
	for _, p := range append(slices.Clone(fx.eps), fx.movie) {
		item[filepath.Base(p)] = fx.file(t, p).ItemID
	}
	for i, j := range jobs {
		if j.Task != heavy.Segments || j.Item != item[reads[i]] {
			t.Fatalf("job %d: %s item %d, read %s", i, j.Task, j.Item, reads[i])
		}
		if j.Bulk || j.Yields || j.Need != 0 || j.Urgent != nil || j.Changed == nil {
			t.Fatalf("job %d: %+v", i, j)
		}
		// the film that was asked for goes first; the season's reads all rank
		// as its newest file due
		added, asked := jan(1), now
		if reads[i] != "Film.mkv" {
			added, asked = jan(4), time.Time{}
		}
		if (i == 0) != (reads[i] == "Film.mkv") || !j.Added.Equal(added) || !j.Asked.Equal(asked) {
			t.Fatalf("job %d (%s): added %v asked %v", i, reads[i], j.Added, j.Asked)
		}
	}
	if gate.passes.Load() != 1 || gate.done.Load() != 1 {
		t.Fatalf("passes %d, done %d", gate.passes.Load(), gate.done.Load())
	}
	if err := fx.w.pass(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if gate.passes.Load() != 1 {
		t.Fatal("a light pass marked a pass")
	}
}

// The window is shut: chapters and lookups are done for the whole library, the
// analysis waits.
func TestWorkerCheapStepsWhileAnalysisWaits(t *testing.T) {
	fx := newFixture(t)
	fx.old(t)
	sched := nightly()
	fx.w.Queue = sched
	var mu sync.Mutex
	heard := map[int64]bool{}
	fx.w.Changed = func(ids []int64) {
		mu.Lock()
		defer mu.Unlock()
		for _, id := range ids {
			heard[id] = true
		}
	}
	first := fx.file(t, fx.eps[0]).ID
	fx.start(t)
	waitFor(t, "the analysis to wait for the window", func() bool { return sched.State(heavy.Segments).State == "window" })
	if ch, fp, bl := fx.calls(); ch != 4 || fp != 0 || bl != 0 {
		t.Fatalf("chapters %d, fingerprints %d, black %d", ch, fp, bl)
	}
	for _, k := range []string{"1418/1", "1418/2", "1418/3", "603/"} {
		if fx.asked(fx.tidb, k) != 1 {
			t.Fatalf("not looked up: %s", k)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !heard[first] {
		t.Fatalf("the chapters' segments not told of: %v", heard)
	}
	if p := fx.w.Progress.Snapshot(); !p.Running || p.Done != 0 || p.Total != 4 {
		t.Fatalf("progress %+v", p)
	}
}

// Progress counts each file once: after the cheap steps when nothing is left,
// else after its analysis.
func TestWorkerProgressCountsEachUnitOnce(t *testing.T) {
	fx := newFixture(t)
	fx.old(t)
	no := false
	fx.w.Chromaprint = &no // the episodes are not analysed
	sched := nightly()
	fx.w.Queue = sched
	done := fx.start(t)
	waitFor(t, "the film to wait for the window", func() bool { return sched.State(heavy.Segments).State == "window" })
	if p := fx.w.Progress.Snapshot(); p.Done != 3 || p.Total != 4 {
		t.Fatalf("progress %+v", p)
	}
	sched.SetWindow(schedule.Schedule{Mode: "now"})
	ended(t, done)
	if p := fx.w.Progress.Snapshot(); p.Running || p.Done != 4 || p.Total != 4 {
		t.Fatalf("progress %+v", p)
	}
}

// New episodes that arrive while the worker waits for the window with old files
// are analysed now.
func TestWorkerNewEpisodesWhileWaiting(t *testing.T) {
	fx := newFixture(t)
	fx.old(t)
	sched := nightly()
	fx.w.Queue = sched
	fx.start(t)
	waiting := func() bool { return sched.State(heavy.Segments).State == "window" }
	waitFor(t, "the old files to wait for the window", waiting)
	a, b := fx.episode(t, "Other", 99, 1), fx.episode(t, "Other", 99, 2)
	fx.w.Kick() // the scan
	waitFor(t, "the new episodes", func() bool { return fx.analysed(t, a) && fx.analysed(t, b) && waiting() })
	for _, r := range fx.readList() {
		if !strings.HasPrefix(r, "Other.") {
			t.Fatalf("read %s outside the window", r)
		}
	}
	fx.noFailures(t)
	if p := fx.w.Progress.Snapshot(); !p.Running || p.Done != 2 || p.Total != 6 {
		t.Fatalf("progress %+v", p)
	}
}

// A new episode of an old season takes the reads of its season with it: none
// of them waits for the night.
func TestWorkerNewEpisodeOfAnOldSeason(t *testing.T) {
	fx := newFixture(t)
	if err := fx.w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	fx.old(t)
	fx.w.Queue = nightly()
	_, before, _ := fx.calls()
	p := fx.episode(t, "Show", 1418, 4)
	ended(t, fx.start(t))
	if _, fp, _ := fx.calls(); fp != before+8 || !fx.analysed(t, p) {
		t.Fatalf("fingerprints %d after %d, analysed %v", fp, before, fx.analysed(t, p))
	}
}

// While the old library runs (the window open), new episodes go next.
func TestWorkerNewEpisodesBetweenUnits(t *testing.T) {
	fx := newFixture(t)
	fx.age(t, fx.movie, jan(1))
	for _, p := range fx.eps {
		fx.age(t, p, jan(2))
	}
	fingerprint := fx.w.Fingerprint
	var once sync.Once
	fx.w.Fingerprint = func(ctx context.Context, path string, idx int, from, dur float64) ([]uint32, error) {
		once.Do(func() {
			fx.episode(t, "Other", 99, 1)
			fx.episode(t, "Other", 99, 2)
			fx.w.Kick()
		})
		return fingerprint(ctx, path, idx, from, dur)
	}
	if err := fx.w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, r := range fx.readList() {
		show, _, _ := strings.Cut(r, ".")
		if len(order) == 0 || order[len(order)-1] != show {
			order = append(order, show)
		}
	}
	if !slices.Equal(order, []string{"Show", "Other", "Film"}) {
		t.Fatalf("read %v", order)
	}
}

func TestWorkerCacheHitsTakeNoTurn(t *testing.T) {
	fx := newFixture(t)
	fx.w.CacheDir = t.TempDir()
	gate := &heavytest.Gate{}
	fx.w.Queue = gate
	if err := fx.w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	n := len(gate.Seen())
	if n == 0 || n != len(fx.readList()) {
		t.Fatalf("%d jobs for %d reads", n, len(fx.readList()))
	}
	fx.exec(t, `UPDATE segment_status SET analysis_v=0`)
	if err := fx.w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := len(gate.Seen()); got != n || len(fx.readList()) != n {
		t.Fatalf("cached reads: %d jobs, %d reads after %d", got, len(fx.readList()), n)
	}
}

// The work changes while a read waits for its turn: the pass starts again, and
// the read that did not happen is no failure and no empty answer.
func TestWorkerAgainDuringBlackRead(t *testing.T) {
	fx := newFixture(t)
	fx.exec(t, `UPDATE files SET missing_since='2026-01-01T00:00:00Z' WHERE path=?`, fx.movie)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue = gate
	done := fx.start(t)
	grant(t, gate) // E01's head
	grant(t, gate) // E01's tail
	waitFor(t, "the black read to wait", func() bool { return len(gate.Seen()) == 3 })
	fx.w.Kick()
	waitFor(t, "the pass to start again", func() bool { return len(gate.Seen()) > 3 })
	for _, p := range fx.eps {
		if fx.analysed(t, p) {
			t.Fatalf("%s marked analysed", p)
		}
	}
	grantAll(t, gate, done)
	if _, fp, bl := fx.calls(); fp != 8 || bl != 3 {
		t.Fatalf("fingerprints %d, black runs %d", fp, bl)
	}
	for _, p := range fx.eps {
		if !fx.analysed(t, p) {
			t.Fatalf("%s not analysed", p)
		}
	}
	fx.noFailures(t)
}

// recapSeason gives every episode its intro and credits by chapters, a shared
// sting, and the second one clips of the first: its recap needs one read of the
// picture.
func recapSeason(t *testing.T, fx *fixture) {
	t.Helper()
	fx.w.Online = nil
	fx.w.CacheDir = t.TempDir()
	fx.exec(t, `UPDATE files SET missing_since='2026-01-01T00:00:00Z' WHERE path=?`, fx.movie)
	fx.w.Chapters = func(context.Context, string) ([]media.Chapter, error) {
		return []media.Chapter{{Title: "Opening", StartMs: 30_000}, {Title: "Part 1", StartMs: 70_000}, {Title: "End Credits", StartMs: 1_240_000}}, nil
	}
	heads := map[string][]uint32{}
	fingerprint := fx.w.Fingerprint
	for _, p := range fx.eps {
		h, err := fingerprint(context.Background(), p, 2, 0, HeadSec(1300))
		if err != nil {
			t.Fatal(err)
		}
		heads[p] = h
	}
	sting := slices.Clone(heads[fx.eps[0]][items(200):items(203)])
	for _, p := range fx.eps {
		copy(heads[p][items(1):], sting)
	}
	copy(heads[fx.eps[1]][items(10):], heads[fx.eps[0]][items(150):items(162)])
	fx.fpCalls, fx.reads, fx.fpTracks = 0, nil, map[int]int{}
	fx.w.Fingerprint = func(ctx context.Context, path string, idx int, from, dur float64) ([]uint32, error) {
		if _, err := fingerprint(ctx, path, idx, from, dur); err != nil {
			return nil, err
		}
		return heads[path], nil
	}
	fx.w.Black = func(_ context.Context, path string, _, _, _ float64, _ bool) ([]media.BlackRun, error) {
		fx.mu.Lock()
		defer fx.mu.Unlock()
		fx.blCalls++
		fx.reads = append(fx.reads, path)
		return []media.BlackRun{{Start: 27, End: 30}}, nil
	}
}

func TestWorkerAgainDuringRecapRead(t *testing.T) {
	fx := newFixture(t)
	recapSeason(t, fx)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue = gate
	done := fx.start(t)
	for range 3 { // the heads
		grant(t, gate)
	}
	waitFor(t, "the recap read to wait", func() bool { return len(gate.Seen()) == 4 })
	fx.w.Kick()
	waitFor(t, "the pass to start again", func() bool { return len(gate.Seen()) > 4 })
	if fx.analysed(t, fx.eps[1]) {
		t.Fatal("marked analysed without its recap read")
	}
	grantAll(t, gate, done)
	if _, fp, bl := fx.calls(); fp != 3 || bl != 1 {
		t.Fatalf("fingerprints %d, black runs %d", fp, bl)
	}
	if got := fx.play(t, fx.eps[1], false); !slices.ContainsFunc(got, func(p Play) bool { return p.Kind == Recap }) {
		t.Fatalf("no recap: %+v", got)
	}
	fx.noFailures(t)
}

// A read set aside is bid again: nothing is noted against the file.
func TestWorkerSetAsideReadIsNotAFailure(t *testing.T) {
	for _, kind := range []string{"fingerprint", "black", "recap"} {
		t.Run(kind, func(t *testing.T) {
			fx := newFixture(t)
			if kind == "recap" {
				recapSeason(t, fx)
			}
			gate := &aside{}
			fx.w.Queue = gate
			asides := 0
			set := func(ctx context.Context) error {
				if asides++; asides > 1 {
					return nil
				}
				gate.setAside()
				return ctx.Err()
			}
			fingerprint, black := fx.w.Fingerprint, fx.w.Black
			if kind == "fingerprint" {
				fx.w.Fingerprint = func(ctx context.Context, path string, idx int, from, dur float64) ([]uint32, error) {
					if err := set(ctx); err != nil {
						return nil, err
					}
					return fingerprint(ctx, path, idx, from, dur)
				}
			} else {
				fx.w.Black = func(ctx context.Context, path string, from, dur, minSec float64, key bool) ([]media.BlackRun, error) {
					if err := set(ctx); err != nil {
						return nil, errors.Join(errors.New("killed"), err)
					}
					return black(ctx, path, from, dur, minSec, key)
				}
			}
			if err := fx.w.Pass(context.Background()); err != nil {
				t.Fatal(err)
			}
			if jobs, reads := len(gate.Seen()), len(fx.readList()); jobs != reads+1 {
				t.Fatalf("%d jobs, %d reads: the one set aside bids again", jobs, reads)
			}
			for _, p := range fx.eps {
				if !fx.analysed(t, p) {
					t.Fatalf("%s not analysed", p)
				}
			}
			fx.noFailures(t)
		})
	}
}

// A file that goes while its read waits for a turn is left for later: the
// pass starts again without it.
func TestWorkerFileGoneWhileWaiting(t *testing.T) {
	fx := newFixture(t)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	fx.w.Queue = gate
	done := fx.start(t)
	waitFor(t, "the first job", func() bool { return len(gate.Seen()) == 1 })
	for _, p := range append(slices.Clone(fx.eps), fx.movie) {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	grant(t, gate)
	ended(t, done)
	if _, fp, bl := fx.calls(); fp != 0 || bl != 0 {
		t.Fatalf("read %d fingerprints, %d black runs of files that went", fp, bl)
	}
	fx.noFailures(t)
	for _, p := range fx.eps {
		if fx.analysed(t, p) {
			t.Fatalf("%s marked analysed", p)
		}
	}
}

// A play's lookup does not wait for the analysis: it is served while a read
// waits for its turn, and while a turn is held.
func TestWorkerLightPassWhileAnalysisWaits(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%v", held), func(t *testing.T) {
			fx := newFixture(t)
			gate := &heavytest.Gate{}
			if held {
				gate.HoldFunc = func() bool { return true }
			} else {
				gate.Grant = make(chan struct{})
			}
			fx.w.Queue = gate
			fx.start(t)
			waitFor(t, "the first job", func() bool { return len(gate.Seen()) == 1 })
			p := fx.episode(t, "Show", 1418, 4) // no scan kicks
			fx.play(t, p, false)
			waitFor(t, "the play's lookup", func() bool { return fx.asked(fx.tidb, "1418/4") == 1 })
			if _, fp, bl := fx.calls(); fp != 0 || bl != 0 {
				t.Fatalf("read while waiting: %d fingerprints, %d black", fp, bl)
			}
			if n := len(gate.Seen()); n != 1 {
				t.Fatalf("%d jobs: the light pass starts nothing again", n)
			}
		})
	}
}

// An episode that was played ranks as asked for while it is recent.
func TestWorkerAskedLapses(t *testing.T) {
	fx := newFixture(t)
	fx.old(t)
	now := time.Now().UTC().Truncate(time.Second)
	var offset atomic.Int64
	fx.w.Now = func() time.Time { return now.Add(time.Duration(offset.Load())) }
	fx.play(t, fx.movie, true)
	offset.Store(int64(72 * time.Hour))
	gate := &heavytest.Gate{}
	fx.w.Queue = gate
	if err := fx.w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, j := range gate.Seen() {
		if !j.Asked.IsZero() {
			t.Fatalf("a request three days old: %v", j.Asked)
		}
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

// The real ffmpeg runs in a viewer's turn too, there with one thread.
func TestFFmpegInAViewersTurn(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	clip := filepath.Join(t.TempDir(), "clip.mkv")
	if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=black:size=160x90:rate=5",
		"-t", "20", "-c:v", "libx264", "-preset", "ultrafast", "-g", "5", clip).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot make a test clip: %v %s", err, out)
	}
	sched := &heavy.Scheduler{Poll: time.Millisecond}
	sched.Pass(heavy.Segments) // «Run Now» is pressed while a pass is under way
	sched.RunNow(heavy.Segments)
	w := &Worker{FFmpeg: ff, Queue: sched}
	w.init()
	bl, err := w.cachedBlack(context.Background(), file{Path: clip, bid: heavy.Job{Task: heavy.Segments}}, 0, 20)
	if err != nil || len(bl) != 1 {
		t.Fatalf("black runs %v %v", bl, err)
	}
}
