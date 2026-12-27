package addons

import (
	"context"
	"testing"
	"time"

	"github.com/antresol-app/antresol/addonkit"
)

var offersHooks = []string{"ways.offers"}

func TestWayOffersTimeoutAndManifest(t *testing.T) {
	if got := HookTimeout("ways.offers"); got != 1500*time.Millisecond {
		t.Errorf("HookTimeout = %v", got)
	}
	if !knownHook("ways.offers") {
		t.Error("ways.offers is not a known hook")
	}
}

// Addons that are on, running, declare the hook and are open to the profile
// are asked, in addon-id order; a kid asks none.
func TestWayOffersAsksOnlyWhoItMay(t *testing.T) {
	h, tg := newHooks(t)
	answer := `{"ways.offers": {"body": {"offers": []}}}`
	hookAddon(t, tg, "open", answer, offersHooks, true)
	hookAddon(t, tg, "admins", answer, offersHooks, true)
	hookAddon(t, tg, "stopped", answer, offersHooks, false)
	hookAddon(t, tg, "other", answer, []string{"disk.usage"}, true)
	forAdults(tg, "open")
	forAdults(tg, "stopped")
	forAdults(tg, "other")
	in := tg.ins["open"]
	in.Manifest.Name = addonkit.Text{RU: "Открытое", EN: "Open"}
	tg.ins["open"] = in
	req := addonkit.OffersRequest{Kind: "movie", TMDBID: 7}

	got, late := h.WayOffers(context.Background(), addonkit.User{ID: 2, UID: "a"}, req)
	if len(got) != 1 || got[0].AddonID != "open" || got[0].Name.EN != "Open" || late {
		t.Errorf("an adult: %+v late %v", got, late)
	}
	got, _ = h.WayOffers(context.Background(), addonkit.User{ID: 1, UID: "b", IsAdmin: true}, req)
	if len(got) != 2 || got[0].AddonID != "admins" || got[1].AddonID != "open" {
		t.Errorf("an admin: %+v", got)
	}
	if got, _ = h.WayOffers(context.Background(), addonkit.User{ID: 3, UID: "k", IsKid: true}, req); got != nil {
		t.Errorf("a kid: %+v", got)
	}
}

// A late addon makes the answer incomplete and is asked again next time: the
// hook has no down period.
func TestWayOffersLateAddonIsNotDown(t *testing.T) {
	h, tg := newHooks(t)
	hookAddon(t, tg, "fast", `{"ways.offers": {"body": {"offers": []}}}`, offersHooks, true)
	hookAddon(t, tg, "slow", `{"ways.offers": {"delayMs": 2000, "body": {"offers": []}}}`, offersHooks, true)
	h.timeouts = map[string]time.Duration{"ways.offers": 300 * time.Millisecond}
	who := addonkit.User{ID: 1, UID: "a", IsAdmin: true}
	req := addonkit.OffersRequest{Kind: "movie", TMDBID: 7}

	for i := range 2 {
		got, late := h.WayOffers(context.Background(), who, req)
		if len(got) != 1 || got[0].AddonID != "fast" || !late {
			t.Fatalf("call %d: %+v late %v", i, got, late)
		}
		if h.isDown(downKey("slow", "ways.offers")) {
			t.Fatal("the late addon counts as down")
		}
	}
	if n := len(calls(t, tg, "slow")); n != 2 {
		t.Errorf("the late addon was asked %d times", n)
	}
}
