package heavy

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func onGPU(j Job) Job {
	j.Uses = GPU
	return j
}

// waitCPU waits, as a worker's command does, until the work on the CPU of a
// GPU turn may go on.
func waitCPU(t *testing.T, what string, hold func() bool) {
	t.Helper()
	await(t, what, func() bool { return !hold() })
}

func TestCPUAndGPUJobsRunAtOnce(t *testing.T) {
	b := newBench(t)
	v := b.take(fresh(Voclean, time.Hour))
	o := b.take(onGPU(fresh(Optimize, 2*time.Hour)))
	if v.Hold() || o.Hold() {
		t.Fatal("a job of one slot holds the other's")
	}
	for _, task := range []string{Voclean, Optimize} {
		if st := b.s.State(task); st.State != "running" {
			t.Fatalf("%s: %+v, want running", task, st)
		}
	}
	if r := b.s.Running(); len(r) != 2 {
		t.Fatalf("running %+v, want both", r)
	}
	b.end(v, Voclean)
	b.end(o, Optimize)
}

func TestJobsOfOneSlotStillSerialize(t *testing.T) {
	b := newBench(t)
	o := b.take(onGPU(fresh(Optimize, time.Hour)))
	a := b.take(fresh(Voclean, time.Hour))
	second := b.bid(fresh(Segments, time.Minute))
	second.waits("a second CPU job beside the first")
	gpu := b.bid(onGPU(fresh(Trickplay, time.Minute)))
	gpu.waits("a second GPU job beside the first")
	b.end(a, Voclean)
	b.end(second.granted(), Segments)
	b.end(o, Optimize)
	b.end(gpu.granted(), Trickplay)
}

func TestWatchingStopsBothSlots(t *testing.T) {
	b := newBench(t)
	v := b.take(fresh(Voclean, time.Hour))
	j := onGPU(fresh(Optimize, 2*time.Hour))
	j.Yields = true
	o := b.take(j)
	hold, done := o.CPU()
	b.busy.set(true)
	if !v.Hold() || !o.Hold() || !hold() {
		t.Fatal("playback left a slot's job going")
	}
	for _, task := range []string{Voclean, Optimize} {
		if st := b.s.State(task); st.State != "playback" {
			t.Fatalf("%s: %+v, want playback", task, st)
		}
	}
	gpu := b.bid(onGPU(fresh(Trickplay, time.Minute)))
	gpu.waits("a GPU bid while someone watches")
	b.busy.set(false)
	if v.Hold() || o.Hold() {
		t.Fatal("not resumed")
	}
	done()
	b.end(v, Voclean)
	b.end(o, Optimize)
	b.end(gpu.granted(), Trickplay)
}

// A GPU job's work on the CPU is a job under way: it waits for the CPU job
// that runs, goes before that task's next one, and leaves the GPU's slot to
// nobody meanwhile.
func TestGPUJobsWorkOnTheCPU(t *testing.T) {
	b := newBench(t)
	b.s.Settle = time.Millisecond
	v := b.take(fresh(Voclean, time.Hour))
	o := b.take(onGPU(fresh(Optimize, 2*time.Hour)))
	hold, done := o.CPU()
	if !hold() {
		t.Fatal("the GPU job's measurement went on beside the CPU job")
	}
	if o.Hold() {
		t.Fatal("waiting for the CPU held the GPU's work")
	}
	if st := b.s.State(Optimize); st.State != "queued" {
		t.Fatalf("waiting for the CPU: %+v", st)
	}
	v.Release()
	next := b.bid(fresh(Voclean, time.Minute)) // newer than the GPU job
	waitCPU(t, "the CPU for the GPU job", hold)
	next.waits("the CPU task's next job before the GPU job's work under way")
	if st := b.s.State(Optimize); st.State != "running" {
		t.Fatalf("on the CPU: %+v", st)
	}
	done()
	v2 := next.granted() // after the Settle of the GPU job's work
	if o.Hold() || v2.Hold() {
		t.Fatal("the GPU job's encode stands beside the CPU job")
	}
	// back on the CPU: it waits for the job that runs there
	hold, done = o.CPU()
	if !hold() {
		t.Fatal("took the CPU from a job of its class")
	}
	b.end(v2, Voclean)
	waitCPU(t, "the CPU again", hold)
	done()
	b.end(o, Optimize)
}

// Better work takes both of a worse job's slots, its GPU and the CPU it
// works on, and gives them back: no job waits for a slot that a job waiting
// for its own holds.
func TestBetterWorkTakesBothSlots(t *testing.T) {
	b := newBench(t)
	low := b.take(onGPU(old(Optimize, time.Hour)))
	lowCPU, lowDone := low.CPU()
	waitCPU(t, "the CPU for the old file's work", lowCPU)
	// a CPU job of new work takes the CPU, not the GPU
	v := b.take(fresh(Voclean, time.Hour))
	if !lowCPU() || low.Hold() {
		t.Fatalf("new CPU work: old CPU work held %v, old GPU work held %v", lowCPU(), low.Hold())
	}
	// a GPU job of new work takes the GPU; its work on the CPU waits for
	// the CPU job of its class, the old one's stays held
	hi := b.take(onGPU(fresh(Trickplay, time.Hour)))
	if !low.Hold() {
		t.Fatal("the old GPU job goes on beside new GPU work")
	}
	hiCPU, hiDone := hi.CPU()
	if !hiCPU() {
		t.Fatal("took the CPU from a job of its class")
	}
	b.end(v, Voclean)
	waitCPU(t, "the CPU for the new GPU job", hiCPU)
	if !lowCPU() {
		t.Fatal("old CPU work goes on beside new")
	}
	hiDone()
	b.end(hi, Trickplay)
	await(t, "the old job going on", func() bool { return !low.Hold() && !lowCPU() })
	lowDone()
	b.end(low, Optimize)
}

func TestRunNowOrderPerSlot(t *testing.T) {
	b := newBench(t)
	b.runNow(Optimize)
	b.runNow(Voclean)
	b.runNow(Segments)
	o := b.take(onGPU(fresh(Optimize, 3*time.Hour)))
	// pressed later, on the other slot: not kept waiting by the GPU job
	v := b.take(fresh(Voclean, 2*time.Hour))
	// pressed after the CPU's one: waits for it
	seg := b.bid(fresh(Segments, time.Hour))
	seg.waits("a later pressed Run Now on the CPU")
	// the GPU job, pressed first, takes the CPU from the later pressed one
	hold, done := o.CPU()
	waitCPU(t, "the CPU for the first pressed", hold)
	if !v.Hold() {
		t.Fatal("a later pressed Run Now goes on beside the first one's work on the CPU")
	}
	done()
	b.s.Pass(Optimize)() // its claim on the CPU ends with its pass
	await(t, "the second pressed going on", func() bool { return !v.Hold() })
	seg.waits("the third pressed while the second runs")
	b.end(v, Voclean)
	b.end(seg.granted(), Segments)
	o.Release()
}

func TestGPUWorkAfterReleaseIsGone(t *testing.T) {
	b := newBench(t)
	o := b.take(onGPU(fresh(Optimize, time.Hour)))
	hold, done := o.CPU()
	waitCPU(t, "the CPU", hold)
	b.end(o, Optimize)
	done() // after the release: nothing
	b.end(b.take(fresh(Voclean, time.Hour)), Voclean)
	b.end(b.take(onGPU(fresh(Trickplay, time.Hour))), Trickplay)
}

// The optimizer's phases, GPU then CPU then GPU again, beside CPU jobs of
// every task and playback that comes and goes: every job ends, and no slot
// has two jobs going at once.
func TestNoDeadlockAcrossSlots(t *testing.T) {
	var busy flag
	s := &Scheduler{Busy: busy.get, Poll: time.Millisecond, Settle: 2 * time.Millisecond, UrgentEvery: time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	var wg sync.WaitGroup
	// waits on hold as a command does, until it may go on
	goOn := func(hold func() bool) error {
		for hold() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Microsecond):
			}
		}
		return nil
	}
	work := func(task string, n int, gpu bool) {
		defer wg.Done()
		defer s.Pass(task)()
		for i := range 20 {
			j := fresh(task, time.Duration(i)*time.Minute)
			if (i+n)%2 == 0 {
				j = old(task, time.Duration(i)*time.Minute)
			}
			if gpu {
				j.Uses, j.Yields = GPU, true
			}
			turn, err := s.Acquire(ctx, j)
			if err != nil {
				t.Errorf("%s: %v", task, err)
				return
			}
			for phase := range 3 {
				if gpu && phase == 1 {
					hold, done := turn.CPU()
					err = goOn(hold)
					time.Sleep(100 * time.Microsecond)
					done()
				} else if err = turn.Wait(ctx); err == nil {
					time.Sleep(100 * time.Microsecond)
				}
				if err != nil {
					if !errors.Is(err, ErrPreempted) {
						t.Errorf("%s: %v", task, err)
					}
					break
				}
			}
			turn.Release()
		}
	}
	for n, task := range Tasks {
		wg.Add(1)
		go work(task, n, task == Optimize)
	}
	wg.Add(1)
	go work("gpu2", 1, true) // a second GPU task: two GPU jobs want the CPU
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
				s.RunNow(Optimize)
			case 10:
				s.RunNow(Voclean)
			case 25:
				s.Return(Optimize)
			case 40:
				s.Return(Voclean)
			}
			s.State(Tasks[tick%len(Tasks)])
			v := s.look()
			s.mu.Lock()
			var going [resources]int
			for _, turn := range s.turns {
				if s.classOf(turn, v) == Viewer || turn.ctx.Err() != nil {
					continue
				}
				for r := range Resource(resources) {
					if turn.wants(r) && !s.heldLocked(turn, r, v) {
						going[r]++
					}
				}
			}
			s.mu.Unlock()
			if going[CPU] > 1 || going[GPU] > 1 {
				t.Errorf("jobs going at once: %d on the CPU, %d on the GPU", going[CPU], going[GPU])
				return
			}
		}
	}()
	wg.Wait()
	close(stop)
	<-stopped
}
