package api

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/events"
	"github.com/antresol-app/antresol/internal/metadata/tmdb"
)

// sendEnv is a library with the offers' database, a bus, fake addons and
// (optionally) a fake TMDB.
type sendEnv struct {
	*libEnv
	fake *fakeAddons
	bus  *events.Bus
	ss   *auth.Sessions

	mu     sync.Mutex
	adopts []pendingCall // family.adopt calls
}

func newSendEnv(t *testing.T, titles *tmdb.Client) *sendEnv {
	t.Helper()
	e := &sendEnv{bus: &events.Bus{},
		fake: &fakeAddons{installed: map[string]addons.Installed{}, status: map[string]addons.Status{},
			sock: map[string]string{}, tokens: map[string]string{}, webRoot: t.TempDir()}}
	e.libEnv = newLibEnvWith(t, func(d *Deps, db *sql.DB) {
		d.DB, d.Events = db, e.bus
		d.AddonHooks = &addons.Hooks{T: e.fake, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		if titles != nil {
			d.Titles = titles
		}
	})
	e.ss = auth.NewSessions(e.db)
	return e
}

// tv signs profile userID in on the TV deviceID (named name) and returns
// the session's token.
func (e *sendEnv) tv(userID int64, deviceID, name string) string {
	e.t.Helper()
	tok, err := e.ss.CreateDevice(context.Background(), userID, auth.DeviceInfo{ID: deviceID, Name: name, Model: "AppleTV14,1", Platform: auth.PlatformTVOS})
	if err != nil {
		e.t.Fatal(err)
	}
	return tok
}

// adoptAddon starts addon id (access "adults") answering family.adopt with 204.
func (e *sendEnv) adoptAddon(id string) {
	e.t.Helper()
	dir, err := os.MkdirTemp("/tmp", "st") // short: a unix socket path is at most 104 bytes on macOS
	if err != nil {
		e.t.Fatal(err)
	}
	sock := filepath.Join(dir, "a.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		e.t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/hooks/family.adopt" {
			http.NotFound(w, r)
			return
		}
		e.mu.Lock()
		e.adopts = append(e.adopts, pendingCall{body: b, user: r.Header.Get("X-Antresol-User")})
		e.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})}
	go srv.Serve(ln)
	e.t.Cleanup(func() { srv.Close(); os.RemoveAll(dir) })
	e.fake.mu.Lock()
	e.fake.installed[id] = addons.Installed{ID: id, Version: "1.0.0", Enabled: true,
		Manifest: addons.Manifest{ID: id, Version: "1.0.0", Contract: addons.ContractVersion, Access: "adults", Hooks: []string{"family.adopt"}}}
	e.fake.status[id] = addons.StatusRunning
	e.fake.sock[id] = sock
	e.fake.mu.Unlock()
}

func (e *sendEnv) adoptCalls() []pendingCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]pendingCall(nil), e.adopts...)
}

type sendResult struct {
	ID         int64     `json:"id"`
	DeviceName string    `json:"deviceName"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

// send posts body to /api/sendto as c and wants code.
func (e *sendEnv) send(c *http.Cookie, body string, code int) sendResult {
	e.t.Helper()
	w := e.do("POST", "/api/sendto", body, c)
	if w.Code != code {
		e.t.Fatalf("send %s: %d %s", body, w.Code, w.Body)
	}
	var out sendResult
	if code == 200 {
		out = decodeJSON[sendResult](e.t, w.Body.Bytes())
	}
	return out
}

func itemBody(deviceID string, itemID, posMs int64) string {
	return `{"deviceKey":"` + auth.DeviceKey(deviceID) + `","item":{"id":` + itoa(itemID) + `},"positionMs":` + itoa(posMs) + `}`
}

func onlineBody(deviceID string, tmdbID, posMs int64) string {
	return `{"deviceKey":"` + auth.DeviceKey(deviceID) + `","online":{"addon":"seed","way":"main","kind":"movie","tmdbId":` + itoa(tmdbID) +
		`,"ref":"play-ref-1","title":"Film Online","poster":"/api/images/0123456789abcdef0123456789abcdef01234567.jpg"},"positionMs":` + itoa(posMs) + `}`
}

type pendingOffer struct {
	ID   int64 `json:"id"`
	From struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"from"`
	Title      string          `json:"title"`
	Subtitle   string          `json:"subtitle"`
	Poster     string          `json:"poster"`
	Item       *sendItem       `json:"item"`
	Online     json.RawMessage `json:"online"`
	PositionMs int64           `json:"positionMs"`
	ExpiresAt  time.Time       `json:"expiresAt"`
}

// pending is the TV tok's offer (nil: 204).
func (e *sendEnv) pending(tok string) *pendingOffer {
	e.t.Helper()
	w := e.do("GET", "/api/sendto/pending", "", nil, bearer(tok)...)
	switch w.Code {
	case 204:
		return nil
	case 200:
		out := decodeJSON[struct{ Offer pendingOffer }](e.t, w.Body.Bytes())
		return &out.Offer
	}
	e.t.Fatalf("pending: %d %s", w.Code, w.Body)
	return nil
}

func (e *sendEnv) accept(tok string, id int64) (int, string) {
	w := e.do("POST", "/api/sendto/"+itoa(id)+"/accept", "", nil, bearer(tok)...)
	return w.Code, w.Body.String()
}

func TestSendtoTargetsAdultSeesAllKidSeesOwn(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	film, _ := e.movie("Film A", "6+", "0123456789")
	annaID, anna := e.profile(`{"name":"Anna"}`)
	kidID, kid := e.profile(`{"name":"Kira","isKid":true}`)
	famID, _ := e.profile(`{"name":"Family","family":true}`)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(kidID), "", e.admin)
	e.tv(1, "tv-living", "Living room")
	e.tv(annaID, "tv-bedroom", "Bedroom")
	e.tv(kidID, "tv-kids", "Kids room")
	e.tv(famID, "tv-hall", "Hall")
	// a phone is not a TV
	if _, err := e.ss.CreateDevice(context.Background(), annaID, auth.DeviceInfo{ID: "phone-1", Name: "Phone", Platform: auth.PlatformIOS}); err != nil {
		t.Fatal(err)
	}
	type target struct {
		DeviceKey string `json:"deviceKey"`
		Name      string `json:"name"`
		Platform  string `json:"platform"`
		Profile   struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"profile"`
		LastUsed *time.Time `json:"lastUsed"`
	}
	targets := func(c *http.Cookie) []target {
		t.Helper()
		w := e.do("GET", "/api/sendto/targets", "", c)
		if w.Code != 200 {
			t.Fatalf("targets: %d %s", w.Code, w.Body)
		}
		return decodeJSON[struct{ Targets []target }](t, w.Body.Bytes()).Targets
	}
	names := func(ts []target) string {
		var s []string
		for _, x := range ts {
			s = append(s, x.Name)
		}
		return strings.Join(s, ",")
	}
	if w := e.do("GET", "/api/sendto/targets", "", anna); strings.Contains(w.Body.String(), `"tv-`) {
		t.Fatalf("a raw device id went out: %s", w.Body)
	}
	all := targets(anna)
	if len(all) != 4 {
		t.Fatalf("adult: %s", names(all))
	}
	for _, x := range all {
		if x.Platform != "tvos" || x.DeviceKey == "" || strings.Contains(x.DeviceKey, "tv-") || x.LastUsed != nil {
			t.Fatalf("target %+v", x)
		}
	}
	if got := names(targets(kid)); got != "Hall,Kids room" && got != "Kids room,Hall" {
		t.Fatalf("kid: %s", got)
	}
	// the last one sent to comes first
	e.send(anna, itemBody("tv-living", film, 1000), 200)
	if ts := targets(anna); ts[0].Name != "Living room" || ts[0].LastUsed == nil || ts[0].Profile.ID != 1 {
		t.Fatalf("after a send: %+v", ts)
	}
	// the living-room TV switches to the kid: the kid sees it now, at once
	e.tv(kidID, "tv-living", "Living room")
	if got := names(targets(kid)); !strings.Contains(got, "Living room") || len(targets(kid)) != 3 {
		t.Fatalf("kid after the switch: %s", got)
	}
	// a kid cannot send to a TV it does not see
	if w := e.do("POST", "/api/sendto", itemBody("tv-bedroom", film, 1000), kid); w.Code != 404 {
		t.Fatalf("kid to an adult's TV: %d %s", w.Code, w.Body)
	}
	e.send(kid, itemBody("tv-hall", film, 1000), 200)
}

func TestSendtoOfferAndAccept(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	film, _ := e.movie("Film A", "16+", "0123456789")
	_, anna := e.profile(`{"name":"Anna"}`)
	e.put("/api/progress/"+itoa(film), `{"positionMs":10000,"durationMs":100000}`, anna)
	tv := e.tv(1, "tv-living", "Living room")

	res := e.send(anna, itemBody("tv-living", film, 43000), 200)
	if res.ID == 0 || res.DeviceName != "Living room" || res.ExpiresAt.Before(time.Now().Add(29*time.Minute)) {
		t.Fatalf("send %+v", res)
	}
	p := e.pending(tv)
	if p == nil || p.ID != res.ID || p.From.Name != "Anna" || p.Title != "Film A" || p.Item == nil || p.Item.ID != film || p.PositionMs != 43000 {
		t.Fatalf("pending %+v", p)
	}
	code, body := e.accept(tv, res.ID)
	if code != 200 || !strings.Contains(body, `"item":{"id":`+itoa(film)+`}`) || !strings.Contains(body, `"positionMs":43000`) {
		t.Fatalf("accept: %d %s", code, body)
	}
	if got := e.myProgress(film, e.admin); got.PositionMs != 43000 {
		t.Fatalf("the TV's profile: %+v", got)
	}
	if got := e.myProgress(film, anna); got.PositionMs != 10000 {
		t.Fatalf("Anna's row changed: %+v", got)
	}
	if code, body := e.accept(tv, res.ID); code != 404 {
		t.Fatalf("second accept: %d %s", code, body)
	}
	if p := e.pending(tv); p != nil {
		t.Fatalf("pending after accept: %+v", p)
	}
}

func TestSendtoReplacesPrevious(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	film, _ := e.movie("Film A", "16+", "0123456789")
	film2, _ := e.movie("Film B", "16+", "9876543210")
	_, anna := e.profile(`{"name":"Anna"}`)
	tv := e.tv(1, "tv-living", "Living room")
	ch, cancel := e.bus.Subscribe()
	defer cancel()
	first := e.send(anna, itemBody("tv-living", film, 1000), 200)
	second := e.send(e.admin, itemBody("tv-living", film2, 2000), 200)
	key := auth.DeviceKey("tv-living")
	want := []events.Event{
		{Type: events.SendtoOffered, Data: events.Sendto{DeviceKey: key, ID: first.ID}},
		{Type: events.SendtoCleared, Data: events.Sendto{DeviceKey: key, ID: first.ID}},
		{Type: events.SendtoOffered, Data: events.Sendto{DeviceKey: key, ID: second.ID}},
	}
	for i, w := range want {
		select {
		case got := <-ch:
			if got != w {
				t.Fatalf("event %d: %+v, want %+v", i, got, w)
			}
		case <-time.After(time.Second):
			t.Fatalf("event %d missing", i)
		}
	}
	if p := e.pending(tv); p == nil || p.ID != second.ID || p.Title != "Film B" {
		t.Fatalf("pending %+v", p)
	}
	if code, _ := e.accept(tv, first.ID); code != 404 {
		t.Fatalf("the replaced offer: %d", code)
	}
	// «Не сейчас» clears it too
	if w := e.do("POST", "/api/sendto/"+itoa(second.ID)+"/decline", "", nil, bearer(tv)...); w.Code != 204 {
		t.Fatalf("decline: %d %s", w.Code, w.Body)
	}
	select {
	case got := <-ch:
		if got.Type != events.SendtoCleared || got.Data != (events.Sendto{DeviceKey: key, ID: second.ID}) {
			t.Fatalf("decline event %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("no event on decline")
	}
	if p := e.pending(tv); p != nil {
		t.Fatalf("pending after decline %+v", p)
	}
}

func TestSendtoExpires30Min(t *testing.T) {
	e := newSendEnv(t, nil)
	film, _ := e.movie("Film A", "16+", "0123456789")
	tv := e.tv(1, "tv-living", "Living room")
	res := e.send(e.admin, itemBody("tv-living", film, 1000), 200)
	t.Cleanup(func() { sendtoNow = time.Now })
	sendtoNow = func() time.Time { return time.Now().Add(29 * time.Minute) }
	if p := e.pending(tv); p == nil {
		t.Fatal("gone before 30 min")
	}
	sendtoNow = func() time.Time { return time.Now().Add(31 * time.Minute) }
	if p := e.pending(tv); p != nil {
		t.Fatalf("pending after 31 min: %+v", p)
	}
	if code, _ := e.accept(tv, res.ID); code != 404 {
		t.Fatalf("accept after 31 min: %d", code)
	}
	var n int
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM sendto_offers`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired offers left: %d %v", n, err)
	}
}

func TestSendtoRefusedForKidTV(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	film, _ := e.movie("Film A", "16+", "0123456789")
	kidID, _ := e.profile(`{"name":"Kira","isKid":true}`)
	tv := e.tv(kidID, "tv-kids", "Kids room")
	w := e.do("POST", "/api/sendto", itemBody("tv-kids", film, 1000), e.admin)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "Kids room") || !strings.Contains(w.Body.String(), "детский профиль") {
		t.Fatalf("send to a kid's TV: %d %s", w.Code, w.Body)
	}
	if p := e.pending(tv); p != nil {
		t.Fatalf("an offer was kept: %+v", p)
	}
	// in English too
	w = e.do("POST", "/api/sendto", itemBody("tv-kids", film, 1000), e.admin, "Accept-Language", "en")
	if w.Code != 403 || !strings.Contains(w.Body.String(), "Kids room") || !strings.Contains(w.Body.String(), "a kid profile") {
		t.Fatalf("en: %d %s", w.Code, w.Body)
	}
	// what the kid may see goes
	cartoon, _ := e.movie("Cartoon", "6+", "abcdef")
	e.send(e.admin, itemBody("tv-kids", cartoon, 1000), 200)
}

func TestSendtoOnlineRefusedByRating(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, newTitleTMDB(t, "18+", false).client)
	e.adoptAddon("seed")
	borisID, _ := e.profile(`{"name":"Boris","maxRating":"12+"}`)
	_, clara := e.profile(`{"name":"Clara"}`)
	e.tv(borisID, "tv-study", "Study")
	e.tv(1, "tv-living", "Living room")
	w := e.do("POST", "/api/sendto", onlineBody("tv-study", 7, 5000), clara)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "Study") || !strings.Contains(w.Body.String(), "не подходит по возрасту") {
		t.Fatalf("18+ to a 12+ TV: %d %s", w.Code, w.Body)
	}
	e.send(clara, onlineBody("tv-living", 7, 5000), 200)
	// an addon for admins only is not the adult's
	e.fake.mu.Lock()
	in := e.fake.installed["seed"]
	in.Manifest.Access = ""
	e.fake.installed["seed"] = in
	e.fake.mu.Unlock()
	annaID, _ := e.profile(`{"name":"Anna"}`)
	e.tv(annaID, "tv-den", "Den")
	if w := e.do("POST", "/api/sendto", onlineBody("tv-den", 7, 5000), e.admin); w.Code != 403 || !strings.Contains(w.Body.String(), "расширение недоступно этому профилю") {
		t.Fatalf("admins' addon to an adult's TV: %d %s", w.Code, w.Body)
	}
}

// Review Focus 4: the TV switches to a profile that may not play the offer
// between the send and «Смотреть»: pending hides it, accept is 403 with the
// reason; a new send to it is refused at once.
func TestSendtoAcceptRechecks(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, newTitleTMDB(t, "18+", false).client)
	e.adoptAddon("seed")
	film, _ := e.movie("Film A", "16+", "0123456789")
	_, anna := e.profile(`{"name":"Anna"}`)
	kidID, _ := e.profile(`{"name":"Kira","isKid":true}`)
	borisID, _ := e.profile(`{"name":"Boris","maxRating":"12+"}`)

	// a library title; the TV switches to the kid
	e.tv(1, "tv-living", "Living room")
	res := e.send(anna, itemBody("tv-living", film, 43000), 200)
	kidTV := e.tv(kidID, "tv-living", "Living room")
	if p := e.pending(kidTV); p != nil {
		t.Fatalf("the kid is shown it: %+v", p)
	}
	if code, body := e.accept(kidTV, res.ID); code != 403 || !strings.Contains(body, "детский профиль") {
		t.Fatalf("kid accept: %d %s", code, body)
	}
	if got := e.myProgress(film, e.admin); got.UpdatedAt != nil {
		t.Fatalf("written for the admin: %+v", got)
	}
	if w := e.do("POST", "/api/sendto", itemBody("tv-living", film, 43000), anna); w.Code != 403 || !strings.Contains(w.Body.String(), "детский профиль") {
		t.Fatalf("send to the kid now: %d %s", w.Code, w.Body)
	}

	// an addon's 18+ title; the TV switches to an adult limited to 12+
	e.tv(1, "tv-study", "Study")
	res = e.send(anna, onlineBody("tv-study", 7, 5000), 200)
	borisTV := e.tv(borisID, "tv-study", "Study")
	if p := e.pending(borisTV); p != nil {
		t.Fatalf("the 12+ profile is shown it: %+v", p)
	}
	if code, body := e.accept(borisTV, res.ID); code != 403 || !strings.Contains(body, "не подходит по возрасту") {
		t.Fatalf("12+ accept: %d %s", code, body)
	}
	if n := len(e.adoptCalls()); n != 0 {
		t.Fatalf("family.adopt called %d times", n)
	}
	// and an online title is never a kid's
	kidStudy := e.tv(kidID, "tv-study", "Study")
	if code, body := e.accept(kidStudy, res.ID); code != 403 || !strings.Contains(body, "детскому профилю недоступно") {
		t.Fatalf("kid accept online: %d %s", code, body)
	}
}

// A sender who hides their progress from the family view can still send:
// hide_progress closes reading, not this.
func TestSendtoIgnoresHideProgress(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	film, _ := e.movie("Film A", "16+", "0123456789")
	_, anna := e.profile(`{"name":"Anna"}`)
	if w := e.do("PATCH", "/api/me", `{"hideProgress":true}`, anna); w.Code != 200 && w.Code != 204 {
		t.Fatalf("hide: %d %s", w.Code, w.Body)
	}
	tv := e.tv(1, "tv-living", "Living room")
	res := e.send(anna, itemBody("tv-living", film, 43000), 200)
	if p := e.pending(tv); p == nil || p.From.Name != "Anna" {
		t.Fatalf("pending %+v", p)
	}
	if code, body := e.accept(tv, res.ID); code != 200 {
		t.Fatalf("accept: %d %s", code, body)
	}
	if got := e.myProgress(film, e.admin); got.PositionMs != 43000 {
		t.Fatalf("admin %+v", got)
	}
}

// A TV under a Family writes the Family's row, which reaches its members.
func TestSendtoAcceptAsFamilyFansOut(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	film, _ := e.movie("Film A", "16+", "0123456789")
	annaID, anna := e.profile(`{"name":"Anna"}`)
	borisID, boris := e.profile(`{"name":"Boris"}`)
	_, clara := e.profile(`{"name":"Clara"}`)
	famID, fam := e.profile(`{"name":"Family","family":true}`)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(annaID), "", e.admin)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(borisID), "", e.admin)
	tv := e.tv(famID, "tv-hall", "Hall")
	res := e.send(clara, itemBody("tv-hall", film, 43000), 200)
	if code, body := e.accept(tv, res.ID); code != 200 {
		t.Fatalf("accept: %d %s", code, body)
	}
	for name, c := range map[string]*http.Cookie{"Family": fam, "Anna": anna, "Boris": boris} {
		if got := e.myProgress(film, c); got.PositionMs != 43000 {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if got := e.myProgress(film, clara); got.UpdatedAt != nil {
		t.Fatalf("the sender got a row: %+v", got)
	}
}

func TestSendtoOnlineCallsFamilyAdopt(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	e.adoptAddon("seed")
	_, anna := e.profile(`{"name":"Anna"}`)
	tv := e.tv(1, "tv-living", "Living room")
	res := e.send(anna, onlineBody("tv-living", 7, 43500), 200)
	p := e.pending(tv)
	if p == nil || p.Title != "Film Online" || p.Poster != "/api/images/0123456789abcdef0123456789abcdef01234567.jpg" || !strings.Contains(string(p.Online), `"ref":"play-ref-1"`) {
		t.Fatalf("pending %+v %s", p, p.Online)
	}
	code, body := e.accept(tv, res.ID)
	if code != 200 || !strings.Contains(body, `"online":{`) || !strings.Contains(body, `"positionMs":43500`) {
		t.Fatalf("accept: %d %s", code, body)
	}
	calls := e.adoptCalls()
	if len(calls) != 1 {
		t.Fatalf("calls %+v", calls)
	}
	var req struct {
		Kind        string   `json:"kind"`
		TMDBID      int64    `json:"tmdbId"`
		FromUID     *string  `json:"fromUid"`
		PositionSec *float64 `json:"positionSec"`
		Ref         string   `json:"ref"`
	}
	if err := json.Unmarshal(calls[0].body, &req); err != nil {
		t.Fatal(err)
	}
	if req.Kind != "movie" || req.TMDBID != 7 || req.FromUID != nil || req.PositionSec == nil || *req.PositionSec != 43.5 || req.Ref != "play-ref-1" {
		t.Fatalf("body %s", calls[0].body)
	}
	if !strings.Contains(calls[0].user, `"id":1,`) || strings.Contains(calls[0].user, "Anna") {
		t.Fatalf("header %s", calls[0].user)
	}
	if p := e.pending(tv); p != nil {
		t.Fatalf("pending after accept %+v", p)
	}
	// a malformed online offer is 400; both or neither of item/online too
	for _, b := range []string{
		`{"deviceKey":"` + auth.DeviceKey("tv-living") + `","online":{"addon":"seed","kind":"movie","tmdbId":7},"positionMs":1}`,
		`{"deviceKey":"` + auth.DeviceKey("tv-living") + `","online":{"addon":"seed","kind":"book","ref":"r"},"positionMs":1}`,
		`{"deviceKey":"` + auth.DeviceKey("tv-living") + `","positionMs":1}`,
		`{"deviceKey":"` + auth.DeviceKey("tv-living") + `","item":{"id":1},"online":{"addon":"seed","kind":"movie","ref":"r"},"positionMs":1}`,
	} {
		e.send(anna, b, 400)
	}
	// an unknown TV
	e.send(anna, onlineBody("tv-nowhere", 7, 1), 404)
}

func TestSendtoPendingOnlyForTV(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	film, _ := e.movie("Film A", "16+", "0123456789")
	annaID, anna := e.profile(`{"name":"Anna"}`)
	tv := e.tv(1, "tv-living", "Living room")
	other := e.tv(1, "tv-study", "Study")
	res := e.send(anna, itemBody("tv-living", film, 1000), 200)
	phone, err := e.ss.CreateDevice(context.Background(), annaID, auth.DeviceInfo{ID: "phone-1", Platform: auth.PlatformIOS})
	if err != nil {
		t.Fatal(err)
	}
	// an old TV app that did not say it is one
	oldTV, err := e.ss.CreateDevice(context.Background(), annaID, auth.DeviceInfo{ID: "tv-old", Model: "AppleTV6,2"})
	if err != nil {
		t.Fatal(err)
	}
	for name, hdr := range map[string][]string{"web": nil, "phone": bearer(phone), "old tv": bearer(oldTV)} {
		c := anna
		if hdr != nil {
			c = nil
		}
		for _, q := range [][2]string{{"GET", "/api/sendto/pending"}, {"POST", "/api/sendto/" + itoa(res.ID) + "/accept"}, {"POST", "/api/sendto/" + itoa(res.ID) + "/decline"}} {
			if w := e.do(q[0], q[1], "", c, hdr...); w.Code != 403 {
				t.Fatalf("%s %s: %d %s", name, q[1], w.Code, w.Body)
			}
		}
	}
	// another TV neither sees nor takes nor declines it
	if p := e.pending(other); p != nil {
		t.Fatalf("other TV: %+v", p)
	}
	if code, _ := e.accept(other, res.ID); code != 404 {
		t.Fatalf("other TV accept: %d", code)
	}
	e.do("POST", "/api/sendto/"+itoa(res.ID)+"/decline", "", nil, bearer(other)...)
	if p := e.pending(tv); p == nil || p.ID != res.ID {
		t.Fatalf("the TV lost it: %+v", p)
	}
}

func TestSendtoRefusesAPIKey(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	film, _ := e.movie("Film A", "16+", "0123456789")
	tv := e.tv(1, "tv-living", "Living room")
	key := e.newKey(e.admin, auth.ScopeAct)
	for _, q := range [][3]string{
		{"GET", "/api/sendto/targets", ""},
		{"POST", "/api/sendto", itemBody("tv-living", film, 1000)},
		{"GET", "/api/sendto/pending", ""},
		{"POST", "/api/sendto/1/accept", ""},
		{"POST", "/api/sendto/1/decline", ""},
		{"PATCH", "/api/me/device", `{"platform":"web"}`},
	} {
		if w := e.do(q[0], q[1], q[2], nil, bearer(key)...); w.Code != 403 {
			t.Fatalf("%s %s with a key: %d %s", q[0], q[1], w.Code, w.Body)
		}
	}
	if p := e.pending(tv); p != nil {
		t.Fatalf("a key sent it: %+v", p)
	}
	var platform string
	if err := e.db.QueryRow(`SELECT platform FROM sessions WHERE device_id='tv-living'`).Scan(&platform); err != nil || platform != "tvos" {
		t.Fatalf("platform %q %v", platform, err)
	}
}

// The sender must be one who may use the addon (the rule of its x/app
// routes), and the addon must take a place over (family.adopt): else the
// send is refused at once, whatever the TV's profile could do.
func TestSendtoOnlineSenderMayUseAddon(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	e.adoptAddon("seed")
	_, anna := e.profile(`{"name":"Anna"}`)
	tv := e.tv(1, "tv-living", "Living room")
	setAddon := func(f func(*addons.Installed)) {
		e.fake.mu.Lock()
		in := e.fake.installed["seed"]
		f(&in)
		e.fake.installed["seed"] = in
		e.fake.mu.Unlock()
	}
	// an addon for admins only: an adult may not drive it through an admin's TV
	setAddon(func(in *addons.Installed) { in.Manifest.Access = "" })
	w := e.do("POST", "/api/sendto", onlineBody("tv-living", 7, 5000), anna)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "Это расширение вам недоступно") {
		t.Fatalf("admins' addon from an adult: %d %s", w.Code, w.Body)
	}
	w = e.do("POST", "/api/sendto", onlineBody("tv-living", 7, 5000), anna, "Accept-Language", "en")
	if w.Code != 403 || !strings.Contains(w.Body.String(), "This addon isn’t available to you") {
		t.Fatalf("en: %d %s", w.Code, w.Body)
	}
	e.send(e.admin, onlineBody("tv-living", 7, 5000), 200) // the admin may
	// an addon that is off
	setAddon(func(in *addons.Installed) { in.Manifest.Access, in.Enabled = "adults", false })
	if w := e.do("POST", "/api/sendto", onlineBody("tv-living", 7, 5000), e.admin); w.Code != 403 || !strings.Contains(w.Body.String(), "Это расширение вам недоступно") {
		t.Fatalf("an addon that is off: %d %s", w.Code, w.Body)
	}
	// an unknown addon
	if w := e.do("POST", "/api/sendto", strings.Replace(onlineBody("tv-living", 7, 5000), `"seed"`, `"nobody"`, 1), anna); w.Code != 403 {
		t.Fatalf("unknown addon: %d %s", w.Code, w.Body)
	}
	// an addon without family.adopt: every accept would fail, so no offer
	setAddon(func(in *addons.Installed) { in.Enabled, in.Manifest.Hooks = true, nil })
	for _, lang := range []string{"ru", "en"} {
		w := e.do("POST", "/api/sendto", onlineBody("tv-living", 7, 5000), anna, "Accept-Language", lang)
		want := map[string]string{"ru": "Это расширение не умеет продолжать на TV", "en": "This addon can’t continue on a TV"}[lang]
		if w.Code != 403 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("no family.adopt (%s): %d %s", lang, w.Code, w.Body)
		}
	}
	// the admin's earlier offer is the TV's still: refusals replace nothing
	if p := e.pending(tv); p == nil {
		t.Fatal("a refused send cleared the offer")
	}
	if n := len(e.adoptCalls()); n != 0 {
		t.Fatalf("family.adopt called %d times", n)
	}
}

// countingTMDB answers the movie 7 (rated 12+) and counts the details
// lookups; down: every request is 502.
type countingTMDB struct {
	details atomic.Int32
	down    atomic.Bool
	client  *tmdb.Client
}

func newCountingTMDB(t *testing.T) *countingTMDB {
	f := &countingTMDB{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.URL.Path == "/3/movie/7" {
			f.details.Add(1)
			w.Write([]byte(`{"id":7,"title":"Film","release_dates":{"results":[{"iso_3166_1":"RU","release_dates":[{"certification":"12+"}]}]}}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	f.client = &tmdb.Client{Key: "k", BaseURL: srv.URL + "/3"}
	return f
}

// The rating of an addon's title is asked of TMDB once (the 24 h rating
// cache), and a TMDB that is down is a 503 with the reason, not a 500.
func TestSendtoOnlineRatingCachedAndTMDBDown(t *testing.T) {
	t.Parallel()
	tm := newCountingTMDB(t)
	e := newSendEnv(t, tm.client)
	e.adoptAddon("seed")
	borisID, _ := e.profile(`{"name":"Boris","maxRating":"12+"}`)
	_, anna := e.profile(`{"name":"Anna"}`)
	tv := e.tv(borisID, "tv-study", "Study")
	e.send(anna, onlineBody("tv-study", 7, 5000), 200)
	res := e.send(anna, onlineBody("tv-study", 7, 6000), 200)
	if p := e.pending(tv); p == nil || p.ID != res.ID {
		t.Fatalf("pending %+v", p)
	}
	if code, body := e.accept(tv, res.ID); code != 200 {
		t.Fatalf("accept %d %s", code, body)
	}
	if n := tm.details.Load(); n != 1 {
		t.Fatalf("TMDB asked %d times", n)
	}
	tm.down.Store(true)
	for lang, want := range map[string]string{"ru": "TMDB сейчас недоступен", "en": "TMDB is unavailable"} {
		w := e.do("POST", "/api/sendto", onlineBody("tv-study", 8, 5000), anna, "Accept-Language", lang)
		if w.Code != 503 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("TMDB down (%s): %d %s", lang, w.Code, w.Body)
		}
	}
}

// App passwords (Subsonic, OPDS, Jellyfin clients) are not sessions: they
// do not reach /api/sendto.
func TestSendtoRefusesAppPassword(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	e.tv(1, "tv-living", "Living room")
	w := e.do("POST", "/api/me/app-password", "", e.admin)
	if w.Code != 200 {
		t.Fatalf("app password: %d %s", w.Code, w.Body)
	}
	pw := decodeJSON[struct{ Password string }](t, w.Body.Bytes()).Password
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("Папа:"+pw))
	for _, auth := range []string{"Bearer " + pw, basic} {
		for _, q := range [][2]string{{"GET", "/api/sendto/targets"}, {"GET", "/api/sendto/pending"}, {"POST", "/api/sendto"}} {
			if w := e.do(q[0], q[1], "", nil, "Authorization", auth); w.Code != 401 {
				t.Fatalf("%s %s with %q: %d %s", q[0], q[1], auth[:6], w.Code, w.Body)
			}
		}
	}
}
