package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
)

func TestUILanguageFollowsTheProfile(t *testing.T) {
	t.Parallel()
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.DB = db })
	get := func() map[string]string {
		var m map[string]string
		w := e.do("GET", "/api/me/ui-language", "", e.admin)
		if w.Code != 200 {
			t.Fatalf("get %d %s", w.Code, w.Body)
		}
		json.Unmarshal(w.Body.Bytes(), &m)
		return m
	}
	// no choice: none, the apps follow the device
	if m := get(); m["language"] != "" || m["effective"] != "" {
		t.Fatalf("default %v", m)
	}
	// the audio languages do not choose the interface's
	if w := e.do("PUT", "/api/me/playback-prefs", `{"audioLangs":["ru","en"],"subMode":"off","subLangs":[],"subSize":"m","subBackground":"translucent"}`, e.admin); w.Code != 200 {
		t.Fatalf("prefs %d %s", w.Code, w.Body)
	}
	if m := get(); m["effective"] != "" {
		t.Fatalf("from prefs %v", m)
	}
	// an explicit choice wins; "" goes back
	if w := e.do("PUT", "/api/me/ui-language", `{"language":"ru"}`, e.admin); w.Code != 200 {
		t.Fatalf("put %d %s", w.Code, w.Body)
	}
	if m := get(); m["language"] != "ru" || m["effective"] != "ru" {
		t.Fatalf("chosen %v", m)
	}
	if w := e.do("PUT", "/api/me/ui-language", `{"language":"de"}`, e.admin); w.Code != 400 {
		t.Fatalf("unknown %d", w.Code)
	}
	e.do("PUT", "/api/me/ui-language", `{"language":""}`, e.admin)
	if m := get(); m["language"] != "" || m["effective"] != "" {
		t.Fatalf("reset %v", m)
	}
}

// A profile without a chosen language is spoken to, in work done without
// its request (addons, the guide), in its device's language: the one its
// signed-in requests state, not its first audio language.
func TestUILanguageWithoutAChoiceIsTheDevices(t *testing.T) {
	t.Parallel()
	seen := &i18n.Seen{}
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.DB = db; d.DeviceLanguages = seen })
	var uid int64
	if err := e.db.QueryRow(`SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	// Russian audio first, an English iPhone
	e.do("PUT", "/api/me/playback-prefs", `{"audioLangs":["ru","en"],"subMode":"off","subLangs":[],"subSize":"m","subBackground":"translucent"}`, e.admin)
	if l, ok := seen.Of(uid); ok {
		t.Fatalf("a request without Accept-Language noted %q", l)
	}
	if w := e.do("GET", "/api/me/ui-language", "", e.admin, "Accept-Language", "en-US,en;q=0.9"); w.Code != 200 {
		t.Fatalf("get %d", w.Code)
	}
	if l, _ := seen.Of(uid); l != "en" {
		t.Fatalf("device language %q, want en", l)
	}
	h := &lib{Deps: Deps{DB: e.db, DeviceLanguages: seen}}
	if c, eff, err := h.effectiveUILanguage(context.Background(), uid); err != nil || c != "" || eff != "en" {
		t.Fatalf("without a request: %q %q %v", c, eff, err)
	}
	// the profile's own request speaks for its device
	var ctx context.Context
	i18n.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).
		ServeHTTP(httptest.NewRecorder(), withAcceptLanguage(httptest.NewRequest("GET", "/", nil), "ru-RU"))
	if _, eff, _ := h.effectiveUILanguage(auth.WithUser(ctx, auth.User{ID: uid}), uid); eff != "ru" {
		t.Fatalf("own request: %q", eff)
	}
	// another profile's request does not
	if _, eff, _ := h.effectiveUILanguage(auth.WithUser(ctx, auth.User{ID: uid + 100}), uid); eff != "en" {
		t.Fatalf("someone else's request: %q", eff)
	}
	a := &addonsAPI{db: e.db, seen: seen}
	if langs, _, err := a.profileLanguages(context.Background()); err != nil || langs[uid] != "en" {
		t.Fatalf("addons see %q %v", langs[uid], err)
	}
	// a choice still wins
	e.do("PUT", "/api/me/ui-language", `{"language":"ru"}`, e.admin)
	if _, eff, _ := h.effectiveUILanguage(context.Background(), uid); eff != "ru" {
		t.Fatalf("chosen: %q", eff)
	}
}

func withAcceptLanguage(r *http.Request, v string) *http.Request {
	r.Header.Set("Accept-Language", v)
	return r
}
