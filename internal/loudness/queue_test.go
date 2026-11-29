package loudness

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/heavy/heavytest"
	"github.com/antresol-app/antresol/internal/library"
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
func start(t *testing.T, w *Worker) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	gone := make(chan struct{})
	go func() { done <- w.Pass(ctx); close(gone) }()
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

// measured records the files measured, in order.
type measured struct {
	mu    sync.Mutex
	files []string
}

func (m *measured) measure(_ context.Context, path string, _ int64, _ *int64) (Result, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files = append(m.files, filepath.Base(path))
	return Result{LUFS: fp(-9), Peak: 0.4}, nil
}

func (m *measured) list() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.files)
}

// age says when the file of track i came into the library.
func (f *fix) age(t *testing.T, i int, at time.Time) {
	t.Helper()
	if _, err := f.db.Exec(`UPDATE files SET added_at=? WHERE id=(SELECT file_id FROM tracks WHERE item_id=?)`,
		at.UTC().Format(time.RFC3339), f.tracks[i]); err != nil {
		t.Fatal(err)
	}
}

// arrive adds an album of one track, new to the library, and returns the
// track (rg: its ReplayGain tags; none, it is to be measured).
func (f *fix) arrive(t *testing.T, name string, rg library.ReplayGain) int64 {
	t.Helper()
	dir := filepath.Join(f.dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name+".flac")
	if err := os.WriteFile(p, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	album, err := f.repo.UpsertAlbumTracks(context.Background(), "Ar", []library.TrackInput{{ReplayGain: rg,
		File: library.FileInput{Path: p, Size: 5, Mtime: 1}, AlbumDir: dir, Album: name, Artist: "Ar", Title: name, Disc: 1, Track: 1, Codec: "flac"}})
	if err != nil {
		t.Fatal(err)
	}
	trs, err := f.repo.AlbumTracks(context.Background(), album)
	if err != nil || len(trs) != 1 {
		t.Fatal(trs, err)
	}
	return trs[0].ID
}

// closedNow is a window that is shut for at least the next hour.
func closedNow() schedule.Schedule {
	h := time.Now().Hour()
	return schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{0, 1, 2, 3, 4, 5, 6},
		From: fmt.Sprintf("%02d:00", (h+2)%24), To: fmt.Sprintf("%02d:00", (h+3)%24)}}}
}

func lastJob(g *heavytest.Gate) heavy.Job {
	seen := g.Seen()
	if len(seen) == 0 {
		return heavy.Job{}
	}
	return seen[len(seen)-1]
}

func grant(t *testing.T, g *heavytest.Gate) {
	t.Helper()
	select {
	case g.Grant <- struct{}{}:
	case <-time.After(patience):
		t.Fatal("no job waits for a turn")
	}
}

// A track is measured only in its turn, and the queue's order decides which is
// next: the newest file first.
func TestWorkerAsksTheQueue(t *testing.T) {
	f := newFix(t)
	newer := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	older := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	f.age(t, 1, newer)
	f.age(t, 2, older)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	var m measured
	w := &Worker{DB: f.db, Queue: gate, Measure: m.measure}
	done := start(t, w)
	for i, want := range []struct {
		track int64
		added time.Time
	}{{f.tracks[1], newer}, {f.tracks[2], older}} {
		waitFor(t, "the next track's job", func() bool { return lastJob(gate).Item == want.track })
		if got := m.list(); len(got) != i {
			t.Fatalf("measured before the grant: %v", got)
		}
		j := lastJob(gate)
		if j.Task != heavy.Loudness || !j.Added.Equal(want.added) || !j.Asked.IsZero() {
			t.Fatalf("job %s added %v asked %v", j.Task, j.Added, j.Asked)
		}
		if j.Bulk || j.Yields || j.Need != 0 || j.Urgent != nil || j.Changed == nil {
			t.Fatalf("job %+v", j)
		}
		grant(t, gate)
	}
	ended(t, done)
	if got := m.list(); !slices.Equal(got, []string{"2.flac", "3.flac"}) {
		t.Fatalf("measured %v", got)
	}
	if g := f.gain(t, 0); g.AlbumGain == nil {
		t.Fatal("no album gain")
	}
}

// A track that arrives while the worker waits for the window with an old one is
// measured now, its album's gain and the progress with it.
func TestWorkerNewTrackWhileWaitingForWindow(t *testing.T) {
	f := newFix(t)
	for i := range f.tracks {
		f.age(t, i, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	}
	sched := &heavy.Scheduler{Poll: time.Millisecond, Settle: time.Millisecond}
	sched.SetWindow(closedNow())
	var m measured
	w := &Worker{DB: f.db, Queue: sched, Measure: m.measure}
	start(t, w)
	waiting := func() bool { return sched.State(heavy.Loudness).State == "window" }
	waitFor(t, "the old tracks to wait for the window", waiting)
	if got := m.list(); len(got) != 0 {
		t.Fatalf("outside the window measured %v", got)
	}
	f.arrive(t, "New", library.ReplayGain{})
	// a tagged track of the same scan: its album's gain needs no measurement
	tagged := f.arrive(t, "Tagged", library.ReplayGain{TrackGain: fp(-4), TrackPeak: fp(0.8)})
	w.Kick() // the scan
	waitFor(t, "the new track", func() bool { return len(m.list()) == 1 && waiting() })
	if got := m.list(); got[0] != "New.flac" {
		t.Fatalf("measured %v", got)
	}
	if p := w.Progress.Snapshot(); !p.Running || p.Done != 1 || p.Total != 3 {
		t.Fatalf("progress %+v", p)
	}
	if tr, err := f.repo.TrackByID(context.Background(), tagged); err != nil || tr.Gain.AlbumGain == nil {
		t.Fatalf("the tagged album's gain %+v %v", tr.Gain, err)
	}
}

// With the old library running (the window open), a new track goes next.
func TestWorkerNewTrackBetweenTracks(t *testing.T) {
	f := newFix(t)
	for i := range f.tracks {
		f.age(t, i, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	}
	var m measured
	w := &Worker{DB: f.db}
	w.Measure = func(ctx context.Context, path string, from int64, to *int64) (Result, error) {
		if len(m.list()) == 0 {
			f.arrive(t, "New", library.ReplayGain{})
			w.Kick()
		}
		return m.measure(ctx, path, from, to)
	}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := m.list(); !slices.Equal(got, []string{"3.flac", "New.flac", "2.flac"}) {
		t.Fatalf("measured %v", got)
	}
	if p := w.Progress.Snapshot(); p.Running || p.Done != 3 || p.Total != 3 {
		t.Fatalf("progress %+v", p)
	}
}

// A track set aside is no failure, and measured again in the same pass.
func TestWorkerSetAsideTrackIsNotAFailure(t *testing.T) {
	f := newFix(t)
	gate := &aside{}
	var m measured
	calls := 0
	w := &Worker{DB: f.db, Queue: gate, Measure: func(ctx context.Context, path string, from int64, to *int64) (Result, error) {
		if calls++; calls == 1 {
			gate.setAside()
			return Result{}, ctx.Err()
		}
		return m.measure(ctx, path, from, to)
	}}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || len(m.list()) != 2 {
		t.Fatalf("%d calls, measured %v", calls, m.list())
	}
	var failed int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM tracks WHERE loud_fails>0 OR loud_retry IS NOT NULL`).Scan(&failed); err != nil || failed != 0 {
		t.Fatalf("%d noted as failed (%v)", failed, err)
	}
	if p := w.Progress.Snapshot(); p.Done != 2 || p.Total != 2 {
		t.Fatalf("progress %+v", p)
	}
}

// A file that goes while its track waits for a turn is left for later, not
// counted as unmeasurable.
func TestWorkerTrackGoneWhileWaiting(t *testing.T) {
	f := newFix(t)
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	var m measured
	w := &Worker{DB: f.db, Queue: gate, Measure: m.measure}
	done := start(t, w)
	waitFor(t, "the first job", func() bool { return lastJob(gate).Item == f.tracks[2] })
	if err := os.Remove(filepath.Join(f.dir, "3.flac")); err != nil {
		t.Fatal(err)
	}
	grant(t, gate)
	waitFor(t, "the next job", func() bool { return lastJob(gate).Item == f.tracks[1] })
	grant(t, gate)
	ended(t, done)
	if got := m.list(); !slices.Equal(got, []string{"2.flac"}) {
		t.Fatalf("measured %v", got)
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
		t.Skip("ffmpeg not installed")
	}
	f := newFix(t)
	for _, name := range []string{"2.flac", "3.flac"} {
		if out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-y", "-f", "lavfi", "-i",
			"sine=frequency=1000:duration=2", filepath.Join(f.dir, name)).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	sched := &heavy.Scheduler{Poll: time.Millisecond}
	sched.Pass(heavy.Loudness) // «Run Now» is pressed while a pass is under way
	sched.RunNow(heavy.Loudness)
	w := &Worker{DB: f.db, FFmpeg: ff, Queue: sched}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g := f.gain(t, 1); g.TrackGain == nil {
		t.Fatal("not measured")
	}
}

// againQueue ends one bid with heavy.ErrAgain for each step, after running
// it, as a bid whose time to look again has come; then it grants.
type againQueue struct {
	heavy.Gate
	steps []func()
}

func (q *againQueue) Acquire(ctx context.Context, j heavy.Job) (heavy.Turn, error) {
	if len(q.steps) > 0 {
		step := q.steps[0]
		q.steps = q.steps[1:]
		step()
		return nil, heavy.ErrAgain
	}
	return q.Gate.Acquire(ctx, j)
}

// A pass that waits reads its tracks again every so often, but the tags and
// the albums' gains only once, and after a Kick.
func TestRebidReadsTagsOnlyAfterAKick(t *testing.T) {
	f := newFix(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE tracks SET rg_scanned=0 WHERE item_id=?`, f.tracks[0])
	var reads int
	var m measured
	w := &Worker{DB: f.db, Measure: m.measure, ReadTags: func(string, bool) (library.ReplayGain, error) {
		reads++
		return library.ReplayGain{TrackGain: fp(-6), TrackPeak: fp(0.9)}, nil
	}}
	const stale = -99.0
	albumGain := func() float64 {
		if g := f.gain(t, 0).AlbumGain; g != nil {
			return *g
		}
		return 0
	}
	q := &againQueue{Gate: heavy.Free(nil)}
	q.steps = []func(){
		func() { // the pass looked at the tags and the albums; they go stale
			if reads != 1 {
				t.Errorf("tags read %d times at the start", reads)
			}
			exec(`UPDATE tracks SET rg_scanned=0 WHERE item_id=?`, f.tracks[0])
			exec(`UPDATE tracks SET loud_album_gain=?`, stale)
		},
		func() { // the list was read again: nothing else
			if reads != 1 || albumGain() != stale {
				t.Errorf("a rebid read the tags (%d reads) or the albums (gain %v)", reads, albumGain())
			}
			w.Kick()
		},
		func() { // after the scan's Kick both are looked at again
			if reads != 2 || albumGain() == stale {
				t.Errorf("after a Kick: %d reads, album gain %v", reads, albumGain())
			}
		},
	}
	w.Queue = q
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(q.steps) != 0 || len(m.list()) != 2 {
		t.Fatalf("%d steps left, measured %v", len(q.steps), m.list())
	}
}
