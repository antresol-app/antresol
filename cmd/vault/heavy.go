package main

import (
	"context"
	"database/sql"
	"log"

	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/progress"
)

// newHeavy is the one queue of the heavy background tasks and what plays now.
// The optimizer's own windows become the shared one (while none was ever
// saved), the saved window is put in force, and prog tells of the titles
// playing; onPlaying (nil: nothing) hears of each one newly playing. busy
// says when the work stands still.
//
// It runs before the optimizer's worker and the API do: a save of the
// optimizer's settings drops the windows it had. Errors are logged, never
// fatal.
func newHeavy(ctx context.Context, db *sql.DB, busy func() bool, prog *progress.Store, onPlaying func()) (*heavy.Scheduler, *heavy.Players) {
	if err := heavy.MoveOptimizerWindows(ctx, db); err != nil {
		log.Printf("heavy tasks: moving the optimizer's windows: %v", err)
	}
	window, err := heavy.LoadWindow(ctx, db)
	if err != nil {
		log.Printf("heavy tasks: window: %v (using none)", err)
	}
	players := &heavy.Players{Next: prog.EpisodeAfter, OnChange: onPlaying}
	prog.OnPlayed = players.Touch
	queue := &heavy.Scheduler{Busy: busy, Players: players}
	queue.SetWindow(window)
	return queue, players
}
