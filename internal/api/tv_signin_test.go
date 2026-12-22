package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db/dbtest"
)

// tvRemember reads «Вход на ТВ» the way a TV does, with no session.
func tvRemember(t *testing.T, e *env) (remember bool, w *httptest.ResponseRecorder) {
	t.Helper()
	w = e.do("GET", "/api/auth/tv-signin", "", nil)
	if w.Code != 200 {
		t.Fatalf("tv-signin %d %s", w.Code, w.Body)
	}
	got := decodeJSON[map[string]bool](t, w.Body.Bytes())
	if len(got) != 1 {
		t.Fatalf("tv-signin carries more than the setting: %s", w.Body)
	}
	v, ok := got["tvRememberProfiles"]
	if !ok {
		t.Fatalf("no tvRememberProfiles in %s", w.Body)
	}
	return v, w
}

// A fresh server asks at every change of profile; the answer is public and
// never kept by a cache (a TV asks again after the admin changes it).
func TestTVSignInDefaultsToAsk(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup() // a server in use; the TV has no session of its own
	got, w := tvRemember(t, e)
	if got {
		t.Fatalf("a fresh server remembers: %s", w.Body)
	}
	if w.Body.String() != "{\"tvRememberProfiles\":false}\n" {
		t.Fatalf("body %q", w.Body)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q", cc)
	}
}

// The admin's PUT /api/settings turns it on and off, through ApplySettings
// as the server wires it; a PUT of other settings leaves it as it is.
func TestTVSignInFollowsSettings(t *testing.T) {
	t.Parallel()
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	st, ss := auth.NewStore(d), auth.NewSessions(d)
	var sw TVSignInSwitch
	e := &env{db: d, t: t, store: st, h: NewRouter(Deps{Users: st, Sessions: ss, DB: d,
		ApplySettings: sw.Apply, TVRememberProfiles: sw.Remember})}
	admin := e.setup()

	put := func(body string, want bool) {
		t.Helper()
		w := e.do("PUT", "/api/settings", body, admin)
		if w.Code != 200 {
			t.Fatalf("PUT %s: %d %s", body, w.Code, w.Body)
		}
		if got := decodeJSON[struct {
			TVRememberProfiles *bool `json:"tvRememberProfiles"`
		}](t, w.Body.Bytes()); got.TVRememberProfiles == nil || *got.TVRememberProfiles != want {
			t.Fatalf("PUT %s: the settings say %v", body, got.TVRememberProfiles)
		}
		if got, w := tvRemember(t, e); got != want {
			t.Fatalf("PUT %s: tv-signin says %v: %s", body, got, w.Body)
		}
	}
	put(`{"tvRememberProfiles":true}`, true)
	put(`{"remoteQuality":"720"}`, true) // another setting does not reset it
	put(`{"tvRememberProfiles":false}`, false)
	put(`{"tvRememberProfiles":true}`, true)
	put(`{"tvRememberProfiles":false}`, false)
}

// TVSignInSwitch asks until the settings say remember; Deps without it (a
// server that never wired it) ask too.
func TestTVSignInSwitch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var s TVSignInSwitch
	if s.Remember(ctx) {
		t.Fatal("a new switch remembers")
	}
	s.Apply(AppSettings{TVRememberProfiles: true})
	if !s.Remember(ctx) {
		t.Fatal("not remembering with the setting on")
	}
	s.Apply(AppSettings{})
	if s.Remember(ctx) {
		t.Fatal("remembering with the setting off")
	}

	e := newEnv(t) // Deps{Users, Sessions}: TVRememberProfiles is nil
	if got, w := tvRemember(t, e); got {
		t.Fatalf("no switch wired: %s", w.Body)
	}
}
