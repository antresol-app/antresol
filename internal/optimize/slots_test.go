package optimize

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
)

// cpuJob bids for a turn of another task's job on the CPU in the background.
func cpuJob(t *testing.T, s *heavy.Scheduler, added time.Time) <-chan heavy.Turn {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	got := make(chan heavy.Turn, 1)
	go func() {
		turn, err := s.Acquire(ctx, heavy.Job{Task: heavy.Voclean, Item: 99, Added: added})
		if err == nil {
			got <- turn
		}
	}()
	return got
}

func waitsFor(t *testing.T, what string, got <-chan heavy.Turn, d time.Duration) {
	t.Helper()
	select {
	case turn := <-got:
		turn.Release()
		t.Fatalf("%s: granted, want it waiting", what)
	case <-time.After(d):
	}
}

// With a GPU encoder the job holds the CPU's slot for its probes, not for its
// encode: another task's CPU job waits for the probes and runs beside the
// encode.
func TestGPUEncodeLeavesTheCPU(t *testing.T) {
	t.Parallel()
	x := newProbeFx(t)
	x.vaapi()
	x.scores(26, valueRange(14, 36)...)
	s, q := x.scheduler(at(12, 0))
	x.probe.DurationMs = 8000
	x.fakeFile("probe-sleep", "300")
	x.hang()
	_, _, j := x.film("manual")
	stop, done := x.start()
	waitFor(t, "the probes", func() bool { return exists(x.fakePath("probing")) })
	voclean := cpuJob(t, s, x.clock())
	waitsFor(t, "a CPU job beside the probes", voclean, 200*time.Millisecond)
	x.encoding(1, 1)
	x.setNow(at(12, 1)) // the probes' claim on the CPU has lapsed
	var turn heavy.Turn
	select {
	case turn = <-voclean:
	case <-time.After(patience):
		t.Fatalf("the CPU job waits for the GPU encode; log %s", x.log)
	}
	for _, task := range []string{heavy.Optimize, heavy.Voclean} {
		if st := s.State(task); st.State != "running" {
			t.Errorf("%s: %+v, want running", task, st)
		}
	}
	if got := x.job(j.ID); got.State != StateRunning {
		t.Errorf("job %+v", got)
	}
	turn.Release()
	stop()
	ended(t, done)
	released(t, q)
}

// With the CPU's encoder the job is all on the CPU, as with one slot: another
// task's CPU job waits for its encode.
func TestCPUEncodeKeepsTheCPU(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	s, q := x.scheduler(at(12, 0))
	x.probe.DurationMs = 8000
	x.hang()
	_, _, j := x.film("manual")
	x.chosen(j.ID)
	stop, done := x.start()
	x.encoding(1, 1)
	x.setNow(at(12, 1))
	voclean := cpuJob(t, s, x.clock())
	waitsFor(t, "a CPU job beside the CPU encode", voclean, 300*time.Millisecond)
	if st := s.State(heavy.Voclean); st.State != "queued" {
		t.Errorf("voclean %+v", st)
	}
	stop()
	ended(t, done)
	released(t, q)
	select {
	case turn := <-voclean:
		turn.Release()
	case <-time.After(patience):
		t.Fatal("the CPU job did not get the CPU after the encode")
	}
}

// On the server's queue, a GPU job's probe windows side by side (encodes on
// the GPU's slot, measurements on the CPU's) choose what one after another
// does on no queue.
func TestParallelProbesOnTheQueue(t *testing.T) {
	t.Parallel()
	seq, seqRounds, _ := paceRun(t, PaceBackground)
	par, parRounds, parTop := paceRun(t, PaceNormal, func(x *wfx) { x.scheduler(at(12, 0)) })
	if seq.State != StateDone || par.State != StateDone {
		t.Fatalf("background %+v, normal %+v", seq, par)
	}
	if !reflect.DeepEqual(seq.Quality, par.Quality) || !reflect.DeepEqual(seqRounds, parRounds) {
		t.Errorf("background %+v, normal on the queue %+v", seq.Quality, par.Quality)
	}
	if parTop < 2 {
		t.Errorf("probe encodes at once on the queue: %d", parTop)
	}
}

// The fast pace with a GPU encoder on the server's queue: two files in one
// turn, both done, the turn released.
func TestFastPaceGPUOnTheQueue(t *testing.T) {
	t.Parallel()
	x := newProbeFx(t)
	x.vaapi()
	x.settings(func(s *Settings) { s.Pace, s.Parallel = PaceFast, 2 })
	x.scores(26, valueRange(14, 36)...)
	x.fakeFile("probe-sleep", "50")
	x.encode(gib, 500*time.Millisecond, false)
	_, q := x.scheduler(at(12, 0))
	_, a := x.add("A.mp4", "manual", 0, 2*time.Hour, false)
	_, b := x.add("B.mp4", "manual", 0, 2*time.Hour, false)
	x.cycle()
	if x.job(a.ID).State != StateDone || x.job(b.ID).State != StateDone {
		t.Fatalf("%+v %+v; log %s", x.job(a.ID), x.job(b.ID), x.log)
	}
	if granted, _ := q.turns(); granted < 1 || granted > 2 {
		t.Errorf("%d turns", granted)
	}
	released(t, q)
}
