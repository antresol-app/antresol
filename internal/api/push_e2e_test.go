package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/notify"
)

// pushClock is the clock of a push test: the notify service's Now, moved by
// the test.
type pushClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *pushClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *pushClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// pushRequest is what the fake relay received: the request and its body as
// the relay's contract has it.
type pushRequest struct {
	method, path, contentType string
	msg                       notify.RelayMsg
}

// fakeRelayServer is a relay over HTTP that takes everything (202) and keeps
// what it was sent.
type fakeRelayServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []pushRequest
}

func newFakeRelayServer(t *testing.T) *fakeRelayServer {
	t.Helper()
	r := &fakeRelayServer{}
	r.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var m notify.RelayMsg
		if err := json.NewDecoder(req.Body).Decode(&m); err != nil {
			t.Errorf("relay: body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		r.reqs = append(r.reqs, pushRequest{req.Method, req.URL.Path, req.Header.Get("Content-Type"), m})
		r.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(r.Close)
	return r
}

func (r *fakeRelayServer) got() []pushRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]pushRequest(nil), r.reqs...)
}

// addEpisodes adds episodes from..to of season 1 of a series to the library.
func (e *libEnv) addEpisodes(title string, from, to int) {
	e.t.Helper()
	for i := from; i <= to; i++ {
		p := filepath.Join(e.media, title+" s01e0"+itoa(int64(i))+".mkv")
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			e.t.Fatal(err)
		}
		if _, err := e.repo.UpsertEpisode(context.Background(), library.EpisodeInput{SeriesTitle: title, SeriesRating: "16+",
			Season: 1, Episode: i, File: library.FileInput{Path: p, Size: 1}}); err != nil {
			e.t.Fatal(err)
		}
	}
}

// The whole push path: an app registers, a series from «Хочу посмотреть»
// gets three episodes, the settled message reaches the relay encrypted and
// opens to the series; the badge it carries goes to zero when the
// notification is opened, in a message of its own after a minute; signing
// out takes the device, and nothing goes any more.
func TestPushEndToEnd(t *testing.T) {
	t.Parallel()
	relay := newFakeRelayServer(t)
	clock := &pushClock{t: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}
	var svc *notify.Service
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) {
		d.DB = db
		svc = &notify.Service{DB: db, Users: d.Users, Secret: []byte("s"), Now: clock.now, Location: time.UTC,
			Relay: notify.NewHTTPRelay(relay.URL, relay.Client())}
		d.Notify = svc
	})
	ctx := context.Background()
	const lang = "ru"
	key := bytes.Repeat([]byte{7}, 32)

	// the app signs in and registers its device
	tok := e.app(1, "phone-0001")
	kid := e.register(tok, pushBody("apns", "tok-1", pushKeyB64(7), lang))

	// a series of the library is in «Хочу посмотреть»; what the library has
	// by now is no news
	const title = "Тед Лассо"
	series, _ := e.series(title, "16+", 1)
	if w := e.do("POST", "/api/watchlist/"+itoa(series), "", e.admin); w.Code != http.StatusNoContent {
		t.Fatalf("watchlist: %d %s", w.Code, w.Body)
	}
	if err := svc.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.badgeOf(e.admin); n != 0 {
		t.Fatalf("badge %d before any news", n)
	}

	// three episodes come
	e.addEpisodes(title, 2, 4)
	if err := svc.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.badgeOf(e.admin); n != 1 {
		t.Fatalf("badge %d after three episodes of one series, want 1", n)
	}

	// the settle window is over: one message for the three, and no other
	clock.advance(11 * time.Minute)
	if err := svc.FlushPush(ctx); err != nil {
		t.Fatal(err)
	}
	sent := 0
	got := relay.got()[sent:]
	if len(got) != 1 {
		t.Fatalf("%d requests after the window, want 1: %+v", len(got), got)
	}
	r := got[0]
	if r.method != http.MethodPost || r.path != "/v1/push" || r.contentType != "application/json" {
		t.Errorf("request %s %s (%s)", r.method, r.path, r.contentType)
	}
	group := "g" + itoa(series)
	sum := sha256.Sum256([]byte("1:" + group))
	collapse := hex.EncodeToString(sum[:])[:32]
	m := r.msg
	if m.Platform != "apns" || m.Token != "tok-1" || m.Kid != kid || m.Badge != 1 || m.CollapseID != collapse || m.ThreadID != collapse || m.Ciphertext == "" {
		t.Fatalf("relay message %+v, want apns tok-1 %s badge 1 collapse %s", m, kid, collapse)
	}
	if strings.Contains(m.Ciphertext, title) || strings.Contains(m.CollapseID, group) {
		t.Error("the relay can read the title or the group")
	}
	pm, err := notify.Open(key, m.Kid, m.Ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	if pm.Title != title || pm.Group != group || pm.ThreadID != group || pm.Category != "" || pm.RequestID != 0 ||
		pm.Link != "/item/"+itoa(series) || !strings.Contains(pm.Body, "3") {
		t.Fatalf("message %+v", pm)
	}
	if _, err := notify.Open(key, "another-kid", m.Ciphertext); err == nil {
		t.Error("opened with another kid")
	}
	// it is not sent twice
	clock.advance(20 * time.Second)
	if err := svc.FlushPush(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(relay.got()) - sent; n != 1 {
		t.Fatalf("%d requests a flush later, want still 1", n)
	}
	sent = len(relay.got())

	// the notification is opened: the app tells the group it carried
	if w := e.do("POST", "/api/me/badge/seen", `{"group":"`+pm.Group+`"}`, nil, bearer(tok)...); w.Code != http.StatusNoContent {
		t.Fatalf("seen: %d %s", w.Code, w.Body)
	}
	if n := e.badgeOf(e.admin); n != 0 {
		t.Fatalf("badge %d after the group was opened", n)
	}
	// the device was told a number less than a minute ago: the new one waits
	if err := svc.FlushPush(ctx); err != nil {
		t.Fatal(err)
	}
	clock.advance(30 * time.Second)
	if err := svc.FlushPush(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(relay.got()) - sent; n != 0 {
		t.Fatalf("%d requests inside the minute, want 0", n)
	}
	clock.advance(31 * time.Second)
	if err := svc.FlushPush(ctx); err != nil {
		t.Fatal(err)
	}
	got = relay.got()[sent:]
	if len(got) != 1 {
		t.Fatalf("%d requests after the minute, want 1: %+v", len(got), got)
	}
	if b := got[0].msg; b.Ciphertext != "" || b.Badge != 0 || b.Kid != kid || b.Token != "tok-1" || b.Platform != "apns" || b.CollapseID != "" {
		t.Fatalf("badge-only message %+v", b)
	}
	// and it is said once
	clock.advance(10 * time.Minute)
	if err := svc.FlushPush(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(relay.got()) - sent; n != 1 {
		t.Fatalf("%d requests after the number was told, want 1", n)
	}
	sent = len(relay.got())

	// another episode waits for its window as the app signs out: its device
	// goes with the session and the news is no longer sent anywhere
	e.addEpisodes(title, 5, 5)
	if err := svc.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.badgeOf(e.admin); n != 1 {
		t.Fatalf("badge %d after a new episode, want 1", n)
	}
	if w := e.do("POST", "/api/logout", "", nil, bearer(tok)...); w.Code != http.StatusNoContent {
		t.Fatalf("logout: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/me", "", nil, bearer(tok)...); w.Code != http.StatusUnauthorized {
		t.Fatalf("the session after logout: %d", w.Code)
	}
	if devs := e.devicesOf(svc, 1); len(devs) != 0 {
		t.Fatalf("devices after logout: %+v", devs)
	}
	for i := 0; i < 3; i++ {
		clock.advance(11 * time.Minute)
		if err := svc.FlushPush(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(relay.got()) - sent; n != 0 {
		t.Fatalf("%d requests after logout, want 0: %+v", n, relay.got()[sent:])
	}
	var waiting int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM notify_events WHERE user_id=1 AND push_on=1 AND push_sent_at IS NULL`).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	if waiting != 0 {
		t.Fatalf("%d events still wait for push of a profile with no device", waiting)
	}
}
