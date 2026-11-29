package heavy

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/schedule"
)

// WindowKey is the settings row that holds the backlog's window.
const WindowKey = "heavy_window"

// optimizerKey is the settings row of the media optimizer, which had a
// schedule of its own before the shared window.
const optimizerKey = "optimize"

// LoadWindow reads the window; mode now (no window) when none was saved or
// the row cannot be read (with the error). The windows are never nil: the web
// app reads them as a list.
func LoadWindow(ctx context.Context, q db.Querier) (schedule.Schedule, error) {
	none := schedule.Schedule{Mode: "now", Windows: []schedule.Window{}}
	s := none
	if _, err := db.GetJSON(ctx, q, WindowKey, &s); err != nil {
		return none, err
	}
	if s.Windows == nil {
		s.Windows = []schedule.Window{}
	}
	return s, nil
}

// SaveWindow validates s and stores it.
func SaveWindow(ctx context.Context, q db.Querier, s schedule.Schedule) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if s.Windows == nil {
		s.Windows = []schedule.Window{}
	}
	return db.PutJSON(ctx, q, WindowKey, s)
}

// MoveOptimizerWindows saves the optimizer's own windows as the shared one
// while no shared window was ever saved. Anything but valid windows (mode
// now, an unreadable row) leaves it unset.
func MoveOptimizerWindows(ctx context.Context, conn *sql.DB) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, saved, err := db.GetSetting(ctx, tx, WindowKey); err != nil || saved {
		return err
	}
	raw, found, err := db.GetSetting(ctx, tx, optimizerKey)
	if err != nil || !found {
		return err
	}
	var old struct {
		Schedule schedule.Schedule `json:"schedule"`
	}
	if json.Unmarshal([]byte(raw), &old) != nil || old.Schedule.Mode != "windows" || old.Schedule.Validate() != nil {
		return nil
	}
	if err := SaveWindow(ctx, tx, old.Schedule); err != nil {
		return err
	}
	return tx.Commit()
}
