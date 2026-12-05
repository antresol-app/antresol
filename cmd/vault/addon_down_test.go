package main

import (
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/notify"
)

// The supervisor's statuses become the watch's calls: a crash starts the
// ten minutes, a restart under way does not end them, running, stopped and
// incompatible do.
func TestAddonDownStatus(t *testing.T) {
	var started, stopped int
	w := &notify.AddonWatch{After: func(time.Duration, func()) func() bool {
		started++
		return func() bool { stopped++; return true }
	}}
	feed := addonDownStatus(w)
	feed("dl", addons.StatusCrashed)
	feed("dl", addons.StatusStarting)
	feed("dl", addons.StatusCrashed)
	if started != 1 || stopped != 0 {
		t.Fatalf("crash, restart, crash: %d started, %d stopped; want one timer still running", started, stopped)
	}
	// coming back ends them; so does stopping and not fitting, each of a new crash
	for i, st := range []addons.Status{addons.StatusRunning, addons.StatusStopped, addons.StatusIncompatible, addons.StatusRunning} {
		feed("dl", st)
		if started != i+1 || stopped != i+1 {
			t.Fatalf("%s: %d started, %d stopped, want %d of each", st, started, stopped, i+1)
		}
		feed("dl", addons.StatusCrashed)
	}
	// an addon nothing waits for that is running is no call
	feed("other", addons.StatusRunning)
	if stopped != 4 {
		t.Fatalf("stopped %d", stopped)
	}
}

func TestAddonDisplayName(t *testing.T) {
	for _, c := range []struct {
		in   addons.Installed
		want string
	}{
		{addons.Installed{ID: "dl", Manifest: addons.Manifest{Name: addons.Text{RU: "Каталог", EN: "Catalog"}}}, "Каталог"},
		{addons.Installed{ID: "dl", Manifest: addons.Manifest{Name: addons.Text{EN: "Catalog"}}}, "Catalog"},
		{addons.Installed{ID: "dl"}, "dl"},
	} {
		if got := addonDisplayName(c.in); got != c.want {
			t.Errorf("%+v: %q, want %q", c.in, got, c.want)
		}
	}
}
