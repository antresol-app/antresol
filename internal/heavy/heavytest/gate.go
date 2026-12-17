// Package heavytest is a heavy.Gate that a worker's tests drive.
package heavytest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/schedule"
)

// poll is how often a waiting or held job of the fake looks again.
const poll = time.Millisecond

// Gate grants turns as the test says: no queue, no window.
type Gate struct {
	// Grant, when set, lets one job start for each value received (nil: every
	// job starts at once).
	Grant chan struct{}
	// HoldFunc says whether a turn is held (nil: never).
	HoldFunc func() bool
	// Items are what plays: their previews and voice-overs rank as the
	// viewer's.
	Items []int64

	mu   sync.Mutex
	seen []heavy.Job
}

var _ heavy.Gate = (*Gate)(nil)

// Seen are the jobs that asked for a turn, in order.
func (g *Gate) Seen() []heavy.Job {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seen)
}

// Acquire implements heavy.Gate; a waiting job's Changed ends it with
// heavy.ErrAgain, as in the real queue.
func (g *Gate) Acquire(ctx context.Context, j heavy.Job) (heavy.Turn, error) {
	g.mu.Lock()
	g.seen = append(g.seen, j)
	g.mu.Unlock()
	for waiting := g.Grant != nil; waiting && ctx.Err() == nil; {
		select {
		case <-g.Grant:
			waiting = false
		case <-ctx.Done():
		case <-time.After(poll):
			if j.Changed != nil && j.Changed() {
				return nil, heavy.ErrAgain
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	t := &turn{g: g, job: j}
	t.ctx, t.cancel = context.WithCancel(ctx)
	return t, nil
}

// Rank implements heavy.Gate.
func (g *Gate) Rank(j heavy.Job) (heavy.Class, time.Time) {
	class, stamp := heavy.Free(nil).Rank(j)
	switch j.Task {
	case heavy.Trickplay, heavy.Voclean, heavy.Vofit:
		if j.Item != 0 && slices.Contains(g.Items, j.Item) {
			class = heavy.Viewer
		}
	}
	return class, stamp
}

// Ranks implements heavy.Gate.
func (g *Gate) Ranks(jobs []heavy.Job) []heavy.Place {
	out := make([]heavy.Place, len(jobs))
	for i, j := range jobs {
		out[i].Class, out[i].Stamp = g.Rank(j)
	}
	return out
}

// Playing implements heavy.Gate.
func (g *Gate) Playing() []int64 { return slices.Clone(g.Items) }

// Window implements heavy.Gate: none.
func (g *Gate) Window() schedule.Schedule { return heavy.Free(nil).Window() }

// Pass implements heavy.Gate.
func (g *Gate) Pass(string) func() { return func() {} }

type turn struct {
	g      *Gate
	job    heavy.Job
	ctx    context.Context
	cancel context.CancelFunc
}

func (t *turn) Context() context.Context { return t.ctx }
func (t *turn) Hold() bool               { return t.g.HoldFunc != nil && t.g.HoldFunc() }
func (t *turn) Expired() bool            { return false }
func (t *turn) Release()                 { t.cancel() }

// CPU: the fake has no slots.
func (t *turn) CPU() (func() bool, func()) { return t.Hold, func() {} }

// OneThread: the fake's viewer is a title that plays, so someone watches.
func (t *turn) OneThread() bool { return t.Class() == heavy.Viewer }

func (t *turn) Class() heavy.Class {
	class, _ := t.g.Rank(t.job)
	return class
}

func (t *turn) Wait(ctx context.Context) error {
	for {
		if err := t.ctx.Err(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !t.Hold() {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-t.ctx.Done():
		case <-time.After(poll):
		}
	}
}
