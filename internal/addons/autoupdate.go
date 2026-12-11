package addons

import (
	"context"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

// Default timing of AutoUpdate: the first round a few minutes after the
// start, then about every six hours; a round that met playback is tried
// again in half an hour.
const (
	autoFirst  = 10 * time.Minute
	autoEvery  = 6 * time.Hour
	autoJitter = time.Hour
	autoRetry  = 30 * time.Minute
	// autoCheck bounds one update check: a slow one is asked again next round.
	autoCheck = 2 * time.Minute
)

// autoTarget is what AutoUpdate needs of *Manager.
type autoTarget interface {
	List(ctx context.Context) ([]Installed, error)
	Pinned(id string) bool
	CheckUpdate(ctx context.Context, id string, fresh bool) UpdateCheck
	Update(ctx context.Context, id, version string) (Installed, error)
}

// AutoUpdate is «Обновлять дополнения автоматически»: while On says so, the
// server installs the newer releases of the addons by itself, one at a time
// and only while nothing plays. Pinned, local and disabled addons are left
// alone, and so is a release that needs a newer core.
type AutoUpdate struct {
	M autoTarget
	// On reads the admin's setting at every round.
	On func(ctx context.Context) bool
	// Playing: someone is watching or listening now (nil: never).
	Playing func() bool
	// Updated (optional) hears of each update done; from is the old version.
	Updated func(ctx context.Context, in Installed, from string)
	Log     *log.Logger // nil: log.Default()

	// First, Every, Jitter, Retry: the timing (0: the defaults above).
	First, Every, Jitter, Retry time.Duration

	mu     sync.Mutex
	failed map[string]string // id → the version whose update failed, with why
}

func (a *AutoUpdate) logger() *log.Logger {
	if a.Log != nil {
		return a.Log
	}
	return log.Default()
}

func durOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Run does the rounds until ctx ends.
func (a *AutoUpdate) Run(ctx context.Context) {
	wait := durOr(a.First, autoFirst)
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if a.Round(ctx) {
			wait = durOr(a.Retry, autoRetry)
			continue
		}
		wait = durOr(a.Every, autoEvery)
		if j := durOr(a.Jitter, autoJitter); j > 0 {
			wait += rand.N(j)
		}
	}
}

// Round updates what it may now; busy is true when playback stopped it
// (the rest waits for a sooner round).
func (a *AutoUpdate) Round(ctx context.Context) (busy bool) {
	if a.On == nil || !a.On(ctx) {
		return false
	}
	list, err := a.M.List(ctx)
	if err != nil {
		a.logger().Printf("addons: auto-update: list: %v", err)
		return false
	}
	for _, in := range list {
		if ctx.Err() != nil {
			return false
		}
		if !in.Enabled || a.M.Pinned(in.ID) || strings.HasPrefix(strings.TrimSpace(in.Source), LocalPrefix) {
			continue
		}
		if a.playing() {
			return true
		}
		cctx, cancel := context.WithTimeout(ctx, autoCheck)
		c := a.M.CheckUpdate(cctx, in.ID, false)
		cancel()
		// CheckUpdate logs its own failures, once each
		if c.Version == "" || c.NeedsCore || c.Pending || c.Err != nil || a.failedBefore(in.ID, c.Version) {
			continue
		}
		if a.playing() { // the check may have taken a while
			return true
		}
		up, err := a.M.Update(ctx, in.ID, c.Version)
		if err != nil {
			a.fail(in.ID, c.Version, err)
			continue
		}
		a.logger().Printf("addons: auto-updated %s %s → %s", in.ID, in.Version, up.Version)
		if a.Updated != nil {
			a.Updated(ctx, up, in.Version)
		}
	}
	return false
}

func (a *AutoUpdate) playing() bool { return a.Playing != nil && a.Playing() }

// failedBefore: the update to version failed already; it is not tried again
// until a newer release (or a restart), so a broken release does not
// restart the addon every round.
func (a *AutoUpdate) failedBefore(id, version string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.failed[id] == version
}

// fail logs a failed update once per version.
func (a *AutoUpdate) fail(id, version string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failed == nil {
		a.failed = map[string]string{}
	}
	a.failed[id] = version
	a.logger().Printf("addons: auto-update of %s to %s: %v", id, version, err)
}
