package heavy

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/db/dbtest"
	"github.com/antresol-app/antresol/internal/schedule"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

var always = schedule.Schedule{Mode: "now", Windows: []schedule.Window{}}

func TestLoadAndSaveWindow(t *testing.T) {
	ctx, d := context.Background(), openDB(t)
	load := func() schedule.Schedule {
		t.Helper()
		s, err := LoadWindow(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := load(); !reflect.DeepEqual(s, always) {
		t.Fatalf("nothing saved: %+v", s)
	}
	if err := SaveWindow(ctx, d, night); err != nil {
		t.Fatal(err)
	}
	if s := load(); !reflect.DeepEqual(s, night) {
		t.Fatalf("saved: %+v", s)
	}
	if err := SaveWindow(ctx, d, schedule.Schedule{Mode: "windows"}); err == nil {
		t.Fatal("saved windows mode without windows")
	}
	if s := load(); !reflect.DeepEqual(s, night) {
		t.Fatalf("after the refusal: %+v", s)
	}
	if err := SaveWindow(ctx, d, schedule.Schedule{Mode: "now"}); err != nil {
		t.Fatal(err)
	}
	raw, _, err := db.GetSetting(ctx, d, WindowKey)
	if err != nil || !strings.Contains(raw, `"windows":[]`) {
		t.Fatalf("stored %q, %v: the windows are a list", raw, err)
	}
	if err := db.PutSetting(ctx, d, WindowKey, `{"mode":"now","windows":null}`); err != nil {
		t.Fatal(err)
	}
	if s := load(); s.Windows == nil {
		t.Fatal("nil windows")
	}
	if err := db.PutSetting(ctx, d, WindowKey, `{`); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadWindow(ctx, d); err == nil || !reflect.DeepEqual(s, always) {
		t.Fatalf("a broken row: %+v %v", s, err)
	}
}

func TestMoveOptimizerWindows(t *testing.T) {
	ctx := context.Background()
	optimizer := func(t *testing.T, d *sql.DB, s schedule.Schedule) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"auto": true, "schedule": s})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PutSetting(ctx, d, "optimize", string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	move := func(t *testing.T, d *sql.DB) {
		t.Helper()
		if err := MoveOptimizerWindows(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	stored := func(t *testing.T, d *sql.DB) (schedule.Schedule, bool) {
		t.Helper()
		var s schedule.Schedule
		found, err := db.GetJSON(ctx, d, WindowKey, &s)
		if err != nil {
			t.Fatal(err)
		}
		return s, found
	}

	t.Run("moves once", func(t *testing.T) {
		d := openDB(t)
		optimizer(t, d, night)
		move(t, d)
		if s, found := stored(t, d); !found || !reflect.DeepEqual(s, night) {
			t.Fatalf("moved: %+v %v", s, found)
		}
		other := schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{1}, From: "02:00", To: "03:00"}}}
		optimizer(t, d, other)
		move(t, d)
		if s, _ := stored(t, d); !reflect.DeepEqual(s, night) {
			t.Fatalf("moved again: %+v", s)
		}
	})
	t.Run("never over a saved window", func(t *testing.T) {
		d := openDB(t)
		if err := SaveWindow(ctx, d, always); err != nil {
			t.Fatal(err)
		}
		optimizer(t, d, night)
		move(t, d)
		if s, _ := stored(t, d); !reflect.DeepEqual(s, always) {
			t.Fatalf("overwritten: %+v", s)
		}
	})
	for name, source := range map[string]string{
		"mode now":       `{"schedule":{"mode":"now","windows":[{"days":[1],"from":"01:00","to":"02:00"}]}}`,
		"invalid window": `{"schedule":{"mode":"windows","windows":[{"days":[1],"from":"25:00","to":"02:00"}]}}`,
		"no windows":     `{"schedule":{"mode":"windows","windows":[]}}`,
		"no schedule":    `{"auto":true}`,
		"broken":         `{"schedule":`,
		"no row":         "",
	} {
		t.Run(name, func(t *testing.T) {
			d := openDB(t)
			if source != "" {
				if err := db.PutSetting(ctx, d, "optimize", source); err != nil {
					t.Fatal(err)
				}
			}
			move(t, d)
			if s, found := stored(t, d); found {
				t.Fatalf("saved %+v", s)
			}
		})
	}
}
