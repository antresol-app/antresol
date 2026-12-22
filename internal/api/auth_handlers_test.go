package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db/dbtest"
	"github.com/antresol-app/antresol/internal/subsonic"
)

type env struct {
	db    *sql.DB
	t     *testing.T
	h     http.Handler
	store *auth.Store
	// peer is the TCP peer of requests: a home address unless a test says
	// otherwise (httptest's default 192.0.2.1 is outside the home network).
	peer string
}

func newEnv(t *testing.T) *env {
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	st, ss := auth.NewStore(d), auth.NewSessions(d)
	return &env{db: d, t: t, store: st, h: NewRouter(Deps{Users: st, Sessions: ss})}
}

func (e *env) do(method, path, body string, c *http.Cookie, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "192.168.1.20:50000"
	if e.peer != "" {
		r.RemoteAddr = e.peer
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json") // as the web client sends it
	}
	if c != nil {
		r.AddCookie(c)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

// session is the session cookie a response sets, under either name.
func session(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if (c.Name == auth.CookieName || c.Name == auth.HostCookieName) && c.Value != "" {
			return c
		}
	}
	return nil
}

// setCookie is the Set-Cookie of the named cookie in w (nil when absent).
func setCookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// adminPass is the first administrator's password in the tests (an
// administrator chooses one of 10 characters or more through the API).
const adminPass = "secret-pass"

func (e *env) setup() *http.Cookie {
	w := e.do("POST", "/api/setup", `{"name":"Папа","password":"`+adminPass+`"}`, nil)
	if w.Code != 200 && w.Code != 201 {
		e.t.Fatalf("setup %d %s", w.Code, w.Body)
	}
	return session(w)
}

func TestSetupOnlyOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var s struct{ NeedsSetup bool }
	json.Unmarshal(e.do("GET", "/api/setup", "", nil).Body.Bytes(), &s)
	if !s.NeedsSetup {
		t.Fatal("needsSetup should be true")
	}
	e.setup()
	if w := e.do("POST", "/api/setup", `{"name":"Хакер","password":"secret-pass"}`, nil); w.Code != 403 {
		t.Fatalf("second setup: %d", w.Code)
	}
}

func TestLoginWrongPassword401(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.setup()
	if w := e.do("POST", "/api/login", `{"userId":1,"password":"bad"}`, nil); w.Code != 401 || session(w) != nil {
		t.Fatalf("%d", w.Code)
	}
	if w := e.do("POST", "/api/login", `{"userId":1}`, nil); w.Code != 401 {
		t.Fatalf("admin without password: %d", w.Code)
	}
	if w := e.do("POST", "/api/login", `{"userId":1,"password":"secret-pass"}`, nil); w.Code != 200 || session(w) == nil {
		t.Fatalf("%d", w.Code)
	}
}

func TestPasswordlessProfileLogin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	w := e.do("POST", "/api/users", `{"name":"Маша"}`, admin)
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var u auth.User
	json.Unmarshal(w.Body.Bytes(), &u)
	w = e.do("POST", "/api/login", `{"userId":`+itoa(u.ID)+`}`, nil)
	c := session(w)
	if w.Code != 200 || c == nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	me := e.do("GET", "/api/me", "", c)
	if me.Code != 200 || !strings.Contains(me.Body.String(), "Маша") {
		t.Fatalf("%d %s", me.Code, me.Body)
	}
	// profiles list is public and hides internals
	pr := e.do("GET", "/api/profiles", "", nil)
	if pr.Code != 200 || !strings.Contains(pr.Body.String(), `"hasPassword":true`) || strings.Contains(pr.Body.String(), "isAdmin") {
		t.Fatalf("%d %s", pr.Code, pr.Body)
	}
	e.do("POST", "/api/logout", "", c)
	if e.do("GET", "/api/me", "", c).Code != 401 {
		t.Fatal("session should be revoked")
	}
}

func itoa(i int64) string { b, _ := json.Marshal(i); return string(b) }

func TestKidCannotAdmin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	if w := e.do("POST", "/api/users", `{"name":"Вася","isKid":true,"maxRating":"PG"}`, admin); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	kid := session(e.do("POST", "/api/login", `{"userId":2}`, nil))
	if kid == nil {
		t.Fatal("kid login")
	}
	for _, c := range [][2]string{{"POST", "/api/users"}, {"PATCH", "/api/users/1"}, {"DELETE", "/api/users/1"}} {
		if w := e.do(c[0], c[1], `{"name":"x"}`, kid); w.Code != 403 {
			t.Fatalf("%v: %d", c, w.Code)
		}
	}
	if w := e.do("POST", "/api/users", `{"name":"x"}`, nil); w.Code != 401 {
		t.Fatalf("anon: %d", w.Code)
	}
}

func TestAdminMustHavePassword(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	if w := e.do("POST", "/api/users", `{"name":"Мама","isAdmin":true}`, admin); w.Code != 400 {
		t.Fatalf("%d", w.Code)
	}
	if w := e.do("POST", "/api/users", `{"name":"Мама","isAdmin":true,"password":"abcd"}`, admin); w.Code != 400 || !strings.Contains(w.Body.String(), "не короче 10") {
		t.Fatalf("short admin password: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/users", `{"name":"Мама","isAdmin":true,"password":"1234567890"}`, admin); w.Code != 400 || !strings.Contains(w.Body.String(), "Слишком простой") {
		t.Fatalf("common admin password: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/users", `{"name":"Мама","isAdmin":true,"password":"abcdef-ghijk"}`, admin); w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/users", `{"name":"Мама"}`, admin); w.Code != 409 {
		t.Fatalf("dup: %d", w.Code)
	}
}

// A profile that becomes an administrator takes a new password of 10
// characters or more: the one it has may be as short as a non-admin's.
func TestPromotionNeedsANewPassword(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	mom := e.addUser(`{"name":"Мама","password":"abcd"}`, admin)
	patch := func(body string) *httptest.ResponseRecorder {
		return e.do("PATCH", "/api/users/"+itoa(mom.ID), body, admin)
	}
	for _, body := range []string{`{"isAdmin":true}`, `{"isAdmin":true,"password":""}`, `{"isAdmin":true,"password":"abcdefghi"}`, `{"isAdmin":true,"password":"1234567890"}`} {
		if w := patch(body); w.Code != 400 {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if u, err := e.store.Get(context.Background(), mom.ID); err != nil || u.IsAdmin {
		t.Fatalf("promoted by a refused patch: %+v %v", u, err)
	}
	if w := patch(`{"isAdmin":true,"password":"abcdef-ghijk"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"isAdmin":true`) {
		t.Fatalf("promotion with a new password: %d %s", w.Code, w.Body)
	}
	// an administrator is edited without a new password
	if w := patch(`{"name":"Мама Л."}`); w.Code != 200 {
		t.Fatalf("rename of an administrator: %d %s", w.Code, w.Body)
	}
	if w := patch(`{"isAdmin":true}`); w.Code != 200 {
		t.Fatalf("an administrator stays one: %d %s", w.Code, w.Body)
	}
}

func TestSessionCookieFlags(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.setup()
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 400*24*3600 || c.Secure || c.Path != "/" {
		t.Fatalf("%+v", c)
	}
	login := func() *http.Cookie {
		return session(e.do("POST", "/api/login", `{"userId":1,"password":"`+adminPass+`"}`, nil, "X-Forwarded-Proto", "https"))
	}
	// the header of a client that is no proxy of ours says nothing
	if c := login(); c == nil || c.Secure {
		t.Fatalf("a stranger's X-Forwarded-Proto made the cookie Secure: %+v", c)
	}
	e.h = NewRouter(Deps{Users: e.store, Sessions: auth.NewSessions(e.db),
		Network: &auth.Network{Proxies: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/32")}}})
	if c := login(); c == nil || !c.Secure {
		t.Fatalf("expected Secure behind https proxy: %+v", c)
	}
	_ = context.Background
}

// Over HTTPS the cookie takes the __Host- prefix (Secure, Path=/, no
// Domain: a sibling subdomain cannot plant or replace it); on plain HTTP,
// where a Secure cookie is dropped by browsers, it keeps the old name.
func TestSessionCookieHostPrefix(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	plain := e.setup()
	if plain.Name != auth.CookieName || plain.Secure {
		t.Fatalf("plain HTTP: %+v", plain)
	}
	e.h = NewRouter(Deps{Users: e.store, Sessions: auth.NewSessions(e.db),
		Network: &auth.Network{Proxies: []netip.Prefix{netip.MustParsePrefix("192.168.1.20/32")}}})
	https := func(c *http.Cookie, method, path string) *httptest.ResponseRecorder {
		return e.do(method, path, "", c, "X-Forwarded-Proto", "https")
	}

	w := e.do("POST", "/api/login", `{"userId":1,"password":"`+adminPass+`"}`, nil, "X-Forwarded-Proto", "https")
	host := session(w)
	if host == nil || host.Name != auth.HostCookieName || !host.Secure || !host.HttpOnly || host.Path != "/" || host.Domain != "" {
		t.Fatalf("login over HTTPS: %+v", host)
	}
	if setCookie(w, auth.CookieName) != nil {
		t.Fatal("a login with no old cookie must not touch the plain one")
	}
	if w := https(host, "GET", "/api/me"); w.Code != 200 || setCookie(w, auth.HostCookieName) == nil {
		t.Fatalf("the prefixed cookie signs in and is renewed: %d %v", w.Code, w.Result().Cookies())
	}
	// the same server over plain HTTP still answers with the plain name
	if w := e.do("POST", "/api/login", `{"userId":1,"password":"`+adminPass+`"}`, nil); session(w).Name != auth.CookieName {
		t.Fatalf("plain HTTP login: %v", w.Result().Cookies())
	}

	// a browser that signed in before the prefix: the plain cookie still
	// works over HTTPS, and the next /api/me swaps it for the prefixed one
	w = https(plain, "GET", "/api/me")
	moved, dropped := setCookie(w, auth.HostCookieName), setCookie(w, auth.CookieName)
	if w.Code != 200 || moved == nil || moved.Value != plain.Value || !moved.Secure || dropped == nil || dropped.MaxAge >= 0 {
		t.Fatalf("legacy cookie over HTTPS: %d %v", w.Code, w.Result().Cookies())
	}
	if w := https(moved, "GET", "/api/me"); w.Code != 200 {
		t.Fatalf("the swapped cookie alone: %d", w.Code)
	}

	// a plain cookie that someone else planted does not beat the prefixed one
	r := httptest.NewRequest("GET", "/api/me", nil)
	r.RemoteAddr = "192.168.1.20:50000"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: "planted"})
	r.AddCookie(moved)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	if rec.Code != 200 {
		t.Fatalf("a planted plain cookie took over from the prefixed one: %d", rec.Code)
	}

	// logout over HTTPS removes both names
	w = https(moved, "POST", "/api/logout")
	for _, name := range []string{auth.HostCookieName, auth.CookieName} {
		if c := setCookie(w, name); c == nil || c.MaxAge >= 0 || !c.Secure {
			t.Fatalf("logout leaves %s: %+v", name, c)
		}
	}
}

func TestLogoutRevokeFailure500(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.setup()
	e.db.Close()
	if w := e.do("POST", "/api/logout", "", c); w.Code != 500 {
		t.Fatalf("%d", w.Code)
	}
}

func TestPasswordTooLong400(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := `{"name":"A","password":"` + strings.Repeat("x", 73) + `"}`
	if w := e.do("POST", "/api/setup", body, nil); w.Code != 400 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestAuthErrorsAreRussianJSON(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	w := e.do("GET", "/api/me", "", nil)
	if w.Code != 401 || !strings.Contains(w.Body.String(), "Нужно войти") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestAppPasswordEndpoints(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.setup()
	sub := &subsonic.Server{Users: e.store}
	ping := func(pass string) int {
		r := httptest.NewRequest("GET", "/rest/ping?f=json&u=%D0%9F%D0%B0%D0%BF%D0%B0&p="+url.QueryEscape(pass), nil)
		r.RemoteAddr = "192.168.1.20:50000"
		w := httptest.NewRecorder()
		sub.ServeHTTP(w, r)
		var out struct {
			R struct {
				Status string `json:"status"`
				Error  *struct {
					Code int `json:"code"`
				} `json:"error"`
			} `json:"subsonic-response"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%v %s", err, w.Body)
		}
		if out.R.Error != nil {
			return out.R.Error.Code
		}
		return 0
	}
	// GET never carries the password: only whether one exists and since when.
	state := func() (bool, *string) {
		t.Helper()
		w := e.do("GET", "/api/me/app-password", "", c)
		var m map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil || w.Code != 200 {
			t.Fatalf("GET %d %s", w.Code, w.Body)
		}
		if _, ok := m["password"]; ok {
			t.Fatalf("GET leaks the password: %s", w.Body)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET cache-control %q", w.Header().Get("Cache-Control"))
		}
		exists, _ := m["exists"].(bool)
		var created *string
		if s, ok := m["createdAt"].(string); ok {
			created = &s
		}
		return exists, created
	}
	if ex, at := state(); ex || at != nil {
		t.Fatalf("none yet: %v %v", ex, at)
	}
	if w := e.do("GET", "/api/me/app-password", "", nil); w.Code != 401 {
		t.Fatalf("anonymous: %d", w.Code)
	}
	w := e.do("POST", "/api/me/app-password", "", c)
	var got struct {
		Password *string `json:"password"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 || got.Password == nil ||
		!regexp.MustCompile(`^[a-z0-9]{4}(-[a-z0-9]{4}){3}$`).MatchString(*got.Password) {
		t.Fatalf("POST %d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST cache-control %q", w.Header().Get("Cache-Control"))
	}
	old := *got.Password
	if ex, at := state(); !ex || at == nil {
		t.Fatalf("after POST: %v %v", ex, at)
	} else if _, err := time.Parse(time.RFC3339, *at); err != nil {
		t.Fatalf("createdAt %q: %v", *at, err)
	}
	if code := ping(old); code != 0 {
		t.Fatalf("app password: code %d", code)
	}
	w = e.do("POST", "/api/me/app-password", "", c) // a new one replaces it
	json.Unmarshal(w.Body.Bytes(), &got)
	if *got.Password == old {
		t.Fatal("POST must make a new password")
	}
	if code := ping(old); code != 40 {
		t.Fatalf("old password after renewal: code %d", code)
	}
	if code := ping(*got.Password); code != 0 {
		t.Fatalf("new password: code %d", code)
	}
	if w := e.do("DELETE", "/api/me/app-password", "", c); w.Code != 204 {
		t.Fatalf("DELETE %d", w.Code)
	}
	if ex, at := state(); ex || at != nil {
		t.Fatalf("after DELETE: %v %v", ex, at)
	}
	if code := ping(*got.Password); code != 40 {
		t.Fatalf("deleted password: code %d", code)
	}
}

// subsonicPing returns the Subsonic error code of a ping as name/pass from
// home (0: ok).
func subsonicPing(t *testing.T, st *auth.Store, name, pass string) int {
	t.Helper()
	sub := &subsonic.Server{Users: st}
	r := httptest.NewRequest("GET", "/rest/ping?f=json&u="+url.QueryEscape(name)+"&p="+url.QueryEscape(pass), nil)
	r.RemoteAddr = "192.168.1.20:50000"
	w := httptest.NewRecorder()
	sub.ServeHTTP(w, r)
	var out struct {
		R struct {
			Error *struct {
				Code int `json:"code"`
			} `json:"error"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%v %s", err, w.Body)
	}
	if out.R.Error != nil {
		return out.R.Error.Code
	}
	return 0
}

// F3: a new, changed or removed login password ends the app password too,
// so a session someone else held cannot keep /rest and /opds access.
func TestPasswordChangeClearsAppPassword(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	ctx := context.Background()
	w := e.do("POST", "/api/users", `{"name":"Маша","password":"masha1"}`, admin)
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var masha auth.User
	json.Unmarshal(w.Body.Bytes(), &masha)
	for _, patch := range []string{`{"password":"masha2"}`, `{"password":""}`, `{"name":"Маша"}`} {
		app, err := e.store.SetAppPassword(ctx, masha.ID)
		if err != nil {
			t.Fatal(err)
		}
		if code := subsonicPing(t, e.store, "Маша", app); code != 0 {
			t.Fatalf("before %s: code %d", patch, code)
		}
		if w := e.do("PATCH", "/api/users/"+itoa(masha.ID), patch, admin); w.Code != 200 {
			t.Fatalf("PATCH %s: %d %s", patch, w.Code, w.Body)
		}
		want := 40
		if !strings.Contains(patch, "password") {
			want = 0 // other edits keep it
		}
		if code := subsonicPing(t, e.store, "Маша", app); code != want {
			t.Fatalf("after %s: code %d, want %d", patch, code, want)
		}
	}
	// the admin's own new password ends the admin's app password as well
	app, _ := e.store.SetAppPassword(ctx, 1)
	if w := e.do("PATCH", "/api/users/1", `{"password":"secret2-pass"}`, admin); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if code := subsonicPing(t, e.store, "Папа", app); code != 40 {
		t.Fatalf("admin after own password change: code %d", code)
	}
}

// F3: the admin resets another profile's app password without its session.
func TestAdminResetsAppPassword(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	ctx := context.Background()
	w := e.do("POST", "/api/users", `{"name":"Вася","isKid":true,"maxRating":"PG"}`, admin)
	var kid auth.User
	json.Unmarshal(w.Body.Bytes(), &kid)
	app, err := e.store.SetAppPassword(ctx, kid.ID)
	if err != nil {
		t.Fatal(err)
	}
	kidC := session(e.do("POST", "/api/login", `{"userId":`+itoa(kid.ID)+`}`, nil))
	if w := e.do("DELETE", "/api/users/1/app-password", "", kidC); w.Code != 403 {
		t.Fatalf("kid: %d", w.Code)
	}
	if w := e.do("DELETE", "/api/users/"+itoa(kid.ID)+"/app-password", "", admin); w.Code != 204 {
		t.Fatalf("admin reset: %d %s", w.Code, w.Body)
	}
	if code := subsonicPing(t, e.store, "Вася", app); code != 40 {
		t.Fatalf("after reset: code %d", code)
	}
	if w := e.do("DELETE", "/api/users/999/app-password", "", admin); w.Code != 404 {
		t.Fatalf("unknown profile: %d", w.Code)
	}
}

// «Сменить профиль»: the picker (GET /api/profiles) works while signed in,
// the old session lives until another profile signs in, and that sign-in
// ends it. /api/me renews the browser's cookie (a rolling session).
func TestSwitchProfileReplacesSessionOnlyOnSignIn(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	w := e.do("POST", "/api/users", `{"name":"Маша"}`, admin)
	var u auth.User
	json.Unmarshal(w.Body.Bytes(), &u)
	if pr := e.do("GET", "/api/profiles", "", admin); pr.Code != 200 {
		t.Fatalf("profiles while signed in: %d", pr.Code)
	}
	me := e.do("GET", "/api/me", "", admin)
	if c := session(me); me.Code != 200 || c == nil || c.Value != admin.Value || c.MaxAge != 400*24*3600 {
		t.Fatalf("/api/me should renew the cookie: %d %+v", me.Code, c)
	}
	// a wrong password keeps the current session
	if w := e.do("POST", "/api/login", `{"userId":1,"password":"bad"}`, admin); w.Code != 401 {
		t.Fatalf("%d", w.Code)
	}
	if e.do("GET", "/api/me", "", admin).Code != 200 {
		t.Fatal("a failed sign-in ended the current session")
	}
	w = e.do("POST", "/api/login", `{"userId":`+itoa(u.ID)+`}`, admin)
	masha := session(w)
	if w.Code != 200 || masha == nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if e.do("GET", "/api/me", "", admin).Code != 401 {
		t.Fatal("the replaced session should end")
	}
	if me := e.do("GET", "/api/me", "", masha); me.Code != 200 || !strings.Contains(me.Body.String(), "Маша") {
		t.Fatalf("%d %s", me.Code, me.Body)
	}
}

// /api/me tells a profile which Family profiles it belongs to, and only
// those: a profile that is in none, and a Family itself, has no "families".
func TestMeCarriesFamilies(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	fam := e.addUser(`{"name":"Семья","family":true}`, admin)
	other := e.addUser(`{"name":"Dacha","family":true}`, admin)
	anna := e.addUser(`{"name":"Anna"}`, admin)
	bob := e.addUser(`{"name":"Bob"}`, admin)
	kid := e.addUser(`{"name":"Kid","isKid":true}`, admin)
	for _, id := range []int64{anna.ID, kid.ID} {
		if w := e.do("PUT", "/api/users/"+itoa(fam.ID)+"/members/"+itoa(id), "", admin); w.Code != 204 {
			t.Fatalf("PUT %d %s", w.Code, w.Body)
		}
	}
	if w := e.do("PUT", "/api/users/"+itoa(other.ID)+"/members/"+itoa(anna.ID), "", admin); w.Code != 204 {
		t.Fatalf("PUT %d %s", w.Code, w.Body)
	}
	meOf := func(u auth.User) (families []int64, raw string) {
		t.Helper()
		c := session(e.do("POST", "/api/login", `{"userId":`+itoa(u.ID)+`}`, nil))
		w := e.do("GET", "/api/me", "", c)
		if c == nil || w.Code != 200 {
			t.Fatalf("me of %s: %d %s", u.Name, w.Code, w.Body)
		}
		var m auth.User
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m.Families, w.Body.String()
	}
	if got, _ := meOf(anna); !slices.Equal(got, []int64{fam.ID, other.ID}) {
		t.Fatalf("a member of two Families: %v", got)
	}
	if got, _ := meOf(kid); !slices.Equal(got, []int64{fam.ID}) {
		t.Fatalf("a kid in a Family: %v", got)
	}
	for name, u := range map[string]auth.User{"a non-member": bob, "a Family": fam} {
		if got, raw := meOf(u); len(got) != 0 || strings.Contains(raw, `"families"`) {
			t.Fatalf("%s: %s", name, raw)
		}
	}
	// the sign-in picker stays as it was: no families and no members in it
	if w := e.do("GET", "/api/profiles", "", nil); strings.Contains(w.Body.String(), `"families"`) {
		t.Fatalf("profiles %s", w.Body)
	}
}

// The public profile list says which profiles are Families and which are
// kids' (the TV's «Кто смотрит?» takes the Family's password and the kid's
// restrictions from it), and still no more: no Family's members, no
// "families". It stays an array, as old clients read it.
func TestProfilesMarkFamilyAndKid(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	fam := e.addUser(`{"name":"Семья","family":true}`, admin)
	anna := e.addUser(`{"name":"Anna"}`, admin)
	kid := e.addUser(`{"name":"Kid","isKid":true}`, admin)
	for _, id := range []int64{anna.ID, kid.ID} {
		if w := e.do("PUT", "/api/users/"+itoa(fam.ID)+"/members/"+itoa(id), "", admin); w.Code != 204 {
			t.Fatalf("PUT %d %s", w.Code, w.Body)
		}
	}
	w := e.do("GET", "/api/profiles", "", nil)
	if w.Code != 200 || !strings.HasPrefix(w.Body.String(), "[") {
		t.Fatalf("profiles %d %s", w.Code, w.Body)
	}
	for _, key := range []string{`"families"`, `"members"`} {
		if strings.Contains(w.Body.String(), key) {
			t.Fatalf("profiles carry %s: %s", key, w.Body)
		}
	}
	var list []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	flags := map[string][2]bool{} // name: isFamily, isKid
	for _, p := range list {
		isFam, famOK := p["isFamily"].(bool)
		isKid, kidOK := p["isKid"].(bool) // present on every profile, false included
		if !famOK || !kidOK {
			t.Fatalf("flags missing in %v", p)
		}
		flags[p["name"].(string)] = [2]bool{isFam, isKid}
	}
	want := map[string][2]bool{"Папа": {false, false}, "Семья": {true, false}, "Anna": {false, false}, "Kid": {false, true}}
	if !reflect.DeepEqual(flags, want) {
		t.Fatalf("flags %v, want %v", flags, want)
	}
}

// The adults of a Family are listed to a TV that has no session (it asks
// when it opens the Family's confirmation screen): who may confirm, and
// whether they have a password. A kid never is on it, as a kid is refused
// as a non-member at sign-in; what is no Family is no such profile.
func TestFamilyMembersOpenListAdultsOnly(t *testing.T) {
	t.Parallel()
	w := newPairPeople(t)
	w.families()
	e := w.e
	type member struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Avatar      string `json:"avatar"`
		Photo       string `json:"photo"`
		HasPassword bool   `json:"hasPassword"`
	}
	list := func(f auth.User) []member {
		t.Helper()
		res := e.do("GET", "/api/profiles/"+itoa(f.ID)+"/members", "", nil) // no session
		if res.Code != 200 || !strings.HasPrefix(res.Body.String(), "[") {
			t.Fatalf("members of %s: %d %s", f.Name, res.Code, res.Body)
		}
		return decodeJSON[[]member](t, res.Body.Bytes())
	}
	got := list(w.f) // D and P in the order of the profile list; K (a kid) is a member too but never listed
	if len(got) != 2 || got[0].ID != w.d.ID || got[1].ID != w.p.ID {
		t.Fatalf("members of the Family: %+v", got)
	}
	if got[0].Name != "Daria" || !got[0].HasPassword || got[1].Name != "Павел" || got[1].HasPassword || got[0].Avatar == "" {
		t.Fatalf("members of the Family: %+v", got)
	}
	if raw := e.do("GET", "/api/profiles/"+itoa(w.f.ID)+"/members", "", nil).Body.String(); strings.Contains(raw, w.k.Name) || strings.Contains(raw, `"isKid"`) {
		t.Fatalf("a kid in %s", raw)
	}
	if got := list(w.g); len(got) != 2 {
		t.Fatalf("members of the second Family: %+v", got)
	}

	// the list follows what the profile is now: an adult who became a kid leaves it
	if _, err := e.db.Exec(`UPDATE users SET is_kid=1 WHERE id=?`, w.p.ID); err != nil {
		t.Fatal(err)
	}
	if got := list(w.f); len(got) != 1 || got[0].ID != w.d.ID {
		t.Fatalf("after Павел became a kid: %+v", got)
	}

	// no Family: a person, a kid, an administrator, an unknown id, one that is no number
	for _, id := range []string{itoa(w.d.ID), itoa(w.k.ID), itoa(w.a.ID), "9999", "0", "x"} {
		res := e.do("GET", "/api/profiles/"+id+"/members", "", nil)
		if res.Code != 404 || !strings.Contains(res.Body.String(), "Нет такого профиля") {
			t.Fatalf("members of %s: %d %s", id, res.Code, res.Body)
		}
	}
	// a Family with no members is an empty list, never null
	empty, err := e.store.CreateUser(context.Background(), auth.NewUser{Name: "Пустая", Family: true})
	if err != nil {
		t.Fatal(err)
	}
	if res := e.do("GET", "/api/profiles/"+itoa(empty.ID)+"/members", "", nil); res.Code != 200 || strings.TrimSpace(res.Body.String()) != "[]" {
		t.Fatalf("an empty Family: %d %s", res.Code, res.Body)
	}
}

// An admin makes a Family profile and sets who is in it.
func TestAdminFamilyMembersAPI(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	fam := e.addUser(`{"name":"Семья","family":true}`, admin)
	if !fam.IsFamily || fam.IsAdmin || fam.IsKid {
		t.Fatalf("created %+v", fam)
	}
	anna := e.addUser(`{"name":"Anna"}`, admin)
	other := e.addUser(`{"name":"Dacha","family":true}`, admin)
	managed, err := e.store.CreateManaged(context.Background(), anna.ID, "Гостиная")
	if err != nil {
		t.Fatal(err)
	}
	path := func(f, u int64) string { return "/api/users/" + itoa(f) + "/members/" + itoa(u) }
	families := func() map[int64][]int64 {
		t.Helper()
		w := e.do("GET", "/api/users", "", admin)
		var list []auth.User
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil {
			t.Fatalf("list %d %s", w.Code, w.Body)
		}
		out := map[int64][]int64{}
		for _, u := range list {
			out[u.ID] = u.Families
		}
		return out
	}
	if got := families(); len(got[anna.ID]) != 0 || strings.Contains(e.do("GET", "/api/users", "", admin).Body.String(), `"families"`) {
		t.Fatalf("a Family has no members at first: %v", got)
	}

	for range 2 { // idempotent
		if w := e.do("PUT", path(fam.ID, anna.ID), "", admin); w.Code != 204 {
			t.Fatalf("PUT %d %s", w.Code, w.Body)
		}
	}
	if got := families(); len(got[anna.ID]) != 1 || got[anna.ID][0] != fam.ID || len(got[fam.ID]) != 0 {
		t.Fatalf("families %v", got)
	}
	if w := e.do("GET", "/api/users", "", admin); !strings.Contains(w.Body.String(), `"families":[`+itoa(fam.ID)+`]`) || !strings.Contains(w.Body.String(), `"isFamily":true`) {
		t.Fatalf("list %s", w.Body)
	}
	// a person is no Family, and /api/me tells which profile is
	annaSession := session(e.do("POST", "/api/login", `{"userId":`+itoa(anna.ID)+`}`, nil))
	if me := e.do("GET", "/api/me", "", annaSession); !strings.Contains(me.Body.String(), `"isFamily":false`) {
		t.Fatalf("me %s", me.Body)
	}

	// a person who is not an admin changes nothing
	for _, m := range []string{"PUT", "DELETE"} {
		if w := e.do(m, path(fam.ID, anna.ID), "", annaSession); w.Code != 403 {
			t.Fatalf("%s as a person: %d", m, w.Code)
		}
		if w := e.do(m, path(fam.ID, anna.ID), "", nil); w.Code != 401 {
			t.Fatalf("%s signed out: %d", m, w.Code)
		}
	}
	if got := families(); len(got[anna.ID]) != 1 {
		t.Fatalf("a refused request changed the members: %v", got)
	}

	if w := e.do("DELETE", path(fam.ID, anna.ID), "", admin); w.Code != 204 {
		t.Fatalf("DELETE %d %s", w.Code, w.Body)
	}
	if w := e.do("DELETE", path(fam.ID, anna.ID), "", admin); w.Code != 204 {
		t.Fatalf("DELETE again %d %s", w.Code, w.Body)
	}
	if got := families(); len(got[anna.ID]) != 0 {
		t.Fatalf("families after DELETE %v", got)
	}

	// the id is not a Family's
	for _, m := range []string{"PUT", "DELETE"} {
		if w := e.do(m, path(anna.ID, anna.ID), "", admin); w.Code != 400 || !strings.Contains(w.Body.String(), "Это не профиль «Семья»") {
			t.Fatalf("%s into a person: %d %s", m, w.Code, w.Body)
		}
	}
	// a Family, another Family and a managed account cannot be members
	for name, id := range map[string]int64{"itself": fam.ID, "another Family": other.ID, "managed account": managed.ID} {
		if w := e.do("PUT", path(fam.ID, id), "", admin); w.Code != 400 || !strings.Contains(w.Body.String(), "Этот профиль нельзя добавить в Семью") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// nobody there, or not an id
	if w := e.do("PUT", path(fam.ID, 9999), "", admin); w.Code != 404 {
		t.Fatalf("no such member: %d %s", w.Code, w.Body)
	}
	if w := e.do("PUT", path(9999, anna.ID), "", admin); w.Code != 404 {
		t.Fatalf("no such Family: %d %s", w.Code, w.Body)
	}
	if w := e.do("PUT", "/api/users/"+itoa(fam.ID)+"/members/x", "", admin); w.Code != 400 {
		t.Fatalf("bad id: %d %s", w.Code, w.Body)
	}

	// a Family is neither an administrator nor a kid's profile
	for _, body := range []string{
		`{"name":"Ещё","family":true,"isAdmin":true,"password":"abcdef-ghijk"}`,
		`{"name":"Ещё","family":true,"isAdmin":true}`,
		`{"name":"Ещё","family":true,"isKid":true}`,
	} {
		if w := e.do("POST", "/api/users", body, admin); w.Code != 400 || !strings.Contains(w.Body.String(), "Профиль «Семья» не может быть админом или детским") {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	for _, body := range []string{`{"isAdmin":true}`, `{"isAdmin":true,"password":"abcdef-ghijk"}`, `{"isKid":true}`} {
		if w := e.do("PATCH", "/api/users/"+itoa(fam.ID), body, admin); w.Code != 400 || !strings.Contains(w.Body.String(), "Профиль «Семья» не может быть админом или детским") {
			t.Fatalf("PATCH %s: %d %s", body, w.Code, w.Body)
		}
	}
	// its members go with the profile
	if w := e.do("PUT", path(fam.ID, anna.ID), "", admin); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if w := e.do("DELETE", "/api/users/"+itoa(fam.ID), "", admin); w.Code != 204 {
		t.Fatalf("delete the Family %d %s", w.Code, w.Body)
	}
	if got := families(); len(got[anna.ID]) != 0 {
		t.Fatalf("families after the Family went %v", got)
	}
}

// A device signed in as the Family keeps no history of its own: the Family
// writes under its own profile only.
func TestFamilySessionRefusesSeparateHistory(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	admin := e.setup()
	fam := e.addUser(`{"name":"Семья","family":true}`, admin)
	anna := e.addUser(`{"name":"Anna"}`, admin)
	famSession := session(e.do("POST", "/api/login", `{"userId":`+itoa(fam.ID)+`}`, nil))
	if famSession == nil {
		t.Fatal("the Family signs in")
	}
	const msg = "У профиля «Семья» нет отдельной истории"
	for _, body := range []string{`{"separate":true}`, `{"separate":true,"accountId":` + itoa(anna.ID) + `}`} {
		if w := e.do("PUT", "/api/me/devices/current/history", body, famSession); w.Code != 400 || !strings.Contains(w.Body.String(), msg) {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if w := e.do("POST", "/api/me/managed", `{"name":"Гостиная"}`, famSession); w.Code != 400 || !strings.Contains(w.Body.String(), msg) {
		t.Fatalf("a managed account for the Family: %d %s", w.Code, w.Body)
	}
	// an admin switching the Family's device is refused the same way
	var devs struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	json.Unmarshal(e.do("GET", "/api/me/devices", "", famSession).Body.Bytes(), &devs)
	if len(devs.Items) == 0 {
		t.Fatal("the Family has no device in the list")
	}
	if w := e.do("PUT", "/api/admin/devices/"+itoa(devs.Items[0].ID)+"/history", `{"separate":true}`, admin); w.Code != 400 || !strings.Contains(w.Body.String(), msg) {
		t.Fatalf("admin switching the Family's device: %d %s", w.Code, w.Body)
	}
	// switching off stays harmless, and a person is unaffected
	if w := e.do("PUT", "/api/me/devices/current/history", `{"separate":false}`, famSession); w.Code != 200 {
		t.Fatalf("switching off: %d %s", w.Code, w.Body)
	}
	if n := countRows(t, e.db, `SELECT COUNT(*) FROM users WHERE owner_id IS NOT NULL`); n != 0 {
		t.Fatalf("%d managed accounts were made", n)
	}
}

func countRows(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
