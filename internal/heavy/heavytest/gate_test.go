package heavytest

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
)

func TestGate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var held atomic.Bool
	g := &Gate{HoldFunc: held.Load, Items: []int64{7}}
	turn, err := g.Acquire(ctx, heavy.Job{Task: heavy.Trickplay, Item: 7})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Class() != heavy.Viewer || turn.Hold() || turn.Expired() {
		t.Fatalf("playing item: class %d", turn.Class())
	}
	held.Store(true)
	if !turn.Hold() {
		t.Fatal("not held")
	}
	time.AfterFunc(20*time.Millisecond, func() { held.Store(false) })
	if err := turn.Wait(ctx); err != nil || held.Load() {
		t.Fatalf("Wait: %v", err)
	}
	turn.Release()
	if turn.Context().Err() == nil {
		t.Fatal("Release left the context")
	}

	g = &Gate{Grant: make(chan struct{})}
	got := make(chan error, 1)
	go func() {
		_, err := g.Acquire(ctx, heavy.Job{Task: heavy.Loudness, Added: time.Now()})
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("granted without a grant: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	g.Grant <- struct{}{}
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	var changed atomic.Bool
	changed.Store(true)
	if _, err := g.Acquire(ctx, heavy.Job{Task: heavy.Segments, Changed: changed.Load}); !errors.Is(err, heavy.ErrAgain) {
		t.Fatalf("changed: %v", err)
	}
	gone, stop := context.WithCancel(ctx)
	stop()
	if _, err := g.Acquire(gone, heavy.Job{Task: heavy.Vofit}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	seen := g.Seen()
	if len(seen) != 3 || seen[0].Task != heavy.Loudness || seen[1].Task != heavy.Segments {
		t.Fatalf("seen %+v", seen)
	}
	if c, _ := g.Rank(heavy.Job{Task: heavy.Loudness, Added: time.Now()}); c != heavy.Fresh {
		t.Fatalf("rank %d", c)
	}
	if w := g.Window(); w.Mode != "now" {
		t.Fatalf("window %+v", w)
	}
	g.Pass(heavy.Loudness)()
}
