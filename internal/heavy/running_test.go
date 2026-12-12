package heavy

import (
	"testing"
	"time"
)

// Running lists the job that has its turn, with its item; a turn held
// while someone watches is not running, nor is one released.
func TestSchedulerRunning(t *testing.T) {
	b := newBench(t)
	if got := b.s.Running(); len(got) != 0 {
		t.Fatalf("idle: %+v", got)
	}
	j := old(Loudness, time.Hour)
	j.Item = 42
	turn := b.take(j)
	got := b.s.Running()
	if len(got) != 1 || got[0].Task != Loudness || got[0].Item != 42 || got[0].Since.IsZero() {
		t.Fatalf("running = %+v", got)
	}
	b.busy.set(true) // old work stands while someone watches
	if got := b.s.Running(); len(got) != 0 {
		t.Fatalf("held: %+v", got)
	}
	b.busy.set(false)
	b.end(turn, Loudness)
	if got := b.s.Running(); len(got) != 0 {
		t.Fatalf("released: %+v", got)
	}
}
