package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// withMinProto sets the lowest level of one platform for a test.
func withMinProto(t *testing.T, platform string, min int) {
	t.Helper()
	old, had := minClientProto[platform]
	minClientProto[platform] = min
	t.Cleanup(func() {
		if had {
			minClientProto[platform] = old
		} else {
			delete(minClientProto, platform)
		}
	})
}

func TestParseClientHeader(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in       string
		platform string
		proto    int
		ok       bool
	}{
		{"androidtv/1.4.2 proto=3", "androidtv", 3, true},
		{"ios/2.0 (build 7) proto=1", "ios", 1, true},
		{"  Android/1.0   proto=2 ", "android", 2, true},
		{"android/1.0", "", 0, false},
		{"android/1.0 proto=x", "", 0, false},
		{"android/1.0 proto=-1", "", 0, false},
		{"proto=2", "", 0, false},
		{"", "", 0, false},
	} {
		p, n, ok := parseClientHeader(c.in)
		if p != c.platform || n != c.proto || ok != c.ok {
			t.Errorf("%q: %q %d %v, want %q %d %v", c.in, p, n, ok, c.platform, c.proto, c.ok)
		}
	}
}

func clientCall(path, header string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", path, nil)
	if header != "" {
		r.Header.Set(clientHeader, header)
	}
	NewRouter(Deps{}).ServeHTTP(w, r)
	return w
}

// An app below its platform's lowest level gets 426 client_too_old on any
// API call, with the level it has and the one it needs.
func TestClientTooOldRefused(t *testing.T) {
	withMinProto(t, "androidtv", 5)
	w := clientCall("/api/me", "androidtv/1.0.0 proto=4")
	if w.Code != http.StatusUpgradeRequired {
		t.Fatalf("code %d %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "client_too_old" || body["platform"] != "androidtv" || body["proto"] != float64(4) || body["min"] != float64(5) {
		t.Fatalf("body %s", w.Body)
	}
}

// At or above the level, without the header (a browser, Jellyfin clients,
// builds before the header), with a platform the server does not list, and
// outside /api/ nothing is refused.
func TestClientNotRefused(t *testing.T) {
	withMinProto(t, "androidtv", 5)
	for _, c := range []struct{ path, header string }{
		{"/api/me", "androidtv/1.0.0 proto=5"},
		{"/api/me", "androidtv/1.0.0 proto=6"},
		{"/api/me", ""},
		{"/api/me", "androidtv/1.0.0"},
		{"/api/me", "someday-os/1.0 proto=0"},
		{"/api/me", "android/1.0 proto=1"},
		{"/", "androidtv/1.0.0 proto=1"},
	} {
		if w := clientCall(c.path, c.header); w.Code == http.StatusUpgradeRequired {
			t.Errorf("%s %q refused", c.path, c.header)
		}
	}
}

// The calls an app makes to learn that it is too old answer it anyway.
func TestClientTooOldStillReadsAbout(t *testing.T) {
	withMinProto(t, "androidtv", 5)
	for _, p := range []string{"/api/about", "/api/health"} {
		if w := clientCall(p, "androidtv/1.0.0 proto=1"); w.Code != http.StatusOK {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
}

// GET /api/about lists the lowest level of each platform, so an app checks
// before anything fails.
func TestAboutListsMinClientProto(t *testing.T) {
	withMinProto(t, "androidtv", 5)
	m, w := getAbout(t)
	levels, ok := m["minClientProto"].(map[string]any)
	if !ok || levels["androidtv"] != float64(5) {
		t.Fatalf("minClientProto: %s", w.Body)
	}
	for _, p := range []string{"ios", "ipados", "tvos", "android", "androidtv"} {
		if _, ok := levels[p]; !ok {
			t.Errorf("%s missing: %s", p, w.Body)
		}
	}
}

func TestParseAppRelease(t *testing.T) {
	t.Parallel()
	page := "https://github.com/antresol-app/antresol-android/releases/tag/v1.0.0"
	got, ok := parseAppRelease("v1.0.0", page, "What's new\r\n\r\nversionCode: 93 (TV 1000093)\r\n")
	want := appRelease{Version: "1.0.0", VersionCode: 93, TVVersionCode: 1000093, Page: page}
	if !ok || got != want {
		t.Fatalf("%+v %v", got, ok)
	}
	for _, body := range []string{"", "no code here", "versionCode: x", "the versionCode: 93 in a sentence"} {
		if _, ok := parseAppRelease("v1.0.0", page, body); ok {
			t.Errorf("%q parsed", body)
		}
	}
}

// /api/about tells the apps their latest release (from the android
// repository's latest GitHub release, fetched by the server), so an app
// offers «Обновить» without asking GitHub itself; one fetch serves many.
func TestAboutListsAndroidRelease(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	deps := Deps{AppRelease: func(context.Context) (string, string, string, error) {
		calls.Add(1)
		return "v1.2.0", "https://github.com/o/r/releases/tag/v1.2.0", "versionCode: 120", nil
	}}
	h := NewRouter(deps)
	for range 3 {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/about", nil))
		var m struct {
			App *appRelease `json:"androidApp"`
		}
		if json.Unmarshal(w.Body.Bytes(), &m) != nil || m.App == nil || m.App.VersionCode != 120 || m.App.TVVersionCode != 1000120 ||
			m.App.Version != "1.2.0" || m.App.Page != "https://github.com/o/r/releases/tag/v1.2.0" {
			t.Fatalf("%s", w.Body)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("%d fetches", calls.Load())
	}
}

// Without a release (none yet, GitHub unreachable, no version code in its
// text) the key is left out and the failure is not asked again at once.
func TestAboutWithoutAndroidRelease(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	h := NewRouter(Deps{AppRelease: func(context.Context) (string, string, string, error) {
		calls.Add(1)
		return "", "", "", errors.New("offline")
	}})
	for range 2 {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/api/about", nil))
		if strings.Contains(w.Body.String(), "androidApp") || w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("%d fetches", calls.Load())
	}
}

// The cache asks again after its time: 6 h after an answer, 10 min after a
// failure.
func TestAppReleaseCacheAges(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_000_000, 0)
	var calls int
	fail := true
	c := &appReleases{now: func() time.Time { return now }, fetch: func(context.Context) (string, string, string, error) {
		calls++
		if fail {
			return "", "", "", errors.New("offline")
		}
		return "v1.0.0", "", "versionCode: 7", nil
	}}
	get := func() (appRelease, bool) { c.refresh(); c.wait(time.Second); return c.get() }
	if _, ok := get(); ok || calls != 1 {
		t.Fatalf("calls %d", calls)
	}
	fail = false
	now = now.Add(9 * time.Minute)
	if _, ok := get(); ok || calls != 1 {
		t.Fatalf("asked again too soon: %d", calls)
	}
	now = now.Add(2 * time.Minute)
	if r, ok := get(); !ok || r.VersionCode != 7 || calls != 2 {
		t.Fatalf("%+v %v %d", r, ok, calls)
	}
	now = now.Add(5 * time.Hour)
	if get(); calls != 2 {
		t.Fatalf("asked again too soon: %d", calls)
	}
	now = now.Add(2 * time.Hour)
	if get(); calls != 3 {
		t.Fatalf("not asked again: %d", calls)
	}
}
