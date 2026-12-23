package heavy

import (
	"testing"

	"github.com/antresol-app/antresol/internal/schedule"
)

// longBench: 01:30 of a night whose window is 01:00-06:00.
func longBench(t *testing.T) (*bench, *clock) {
	b, c := newBench(t), &clock{t: local(4, 1, 30)}
	b.s.Now = c.now
	b.s.SetWindow(schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "01:00", To: "06:00"}}})
	return b, c
}

func TestLongJobsShareTheNight(t *testing.T) {
	t.Parallel()
	b, c := longBench(t)
	long := Job{Task: Voclean, Asked: local(3, 20, 0), Yields: true, Long: true}
	short := Job{Task: Segments, Added: local(1, 0, 0).AddDate(0, -1, 0)}

	first := b.take(long)
	read := b.bid(short)
	read.waits("old work beside a new job under way")
	c.set(local(4, 3, 0))
	first.Release()
	next := b.bid(long)
	turn := read.granted() // the next long job does not go first now
	next.waits("a second long job at once")
	turn.Release()
	// the short task has its next reads too
	turn = b.take(short)
	next.waits("a long job between two reads")
	// 90 minutes ran, 90 minutes are owed; then new work goes first again
	c.set(local(4, 4, 31))
	again := next.granted()
	if !turn.Hold() {
		t.Error("the old work goes on beside the new job")
	}
	again.Release()
	turn.Release()
}

func TestALongJobRunsWhenNothingElseMay(t *testing.T) {
	t.Parallel()
	b, c := longBench(t)
	long := Job{Task: Voclean, Asked: local(3, 20, 0), Yields: true, Long: true}
	first := b.take(long)
	c.set(local(4, 7, 0)) // the window is closed
	first.Release()
	old := b.bid(Job{Task: Segments})
	turn := b.take(long)
	if turn.Class() != Rested {
		t.Errorf("class %v, want Rested", turn.Class())
	}
	// it stands while someone watches and goes on after, whatever waits for the night
	b.busy.set(true)
	if !turn.Hold() {
		t.Error("goes on beside playback")
	}
	b.busy.set(false)
	if turn.Hold() {
		t.Error("held by work that waits for the window")
	}
	old.waits("old work by day")
	turn.Release()
}

func TestAStandingLongJobGoesOnByDay(t *testing.T) {
	t.Parallel()
	b, c := longBench(t)
	long := Job{Task: Voclean, Asked: local(3, 20, 0), Yields: true, Long: true}
	first := b.take(long)
	c.set(local(4, 7, 0))
	first.Release()
	turn := b.take(long)
	b.bid(Job{Task: Segments}).waits("old work by day")
	added := b.take(Job{Task: Trickplay, Added: local(4, 6, 0)})
	if !turn.Hold() {
		t.Fatal("not held by new work")
	}
	added.Release()
	b.s.mu.Lock()
	b.s.kept = [resources]reservation{}
	b.s.mu.Unlock()
	if turn.Hold() {
		t.Error("the bid for the night keeps it standing by day")
	}
}

func TestTheRestIsBounded(t *testing.T) {
	t.Parallel()
	b, c := longBench(t)
	first := b.take(Job{Task: Voclean, Asked: local(3, 20, 0), Long: true})
	c.set(local(5, 1, 30))
	first.Release()
	if want := local(5, 1, 30).Add(LongRest); !b.s.rest.Equal(want) {
		t.Errorf("rest until %v, want %v", b.s.rest, want)
	}
	// «Run Now» knows no rest
	b.runNow(Voclean)
	if got, _ := b.s.Rank(Job{Task: Voclean, Long: true}); got != Hurried {
		t.Errorf("class %v, want Hurried", got)
	}
}
