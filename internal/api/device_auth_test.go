package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db/dbtest"
)

func tokenBody(userID int64, password, deviceID string) string {
	b, _ := json.Marshal(map[string]any{"userId": userID, "password": password,
		"device": map[string]string{"id": deviceID, "name": "iPhone Маши", "model": "iPhone17,1", "version": "1.0"}})
	return string(b)
}

// deviceLogin signs a device in through /api/auth/token and returns its token.
func (e *env) deviceLogin(userID int64, password, deviceID string) string {
	e.t.Helper()
	w := e.do("POST", "/api/auth/token", tokenBody(userID, password, deviceID), nil)
	if w.Code != 200 {
		e.t.Fatalf("token %d %s", w.Code, w.Body)
	}
	var out struct{ Token string }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Token == "" {
		e.t.Fatalf("token body %s", w.Body)
	}
	return out.Token
}

func bearer(tok string) []string { return []string{"Authorization", "Bearer " + tok} }

func TestRequireAcceptsBearer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup()
	tok := e.deviceLogin(1, adminPass, "phone-0001")
	if w := e.do("GET", "/api/me", "", nil, bearer(tok)...); w.Code != 200 || !strings.Contains(w.Body.String(), `"id":1`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer("nope")...); w.Code != 401 {
		t.Fatalf("unknown bearer %d", w.Code)
	}
}

func TestRequireCookieCarriesNativeToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup()
	tok := e.deviceLogin(1, adminPass, "phone-0001")
	if w := e.do("GET", "/api/me", "", &http.Cookie{Name: auth.CookieName, Value: tok}); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestNativePasswordlessRemoteRefused(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	masha := e.addUser(`{"name":"Маша"}`, e.admin)
	tok := e.deviceLogin(masha.ID, "", "ipad-00001")
	web := session(e.do("POST", "/api/login", `{"userId":`+itoa(masha.ID)+`}`, nil))
	if web == nil {
		t.Fatal("web login")
	}
	for _, p := range []string{"/api/home", "/api/me"} {
		e.peer = "127.0.0.1:5000"
		if w := e.do("GET", p, "", nil, bearer(tok)...); w.Code != 200 {
			t.Fatalf("%s at home: %d %s", p, w.Code, w.Body)
		}
		hdr := append(bearer(tok), "X-Forwarded-For", "8.8.8.8")
		w := e.do("GET", p, "", nil, hdr...)
		if w.Code != 403 || w.Header().Get("X-Vault-Error") != "remote-passwordless" ||
			!strings.Contains(w.Body.String(), auth.MsgRemotePasswordless) {
			t.Fatalf("%s remote: %d %v %s", p, w.Code, w.Header(), w.Body)
		}
		// web sessions keep their behaviour
		if w := e.do("GET", p, "", web, "X-Forwarded-For", "8.8.8.8"); w.Code != 200 {
			t.Fatalf("%s web remote: %d %s", p, w.Code, w.Body)
		}
	}
}

func TestMeUsesConfiguredNetwork(t *testing.T) {
	t.Parallel()
	npm := netip.MustParsePrefix("192.168.1.2/32")
	e := newLibEnvWith(t, func(d *Deps, _ *sql.DB) { d.Network = &auth.Network{Proxies: []netip.Prefix{npm}} })
	masha := e.addUser(`{"name":"Маша"}`, e.admin)
	tok := e.deviceLogin(masha.ID, "", "ipad-00001")
	e.peer = "192.168.1.2:3333"
	hdr := append(bearer(tok), "X-Forwarded-For", "192.168.1.5")
	for _, p := range []string{"/api/me", "/api/home"} {
		if w := e.do("GET", p, "", nil, hdr...); w.Code != 200 {
			t.Fatalf("%s: %d %s", p, w.Code, w.Body)
		}
	}
}

func TestTokenLoginSharesThrottle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup()
	e.peer = internetPeer
	for i := 0; i < 5; i++ {
		if w := e.do("POST", "/api/auth/token", tokenBody(1, "wrong1", "phone-0001"), nil); w.Code != 401 {
			t.Fatalf("attempt %d: %d %s", i, w.Code, w.Body)
		}
	}
	w := e.do("POST", "/api/login", `{"userId":1,"password":"secret-pass"}`, nil)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Retry-After"))
	}
}

func TestTokenLoginRemotePasswordlessRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	masha := e.addUser(`{"name":"Маша"}`, admin)
	e.peer = internetPeer
	w := e.do("POST", "/api/auth/token", tokenBody(masha.ID, "", "phone-0001"), nil)
	if w.Code != 403 || !strings.Contains(w.Body.String(), auth.MsgRemotePasswordless) || strings.Contains(w.Body.String(), "token") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestTokenLoginNoCookie(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup()
	w := e.do("POST", "/api/auth/token", tokenBody(1, adminPass, "phone-0001"), nil)
	if w.Code != 200 || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	var out struct {
		Token string
		User  struct {
			ID     int64
			Remote *bool
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Token == "" || out.User.ID != 1 || out.User.Remote == nil {
		t.Fatalf("%s", w.Body)
	}
}

func TestTokenRequiresDevice(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup()
	for _, id := range []string{"", "short", "has space!", strings.Repeat("a", 65), "абвгдежзи"} {
		w := e.do("POST", "/api/auth/token", tokenBody(1, adminPass, id), nil)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "Не указано устройство") {
			t.Fatalf("%q: %d %s", id, w.Code, w.Body)
		}
	}
	if w := e.do("POST", "/api/auth/token", `{"userId":1,"password":"secret-pass"}`, nil); w.Code != 400 {
		t.Fatalf("no device: %d", w.Code)
	}
}

func TestTokenTrimsDeviceFields(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup()
	b, _ := json.Marshal(map[string]any{"userId": 1, "password": adminPass,
		"device": map[string]string{"id": "phone-0001", "name": "  " + strings.Repeat("я", 150) + "  ", "model": strings.Repeat("m", 100), "version": strings.Repeat("v", 100)}})
	w := e.do("POST", "/api/auth/token", string(b), nil)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out struct{ Token string }
	json.Unmarshal(w.Body.Bytes(), &out)
	_, s, err := auth.NewSessions(e.db).LookupSession(context.Background(), out.Token)
	if err != nil || len([]rune(s.Device.Name)) != 100 || s.Device.Name[0] == ' ' || len(s.Device.Model) != 64 || len(s.Device.Version) != 64 {
		t.Fatalf("%+v %v", s.Device, err)
	}
}

func TestPasswordChangeRevokesDevices(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	u := e.addUser(`{"name":"Дед","password":"ded1"}`, admin)
	tok := e.deviceLogin(u.ID, "ded1", "phone-0001")
	if w := e.do("PATCH", "/api/users/"+itoa(u.ID), `{"password":"ded12"}`, admin); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(tok)...); w.Code != 401 {
		t.Fatalf("device survived: %d", w.Code)
	}
	// an admin changing their own password from the app keeps that device
	atok := e.deviceLogin(1, adminPass, "mac-000001")
	if w := e.do("PATCH", "/api/users/1", `{"password":"newsecret-pass"}`, nil, bearer(atok)...); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(atok)...); w.Code != 200 {
		t.Fatalf("own device revoked: %d", w.Code)
	}
}

func TestAppPasswordResetKeepsDevices(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup()
	tok := e.deviceLogin(1, adminPass, "phone-0001")
	if w := e.do("POST", "/api/me/app-password", `{}`, nil, bearer(tok)...); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("DELETE", "/api/me/app-password", "", nil, bearer(tok)...); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(tok)...); w.Code != 200 {
		t.Fatalf("device revoked: %d", w.Code)
	}
}

func TestDeleteProfileRevokesDevices(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	u := e.addUser(`{"name":"Дед","password":"ded1"}`, admin)
	tok := e.deviceLogin(u.ID, "ded1", "phone-0001")
	if w := e.do("DELETE", "/api/users/"+itoa(u.ID), "", admin); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(tok)...); w.Code != 401 {
		t.Fatalf("%d", w.Code)
	}
}

type deviceItem struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Model     string `json:"model"`
	Version   string `json:"version"`
	CreatedAt string `json:"createdAt"`
	LastSeen  string `json:"lastSeen"`
	Current   bool   `json:"current"`
	UserID    int64  `json:"userId"`
	UserName  string `json:"userName"`
}

func (e *env) devices(c *http.Cookie, hdr ...string) []deviceItem {
	e.t.Helper()
	return e.devicesAt("/api/me/devices", c, hdr...)
}

func (e *env) devicesAt(path string, c *http.Cookie, hdr ...string) []deviceItem {
	e.t.Helper()
	w := e.do("GET", path, "", c, hdr...)
	if w.Code != 200 {
		e.t.Fatalf("devices %d %s", w.Code, w.Body)
	}
	var out struct{ Items []deviceItem }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Items == nil {
		e.t.Fatalf("%s", w.Body)
	}
	return out.Items
}

func TestDevicesListAndRevoke(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	u := e.addUser(`{"name":"Дед","password":"ded1"}`, admin)
	phone := e.deviceLogin(1, adminPass, "phone-0001")
	mac := e.deviceLogin(1, adminPass, "mac-000001")
	other := e.deviceLogin(u.ID, "ded1", "ipad-00001")

	// the admin's own «Устройства» are the admin's own devices only
	if own := e.devices(nil, bearer(phone)...); len(own) != 3 {
		t.Fatalf("admin's own %+v", own)
	}
	// the server's list (Профили → Устройства): every profile's devices, each with its profile
	list := e.devicesAt("/api/admin/devices", nil, bearer(phone)...)
	if len(list) != 4 {
		t.Fatalf("%+v", list)
	}
	var cur, macID, webID, otherID int64
	for _, d := range list {
		if d.UserID == u.ID {
			otherID = d.ID
			if d.UserName != "Дед" || d.Current {
				t.Fatalf("other's %+v", d)
			}
			continue
		}
		if d.UserID != 1 || d.UserName == "" {
			t.Fatalf("admin's %+v", d)
		}
		if d.Kind == "web" {
			webID = d.ID
			if d.Current || d.Name != "" {
				t.Fatalf("web %+v", d)
			}
			continue
		}
		if d.Kind != "native" {
			t.Fatalf("kind %+v", d)
		}
		if d.Current {
			cur = d.ID
		} else {
			macID = d.ID
		}
		if d.Name != "iPhone Маши" || d.Model != "iPhone17,1" || d.Version != "1.0" || d.CreatedAt == "" || d.LastSeen == "" {
			t.Fatalf("%+v", d)
		}
	}
	if cur == 0 || macID == 0 || webID == 0 {
		t.Fatalf("current %+v", list)
	}
	// the browser sees itself as the current one
	for _, d := range e.devices(admin) {
		if d.Current != (d.ID == webID) {
			t.Fatalf("web view %+v", d)
		}
	}
	// everyone else sees only their own, and cannot sign out the admin's
	if own := e.devices(nil, bearer(other)...); len(own) != 1 || own[0].ID != otherID || own[0].UserName != "Дед" {
		t.Fatalf("other's view %+v", own)
	}
	if w := e.do("DELETE", "/api/me/devices/"+itoa(macID), "", nil, bearer(other)...); w.Code != 404 || !strings.Contains(w.Body.String(), "Устройство не найдено") {
		t.Fatalf("admin's from other: %d %s", w.Code, w.Body)
	}
	if w := e.do("DELETE", "/api/me/devices/"+itoa(macID), "", admin); w.Code != 204 || w.Body.Len() != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(mac)...); w.Code != 401 {
		t.Fatalf("revoked mac: %d", w.Code)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(other)...); w.Code != 200 {
		t.Fatalf("other user's device: %d", w.Code)
	}
	// not as one of the admin's own; from the server's list it is
	if w := e.do("DELETE", "/api/me/devices/"+itoa(otherID), "", nil, bearer(phone)...); w.Code != 404 {
		t.Fatalf("other's as own: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/admin/devices", "", nil, bearer(other)...); w.Code != 403 {
		t.Fatalf("server list for a non-admin: %d", w.Code)
	}
	if w := e.do("DELETE", "/api/admin/devices/"+itoa(otherID), "", nil, bearer(other)...); w.Code != 403 {
		t.Fatalf("server sign-out by a non-admin: %d", w.Code)
	}
	if w := e.do("DELETE", "/api/admin/devices/"+itoa(otherID), "", nil, bearer(phone)...); w.Code != 204 {
		t.Fatalf("other's by admin: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(other)...); w.Code != 401 {
		t.Fatalf("revoked other: %d", w.Code)
	}
	// the phone ends the browser's session
	if w := e.do("DELETE", "/api/me/devices/"+itoa(webID), "", nil, bearer(phone)...); w.Code != 204 {
		t.Fatalf("web rowid: %d", w.Code)
	}
	if w := e.do("GET", "/api/me", "", admin); w.Code != 401 {
		t.Fatalf("revoked browser: %d", w.Code)
	}
}

func TestLogoutRevokesBearer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup()
	tok := e.deviceLogin(1, adminPass, "phone-0001")
	if w := e.do("POST", "/api/logout", "", nil, bearer(tok)...); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(tok)...); w.Code != 401 {
		t.Fatalf("%d", w.Code)
	}
}

func TestHealthServerIDStable(t *testing.T) {
	t.Parallel()
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	get := func() string {
		w := httptest.NewRecorder()
		NewRouter(Deps{DB: d}).ServeHTTP(w, httptest.NewRequest("GET", "/api/health", nil))
		var b struct {
			OK       bool
			ServerID string `json:"serverId"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || !b.OK {
			t.Fatalf("%s", w.Body)
		}
		return b.ServerID
	}
	a, b := get(), get()
	if len(a) != 32 || a != b {
		t.Fatalf("%q %q", a, b)
	}
	if id, err := LoadServerID(context.Background(), d); err != nil || id != a {
		t.Fatalf("%q %v", id, err)
	}
}

// memberBody is the body of a Family sign-in by a member's own password:
// the device asks for familyID, and memberID's password is what it types.
func memberBody(familyID, memberID int64, password, deviceID string) string {
	b, _ := json.Marshal(map[string]any{"userId": familyID, "memberId": memberID, "password": password,
		"device": map[string]string{"id": deviceID, "name": "Гостиная", "model": "Android TV", "version": "3.1"}})
	return string(b)
}

// tokenUserID is the profile a /api/auth/token answer signs the device in as.
func tokenUserID(t *testing.T, w *httptest.ResponseRecorder) (token string, userID int64) {
	t.Helper()
	var out struct {
		Token string
		User  struct{ ID int64 }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Token == "" {
		t.Fatalf("token body %d %s", w.Code, w.Body)
	}
	return out.Token, out.User.ID
}

// A member opens the Family on a device with its own password: the token
// and the user are the Family's, the member is not signed in.
func TestTokenByMemberPassword(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	for i, f := range []auth.User{w.f, w.g} { // with the Family's own password, and without one
		res := e.do("POST", "/api/auth/token", memberBody(f.ID, w.d.ID, "daria-pw", "tv-signin-0"+itoa(int64(i+1))), nil)
		if res.Code != 200 || res.Header().Get("Set-Cookie") != "" {
			t.Fatalf("%s: %d %v %s", f.Name, res.Code, res.Header(), res.Body)
		}
		tok, id := tokenUserID(t, res)
		if id != f.ID {
			t.Fatalf("%s: signed in as %d", f.Name, id)
		}
		me := e.do("GET", "/api/me", "", nil, bearer(tok)...)
		var who struct{ ID int64 }
		if json.Unmarshal(me.Body.Bytes(), &who) != nil || me.Code != 200 || who.ID != f.ID {
			t.Fatalf("%s: /api/me with the token: %d %s", f.Name, me.Code, me.Body)
		}
	}
	// the member's profile has no app signed in from this (its web session is the fixture's)
	for _, d := range e.devicesAt("/api/admin/devices", w.ac) {
		if d.UserID == w.d.ID && d.Kind == "native" {
			t.Fatalf("a device signed in as the member: %+v", d)
		}
	}
}

// What the server says to someone who may not open the Family this way, and
// where (the status and the text).
func TestTokenByMemberRefusals(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	const notMember = "Подтвердить вход в «Семья» может участник «Семьи» или администратор"
	rows := []struct {
		name string
		body string
		code int
		msg  string
	}{
		// a kid member is refused as a non-member is: no one unsigned learns who belongs to a Family
		{"a kid", memberBody(w.f.ID, w.k.ID, "masha-pw", "tv-signin-01"), 403, notMember},
		{"a member without a password", memberBody(w.f.ID, w.p.ID, "", "tv-signin-01"), 403, "У «Павел» нет пароля — подтвердите вход на телефоне"},
		{"a member without a password, a password typed", memberBody(w.f.ID, w.p.ID, "any-pw", "tv-signin-01"), 403, "У «Павел» нет пароля — подтвердите вход на телефоне"},
		{"not a member, with its right password", memberBody(w.f.ID, w.x.ID, "guest-pw", "tv-signin-01"), 403, notMember},
		// the administrator who is no member is refused too: the rule here is membership
		{"an administrator who is no member", memberBody(w.f.ID, w.a.ID, adminPass, "tv-signin-01"), 403, notMember},
		{"no such member", memberBody(w.f.ID, 9999, "daria-pw", "tv-signin-01"), 403, notMember},
		{"the Family as its own member", memberBody(w.f.ID, w.f.ID, "family-pw", "tv-signin-01"), 403, notMember},
		{"not a Family", memberBody(w.d.ID, w.d.ID, "daria-pw", "tv-signin-01"), 400, "Это не профиль «Семья»"},
		{"no such profile", memberBody(9999, w.d.ID, "daria-pw", "tv-signin-01"), 400, "Это не профиль «Семья»"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			res := e.do("POST", "/api/auth/token", r.body, nil)
			if res.Code != r.code || !strings.Contains(res.Body.String(), r.msg) || strings.Contains(res.Body.String(), "token") {
				t.Fatalf("%d %s, want %d %q", res.Code, res.Body, r.code, r.msg)
			}
		})
	}
	// the kid's refusal and a non-member's are the same answer, whatever is typed
	for _, pw := range []string{"masha-pw", "guest-pw", "wrong1"} {
		kid := e.do("POST", "/api/auth/token", memberBody(w.f.ID, w.k.ID, pw, "tv-signin-01"), nil)
		stranger := e.do("POST", "/api/auth/token", memberBody(w.f.ID, w.x.ID, pw, "tv-signin-01"), nil)
		if kid.Code != 403 || kid.Code != stranger.Code || kid.Body.String() != stranger.Body.String() {
			t.Fatalf("%q: a kid member %d %s, a non-member %d %s", pw, kid.Code, kid.Body, stranger.Code, stranger.Body)
		}
	}
	// in English too
	res := e.do("POST", "/api/auth/token", memberBody(w.f.ID, w.p.ID, "", "tv-signin-01"), nil, "Accept-Language", "en")
	if res.Code != 403 || !strings.Contains(res.Body.String(), "“Павел” has no password. Confirm the sign-in on a phone") {
		t.Fatalf("in English: %d %s", res.Code, res.Body)
	}
}

// Five wrong passwords lock the member's key, as for the member's own
// login; the Family's own login is another key.
func TestTokenByMemberWrongPasswordThrottlesMember(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	for i := 0; i < 5; i++ {
		if res := e.do("POST", "/api/auth/token", memberBody(w.f.ID, w.d.ID, "wrong1", "tv-signin-01"), nil); res.Code != 401 || !strings.Contains(res.Body.String(), "Неверный пароль") {
			t.Fatalf("attempt %d: %d %s", i, res.Code, res.Body)
		}
	}
	// from another address in the house: the member's key is locked, whatever it types
	e.peer = "192.168.1.21:50000"
	res := e.do("POST", "/api/auth/token", memberBody(w.f.ID, w.d.ID, "daria-pw", "tv-signin-01"), nil)
	if res.Code != 429 || res.Header().Get("Retry-After") == "" {
		t.Fatalf("member's right password after five wrong: %d %v %s", res.Code, res.Header(), res.Body)
	}
	// the member's own login shares the key
	if res := e.do("POST", "/api/auth/token", tokenBody(w.d.ID, "daria-pw", "phone-0001"), nil); res.Code != 429 {
		t.Fatalf("member's own login: %d %s", res.Code, res.Body)
	}
	// the Family's own login does not
	if res := e.do("POST", "/api/auth/token", tokenBody(w.f.ID, "family-pw", "tv-signin-02"), nil); res.Code != 200 {
		t.Fatalf("the Family's own login: %d %s", res.Code, res.Body)
	}
}

// Review Focus 3: a Family without a password is not opened from outside
// the house, whatever the member's password is.
func TestTokenByMemberRemotePasswordlessFamily(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	e.peer = internetPeer
	res := e.do("POST", "/api/auth/token", memberBody(w.g.ID, w.d.ID, "daria-pw", "tv-signin-01"), nil)
	if res.Code != 403 || !strings.Contains(res.Body.String(), auth.MsgRemotePasswordless) || strings.Contains(res.Body.String(), "token") {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	// the Family with a password is opened from outside by the same member
	if res := e.do("POST", "/api/auth/token", memberBody(w.f.ID, w.d.ID, "daria-pw", "tv-signin-02"), nil); res.Code != 200 {
		t.Fatalf("the Family with a password: %d %s", res.Code, res.Body)
	}
}

// The refusal that does not depend on the password is the same for a right
// and a wrong one, and leaves no failed attempt on the member's key (else a
// 403 after the right password against a 401 after a wrong one, or a lock
// after five tries, would tell the password from outside).
func TestTokenByMemberRemoteRefusalDoesNotLeakPassword(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	e.peer = internetPeer
	first := e.do("POST", "/api/auth/token", memberBody(w.g.ID, w.d.ID, "daria-pw", "tv-signin-01"), nil)
	if first.Code != 403 {
		t.Fatalf("%d %s", first.Code, first.Body)
	}
	for i := 0; i < 12; i++ { // more than the free attempts
		pw := "wrong1"
		if i%2 == 1 {
			pw = "daria-pw"
		}
		res := e.do("POST", "/api/auth/token", memberBody(w.g.ID, w.d.ID, pw, "tv-signin-01"), nil)
		if res.Code != first.Code || res.Body.String() != first.Body.String() || res.Header().Get("Retry-After") != "" {
			t.Fatalf("attempt %d (%q): %d %v %s, the first was %d %s", i, pw, res.Code, res.Header(), res.Body, first.Code, first.Body)
		}
	}
	// no strike on the member's key or on the address: the member signs in
	// with its own password, from the same address
	if res := e.do("POST", "/api/auth/token", tokenBody(w.d.ID, "daria-pw", "phone-0001"), nil); res.Code != 200 {
		t.Fatalf("the member's own login after the refusals: %d %s", res.Code, res.Body)
	}
}

// The checks that do not look at the password come first: a wrong password
// never turns a refusal into a 401.
func TestTokenByMemberOrder(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	rows := []struct {
		name string
		body string
		code int
		msg  string
	}{
		{"a kid", memberBody(w.f.ID, w.k.ID, "wrong1", "tv-signin-01"), 403, "может участник «Семьи» или администратор"},
		{"a member without a password", memberBody(w.f.ID, w.p.ID, "wrong1", "tv-signin-01"), 403, "нет пароля"},
		{"not a member", memberBody(w.f.ID, w.x.ID, "wrong1", "tv-signin-01"), 403, "может участник «Семьи» или администратор"},
		{"not a Family", memberBody(w.d.ID, w.d.ID, "wrong1", "tv-signin-01"), 400, "Это не профиль «Семья»"},
	}
	for round := 0; round < 7; round++ { // past the free attempts: still no 429
		for _, r := range rows {
			res := e.do("POST", "/api/auth/token", r.body, nil)
			if res.Code != r.code || !strings.Contains(res.Body.String(), r.msg) {
				t.Fatalf("%s, round %d: %d %s", r.name, round, res.Code, res.Body)
			}
		}
	}
	// no strike landed on the address or on anyone's key: each signs in with
	// its own password from the same home address
	for _, u := range []struct {
		name     string
		id       int64
		password string
	}{{"the stranger", w.x.ID, "guest-pw"}, {"the kid", w.k.ID, "masha-pw"}, {"the member", w.d.ID, "daria-pw"}} {
		if res := e.do("POST", "/api/auth/token", tokenBody(u.id, u.password, "phone-0001"), nil); res.Code != 200 {
			t.Fatalf("%s's own login after the refusals: %d %s", u.name, res.Code, res.Body)
		}
	}
}

// Without memberId the sign-in is what it was: the Family with its own
// password, and any profile with its own.
func TestTokenWithoutMemberUnchanged(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	for _, body := range []string{
		tokenBody(w.f.ID, "family-pw", "tv-signin-01"),
		memberBody(w.f.ID, 0, "family-pw", "tv-signin-02"), // memberId 0: the same
	} {
		res := e.do("POST", "/api/auth/token", body, nil)
		if _, id := tokenUserID(t, res); res.Code != 200 || id != w.f.ID {
			t.Fatalf("%d %s", res.Code, res.Body)
		}
	}
	if res := e.do("POST", "/api/auth/token", tokenBody(w.f.ID, "wrong1", "tv-signin-01"), nil); res.Code != 401 {
		t.Fatalf("wrong password: %d %s", res.Code, res.Body)
	}
	if res := e.do("POST", "/api/auth/token", tokenBody(w.d.ID, "daria-pw", "tv-signin-01"), nil); res.Code != 200 {
		t.Fatalf("a profile with its own password: %d %s", res.Code, res.Body)
	}
}
