package heavy

import (
	"context"
	"errors"
	"testing"
	"time"
)

// «Run Now» jobs go one at a time, in the order their tasks were pressed,
// however new their files are.
func TestRunNowGoesOneAtATimeInPressOrder(t *testing.T) {
	b := newBench(t)
	c := &clock{t: local(2, 12, 0)}
	b.s.Now = c.now
	b.s.SetWindow(night)
	file := func(task string, h int) Job { return Job{Task: task, Added: local(1, h, 0).Add(-FreshFor)} }
	// the later pressed ones have the newer files
	first := b.bid(file(Segments, 1))
	first.waits("by day")
	b.runNow(Segments)
	turn := first.granted()
	second := b.bid(file(Loudness, 2))
	b.runNow(Loudness)
	third := b.bid(file(Voclean, 3))
	b.runNow(Voclean)
	second.waits("a second «Run Now»")
	third.waits("a third «Run Now»")
	for _, task := range []string{Loudness, Voclean} {
		if st := b.s.State(task); st.State != "queued" || !st.Urgent {
			t.Fatalf("%s: state %+v", task, st)
		}
	}
	if turn.Hold() || turn.Context().Err() != nil {
		t.Fatal("the first pressed does not go on")
	}
	turn.Release()
	second.waits("between two jobs of the first pass")
	turn = b.take(file(Segments, 0))
	second.waits("beside the first pass' next job")
	b.end(turn, Segments)
	turn = second.granted()
	third.waits("a third «Run Now» beside the second")
	b.end(turn, Loudness)
	b.end(third.granted(), Voclean)
}

// «Back to Schedule» passes the turn on; pressed again, the task is last in
// line. A press of a task already in line changes nothing.
func TestRunNowReturnPassesTheTurn(t *testing.T) {
	b := newBench(t)
	first := b.take(old(Segments, time.Hour))
	b.runNow(Segments)
	o := b.bid(old(Loudness, time.Minute))
	b.runNow(Loudness)
	o.waits("a second «Run Now»")
	b.s.RunNow(Segments)
	o.waits("the first pressed again")
	b.s.Return(Segments)
	second := o.granted()
	if second.Hold() || !first.Hold() {
		t.Fatal("after «Back to Schedule» the next pressed runs, the returned job stands")
	}
	b.s.RunNow(Segments)
	if second.Hold() || !first.Hold() {
		t.Fatal("pressed again, the task passed the one now first")
	}
	if st := b.s.State(Segments); st.State != "queued" || !st.Urgent {
		t.Fatalf("state %+v", st)
	}
	b.end(second, Loudness)
	if first.Hold() || first.Context().Err() != nil {
		t.Fatal("the task did not go on when its turn came")
	}
}

// Of two jobs already under way, the one pressed first goes on.
func TestRunNowPressOrderOfJobsUnderWay(t *testing.T) {
	b := newBench(t)
	older := b.take(old(Optimize, time.Hour))
	newer := b.take(fresh(Segments, time.Minute))
	if !older.Hold() {
		t.Fatal("old work goes on beside new")
	}
	b.runNow(Optimize)
	b.runNow(Segments)
	for range 3 {
		if older.Hold() || !newer.Hold() {
			t.Fatal("the one pressed first goes on, the other stands")
		}
	}
	b.end(older, Optimize)
	if newer.Hold() || newer.Context().Err() != nil {
		t.Fatal("the second did not go on")
	}
}

// What a viewer needs starts at once; a «Run Now» job stands meanwhile and
// goes on afterwards, and none starts beside it.
func TestViewerWorkHoldsRunNow(t *testing.T) {
	b := newBench(t)
	b.s.Players = &Players{}
	var watching flag
	b.s.Watching = watching.get
	b.runNow(Loudness)
	j := old(Loudness, time.Hour)
	manual := b.take(j)
	if manual.OneThread() {
		t.Fatal("one thread with nobody watching")
	}
	b.s.Players.Touch(7)
	need := Job{Task: Trickplay, Item: 7}
	viewer := b.take(need)
	if !manual.Hold() || manual.Context().Err() != nil {
		t.Fatalf("beside the viewer's job: %v", context.Cause(manual.Context()))
	}
	if st := b.s.State(Loudness); st.State != "queued" || !st.Urgent {
		t.Fatalf("state %+v", st)
	}
	viewer.Release()
	if manual.Hold() || manual.Context().Err() != nil {
		t.Fatalf("after the viewer's job: %v", context.Cause(manual.Context()))
	}

	// while someone watches: the job that has all threads stands too, and
	// only then starts again with one
	viewer = b.take(need)
	watching.set(true)
	b.busy.set(true)
	if !manual.Hold() || manual.Context().Err() != nil {
		t.Fatalf("watched, beside the viewer's job: %v", context.Cause(manual.Context()))
	}
	viewer.Release()
	if manual.Hold() {
		t.Fatal("held: the set-aside process must go on to die")
	}
	if cause := context.Cause(manual.Context()); !errors.Is(cause, ErrPreempted) {
		t.Fatalf("all threads beside playback: %v", cause)
	}
	manual.Release()
	viewer = b.take(need)
	again := b.bid(j)
	again.waits("a «Run Now» bid beside the viewer's job")
	if st := b.s.State(Loudness).State; st != "queued" {
		t.Fatalf("state %q", st)
	}
	viewer.Release()
	manual = again.granted()
	if !manual.OneThread() || manual.Hold() {
		t.Fatal("«Run Now» goes on beside playback with one thread")
	}
	viewer = b.take(need)
	if !manual.Hold() {
		t.Fatal("one thread, yet not held beside the viewer's job")
	}
	if st := b.s.State(Loudness).State; st != "queued" {
		t.Fatalf("state %q", st)
	}
	viewer.Release()
	if manual.Hold() || manual.Context().Err() != nil {
		t.Fatalf("not resumed: %v", context.Cause(manual.Context()))
	}
}

// A task has one worker: its «Run Now» job, running or held, is set aside for
// its own viewer's work.
func TestViewerWorkOfItsTaskSetsRunNowAside(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "running", true: "held"}[held], func(t *testing.T) {
			b := newBench(t)
			b.s.Players = &Players{}
			b.s.UrgentEvery = time.Millisecond
			var urgent flag
			j := old(Trickplay, time.Hour)
			j.Urgent = func(context.Context) bool { return urgent.get() }
			b.runNow(Trickplay)
			turn := b.take(j)
			if turn.Hold() || turn.Context().Err() != nil {
				t.Fatalf("with nothing urgent: %v", context.Cause(turn.Context()))
			}
			if held {
				b.s.Players.Touch(8)
				viewer := b.take(Job{Task: Voclean, Item: 8})
				defer viewer.Release()
				if !turn.Hold() {
					t.Fatal("not held")
				}
			}
			urgent.set(true)
			await(t, "the job to be set aside", func() bool {
				turn.Hold()
				return context.Cause(turn.Context()) == ErrPreempted
			})
		})
	}
}

// The playing title's work goes before the rest of its task's «Run Now».
func TestPlayingGoesBeforeRunNow(t *testing.T) {
	s := &Scheduler{Players: &Players{}}
	s.Players.Touch(7)
	defer s.Pass(Trickplay)()
	s.RunNow(Trickplay)
	list := []Job{fresh(Trickplay, time.Minute), old(Trickplay, time.Hour)}
	list[0].Item, list[1].Item = 9, 7
	Sort(s, list, func(j Job) Job { return j })
	if list[0].Item != 7 {
		t.Fatalf("the playing title is not first: %+v", list)
	}
}

// Compression run now waits while someone watches, and those pressed after it
// wait for it.
func TestRunNowBehindWaitingCompression(t *testing.T) {
	b := newBench(t)
	b.busy.set(true)
	j := Job{Task: Optimize, Yields: true}
	o := b.bid(j)
	b.runNow(Optimize)
	o.waits("compression while someone watches")
	next := b.bid(old(Loudness, time.Hour))
	b.runNow(Loudness)
	next.waits("pressed after compression")
	if st := b.s.State(Optimize).State; st != "playback" {
		t.Fatalf("compression: state %q", st)
	}
	if st := b.s.State(Loudness).State; st != "queued" {
		t.Fatalf("behind it: state %q", st)
	}
	b.busy.set(false)
	turn := o.granted()
	next.waits("beside compression")
	b.busy.set(true)
	if !turn.Hold() {
		t.Fatal("compression goes on while someone watches")
	}
	next.waits("beside held compression")
	b.end(turn, Optimize)
	b.end(next.granted(), Loudness) // while watched: only compression waits
}

// A «Run Now» task that has no job for a while (it waits for a service, say)
// does not keep the next one waiting; back with a job, it goes first again.
func TestRunNowIdleTaskDoesNotBlockTheNext(t *testing.T) {
	b := newBench(t)
	c := &clock{t: time.Now()}
	b.s.Now, b.s.Settle = c.now, 10*time.Second
	later := func() { c.set(c.now().Add(11 * time.Second)) }
	turn := b.take(old(Segments, 2*time.Hour))
	b.runNow(Segments)
	o := b.bid(old(Loudness, time.Hour))
	b.runNow(Loudness)
	o.waits("a second «Run Now»")
	turn.Release() // and no bid
	o.waits("inside Settle")
	later()
	second := o.granted()
	turn = b.take(old(Segments, time.Hour))
	if turn.Hold() || !second.Hold() || second.Context().Err() != nil {
		t.Fatal("the first pressed has a job again: it runs, the other stands")
	}
	turn.Release()
	if !second.Hold() {
		t.Fatal("resumed between two jobs of the first")
	}
	later()
	if second.Hold() {
		t.Fatal("held by a task with no job")
	}
	second.Release()

	// a task with no job at all when pressed keeps nobody waiting, and the end
	// of a pass frees the turn at once
	b = newBench(t)
	b.runNow(Segments)
	b.runNow(Loudness)
	turn = b.take(old(Loudness, time.Hour))
	b.end(turn, Loudness)
	b.runNow(Voclean)
	o = b.bid(old(Voclean, time.Hour))
	turn = o.granted()
	turn.Release()
	b.runNow(Vofit)
	o = b.bid(old(Vofit, time.Hour))
	o.waits("between two jobs of an earlier one")
	b.s.Pass(Voclean)()
	o.granted()
}

// A «Run Now» job keeps its task's place while the worker reads its work
// again.
func TestRunNowKeepsItsPlaceThroughAReread(t *testing.T) {
	b := newBench(t)
	b.busy.set(true)
	var changed flag
	j := Job{Task: Optimize, Yields: true, Changed: changed.get}
	o := b.bid(j)
	b.runNow(Optimize)
	o.waits("while someone watches")
	next := b.bid(old(Loudness, time.Hour))
	b.runNow(Loudness)
	next.waits("a second «Run Now»")
	changed.set(true)
	if a := recv(t, "Acquire to end", o.ch); !errors.Is(a.err, ErrAgain) {
		t.Fatalf("answer: %v", a.err)
	}
	next.waits("while the first reads its work again")
	changed.set(false)
	o = b.bid(j)
	b.busy.set(false)
	o.granted()
	next.waits("beside the first")
}
