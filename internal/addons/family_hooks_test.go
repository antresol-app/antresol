package addons

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/addonkit"
)

var familyHooks = []string{"family.of", "family.adopt", "family.recent"}

// forAdults opens addon id to the profiles that are not admins (access
// "adults"): the Family is never an admin.
func forAdults(tg *hookTarget, id string) {
	in := tg.ins[id]
	in.Manifest.Access = "adults"
	tg.ins[id] = in
}

func TestManifestAcceptsFamilyHooks(t *testing.T) {
	with := func(hooks string) string {
		return strings.Replace(validJSON(), `"permissions"`, `"hooks":[`+hooks+`],"permissions"`, 1)
	}
	m, err := ParseManifest([]byte(with(`"family.of","family.adopt","family.recent"`)))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range familyHooks {
		if !m.Answers(h) || !knownHook(h) {
			t.Errorf("%s: answers %v, known %v", h, m.Answers(h), knownHook(h))
		}
	}
	// each alone, and none of them needs another
	for _, h := range familyHooks {
		if _, err := ParseManifest([]byte(with(`"` + h + `"`))); err != nil {
			t.Errorf("%s alone: %v", h, err)
		}
	}
	if _, err := ParseManifest([]byte(with(`"family.of","family.of"`))); err == nil {
		t.Error("a repeated family.of is accepted")
	}
	if _, err := ParseManifest([]byte(with(`"family.nope"`))); err == nil {
		t.Error("an unknown family.* hook is accepted")
	}
}

// family.of and family.adopt have 3 s; family.recent is a shelf's hook
// and has 500 ms, like home.continue.
func TestFamilyHooksTimeouts(t *testing.T) {
	for hook, want := range map[string]time.Duration{
		"family.of":     3 * time.Second,
		"family.adopt":  3 * time.Second,
		"family.recent": 500 * time.Millisecond,
	} {
		if got := HookTimeout(hook); got != want {
			t.Errorf("HookTimeout(%s) = %v, want %v", hook, got, want)
		}
		if got := hookDeadline(context.Background(), hook, nil); got != want {
			t.Errorf("hookDeadline(%s) = %v, want %v", hook, got, want)
		}
	}
}

// family.recent runs on every addon that answers it at once, under its
// hard 500 ms: a slow addon is left out and does not hold the others.
func TestFamilyRecentLeavesOutSlowAddon(t *testing.T) {
	h, tg := newHooks(t)
	hookAddon(t, tg, "fast", `{"family.recent": {"body": {"cards": [{"key":"f1","uid":"a","kind":"series","tmdbId":1,"updatedAt":"2026-12-05T10:00:00Z"}]}}}`, familyHooks, true)
	hookAddon(t, tg, "slow", `{"family.recent": {"delayMs": 3000, "body": {"cards": [{"key":"s1","uid":"a","kind":"movie","tmdbId":2,"updatedAt":"2026-12-06T10:00:00Z"}]}}}`, familyHooks, true)
	forAdults(tg, "fast")
	forAdults(tg, "slow")
	who := addonkit.User{ID: 7, UID: "fam", Name: "Семья", Lang: "ru"}

	t0 := time.Now()
	got := h.FamilyRecent(context.Background(), who, addonkit.FamilyRecentRequest{UIDs: []string{"a"}, Since: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)})
	if d := time.Since(t0); d > 1500*time.Millisecond {
		t.Fatalf("FamilyRecent took %v: the slow addon was waited for", d)
	}
	if len(got) != 1 || got[0].Key != "f1" || got[0].UID != "a" {
		t.Fatalf("cards = %+v", got)
	}
	// the viewer is the header's profile; the body is the request
	cs := calls(t, tg, "fast")
	if len(cs) != 1 || cs[0].Name != "family.recent" || !strings.Contains(cs[0].User, `"uid":"fam"`) {
		t.Fatalf("calls = %+v", cs)
	}
	var body addonkit.FamilyRecentRequest
	if err := json.Unmarshal(cs[0].Body, &body); err != nil || !slices.Equal(body.UIDs, []string{"a"}) || body.Since.Year() != 2026 {
		t.Fatalf("body = %s: %v", cs[0].Body, err)
	}
}

// What the Family may see is the core's rule: only cards of the asked
// profiles stay, newest first with the addon each came from; an addon the
// viewer has no access to is not asked, and nobody to ask is no call.
func TestFamilyRecentKeepsOnlyAskedProfiles(t *testing.T) {
	h, tg := newHooks(t)
	hookAddon(t, tg, "alpha", `{"family.recent": {"body": {"cards": [
		{"key":"a1","uid":"a","kind":"series","tmdbId":1,"updatedAt":"2026-12-04T10:00:00Z"},
		{"key":"hidden","uid":"h","kind":"series","tmdbId":3,"updatedAt":"2026-12-06T10:00:00Z"},
		{"key":"nobody","kind":"series","tmdbId":4,"updatedAt":"2026-12-06T11:00:00Z"}]}}}`, familyHooks, true)
	hookAddon(t, tg, "beta", `{"family.recent": {"body": {"cards": [{"key":"b1","uid":"b","kind":"movie","tmdbId":2,"updatedAt":"2026-12-05T10:00:00Z"}]}}}`, familyHooks, true)
	hookAddon(t, tg, "admins", `{"family.recent": {"body": {"cards": [{"key":"x","uid":"a","kind":"movie","tmdbId":9,"updatedAt":"2026-12-06T10:00:00Z"}]}}}`, familyHooks, true)
	forAdults(tg, "alpha")
	forAdults(tg, "beta")
	who := addonkit.User{ID: 7, UID: "fam", Name: "Семья"}
	req := addonkit.FamilyRecentRequest{UIDs: []string{"a", "b"}}

	cards := h.FamilyRecentCards(context.Background(), who, req)
	var keys []string
	for _, c := range cards {
		keys = append(keys, c.AddonID+":"+c.Card.Key)
	}
	if want := []string{"beta:b1", "alpha:a1"}; !slices.Equal(keys, want) {
		t.Fatalf("cards = %v, want %v", keys, want)
	}
	if got := h.FamilyRecent(context.Background(), who, req); len(got) != 2 || got[0].Key != "b1" || got[1].Key != "a1" {
		t.Fatalf("FamilyRecent = %+v", got)
	}
	if cs := calls(t, tg, "admins"); len(cs) != 0 {
		t.Fatalf("an admins-only addon was asked for the Family: %+v", cs)
	}

	// a card of no profile is dropped even when the list names "" by mistake
	if got := h.FamilyRecent(context.Background(), who, addonkit.FamilyRecentRequest{UIDs: []string{"", "a", "b"}}); len(got) != 2 {
		t.Fatalf("an empty uid let a card through: %+v", got)
	}

	before := len(calls(t, tg, "alpha"))
	if got := h.FamilyRecent(context.Background(), who, addonkit.FamilyRecentRequest{}); len(got) != 0 {
		t.Fatalf("no profiles: %+v", got)
	}
	if n := len(calls(t, tg, "alpha")); n != before {
		t.Fatalf("no profiles asked, yet %d calls were made", n-before)
	}
}

// family.of: the places of the asked profiles, one each (the newest);
// a place of a profile that was not asked is dropped whatever the addon
// sends. The hook runs for no profile.
func TestFamilyOfKeepsOnlyAskedProfiles(t *testing.T) {
	h, tg := newHooks(t)
	hookAddon(t, tg, "online", `{"family.of": {"body": {"places": [
		{"uid":"a","season":1,"episode":2,"positionMs":43000,"durationMs":3000000,"updatedAt":"2026-12-05T10:00:00Z"},
		{"uid":"a","season":1,"episode":3,"positionMs":0,"durationMs":3000000,"next":true,"updatedAt":"2026-12-06T10:00:00Z"},
		{"uid":"hidden","season":2,"episode":1,"positionMs":5000,"updatedAt":"2026-12-06T10:00:00Z"},
		{"uid":"","season":1,"episode":1}]}}}`, familyHooks, true)
	got, err := h.FamilyOf(context.Background(), "online", addonkit.FamilyOfRequest{Kind: "series", TMDBID: 1399, UIDs: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].UID != "a" || got[0].Episode != 3 || !got[0].Next {
		t.Fatalf("places = %+v", got)
	}
	cs := calls(t, tg, "online")
	if len(cs) != 1 || cs[0].Name != "family.of" || cs[0].User != "" {
		t.Fatalf("calls = %+v", cs)
	}
	var body addonkit.FamilyOfRequest
	if err := json.Unmarshal(cs[0].Body, &body); err != nil || body.Kind != "series" || body.TMDBID != 1399 || !slices.Equal(body.UIDs, []string{"a", "b"}) {
		t.Fatalf("body = %s: %v", cs[0].Body, err)
	}

	// nobody to ask: no call; an addon without the hook (404) and a failure
	if got, err := h.FamilyOf(context.Background(), "online", addonkit.FamilyOfRequest{Kind: "movie", TMDBID: 603}); err != nil || len(got) != 0 {
		t.Fatalf("no profiles: %+v %v", got, err)
	}
	if n := len(calls(t, tg, "online")); n != 1 {
		t.Fatalf("no profiles asked, yet %d calls", n)
	}
	hookAddon(t, tg, "plain", `{}`, familyHooks, true)
	if got, err := h.FamilyOf(context.Background(), "plain", addonkit.FamilyOfRequest{Kind: "movie", TMDBID: 603, UIDs: []string{"a"}}); err != nil || len(got) != 0 {
		t.Fatalf("404: %+v %v", got, err)
	}
	hookAddon(t, tg, "broken", `{"family.of": {"status": 500}}`, familyHooks, true)
	if _, err := h.FamilyOf(context.Background(), "broken", addonkit.FamilyOfRequest{Kind: "movie", TMDBID: 603, UIDs: []string{"a"}}); !errors.Is(err, ErrHookFailed) {
		t.Fatalf("500: %v", err)
	}
}

// family.adopt is one profile taking a place over: its header is that
// profile, a 409 is the addon's refusal.
func TestFamilyAdoptHeaderAndRefusal(t *testing.T) {
	h, tg := newHooks(t)
	hookAddon(t, tg, "online", `{"family.adopt": {"status": 204}}`, familyHooks, true)
	who := addonkit.User{ID: 4, UID: "tv", Name: "Проектор"}
	pos := 43.5
	err := h.FamilyAdopt(context.Background(), "online", who, addonkit.FamilyAdoptRequest{Kind: "series", TMDBID: 1399, FromUID: "a", Season: 1, Episode: 2, PositionSec: &pos, Ref: "r"})
	if err != nil {
		t.Fatal(err)
	}
	cs := calls(t, tg, "online")
	if len(cs) != 1 || cs[0].Name != "family.adopt" || !strings.Contains(cs[0].User, `"uid":"tv"`) {
		t.Fatalf("calls = %+v", cs)
	}
	var body addonkit.FamilyAdoptRequest
	if err := json.Unmarshal(cs[0].Body, &body); err != nil || body.FromUID != "a" || body.PositionSec == nil || *body.PositionSec != 43.5 || body.Ref != "r" {
		t.Fatalf("body = %s: %v", cs[0].Body, err)
	}

	hookAddon(t, tg, "no", `{"family.adopt": {"status": 409, "body": {"error": "Источник недоступен"}}}`, familyHooks, true)
	var ref *HookRefusal
	if err := h.FamilyAdopt(context.Background(), "no", who, addonkit.FamilyAdoptRequest{Kind: "movie", TMDBID: 603}); !errors.As(err, &ref) || ref.Message != "Источник недоступен" {
		t.Fatalf("409: %v", err)
	}
}
