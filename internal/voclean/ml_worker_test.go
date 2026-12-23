package voclean

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/audioml"
	"github.com/antresol-app/antresol/internal/heavy"
)

// fakeModels are the local audio models of a test.
type fakeModels struct {
	mu     sync.Mutex
	on     bool
	use    context.Context
	off    context.CancelFunc
	inUse  int
	heard  int // Languages runs
	langs  func(rms float64) audioml.Guess
	broken error // Languages fails with it
}

func newFakeModels(on bool) *fakeModels {
	m := &fakeModels{on: on}
	m.use, m.off = context.WithCancel(context.Background())
	return m
}

func (m *fakeModels) Ready() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.on
}

func (m *fakeModels) Use(ctx context.Context) (context.Context, func(), bool) {
	if !m.Ready() {
		return ctx, nil, false
	}
	u, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.use, cancel)
	m.mu.Lock()
	m.inUse++
	m.mu.Unlock()
	return u, func() {
		stop()
		cancel()
		m.mu.Lock()
		m.inUse--
		m.mu.Unlock()
	}, true
}

func (m *fakeModels) switchOff() {
	m.mu.Lock()
	m.on = false
	m.mu.Unlock()
	m.off()
}

func (m *fakeModels) Speech(context.Context, io.Reader, io.Writer, audioml.Options) error {
	return nil
}

func (m *fakeModels) Languages(_ context.Context, ex [][]float32, _ audioml.Options) ([]audioml.Guess, error) {
	m.mu.Lock()
	m.heard++
	m.mu.Unlock()
	if m.broken != nil {
		return nil, m.broken
	}
	var out []audioml.Guess
	for _, x := range ex {
		out = append(out, m.langs(math.Sqrt(energy(x)/float64(len(x)))))
	}
	return out, nil
}

func sure(lang string) audioml.Guess {
	return audioml.Guess{Lang: lang, Prob: 0.99, Probs: map[string]float64{lang: 0.99}}
}

// stereoFix is a worker over fake ffmpeg work where a stereo pair is eligible
// only with the speech model, as Eligible decides.
func stereoFix(t *testing.T, m *fakeModels) *wfix {
	fx := newWFix(t)
	if m != nil {
		fx.w.Models = m
	}
	old := fx.w.Eligible
	fx.w.Eligible = func(ctx context.Context, in Input, pairs []Pair) ([]Measure, error) {
		out, err := old(ctx, in, pairs)
		for i, p := range pairs {
			if why := layoutWhy(p, in.Speech != nil); why != "" {
				out[i] = Measure{Why: why}
			}
		}
		return out, err
	}
	return fx
}

const (
	stereoVo   = "rus:LostFilm:2"
	stereoOrig = "eng::2"
)

func (fx *wfix) method(name string) (m string) {
	_ = fx.d.QueryRow(`SELECT method FROM cleaned_audio WHERE file_id=?`, fx.files[name]).Scan(&m)
	return m
}

func (fx *wfix) reasonOf(name string) string {
	fx.t.Helper()
	list, _, err := fx.w.NotCleaned(context.Background(), ListLimit)
	if err != nil {
		fx.t.Fatal(err)
	}
	for _, n := range list {
		if n.FileID == fx.files[name] {
			return n.Reason
		}
	}
	return ""
}

// Without the models a stereo pair stays «stereo»; once they are there
// exactly those rows are measured again, and the track is cleaned as «ml».
func TestWorkerStereoWaitsForTheModel(t *testing.T) {
	t.Parallel()
	m := newFakeModels(false)
	fx := stereoFix(t, m)
	fx.file("stereo", fx.item("movie", 0, "Stereo", 1, 0, 0), probeOf(stereoVo, stereoOrig))
	fx.file("other", fx.item("movie", 0, "Other", 1, 0, 0), probeOf(lfEng, "eng:"))
	fx.notEligible["other/1"] = true
	fx.pass()
	if s, _, _ := fx.state("stereo", 1); s != "not_eligible" || fx.reasonOf("stereo") != ReasonStereo {
		t.Fatal(s, fx.reasonOf("stereo"))
	}
	fx.takeCalls()
	m.on = true
	fx.pass()
	if s, _, _ := fx.state("stereo", 1); s != "done" || fx.method("stereo") != MethodML {
		t.Fatal(s, fx.method("stereo"))
	}
	if got := fx.takeCalls(); !slices.Equal(got, []string{"measure stereo/1", "clean stereo/1"}) {
		t.Fatal(got)
	}
	if fx.lastIn.Limit != mlLimit(3_600_000) || fx.lastIn.StallAfter != mlStall || fx.lastIn.Speech == nil {
		t.Fatalf("%+v", fx.lastIn)
	}
}

// A worker with no models at all (no helper) keeps the reason.
func TestWorkerStereoWithoutModels(t *testing.T) {
	t.Parallel()
	fx := stereoFix(t, nil)
	fx.file("stereo", fx.item("movie", 0, "Stereo", 1, 0, 0), probeOf(stereoVo, stereoOrig))
	fx.pass()
	fx.pass()
	if s, _, _ := fx.state("stereo", 1); s != "not_eligible" || fx.reasonOf("stereo") != ReasonStereo {
		t.Fatal(s)
	}
	if got := fx.takeCalls(); len(got) != 1 {
		t.Fatal(got)
	}
}

// Cheap work goes before the model's, within a class.
func TestWorkerCheapBeforeModel(t *testing.T) {
	t.Parallel()
	fx := stereoFix(t, newFakeModels(true))
	fx.file("surround", fx.item("movie", 0, "Surround", 1, 0, 0), probeOf(lfEng, "eng:"))
	fx.file("stereo", fx.item("movie", 0, "Stereo", 2, 0, 0), probeOf(stereoVo, stereoOrig)) // newer
	fx.pass()
	var cleaned []string
	for _, c := range fx.takeCalls() {
		if strings.HasPrefix(c, "clean ") {
			cleaned = append(cleaned, c)
		}
	}
	if !slices.Equal(cleaned, []string{"clean surround/1", "clean stereo/1"}) {
		t.Fatal(cleaned)
	}
}

// Too little memory: the track waits, no try counted, and it is done later.
func TestWorkerLowMemory(t *testing.T) {
	t.Parallel()
	fx := stereoFix(t, newFakeModels(true))
	free := int64(1 << 30)
	fx.w.Memory = func() (int64, error) { return free, nil }
	fx.file("stereo", fx.item("movie", 0, "Stereo", 1, 0, 0), probeOf(stereoVo, stereoOrig))
	for range maxFails + 1 {
		fx.pass()
		s, fails, retry := fx.state("stereo", 1)
		if s != "failed" || fails != 0 || retry.String != fx.now.Add(time.Hour).Format(time.RFC3339) || fx.reasonOf("stereo") != ReasonMemory {
			t.Fatal(s, fails, retry, fx.reasonOf("stereo"))
		}
		fx.now = fx.now.Add(time.Hour)
	}
	for _, c := range fx.takeCalls() {
		// nor measured: a small server does not read the file every hour
		t.Fatal("read without memory: ", c)
	}
	free = 8 << 30
	fx.now = fx.now.Add(time.Hour)
	fx.pass()
	if s, _, _ := fx.state("stereo", 1); s != "done" {
		t.Fatal(s)
	}
}

// A model killed for memory is tried once more a day later, then given up on.
func TestWorkerModelKilled(t *testing.T) {
	t.Parallel()
	fx := stereoFix(t, newFakeModels(true))
	fx.file("stereo", fx.item("movie", 0, "Stereo", 1, 0, 0), probeOf(stereoVo, stereoOrig))
	fx.cleanErr["stereo/1"] = audioml.ErrKilled
	fx.pass()
	if s, fails, retry := fx.state("stereo", 1); s != "failed" || fails != 1 || retry.String != fx.now.Add(24*time.Hour).Format(time.RFC3339) {
		t.Fatal(s, fails, retry)
	}
	fx.now = fx.now.Add(24 * time.Hour)
	fx.pass()
	if s, fails, retry := fx.state("stereo", 1); s != "failed" || fails != maxFails || retry.Valid {
		t.Fatal(s, fails, retry)
	}
}

// Switching the models off ends the run without counting a failure.
func TestWorkerSwitchedOffMidway(t *testing.T) {
	t.Parallel()
	m := newFakeModels(true)
	fx := stereoFix(t, m)
	fx.file("stereo", fx.item("movie", 0, "Stereo", 1, 0, 0), probeOf(stereoVo, stereoOrig))
	fx.w.Clean = func(ctx context.Context, _ Input, jobs []Job) []error {
		m.switchOff()
		<-ctx.Done()
		return []error{ctx.Err()}
	}
	fx.pass()
	if s, fails, _ := fx.state("stereo", 1); s != "queued" || fails != 0 {
		t.Fatal(s, fails)
	}
}

// hearFix is a file of two untagged stereo tracks on disk, a loud one and a
// quiet one, which the fake language model tells apart by their level.
func hearFix(t *testing.T, m *fakeModels) *wfix {
	ff := ffmpegPath(t)
	fx := stereoFix(t, m)
	fx.w.FFmpeg = ff
	const n = 60 * sr
	loud, quietTrack := originalStereo(n, 51), originalStereo(n, 52)
	for c := range 2 {
		for i := range n {
			loud[c][i] *= 3
		}
	}
	path := muxTracks(t, ff, loud, quietTrack)
	id := fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("::2", "und::2"))
	// the streams of the muxed file
	js := strings.NewReplacer(`"Index":1`, `"Index":0`, `"Index":2`, `"Index":1`).Replace(probeOf("::2", "und::2"))
	fx.exec(`UPDATE files SET path=?, probe_json=?, duration_ms=60000 WHERE id=?`, path, js, id)
	return fx
}

func byLevel(loud, quiet audioml.Guess) func(float64) audioml.Guess {
	return func(rms float64) audioml.Guess {
		if rms > 0.08 {
			return loud
		}
		return quiet
	}
}

// Untagged tracks are heard, stored as detected, and the file is cleaned in
// the same pass; it is heard once.
func TestWorkerHearsLanguages(t *testing.T) {
	t.Parallel()
	m := newFakeModels(true)
	m.langs = byLevel(sure("rus"), sure("eng"))
	fx := hearFix(t, m)
	fx.pass()
	a := fx.audio("film")
	if a[0].Lang != "rus" || a[1].Lang != "eng" || !a[0].Stated {
		t.Fatalf("%+v", a)
	}
	if s, _, _ := fx.state("film", 0); s != "done" || fx.method("film") != MethodML {
		t.Fatal(s, fx.method("film"))
	}
	stated, _, err := fx.w.Stated(context.Background(), ListLimit)
	if err != nil || len(stated) != 1 || !stated[0].Audio[0].Detected {
		t.Fatalf("%+v %v", stated, err)
	}
	heard := m.heard
	fx.pass()
	if m.heard != heard || heard != 2 {
		t.Fatal("heard again", heard, m.heard)
	}
}

// What the model is unsure of stays in the list, said so, and is not heard
// again until the file changes.
func TestWorkerUnsureLanguage(t *testing.T) {
	t.Parallel()
	m := newFakeModels(true)
	m.langs = byLevel(sure("rus"), audioml.Guess{Lang: "eng", Prob: 0.3, Probs: map[string]float64{"eng": 0.3}})
	fx := hearFix(t, m)
	ctx := context.Background()
	fx.pass()
	fx.pass()
	list, _, err := fx.w.NotCleaned(ctx, ListLimit)
	if err != nil || len(list) != 1 || list[0].Reason != ReasonNoLanguage || !list[0].Undetected || m.heard != 2 {
		t.Fatalf("%+v %v heard %d", list, err, m.heard)
	}
	fx.exec(`UPDATE files SET size=size+1 WHERE id=?`, fx.files["film"])
	m.langs = byLevel(sure("rus"), sure("eng"))
	fx.pass()
	if a := fx.audio("film"); a[1].Lang != "eng" {
		t.Fatalf("not heard again: %+v", a)
	}
}

// Excerpts the model finds no speech in are no answer: further places are
// tried.
func TestWorkerSilentExcerpts(t *testing.T) {
	t.Parallel()
	m := newFakeModels(true)
	m.langs = func(float64) audioml.Guess { return audioml.Guess{Silent: true} }
	fx := hearFix(t, m)
	fx.pass()
	if a := fx.audio("film"); a[0].Stated || a[1].Stated || m.heard < 2 {
		t.Fatal(a, m.heard)
	}
	if list, _, _ := fx.w.NotCleaned(context.Background(), ListLimit); len(list) != 1 || !list[0].Undetected {
		t.Fatalf("%+v", list)
	}
}

// A person's word wins: a track with a manual statement is not heard, and a
// manual one over a detected one stays.
func TestWorkerManualBeforeHeard(t *testing.T) {
	t.Parallel()
	m := newFakeModels(true)
	m.langs = byLevel(sure("ger"), sure("eng"))
	fx := hearFix(t, m)
	layout := audiolang.Layout(fx.audio("film"))
	if err := audiolang.Put(context.Background(), fx.d, fx.files["film"], 0, audiolang.Statement{Source: audiolang.Manual, Lang: "rus", Layout: layout, At: fx.now}); err != nil {
		t.Fatal(err)
	}
	fx.pass()
	if a := fx.audio("film"); a[0].Lang != "rus" || a[1].Lang != "eng" {
		t.Fatalf("%+v", a)
	}
	if m.heard != 1 {
		t.Fatal("the stated track was heard", m.heard)
	}
}

// A listening that fails is tried again later, a killed one only once more.
func TestWorkerHearingFails(t *testing.T) {
	t.Parallel()
	m := newFakeModels(true)
	m.broken = errors.Join(audioml.ErrKilled)
	fx := hearFix(t, m)
	fx.pass()
	fx.pass()
	if m.heard != 1 {
		t.Fatal(m.heard)
	}
	fx.now = fx.now.Add(2 * time.Hour)
	fx.pass()
	fx.now = fx.now.Add(30 * 24 * time.Hour)
	fx.pass()
	if m.heard != 2 {
		t.Fatal("not given up", m.heard)
	}
}

// The models are taken to clean, not to measure: switching them off and
// deleting them does not wait for a file being measured; switched off
// meanwhile, the track stays queued.
func TestWorkerTakesModelsOnlyToClean(t *testing.T) {
	t.Parallel()
	m := newFakeModels(true)
	fx := stereoFix(t, m)
	fx.file("stereo", fx.item("movie", 0, "Stereo", 1, 0, 0), probeOf(stereoVo, stereoOrig))
	measure, clean := fx.w.Eligible, fx.w.Clean
	var during []int
	off := true
	fx.w.Eligible = func(ctx context.Context, in Input, pairs []Pair) ([]Measure, error) {
		during = append(during, m.inUse)
		out, err := measure(ctx, in, pairs)
		if off {
			m.on = false
		}
		return out, err
	}
	fx.w.Clean = func(ctx context.Context, in Input, jobs []Job) []error {
		during = append(during, m.inUse)
		return clean(ctx, in, jobs)
	}
	fx.pass()
	if s, fails, _ := fx.state("stereo", 1); s != "queued" || fails != 0 || !slices.Equal(during, []int{0}) {
		t.Fatal(s, fails, during)
	}
	off, m.on, during = false, true, nil
	fx.pass()
	if s, _, _ := fx.state("stereo", 1); s != "done" || !slices.Equal(during, []int{0, 1}) || m.inUse != 0 {
		t.Fatal(s, during, m.inUse)
	}
}

// The model's work never goes on beside a viewer, not even for what plays: it
// stands before it starts and in the middle, and goes on where it was, with
// all threads.
func TestWorkerModelStandsWhileWatched(t *testing.T) {
	t.Parallel()
	fx := stereoFix(t, newFakeModels(true))
	movie := fx.item("movie", 0, "Stereo", 1, 0, 0)
	fx.file("stereo", movie, probeOf(stereoVo, stereoOrig))
	var busy atomic.Bool
	busy.Store(true)
	sched := quickScheduler()
	sched.Busy, sched.Players = busy.Load, &heavy.Players{}
	fx.w.Queue = sched
	sched.Players.Touch(movie)
	var held, resumed, oneThread atomic.Bool
	clean := fx.w.Clean
	fx.w.Clean = func(ctx context.Context, in Input, jobs []Job) []error {
		oneThread.Store(in.OneThread)
		busy.Store(true) // someone starts it again
		held.Store(in.Busy() && ctx.Err() == nil)
		busy.Store(false)
		resumed.Store(!in.Busy() && ctx.Err() == nil)
		return clean(ctx, in, jobs)
	}
	done := fx.start(t)
	fx.waitState(t, sched, "playback", 0)
	busy.Store(false)
	ended(t, done)
	if got := fx.takeCalls(); !slices.Equal(got, []string{"measure stereo/1", "clean stereo/1"}) {
		t.Fatal(got)
	}
	if !held.Load() || !resumed.Load() || oneThread.Load() {
		t.Fatalf("held %v, went on %v, one thread %v", held.Load(), resumed.Load(), oneThread.Load())
	}
}

// A model's job under way is not set aside for more of its own kind.
func TestWorkerModelNotUrgent(t *testing.T) {
	t.Parallel()
	fx := stereoFix(t, newFakeModels(true))
	movie := fx.item("movie", 0, "Stereo", 1, 0, 0)
	fx.file("stereo", movie, probeOf(stereoVo, stereoOrig))
	cheap := fx.item("movie", 0, "Surround", 2, 0, 0)
	fx.file("surround", cheap, probeOf(lfEng, "eng:"))
	players := &heavy.Players{}
	sched := quickScheduler()
	sched.Players = players
	players.Touch(movie)
	fx.w.init()
	urgent := fx.w.urgent(sched, 0, nil)
	if urgent(context.Background()) {
		t.Fatal("the model's work is urgent")
	}
	players.Touch(cheap)
	logs := &strings.Builder{}
	fx.w.Log = slog.New(slog.NewTextHandler(logs, nil))
	if !urgent(context.Background()) {
		t.Fatal("the playing title's cheap work is not urgent")
	}
	if !strings.Contains(logs.String(), "surround.mkv") {
		t.Fatalf("the log does not say for what: %q", logs)
	}
}

// The next episode first, then the later ones, other titles, and the episode
// watched and those before it last.
func TestWorkerModelNextEpisodeFirst(t *testing.T) {
	t.Parallel()
	fx := stereoFix(t, newFakeModels(true))
	fx.w.Backfill = func(context.Context) bool { return true }
	show := fx.item("series", 0, "S", 1, 0, 0)
	s1 := fx.item("season", show, "S1", 1, 1, 0)
	eps := map[string]int64{}
	for i, name := range []string{"e1", "e2", "e3", "e4", "e5"} {
		eps[name] = fx.item("episode", s1, name, 1+i, 1, i+1)
		fx.file(name, eps[name], probeOf(stereoVo, stereoOrig))
	}
	fx.file("film", fx.item("movie", 0, "Film", 20, 0, 0), probeOf(stereoVo, stereoOrig))
	fx.progress(1, eps["e1"], true, fx.now.Add(-3*time.Hour))
	fx.progress(1, eps["e2"], false, fx.now.Add(-time.Hour))
	fx.pass()
	var cleaned []string
	for _, c := range fx.takeCalls() {
		if n, ok := strings.CutPrefix(c, "clean "); ok {
			cleaned = append(cleaned, strings.TrimSuffix(n, "/1"))
		}
	}
	if want := []string{"e3", "e4", "e5", "film"}; len(cleaned) != 6 || !slices.Equal(cleaned[:4], want) {
		t.Fatalf("%v, want %v and then e1, e2", cleaned, want)
	}
}

// Line: the file being cleaned with how far it is and what is left, those
// after it in order; a hold for a viewer does not count as work.
func TestWorkerLine(t *testing.T) {
	t.Parallel()
	fx := stereoFix(t, newFakeModels(true))
	fx.w.Backfill = func(context.Context) bool { return true }
	show := fx.item("series", 0, "S", 1, 0, 0)
	s1 := fx.item("season", show, "S1", 1, 1, 0)
	for i, name := range []string{"e1", "e2", "e3"} {
		fx.file(name, fx.item("episode", s1, name, 1+i, 1, i+1), probeOf(stereoVo, stereoOrig))
	}
	if _, err := fx.d.Exec(`UPDATE files SET duration_ms=1000000`); err != nil {
		t.Fatal(err)
	}
	clean, runs := fx.w.Clean, 0
	fx.w.Clean = func(ctx context.Context, in Input, jobs []Job) []error {
		cur, next := fx.w.Line()
		if cur == nil || cur.Known || cur.Work != WorkModel || len(next) != 2-runs || in.Progress == nil {
			t.Fatalf("run %d: %+v, %d waiting", runs, cur, len(next))
		}
		for _, q := range next {
			if q.FileID == cur.FileID {
				t.Fatalf("the file being cleaned waits too: %+v", next)
			}
		}
		in.Progress(0)
		fx.now = fx.now.Add(50 * time.Second)
		in.Progress(100)
		fx.now = fx.now.Add(2 * time.Hour) // held
		in.Progress(100)
		fx.now = fx.now.Add(50 * time.Second)
		in.Progress(200)
		if cur, _ := fx.w.Line(); !cur.Known || cur.Percent != 20 || cur.Left.Round(time.Second) != 400*time.Second {
			t.Fatalf("a fifth done in 100 s: %+v", cur)
		}
		runs++
		return clean(ctx, in, jobs)
	}
	fx.pass()
	if cur, next := fx.w.Line(); runs != 3 || cur != nil || len(next) != 0 {
		t.Fatalf("after %d runs: %+v, %v", runs, cur, next)
	}
}

// What an earlier run had done is not of this one's pace.
func TestWorkerLineResumed(t *testing.T) {
	t.Parallel()
	fx := stereoFix(t, newFakeModels(true))
	fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf(stereoVo, stereoOrig))
	fx.exec(`UPDATE files SET duration_ms=1000000`)
	clean := fx.w.Clean
	fx.w.Clean = func(ctx context.Context, in Input, jobs []Job) []error {
		in.Progress(0)
		fx.now = fx.now.Add(10 * time.Second)
		in.Progress(500)
		in.Resumed()
		if cur, _ := fx.w.Line(); !cur.Known || cur.Percent != 50 || cur.Left != 0 {
			t.Errorf("caught up: %+v", cur)
		}
		fx.now = fx.now.Add(50 * time.Second)
		in.Progress(550)
		fx.now = fx.now.Add(50 * time.Second)
		in.Progress(600)
		if cur, _ := fx.w.Line(); cur.Percent != 60 || cur.Left.Round(time.Second) != 400*time.Second {
			t.Errorf("a tenth in 100 s, four to go: %+v", cur)
		}
		return clean(ctx, in, jobs)
	}
	fx.pass()
	if s, _, _ := fx.state("film", 1); s != "done" {
		t.Fatal(s)
	}
}
