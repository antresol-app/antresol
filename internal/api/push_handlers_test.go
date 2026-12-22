package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/notify"
)

// nopRelay is a relay that takes everything.
type nopRelay struct{}

func (nopRelay) Send(context.Context, notify.RelayMsg) error { return nil }

func newPushEnv(t *testing.T) (*libEnv, *notify.Service) {
	t.Helper()
	var svc *notify.Service
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) {
		d.DB = db
		svc = &notify.Service{DB: db, Users: d.Users, Secret: []byte("s")}
		d.Notify = svc
	})
	return e, svc
}

// app signs the profile in on an app (a native session) and returns its
// token, ready for bearer().
func (e *libEnv) app(uid int64, device string) string {
	e.t.Helper()
	pass := ""
	if uid == 1 {
		pass = adminPass
	}
	return e.deviceLogin(uid, pass, device)
}

func pushKeyB64(n byte) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{n}, 32)) }

func pushBody(platform, token, key, lang string) string {
	return `{"platform":"` + platform + `","token":"` + token + `","key":"` + key + `","lang":"` + lang + `"}`
}

// register has the app with token tok register a push device and returns its kid.
func (e *libEnv) register(tok, body string) string {
	e.t.Helper()
	w := e.do("POST", "/api/me/push/device", body, nil, bearer(tok)...)
	if w.Code != 200 {
		e.t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	return decodeJSON[struct{ Kid string }](e.t, w.Body.Bytes()).Kid
}

func (e *libEnv) devicesOf(svc *notify.Service, uid int64) []notify.PushDevice {
	e.t.Helper()
	got, err := svc.PushDevices(context.Background(), uid)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

func TestPushRegisterDevice(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	tok := e.app(1, "phone-0001")
	w := e.do("POST", "/api/me/push/device", pushBody("apns", "tok-1", pushKeyB64(1), " en "), nil, bearer(tok)...)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("register: %d %s %v", w.Code, w.Body, w.Header())
	}
	kid := decodeJSON[struct{ Kid string }](t, w.Body.Bytes()).Kid
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(kid) {
		t.Fatalf("kid %q", kid)
	}
	got := e.devicesOf(svc, 1)
	if len(got) != 1 {
		t.Fatalf("%d devices, want 1: %+v", len(got), got)
	}
	d := got[0]
	if d.Kid != kid || d.Platform != "apns" || d.Token != "tok-1" || d.Lang != "en" || !bytes.Equal(d.Key, bytes.Repeat([]byte{1}, 32)) ||
		d.SessionToken != auth.TokenHash(tok) {
		t.Fatalf("device %+v", d)
	}
	// the same session registers again: one device, a new kid, the language
	// the app speaks that the server does not is left to the profile's
	kid2 := e.register(tok, pushBody("apns-sandbox", "tok-2", pushKeyB64(2), "de"))
	got = e.devicesOf(svc, 1)
	if len(got) != 1 || got[0].Kid != kid2 || kid2 == kid || got[0].Platform != "apns-sandbox" || got[0].Lang != "" {
		t.Fatalf("after a second registration: %+v", got)
	}
	// a poll device needs no token
	tok2 := e.app(1, "phone-0002")
	e.register(tok2, pushBody("poll", "", pushKeyB64(3), "ru"))
	if got := e.devicesOf(svc, 1); len(got) != 2 || got[1].Platform != "poll" || got[1].Lang != "ru" {
		t.Fatalf("with a poll device: %+v", got)
	}
}

func TestPushRegisterNeedsAnApp(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	// a browser's session
	w := e.do("POST", "/api/me/push/device", pushBody("fcm", "tok", pushKeyB64(1), "ru"), e.admin)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"error"`) {
		t.Fatalf("web: %d %s", w.Code, w.Body)
	}
	// an API key has no session at all, and may not write devices anyway
	key := e.newKey(e.admin, auth.ScopeAct)
	if w := e.do("POST", "/api/me/push/device", pushBody("fcm", "tok", pushKeyB64(1), "ru"), nil, bearer(key)...); w.Code != http.StatusForbidden {
		t.Fatalf("api key: %d %s", w.Code, w.Body)
	}
	// no session
	if w := e.do("POST", "/api/me/push/device", pushBody("fcm", "tok", pushKeyB64(1), "ru"), nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d %s", w.Code, w.Body)
	}
	if got := e.devicesOf(svc, 1); len(got) != 0 {
		t.Fatalf("devices after refusals: %+v", got)
	}
}

func TestPushRegisterRejects(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	tok := e.app(1, "phone-0001")
	for name, body := range map[string]string{
		"short key":   pushBody("apns", "tok", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 31)), "ru"),
		"long key":    pushBody("apns", "tok", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 33)), "ru"),
		"not base64":  pushBody("apns", "tok", "!!!not base64!!!", "ru"),
		"no key":      `{"platform":"apns","token":"tok"}`,
		"platform":    pushBody("wns", "tok", pushKeyB64(1), "ru"),
		"no platform": pushBody("", "tok", pushKeyB64(1), "ru"),
		"no token":    pushBody("fcm", "", pushKeyB64(1), "ru"),
		"long token":  pushBody("fcm", strings.Repeat("a", 5000), pushKeyB64(1), "ru"),
		"not json":    `push me`,
		"empty":       ``,
	} {
		w := e.do("POST", "/api/me/push/device", body, nil, bearer(tok)...)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if got := e.devicesOf(svc, 1); len(got) != 0 {
		t.Fatalf("devices after refusals: %+v", got)
	}
	// the message is in the caller's language
	w := e.do("POST", "/api/me/push/device", pushBody("apns", "tok", "AAAA", "ru"), nil, append(bearer(tok), "Accept-Language", "en")...)
	if w.Code != http.StatusBadRequest || strings.ContainsAny(w.Body.String(), "абвгдеж") {
		t.Fatalf("english message: %d %s", w.Code, w.Body)
	}
}

func TestPushKidRegistersADevice(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	kidID, _ := e.profile(`{"name":"Вася","isKid":true}`)
	tok := e.app(kidID, "kid-phone")
	kid := e.register(tok, pushBody("fcm", "tok-kid", pushKeyB64(4), "ru"))
	got := e.devicesOf(svc, kidID)
	if len(got) != 1 || got[0].Kid != kid {
		t.Fatalf("kid's devices %+v", got)
	}
	// and may take it away again
	if w := e.do("DELETE", "/api/me/push/device", "", nil, bearer(tok)...); w.Code != http.StatusNoContent {
		t.Fatalf("kid delete: %d %s", w.Code, w.Body)
	}
	if got := e.devicesOf(svc, kidID); len(got) != 0 {
		t.Fatalf("kid's devices after delete %+v", got)
	}
}

// An API key reads the push routes but never registers or lets go of an
// app's device, as it never touches the profile's other devices.
func TestPushKeyCannotChangeDevices(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	tok := e.app(1, "phone-0001")
	kid := e.register(tok, pushBody("poll", "", pushKeyB64(1), "ru"))
	key := e.newKey(e.admin, auth.ScopeAct)
	for name, c := range map[string][2]string{
		"delete by kid": {"DELETE", "/api/me/push/devices/" + kid},
		"delete own":    {"DELETE", "/api/me/push/device"},
		"register":      {"POST", "/api/me/push/device"},
	} {
		body := ""
		if c[0] == "POST" {
			body = pushBody("poll", "", pushKeyB64(2), "ru")
		}
		if w := e.do(c[0], c[1], body, nil, bearer(key)...); w.Code != http.StatusForbidden {
			t.Errorf("%s with a key: %d %s", name, w.Code, w.Body)
		}
	}
	if got := e.devicesOf(svc, 1); len(got) != 1 || got[0].Kid != kid {
		t.Fatalf("devices after the refused calls: %+v", got)
	}
	if w := e.do("GET", "/api/me/push/config", "", nil, bearer(key)...); w.Code != 200 {
		t.Fatalf("a key reads the config: %d %s", w.Code, w.Body)
	}
}

func TestPushUnregisterOwnDevice(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	tok := e.app(1, "phone-0001")
	other := e.app(1, "phone-0002")
	e.register(tok, pushBody("fcm", "tok-a", pushKeyB64(1), "ru"))
	keep := e.register(other, pushBody("fcm", "tok-b", pushKeyB64(2), "ru"))
	if w := e.do("DELETE", "/api/me/push/device", "", nil, bearer(tok)...); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if got := e.devicesOf(svc, 1); len(got) != 1 || got[0].Kid != keep {
		t.Fatalf("devices %+v, want only the other app's", got)
	}
	// nothing registered: still fine
	if w := e.do("DELETE", "/api/me/push/device", "", nil, bearer(tok)...); w.Code != http.StatusNoContent {
		t.Fatalf("delete again: %d %s", w.Code, w.Body)
	}
	if got := e.devicesOf(svc, 1); len(got) != 1 {
		t.Fatalf("devices after a second delete %+v", got)
	}
}

func TestPushUnregisterByKid(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	momID, _ := e.profile(`{"name":"Мама"}`)
	mine := e.app(1, "phone-0001")
	mineToo := e.app(1, "phone-0002")
	moms := e.app(momID, "phone-0003")
	kidMine := e.register(mine, pushBody("fcm", "tok-a", pushKeyB64(1), "ru"))
	kidToo := e.register(mineToo, pushBody("fcm", "tok-b", pushKeyB64(2), "ru"))
	kidMom := e.register(moms, pushBody("fcm", "tok-c", pushKeyB64(3), "ru"))

	// another profile's device, and one nobody has: 404, nothing removed
	for _, kid := range []string{kidMom, "0123456789abcdef0123456789abcdef", "x"} {
		if w := e.do("DELETE", "/api/me/push/devices/"+kid, "", nil, bearer(mine)...); w.Code != http.StatusNotFound {
			t.Errorf("delete %s: %d %s", kid, w.Code, w.Body)
		}
	}
	if got := e.devicesOf(svc, momID); len(got) != 1 || got[0].Kid != kidMom {
		t.Fatalf("mom's device %+v", got)
	}
	// another app of the profile (from a browser too: it manages them)
	if w := e.do("DELETE", "/api/me/push/devices/"+kidToo, "", e.admin); w.Code != http.StatusNoContent {
		t.Fatalf("delete own other: %d %s", w.Code, w.Body)
	}
	if got := e.devicesOf(svc, 1); len(got) != 1 || got[0].Kid != kidMine {
		t.Fatalf("devices %+v", got)
	}
	if w := e.do("DELETE", "/api/me/push/devices/"+kidToo, "", e.admin); w.Code != http.StatusNotFound {
		t.Fatalf("delete twice: %d %s", w.Code, w.Body)
	}
}

func TestPushConfig(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	w := e.do("GET", "/api/me/push/config", "", e.admin)
	if got := decodeJSON[map[string]bool](t, w.Body.Bytes()); w.Code != 200 || len(got) != 2 || got["enabled"] || !got["poll"] {
		t.Fatalf("no relay: %d %s", w.Code, w.Body)
	}
	svc.Relay = nopRelay{}
	w = e.do("GET", "/api/me/push/config", "", e.admin)
	if got := decodeJSON[map[string]bool](t, w.Body.Bytes()); w.Code != 200 || len(got) != 2 || !got["enabled"] || !got["poll"] {
		t.Fatalf("with a relay: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me/push/config", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", w.Code)
	}
}

type pushBadge struct {
	Count int `json:"count"`
}

func (e *libEnv) badgeOf(c *http.Cookie) int {
	e.t.Helper()
	w := e.do("GET", "/api/me/badge", "", c)
	if w.Code != 200 {
		e.t.Fatalf("badge: %d %s", w.Code, w.Body)
	}
	return decodeJSON[pushBadge](e.t, w.Body.Bytes()).Count
}

func TestPushBadgeAndSeen(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	tok := e.app(1, "phone-0001")
	e.register(tok, pushBody("poll", "", pushKeyB64(1), "ru"))
	a, _ := e.movie("Брат", "16+", "0123456789abcdef")
	b, _ := e.movie("Брат 2", "16+", "0123456789abcdef")
	c, _ := e.movie("Сестра", "16+", "0123456789abcdef")
	if n := e.badgeOf(e.admin); n != 0 {
		t.Fatalf("badge %d, want 0", n)
	}
	for i, id := range []int64{a, b, c} {
		ok, err := svc.Enqueue(context.Background(), notify.Event{UserID: 1, Topic: notify.Episodes, Key: "ep:" + strconv.Itoa(i),
			ItemID: id, Data: notify.Data{Title: "T"}})
		if err != nil || !ok {
			t.Fatalf("enqueue: %v %v", ok, err)
		}
	}
	if n := e.badgeOf(e.admin); n != 3 {
		t.Fatalf("badge %d, want 3", n)
	}
	w := e.do("GET", "/api/me/badge", "", nil, bearer(tok)...)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || decodeJSON[pushBadge](t, w.Body.Bytes()).Count != 3 {
		t.Fatalf("badge by an app: %d %s %v", w.Code, w.Body, w.Header())
	}
	// an item: the player's report, as the app sends it
	if w := e.do("POST", "/api/me/badge/seen", `{"itemId":`+itoa(a)+`}`, nil, bearer(tok)...); w.Code != http.StatusNoContent {
		t.Fatalf("seen item: %d %s", w.Code, w.Body)
	}
	if n := e.badgeOf(e.admin); n != 2 {
		t.Fatalf("badge %d after an item, want 2", n)
	}
	// a group: the notification opened
	if w := e.do("POST", "/api/me/badge/seen", `{"group":"i`+itoa(b)+`"}`, nil, bearer(tok)...); w.Code != http.StatusNoContent {
		t.Fatalf("seen group: %d %s", w.Code, w.Body)
	}
	if n := e.badgeOf(e.admin); n != 1 {
		t.Fatalf("badge %d after a group, want 1", n)
	}
	// a group nobody has is no error
	if w := e.do("POST", "/api/me/badge/seen", `{"group":"g999999"}`, e.admin); w.Code != http.StatusNoContent {
		t.Fatalf("seen unknown group: %d %s", w.Code, w.Body)
	}
	for name, body := range map[string]string{
		"neither":      `{}`,
		"both":         `{"itemId":` + itoa(c) + `,"group":"i` + itoa(c) + `"}`,
		"item, topic":  `{"itemId":` + itoa(c) + `,"topic":"episodes"}`,
		"group, topic": `{"group":"i` + itoa(c) + `","topic":"episodes"}`,
		"blank topic":  `{"topic":"  "}`,
		"zero item":    `{"itemId":0}`,
		"negative":     `{"itemId":-4}`,
		"empty group":  `{"group":""}`,
		"blank group":  `{"group":"  "}`,
		"not json":     `seen`,
		"empty body":   ``,
		"item as text": `{"itemId":"x"}`,
	} {
		if w := e.do("POST", "/api/me/badge/seen", body, e.admin); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if n := e.badgeOf(e.admin); n != 1 {
		t.Fatalf("badge %d after refusals, want 1", n)
	}
}

// A topic is seen by the page that shows its events: a download or an
// answered request has no title to open.
func TestPushBadgeSeenTopic(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	const mine = "addon:files:mine"
	svc.SetAddonTopics(func(context.Context) []notify.AddonTopic {
		return []notify.AddonTopic{{Addon: "files", Topic: "mine", Title: map[string]string{"en": "My files"}, Audience: "adults", Personal: true}}
	})
	tok := e.app(1, "phone-0001")
	e.register(tok, pushBody("poll", "", pushKeyB64(1), "ru"))
	enqueue := func(uid int64, topic, key string) {
		t.Helper()
		if ok, err := svc.Enqueue(context.Background(), notify.Event{UserID: uid, Topic: topic, Key: key, Data: notify.Data{Title: "T"}}); err != nil || !ok {
			t.Fatalf("enqueue %s: %v %v", key, ok, err)
		}
	}
	enqueue(1, mine, "dl:abc")
	enqueue(1, mine, "dl:def")
	enqueue(1, notify.Requests, "req:5:approved")
	if n := e.badgeOf(e.admin); n != 3 {
		t.Fatalf("badge %d, want 3", n)
	}
	if w := e.do("POST", "/api/me/badge/seen", `{"topic":" `+mine+` "}`, nil, bearer(tok)...); w.Code != http.StatusNoContent {
		t.Fatalf("seen topic: %d %s", w.Code, w.Body)
	}
	if n := e.badgeOf(e.admin); n != 1 {
		t.Fatalf("badge %d after the downloads page, want 1", n)
	}
	// a topic nobody has is no error
	if w := e.do("POST", "/api/me/badge/seen", `{"topic":"addon:nothing:here"}`, e.admin); w.Code != http.StatusNoContent {
		t.Fatalf("seen unknown topic: %d %s", w.Code, w.Body)
	}
	if n := e.badgeOf(e.admin); n != 1 {
		t.Fatalf("badge %d after an unknown topic, want 1", n)
	}
	if w := e.do("POST", "/api/me/badge/seen", `{"topic":"requests"}`, e.admin); w.Code != http.StatusNoContent {
		t.Fatalf("seen requests: %d %s", w.Code, w.Body)
	}
	if n := e.badgeOf(e.admin); n != 0 {
		t.Fatalf("badge %d after the requests page, want 0", n)
	}
}

// An app sets only its push topics: PUT /api/me/push/topics changes the ones
// it lists and touches nothing else (not the address, not the letters' topics,
// not the quiet hours), and answers what GET /api/me/notify has as push.
func TestPushTopicsOnly(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	tok := e.app(1, "phone-0001")
	e.register(tok, pushBody("poll", "", pushKeyB64(1), "ru"))
	if w := e.do("PUT", "/api/me/notify", `{"email":"a@example.com","episodes":true,"available":true,"quietHours":false}`, e.admin); w.Code != 200 {
		t.Fatalf("mail settings: %d %s", w.Code, w.Body)
	}
	before := decodeJSON[notifyOut](t, e.do("GET", "/api/me/notify", "", e.admin).Body.Bytes())
	m, _ := e.movie("Брат", "16+", "0123456789abcdef")
	if ok, err := svc.Enqueue(context.Background(), notify.Event{UserID: 1, Topic: notify.Available, Key: "av:1", ItemID: m, Data: notify.Data{Title: "T"}}); err != nil || !ok {
		t.Fatalf("enqueue: %v %v", ok, err)
	}
	waiting := func() int {
		return rowsOf(t, e.db, `SELECT COUNT(*) FROM notify_events WHERE user_id=1 AND push_on=1 AND push_sent_at IS NULL`)
	}
	if waiting() != 1 {
		t.Fatalf("%d events wait for push, want 1", waiting())
	}
	body := `{"topics":[{"topic":"available","on":false},{"topic":"server_health","on":true},{"topic":"nonsense","on":true},{"topic":"addon:nothing:here","on":true}]}`
	w := e.do("PUT", "/api/me/push/topics", body, nil, bearer(tok)...)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("save push topics: %d %s %v", w.Code, w.Body, w.Header())
	}
	got := decodeJSON[notify.PushPrefs](t, w.Body.Bytes())
	on := map[string]bool{}
	for _, pt := range got.Topics {
		on[pt.Topic] = pt.On
		if pt.Title == "" {
			t.Errorf("topic %s has no title", pt.Topic)
		}
	}
	if v, ok := on["available"]; !ok || v {
		t.Errorf("available: listed %v, on %v; want off", ok, v)
	}
	if v := on["server_health"]; !v {
		t.Error("server_health is not on")
	}
	if !on["episodes"] || !on["request_pending"] {
		t.Errorf("topics not listed in the save changed: %v", on)
	}
	if _, ok := on["nonsense"]; ok {
		t.Error("an unknown topic is listed")
	}
	if len(got.Devices) != 1 {
		t.Errorf("%d devices in the answer, want 1", len(got.Devices))
	}
	// the letters' side is as it was
	after := decodeJSON[notifyOut](t, e.do("GET", "/api/me/notify", "", e.admin).Body.Bytes())
	if after.Email != "a@example.com" || !after.Episodes || !after.Available || after.QuietHours != before.QuietHours || after.EmailOn != before.EmailOn ||
		after.Requests != before.Requests {
		t.Fatalf("mail settings changed: before %+v, after %+v", before.Prefs, after.Prefs)
	}
	if !slices.Equal(after.Topics, before.Topics) {
		t.Fatalf("topics offered changed: %v -> %v", before.Topics, after.Topics)
	}
	// and the answer is what GET /api/me/notify names push
	if a, b := w.Body.String(), mustJSON(t, after.Push); strings.TrimSpace(a) != b {
		t.Fatalf("answer %s\nGET push %s", a, b)
	}
	// what waited for the topic turned off is let go
	if waiting() != 0 {
		t.Fatalf("%d events still wait for push after the topic was turned off", waiting())
	}
	// no topics: nothing changes; unreadable: 400
	if w := e.do("PUT", "/api/me/push/topics", `{"topics":[]}`, e.admin); w.Code != 200 {
		t.Fatalf("no topics: %d %s", w.Code, w.Body)
	}
	for name, b := range map[string]string{"not json": `topics`, "empty": ``} {
		if w := e.do("PUT", "/api/me/push/topics", b, e.admin); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// a kid's are its admin's to set, as the letters' are
	kidID, _ := e.profile(`{"name":"Вася","isKid":true}`)
	kidTok := e.app(kidID, "kid-phone")
	if w := e.do("PUT", "/api/me/push/topics", body, nil, bearer(kidTok)...); w.Code != http.StatusForbidden {
		t.Fatalf("a kid's own save: %d %s", w.Code, w.Body)
	}
	if n := rowsOf(t, e.db, `SELECT COUNT(*) FROM notify_push_prefs WHERE user_id=?`, kidID); n != 0 {
		t.Fatalf("the refused save wrote %d rows", n)
	}
	// signed out
	if w := e.do("PUT", "/api/me/push/topics", body, nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d %s", w.Code, w.Body)
	}
}

type pushFeedOut struct {
	Items []struct {
		ID        int64              `json:"id"`
		Message   notify.PushMessage `json:"message"`
		CreatedAt string             `json:"createdAt"`
	} `json:"items"`
	Badge int `json:"badge"`
}

// outbox adds a message of uid made now; outboxAt one made at (Unix seconds).
func (e *libEnv) outbox(uid int64, title string) int64 {
	return e.outboxAt(uid, title, time.Now().Unix())
}

func (e *libEnv) outboxAt(uid int64, title string, at int64) int64 {
	e.t.Helper()
	res, err := e.db.Exec(`INSERT INTO push_outbox(user_id, json, created_at) VALUES(?,?,?)`, uid,
		`{"title":"`+title+`","body":"b","link":"/","group":"g1","category":"","requestId":0,"threadId":"t","poster":""}`, at)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func (e *libEnv) feed(path string, tok string) (int, pushFeedOut) {
	e.t.Helper()
	w := e.do("GET", path, "", nil, bearer(tok)...)
	if w.Code != 200 {
		return w.Code, pushFeedOut{}
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		e.t.Fatalf("feed cache header %v", w.Header())
	}
	return w.Code, decodeJSON[pushFeedOut](e.t, w.Body.Bytes())
}

func TestPushFeed(t *testing.T) {
	e, _ := newPushEnv(t)
	momID, _ := e.profile(`{"name":"Мама"}`)
	tok := e.app(1, "phone-0001")
	e.register(tok, pushBody("poll", "", pushKeyB64(1), "ru"))
	id1 := e.outbox(1, "one")
	e.outbox(momID, "mom's")
	id2 := e.outbox(1, "two")
	id3 := e.outbox(1, "three")

	code, got := e.feed("/api/me/push/feed", tok)
	if code != 200 || len(got.Items) != 3 || got.Items[0].ID != id1 || got.Items[1].ID != id2 || got.Items[2].ID != id3 {
		t.Fatalf("feed: %d %+v", code, got)
	}
	m := got.Items[0].Message
	if m.Title != "one" || m.Body != "b" || m.Link != "/" || m.Group != "g1" || m.ThreadID != "t" {
		t.Fatalf("first item %+v", got.Items[0])
	}
	if at, err := time.Parse(time.RFC3339, got.Items[0].CreatedAt); err != nil || time.Since(at) > time.Minute || time.Since(at) < -time.Minute {
		t.Fatalf("first item made at %q (%v), want about now", got.Items[0].CreatedAt, err)
	}
	// after: what came later, oldest first
	code, got = e.feed("/api/me/push/feed?after="+itoa(id1), tok)
	if code != 200 || len(got.Items) != 2 || got.Items[0].ID != id2 || got.Items[1].ID != id3 {
		t.Fatalf("after %d: %d %+v", id1, code, got)
	}
	if _, got = e.feed("/api/me/push/feed?after="+itoa(id3), tok); len(got.Items) != 0 {
		t.Fatalf("after the last: %+v", got)
	}
	// the answer's items are a list even when empty
	w := e.do("GET", "/api/me/push/feed?after="+itoa(id3), "", nil, bearer(tok)...)
	if !strings.Contains(w.Body.String(), `"items":[]`) || !strings.Contains(w.Body.String(), `"badge":0`) {
		t.Fatalf("empty feed %s", w.Body)
	}
	for _, bad := range []string{"abc", "-1", "1.5"} {
		if w := e.do("GET", "/api/me/push/feed?after="+bad, "", nil, bearer(tok)...); w.Code != http.StatusBadRequest {
			t.Errorf("after=%s: %d %s", bad, w.Code, w.Body)
		}
	}
}

// A device is told of what came after it registered: an app installed today
// does not get the week of messages other devices have already read, and
// one that registers again with the same session keeps what it has not
// fetched. (The registration moment is set by hand: a test cannot wait for
// the clock's second to turn.)
func TestPushFeedStartsAtTheDevice(t *testing.T) {
	t.Parallel()
	e, _ := newPushEnv(t)
	now := time.Now().Unix()
	e.outboxAt(1, "last week", now-6*24*3600)
	e.outboxAt(1, "an hour ago", now-3600)
	tok := e.app(1, "phone-0001")
	e.register(tok, pushBody("poll", "", pushKeyB64(1), "ru"))
	if code, got := e.feed("/api/me/push/feed", tok); code != 200 || len(got.Items) != 0 {
		t.Fatalf("a new device got the old messages: %d %+v", code, got)
	}
	setCreated := func(token string, at int64) {
		t.Helper()
		if _, err := e.db.Exec(`UPDATE push_devices SET created_at=? WHERE session_token=?`, at, auth.TokenHash(token)); err != nil {
			t.Fatal(err)
		}
	}
	// the device registered two hours ago (the week-old message is before it,
	// the one of an hour ago after it); another message came after
	setCreated(tok, now-7200)
	kept := e.outboxAt(1, "came after it registered", now-3600)
	// it registers again (a new key, the same session): what it did not
	// fetch yet is still there
	e.register(tok, pushBody("poll", "", pushKeyB64(2), "ru"))
	_, got := e.feed("/api/me/push/feed", tok)
	if len(got.Items) != 2 || got.Items[0].Message.Title != "an hour ago" || got.Items[1].ID != kept {
		t.Fatalf("after registering again: %+v", got)
	}
	// another device of the profile registers later, and starts from its
	// own moment
	late := e.app(1, "phone-0002")
	e.register(late, pushBody("poll", "", pushKeyB64(3), "ru"))
	setCreated(late, now-1800)
	newer := e.outboxAt(1, "newer", now-600)
	if _, got = e.feed("/api/me/push/feed", late); len(got.Items) != 1 || got.Items[0].ID != newer {
		t.Fatalf("the second device: %+v, want only the newer message", got)
	}
}

func TestPushFeedHoldsFifty(t *testing.T) {
	t.Parallel()
	e, _ := newPushEnv(t)
	tok := e.app(1, "phone-0001")
	e.register(tok, pushBody("poll", "", pushKeyB64(1), "ru"))
	var ids []int64
	for i := 0; i < 60; i++ {
		ids = append(ids, e.outbox(1, "m"+strconv.Itoa(i)))
	}
	_, got := e.feed("/api/me/push/feed", tok)
	if len(got.Items) != 50 || got.Items[0].ID != ids[0] || got.Items[49].ID != ids[49] {
		t.Fatalf("%d items", len(got.Items))
	}
	_, got = e.feed("/api/me/push/feed?after="+itoa(ids[49]), tok)
	if len(got.Items) != 10 || got.Items[0].ID != ids[50] {
		t.Fatalf("%d items after the first fifty", len(got.Items))
	}
}

func TestPushFeedOnlyForAPollApp(t *testing.T) {
	t.Parallel()
	e, svc := newPushEnv(t)
	// made after every app below registers (a device is told only of what
	// came after it)
	e.outboxAt(1, "one", time.Now().Unix()+3600)
	// the session of a browser, and an app with no device
	if w := e.do("GET", "/api/me/push/feed", "", e.admin); w.Code != 200 || !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatalf("web: %d %s", w.Code, w.Body)
	}
	bare := e.app(1, "phone-0001")
	if code, got := e.feed("/api/me/push/feed", bare); code != 200 || len(got.Items) != 0 {
		t.Fatalf("app with no device: %d %+v", code, got)
	}
	// an app of the same profile reached by a relay: nothing waits for it
	relayed := e.app(1, "phone-0002")
	e.register(relayed, pushBody("fcm", "tok", pushKeyB64(1), "ru"))
	if code, got := e.feed("/api/me/push/feed", relayed); code != 200 || len(got.Items) != 0 {
		t.Fatalf("relayed app: %d %+v", code, got)
	}
	// the poll app of the profile reads what waits; the badge comes either way
	polled := e.app(1, "phone-0003")
	e.register(polled, pushBody("poll", "", pushKeyB64(2), "ru"))
	if code, got := e.feed("/api/me/push/feed", polled); code != 200 || len(got.Items) != 1 {
		t.Fatalf("poll app: %d %+v", code, got)
	}
	// with a badge to tell
	a, _ := e.movie("Брат", "16+", "0123456789abcdef")
	if ok, err := svc.Enqueue(context.Background(), notify.Event{UserID: 1, Topic: notify.Episodes, Key: "ep:1", ItemID: a, Data: notify.Data{Title: "T"}}); err != nil || !ok {
		t.Fatalf("enqueue: %v %v", ok, err)
	}
	if _, got := e.feed("/api/me/push/feed", relayed); got.Badge != 1 || len(got.Items) != 0 {
		t.Fatalf("relayed app's badge: %+v", got)
	}
	if _, got := e.feed("/api/me/push/feed", polled); got.Badge != 1 || len(got.Items) != 1 {
		t.Fatalf("poll app's badge: %+v", got)
	}
	if w := e.do("GET", "/api/me/push/feed", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", w.Code)
	}
}
