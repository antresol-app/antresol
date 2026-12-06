package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// platformOf is the platform stored for the session of the device id.
func (e *env) platformOf(deviceID string) string {
	e.t.Helper()
	var p string
	if err := e.db.QueryRow(`SELECT platform FROM sessions WHERE device_id=?`, deviceID).Scan(&p); err != nil {
		e.t.Fatal(err)
	}
	return p
}

func tokenBodyPlatform(userID int64, password, deviceID, platform string) string {
	b, _ := json.Marshal(map[string]any{"userId": userID, "password": password,
		"device": map[string]string{"id": deviceID, "name": "TV", "model": "AppleTV14,1", "version": "2.0", "platform": platform}})
	return string(b)
}

func TestPatchMeDevicePlatform(t *testing.T) {
	e, admin := newPairEnv(t)
	tok := e.deviceLogin(1, adminPass, "tv-living-001")
	if got := e.platformOf("tv-living-001"); got != "" {
		t.Fatalf("an app that did not say: %q", got)
	}
	// the app says it
	if w := e.do("PATCH", "/api/me/device", `{"platform":"tvos"}`, nil, bearer(tok)...); w.Code != 204 {
		t.Fatalf("patch: %d %s", w.Code, w.Body)
	}
	if got := e.platformOf("tv-living-001"); got != "tvos" {
		t.Fatalf("platform %q", got)
	}
	// unknown: 400 with a message, nothing changes
	for _, body := range []string{`{"platform":"toaster"}`, `{"platform":"TVOS"}`, `{"platform":" tvos"}`, `{}`, `{"platform":null}`} {
		w := e.do("PATCH", "/api/me/device", body, nil, bearer(tok)...)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "Неизвестная платформа") {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if got := e.platformOf("tv-living-001"); got != "tvos" {
		t.Fatalf("platform after the refusals %q", got)
	}
	// a browser's session cannot say it, not even a valid one
	if w := e.do("PATCH", "/api/me/device", `{"platform":"web"}`, admin); w.Code != 403 {
		t.Fatalf("web: %d %s", w.Code, w.Body)
	}
	if w := e.do("PATCH", "/api/me/device", `{"platform":"toaster"}`, admin); w.Code != 403 {
		t.Fatalf("web, unknown: %d %s", w.Code, w.Body)
	}
	if w := e.do("PATCH", "/api/me/device", `{"platform":"tvos"}`, nil); w.Code != 401 {
		t.Fatalf("signed out: %d %s", w.Code, w.Body)
	}
	// it is the caller's session that changes, not the profile's others
	other := e.deviceLogin(1, adminPass, "phone-00001")
	if w := e.do("PATCH", "/api/me/device", `{"platform":"ios"}`, nil, bearer(other)...); w.Code != 204 {
		t.Fatalf("phone: %d %s", w.Code, w.Body)
	}
	if e.platformOf("phone-00001") != "ios" || e.platformOf("tv-living-001") != "tvos" {
		t.Fatalf("platforms: phone %q, tv %q", e.platformOf("phone-00001"), e.platformOf("tv-living-001"))
	}
	// "" is a platform too: the app takes it back
	if w := e.do("PATCH", "/api/me/device", `{"platform":""}`, nil, bearer(tok)...); w.Code != 204 || e.platformOf("tv-living-001") != "" {
		t.Fatalf("clear: %d %s", w.Code, w.Body)
	}
}

func TestTokenAndPairingCarryPlatform(t *testing.T) {
	e, admin := newPairEnv(t)
	// sign-in names it
	if w := e.do("POST", "/api/auth/token", tokenBodyPlatform(1, adminPass, "tv-token-001", "androidtv"), nil); w.Code != 200 {
		t.Fatalf("token: %d %s", w.Code, w.Body)
	}
	if got := e.platformOf("tv-token-001"); got != "androidtv" {
		t.Fatalf("token platform %q", got)
	}
	// an unknown one is refused before the password is looked at, and no session is made
	w := e.do("POST", "/api/auth/token", tokenBodyPlatform(1, "wrong-password", "tv-token-002", "toaster"), nil)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "Неизвестная платформа") {
		t.Fatalf("token, unknown platform: %d %s", w.Code, w.Body)
	}
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE device_id='tv-token-002'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("sessions of the refused sign-in: %d %v", n, err)
	}
	// a QR pairing carries it to the session it mints
	st := e.pairStart(`{"device":{"id":"tv-pair-0001","name":"Гостиная","model":"AppleTV14,1","version":"2.0","platform":"tvos"}}`)
	if w := e.do("POST", "/api/auth/pair/approve", codeBody(st.Code, 0), admin); w.Code != 200 {
		t.Fatalf("approve %d %s", w.Code, w.Body)
	}
	if code, out := e.pairPoll(st.Secret); code != 200 || out["status"] != "approved" {
		t.Fatalf("poll %d %v", code, out)
	}
	if got := e.platformOf("tv-pair-0001"); got != "tvos" {
		t.Fatalf("pairing platform %q", got)
	}
	if w := e.do("POST", "/api/auth/pair/start", `{"device":{"id":"tv-pair-0002","platform":"toaster"}}`, nil); w.Code != 400 ||
		!strings.Contains(w.Body.String(), "Неизвестная платформа") {
		t.Fatalf("pair start, unknown platform: %d %s", w.Code, w.Body)
	}
}
