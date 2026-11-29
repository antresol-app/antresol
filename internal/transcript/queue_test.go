package transcript

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// start runs one pass of w in the background; the test's end stops it.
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

func running(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("the pass ended: %v", err)
	default:
	}
}

// cuts counts the pieces read by w.
func cuts(w *Worker) *atomic.Int32 {
	var n atomic.Int32
	cut := w.Cut
	w.Cut = func(ctx context.Context, path string, startMs, durMs int64) ([]byte, error) {
		n.Add(1)
		return cut(ctx, path, startMs, durMs)
	}
	return &n
}

// watched is a playback the test switches, which counts how often the worker
// asked about it.
type watched struct {
	on    atomic.Bool
	asked atomic.Int32
}

func (p *watched) busy() bool { p.asked.Add(1); return p.on.Load() }

// stands waits until the worker has asked a few more times: it stands still.
func (p *watched) stands(t *testing.T) {
	t.Helper()
	from := p.asked.Load()
	waitFor(t, "the worker to stand still", func() bool { return p.asked.Load() >= from+3 })
}

const oneChapter = `{"chapters":[{"line":1,"title":"Всё"}]}`

// closedNow is a window that is shut for at least the next hour.
func closedNow() schedule.Schedule {
	h := time.Now().Hour()
	return schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{0, 1, 2, 3, 4, 5, 6},
		From: fmt.Sprintf("%02d:00", (h+2)%24), To: fmt.Sprintf("%02d:00", (h+3)%24)}}}
}

func quickScheduler() *heavy.Scheduler {
	return &heavy.Scheduler{Poll: time.Millisecond, Settle: time.Millisecond}
}

// Each piece, and each book's chapters, takes a turn asked for before the
// work: a book is as new as its newest file, and asked for while someone is
// listening to it.
func TestWorkerAsksTheQueue(t *testing.T) {
	r := newRig(t)
	other, files := r.book("other", nil, minute, minute)
	listened, _ := r.book("listened", nil, 12*minute)
	// the second file of «other» came later
	newest := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	r.exec(`UPDATE files SET added_at=? WHERE id=?`, newest.Format(time.RFC3339), files[1])
	asked := r.now.Add(-time.Hour)
	r.listened(listened, asked)
	llm := &fakeLLM{answers: []string{oneChapter}}
	r.llm = llm
	gate := &heavytest.Gate{Grant: make(chan struct{})}
	w := r.worker()
	w.Queue = gate
	read := cuts(w)
	done := start(t, w)
	listenedAdded := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for i, want := range []struct {
		item         int64
		added, asked time.Time
		cut, llm     int
	}{
		{listened, listenedAdded, asked, 0, 0},
		{listened, listenedAdded, asked, 1, 0},
		{listened, listenedAdded, asked, 2, 0}, // its chapters
		{other, newest, time.Time{}, 2, 1},
		{other, newest, time.Time{}, 3, 1},
		{other, newest, time.Time{}, 4, 1},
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
		if int(read.Load()) != want.cut || llm.count() != want.llm {
			t.Fatalf("job %d: worked before the grant: %d cuts, %d asks", i, read.Load(), llm.count())
		}
		if j.Task != heavy.Transcripts || j.Item != want.item || !j.Added.Equal(want.added) || !j.Asked.Equal(want.asked) {
			t.Fatalf("job %d: %+v", i, j)
		}
		if j.Bulk || j.Yields || j.Need != 0 || j.Changed == nil || j.Urgent != nil {
			t.Fatalf("job %d: %+v", i, j)
		}
		select {
		case gate.Grant <- struct{}{}:
		case <-time.After(patience):
			t.Fatal("no job waits for a turn")
		}
	}
	ended(t, done)
	if p := w.Progress.Snapshot(); p.Running || p.Done != 2 || p.Total != 2 {
		t.Fatalf("progress %+v", p)
	}
}

// While someone watches nothing is read or sent; a play that starts during a
// request lets it finish, its piece is saved, and no further request goes
// out until it is quiet.
func TestWorkerSendsNothingWhileWatched(t *testing.T) {
	r := newRig(t)
	id, _ := r.book("a", nil, 25*minute)
	var play watched
	play.on.Store(true)
	r.busy = play.busy
	r.stt.set(func(string) (int, string, []string) { play.on.Store(true); return 0, "", nil })
	w := r.worker()
	read := cuts(w)
	done := start(t, w)
	play.stands(t)
	if read.Load() != 0 {
		t.Fatalf("read while watched: %d", read.Load())
	}
	wantAsked(t, r.stt.take())
	play.on.Store(false)
	waitFor(t, "the first piece saved", func() bool { return len(r.segments(id)) == 2 })
	play.stands(t)
	if read.Load() != 1 {
		t.Fatalf("read after the play started: %d", read.Load())
	}
	wantAsked(t, r.stt.take(), "a1@0+600")
	running(t, done)
	r.stt.set(nil)
	play.on.Store(false)
	ended(t, done)
	wantAsked(t, r.stt.take(), "a1@600+600", "a1@1200+300")
	if s, _ := r.stored(id); s.State != StateReady {
		t.Fatalf("%+v", s)
	}
}

// A play that starts between the read of a piece and its request, or between
// two services, holds the request back.
func TestWorkerHoldsTheRequestForPlayback(t *testing.T) {
	r := newRig(t)
	r.book("a", nil, minute)
	var play watched
	r.busy = play.busy
	w := r.worker()
	cut := w.Cut
	w.Cut = func(ctx context.Context, path string, startMs, durMs int64) ([]byte, error) {
		play.on.Store(true)
		return cut(ctx, path, startMs, durMs)
	}
	done := start(t, w)
	waitFor(t, "the read", func() bool { return play.on.Load() })
	play.stands(t)
	wantAsked(t, r.stt.take())
	play.on.Store(false)
	ended(t, done)
	wantAsked(t, r.stt.take(), "a1@0+60")
}

func TestAskServicesWaitsBeforeEveryAttempt(t *testing.T) {
	r := newRig(t)
	r.stt.set(func(string) (int, string, []string) { return 503, "busy", nil })
	m := Member{ID: "a", Config: Config{Provider: ProviderCustom, URL: r.stt.URL + "/v1", Model: "w"}}
	n := m
	n.ID = "b"
	stop := errors.New("stop")
	var before, reported int
	sp := Speech{Members: []Member{m, n}, Report: func(string, time.Duration, error) { reported++ }}
	_, _, err := (&Worker{}).askServices(context.Background(), sp, Audio{Data: []byte("x"), Name: "p.mp3", MIME: "audio/mp3", DurationMs: 1000},
		func(context.Context) error {
			if before++; before == 2 {
				return stop
			}
			return nil
		})
	// the second wait ends it: nothing more is sent, nothing held against it
	if !errors.Is(err, stop) || before != 2 || reported != 1 || len(r.stt.take()) != 1 {
		t.Fatalf("%v, %d waits, %d reports", err, before, reported)
	}
}

// The chapters are not asked for while someone watches, nor asked again.
func TestWorkerChaptersWaitWhileWatched(t *testing.T) {
	r := newRig(t)
	id, _ := r.book("a", nil, minute)
	r.pass(r.worker()) // the transcript, no model yet
	var play watched
	play.on.Store(true)
	r.busy = play.busy
	llm := &fakeLLM{}
	llm.reply = func(string) string {
		if len(llm.asked) == 1 { // a bad answer, and a play starts meanwhile
			play.on.Store(true)
			return "nonsense"
		}
		return oneChapter
	}
	r.llm = llm
	w := r.worker()
	done := start(t, w)
	play.stands(t)
	if llm.count() != 0 {
		t.Fatalf("asked while watched: %d", llm.count())
	}
	play.on.Store(false)
	waitFor(t, "the first answer", func() bool { return llm.count() == 1 })
	play.stands(t)
	if llm.count() != 1 {
		t.Fatalf("asked again while watched: %d", llm.count())
	}
	play.on.Store(false)
	ended(t, done)
	if s, _ := r.stored(id); !s.Chapters || llm.count() != 2 {
		t.Fatalf("%+v after %d asks", s, llm.count())
	}
}

// A book set aside for the viewer's work is no failure, of the book or of a
// service, and is done again in the same pass.
func TestWorkerSetAsideBookIsNoFailure(t *testing.T) {
	for _, during := range []string{"a piece", "the chapters"} {
		t.Run(during, func(t *testing.T) {
			r := newRig(t)
			id, _ := r.book("a", nil, minute)
			var busy atomic.Bool
			sched := quickScheduler()
			sched.Busy = busy.Load
			// «Run Now», pressed while someone watches, starts the job again
			var once sync.Once
			runNow := func() { once.Do(func() { busy.Store(true); sched.RunNow(heavy.Transcripts) }) }
			llm := &fakeLLM{}
			llm.reply = func(string) string {
				if during == "the chapters" && len(llm.asked) == 1 {
					runNow()
					return "nonsense" // asked again only after a wait
				}
				return oneChapter
			}
			r.llm = llm
			w := r.worker()
			w.Queue = sched
			read := cuts(w)
			if during == "a piece" {
				cut := w.Cut
				w.Cut = func(ctx context.Context, path string, startMs, durMs int64) ([]byte, error) {
					runNow()
					return cut(ctx, path, startMs, durMs)
				}
			}
			ended(t, start(t, w))
			wantAsked(t, r.stt.take(), "a1@0+60")
			if s, _ := r.stored(id); s.State != StateReady || !s.Chapters {
				t.Fatalf("%+v", s)
			}
			var fails, chaptersFails int
			if err := r.db.QueryRow(`SELECT fails, chapters_fails FROM transcripts WHERE item_id=?`, id).Scan(&fails, &chaptersFails); err != nil || fails != 0 || chaptersFails != 0 {
				t.Fatal(fails, chaptersFails, err)
			}
			if w.sttHold.fails != 0 || w.llmHold.fails != 0 {
				t.Fatalf("held: %+v %+v", w.sttHold, w.llmHold)
			}
			cut, asks := 1, 1
			if during == "a piece" {
				cut = 2
			} else {
				asks = 2
			}
			if int(read.Load()) != cut || llm.count() != asks {
				t.Fatalf("%d cuts, %d asks", read.Load(), llm.count())
			}
		})
	}
}

// A book that arrives while the worker waits for the window with an old one
// is done now.
func TestWorkerNewBookWhileWaitingForWindow(t *testing.T) {
	r := newRig(t)
	old, _ := r.book("old", nil, minute)
	sched := quickScheduler()
	sched.SetWindow(closedNow())
	w := r.worker()
	w.Queue = sched
	done := start(t, w)
	waitFor(t, "the old book to wait", func() bool { return sched.State(heavy.Transcripts).State == "window" })
	wantAsked(t, r.stt.take())
	id, _ := r.book("new", nil, minute)
	r.exec(`UPDATE files SET added_at=? WHERE item_id=?`, time.Now().UTC().Format(time.RFC3339), id)
	w.Kick()
	waitFor(t, "the new book", func() bool {
		s, _ := r.stored(id)
		return s.State == StateReady && sched.State(heavy.Transcripts).State == "window"
	})
	wantAsked(t, r.stt.take(), "new1@0+60")
	if s, ok := r.stored(old); ok && s.State == StateReady {
		t.Fatalf("old %+v", s)
	}
	running(t, done)
}

// A service's wait that ends while the pass waits for the window is not
// slept through.
func TestWorkerServiceWaitEndsWhileWaiting(t *testing.T) {
	r := newRig(t)
	old, _ := r.book("old", nil, minute)
	r.pass(r.worker()) // its transcript; the chapters wait for the window
	r.stt.take()
	id, _ := r.book("new", nil, minute)
	r.exec(`UPDATE files SET added_at=? WHERE item_id=?`, time.Now().UTC().Format(time.RFC3339), id)
	var limited atomic.Bool
	limited.Store(true)
	r.stt.set(func(string) (int, string, []string) {
		if limited.Load() {
			return 429, "slow down", []string{"Retry-After", "60"}
		}
		return 0, "", nil
	})
	llm := &fakeLLM{answers: []string{oneChapter}}
	r.llm = llm
	sched := quickScheduler()
	sched.SetWindow(closedNow())
	var later atomic.Int64
	w := r.worker()
	w.Queue = sched
	now := r.now
	w.Now = func() time.Time { return now.Add(time.Duration(later.Load())) }
	done := start(t, w)
	waitFor(t, "the old chapters to wait", func() bool {
		return sched.State(heavy.Transcripts).State == "window" && w.Progress.Snapshot().State == "waiting"
	})
	wantAsked(t, r.stt.take(), "new1@0+60")
	limited.Store(false)
	later.Store(int64(2 * time.Minute))
	waitFor(t, "the new book", func() bool {
		s, _ := r.stored(id)
		return s.State == StateReady
	})
	wantAsked(t, r.stt.take(), "new1@0+60")
	if s, _ := r.stored(old); s.Chapters {
		t.Fatalf("old %+v", s)
	}
	running(t, done)
}

// The wait may have lasted all night: the feature turned off or a file gone
// meanwhile, nothing is sent and nothing counted.
func TestWorkerLooksAgainAfterWaiting(t *testing.T) {
	for _, what := range []string{"the feature went off", "the file went"} {
		t.Run(what, func(t *testing.T) {
			r := newRig(t)
			id, _ := r.book("a", nil, minute)
			gate := &heavytest.Gate{Grant: make(chan struct{})}
			var off atomic.Bool
			w := r.worker()
			w.Queue = gate
			stt := w.STT
			w.STT = func(ctx context.Context) (Speech, bool) {
				sp, on := stt(ctx)
				return sp, on && !off.Load()
			}
			read := cuts(w)
			done := start(t, w)
			waitFor(t, "the job", func() bool { return len(gate.Seen()) == 1 })
			if what == "the file went" {
				if err := os.Remove(filepath.Join(r.dir, "a", "a1.mp3")); err != nil {
					t.Fatal(err)
				}
			} else {
				off.Store(true)
			}
			select {
			case gate.Grant <- struct{}{}:
			case <-time.After(patience):
				t.Fatal("no job waits for a turn")
			}
			ended(t, done)
			if read.Load() != 0 || len(gate.Seen()) != 1 {
				t.Fatalf("%d cuts, %d jobs", read.Load(), len(gate.Seen()))
			}
			wantAsked(t, r.stt.take())
			if s, _ := r.stored(id); s.State != StatePending {
				t.Fatalf("%+v", s)
			}
		})
	}
}

// The real ffmpeg takes the one-thread arguments of a viewer's turn.
func TestFFmpegInAViewersTurn(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	src := filepath.Join(t.TempDir(), "part.m4a")
	if out, err := exec.Command(ff, "-loglevel", "error", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "5", "-c:a", "aac", src).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	sched := quickScheduler()
	sched.Pass(heavy.Transcripts) // «Run Now» is pressed while a pass is under way
	sched.RunNow(heavy.Transcripts)
	turn, err := sched.Acquire(context.Background(), heavy.Job{Task: heavy.Transcripts})
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release()
	if turn.Class() != heavy.Hurried {
		t.Fatalf("class %d", turn.Class())
	}
	got, err := (&Worker{FFmpeg: ff}).cut(turn, src, 0, 5_000)
	if err != nil || len(got) < emptyPiece {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
}
