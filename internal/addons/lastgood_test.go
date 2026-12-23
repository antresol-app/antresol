package addons

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/antresol-app/antresol/addonkit"
)

// A late or cooling shelf hook gives the addon's last answer to the same
// profile, for a day, until the addon stops or changes version.
func TestShelfHookServesLastGoodAnswer(t *testing.T) {
	h, tg := newHooks(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	hooks := []string{"home.continue"}
	fast := `{"home.continue": {"body": {"cards": [{"key":"a"}]}}}`
	slow := `{"home.continue": {"delayMs": 3000, "body": {"cards": []}}}`
	hookAddon(t, tg, "alpha", fast, hooks, true)
	anna := addonkit.User{ID: 1, UID: "anna", Lang: "ru"}
	ask := func(u addonkit.User) string {
		var got string
		h.EachShelf(context.Background(), "home.continue", u, nil, nil, func(_ string, raw json.RawMessage) { got = string(raw) })
		return got
	}
	good := ask(anna)
	if good == "" {
		t.Fatal("no answer")
	}
	// the same addon, now too slow for the hook
	restart := func() {
		tg.sup.Stop("alpha")
		hookAddon(t, tg, "alpha", slow, hooks, true)
	}
	restart() // h does not hear of it: no OnStatus listener here
	if got := ask(anna); got != good {
		t.Fatalf("late: %q, want %q", got, good)
	}
	if got := ask(anna); got != good {
		t.Fatalf("cooling: %q", got)
	}
	for name, u := range map[string]addonkit.User{
		"profile":  {ID: 2, UID: "boris", Lang: "ru"},
		"history":  {ID: 1, UID: "anna", Lang: "ru", History: &addonkit.History{ID: 9, UID: "h"}},
		"limit":    {ID: 1, UID: "anna", Lang: "ru", MaxRating: "12+"},
		"language": {ID: 1, UID: "anna", Lang: "en"},
	} {
		if got := ask(u); got != "" {
			t.Errorf("another %s got %q", name, got)
		}
	}
	in := tg.ins["alpha"]
	in.Version = "1.0.1"
	tg.ins["alpha"] = in
	if got := ask(anna); got != "" {
		t.Fatalf("after an update: %q", got)
	}
	in.Version = "1.0.0"
	tg.ins["alpha"] = in
	now = now.Add(25 * time.Hour)
	h.StatusChanged("alpha", StatusRunning) // the down period over, the answer a day old
	if got := ask(anna); got != "" {
		t.Fatalf("a day old: %q", got)
	}
	now = now.Add(-25 * time.Hour)
	if got := ask(anna); got != good {
		t.Fatalf("within the day: %q", got)
	}
	h.StatusChanged("alpha", StatusStopped)
	if got := ask(anna); got != "" {
		t.Fatalf("after a stop: %q", got)
	}
}

func TestShelfAnswersAreBounded(t *testing.T) {
	h := &Hooks{}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	for i := range lastGoodMax + 10 {
		now = now.Add(time.Second)
		h.keepGood(lastGoodKey{addon: "a", user: string(rune(1000 + i))}, "1", json.RawMessage(`{}`))
	}
	if len(h.good) != lastGoodMax {
		t.Fatalf("kept %d", len(h.good))
	}
	if h.lastGood(lastGoodKey{addon: "a", user: string(rune(1000))}, "1") != nil {
		t.Fatal("the oldest stays")
	}
}
