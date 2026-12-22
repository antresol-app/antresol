package api

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/events"
	"github.com/antresol-app/antresol/internal/notify"
	"github.com/antresol-app/antresol/internal/together"
)

// togetherEnv is a library with the sessions, a bus and a stand-in for the
// voice service (rtc) that records what reached it.
type togetherEnv struct {
	*libEnv
	bus *events.Bus
	rtc *httptest.Server
	st  *together.Store
	ntf *notify.Service

	mu   sync.Mutex
	seen []seenRequest
	up   bool          // the stand-in answers GET /
	hold chan struct{} // not nil: GET / waits until it is closed
	// the room service: who is in each room (a room not there: not_found),
	// and whether it fails
	rooms     map[string][]string
	roomsFail bool
}

type seenRequest struct {
	URI, Cookie, Authorization, XFF string
	Header                          http.Header
}

func (e *togetherEnv) requests() []seenRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.seen)
}

func (e *togetherEnv) setUp(up bool) {
	e.mu.Lock()
	e.up = up
	e.mu.Unlock()
}

func newTogetherEnv(t *testing.T) *togetherEnv { return newTogetherEnvWith(t, true) }

// newTogetherEnvWith is newTogetherEnv; with on false the server is not told
// the voice service's address (the default: VAULT_TOGETHER_RTC_URL unset),
// though the stand-in is up and sees every request that reaches it.
func newTogetherEnvWith(t *testing.T, on bool) *togetherEnv {
	t.Helper()
	e := &togetherEnv{bus: &events.Bus{}, up: true}
	e.rtc = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.seen = append(e.seen, seenRequest{r.URL.RequestURI(), r.Header.Get("Cookie"), r.Header.Get("Authorization"), r.Header.Get("X-Forwarded-For"), r.Header.Clone()})
		up, hold := e.up, e.hold
		e.mu.Unlock()
		switch {
		case r.URL.Path == "/":
			if hold != nil {
				select {
				case <-hold:
				case <-r.Context().Done():
				}
			}
			if !up {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			io.WriteString(w, "OK")
		case r.URL.Path == "/twirp/livekit.RoomService/ListParticipants":
			e.listParticipants(w, r)
		case r.URL.Path == "/rtc/validate":
			// what a voice service has no business setting on the core's origin
			w.Header().Set("Set-Cookie", "lk=1; Path=/")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Clear-Site-Data", `"*"`)
			w.Header().Set("Service-Worker-Allowed", "/")
			io.WriteString(w, "valid")
		case r.URL.Path == "/rtc" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket"):
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			io.Copy(conn, buf) // echo
		default:
			http.Error(w, "backend "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(e.rtc.Close)
	e.libEnv = newLibEnvWith(t, func(d *Deps, db *sql.DB) {
		e.st = &together.Store{DB: db}
		e.ntf = &notify.Service{DB: db, Users: d.Users, Secret: []byte("s")}
		d.DB, d.Events, d.Together, d.Notify = db, e.bus, e.st, e.ntf
		if on {
			d.TogetherRTC = e.rtc.URL
		}
	})
	return e
}

// person makes a profile and signs it in.
func (e *togetherEnv) person(nu auth.NewUser) (auth.User, *http.Cookie) {
	e.t.Helper()
	u, err := e.store.CreateUser(context.Background(), nu)
	if err != nil {
		e.t.Fatal(err)
	}
	c := session(e.do("POST", "/api/login", `{"userId":`+itoa(u.ID)+`}`, nil))
	if c == nil {
		e.t.Fatal("login")
	}
	return u, c
}

func idsOf(us ...auth.User) []int64 {
	out := []int64{}
	for _, u := range us {
		out = append(out, u.ID)
	}
	return out
}

func idsJSON(v []int64) string { b, _ := json.Marshal(v); return string(b) }

type peopleRow struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	IsKid  bool   `json:"isKid"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason"`
}

func (e *togetherEnv) people(c *http.Cookie, item int64, hdr ...string) []peopleRow {
	e.t.Helper()
	w := e.do("GET", "/api/me/together/people?item="+itoa(item), "", c, hdr...)
	if w.Code != 200 {
		e.t.Fatalf("people: %d %s", w.Code, w.Body)
	}
	return decodeJSON[[]peopleRow](e.t, w.Body.Bytes())
}

func personRow(rows []peopleRow, id int64) (peopleRow, bool) {
	for _, r := range rows {
		if r.ID == id {
			return r, true
		}
	}
	return peopleRow{}, false
}

type sessionJSON struct {
	ID   int64 `json:"id"`
	Item struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	} `json:"item"`
	Host struct {
		ID int64 `json:"id"`
	} `json:"host"`
	From *struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"from"`
	Members []struct {
		ID     int64  `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"members"`
	State    together.State `json:"state"`
	ServerMs int64          `json:"serverMs"`
}

func (s sessionJSON) status(id int64) string {
	for _, m := range s.Members {
		if m.ID == id {
			return m.Status
		}
	}
	return ""
}

// create opens a session as c and wants code.
func (e *togetherEnv) create(c *http.Cookie, item int64, invite []int64, code int) (sessionJSON, string) {
	e.t.Helper()
	w := e.do("POST", "/api/me/together", `{"itemId":`+itoa(item)+`,"invite":`+idsJSON(invite)+`}`, c)
	if w.Code != code {
		e.t.Fatalf("create: %d %s (want %d)", w.Code, w.Body, code)
	}
	if code != 201 {
		return sessionJSON{}, w.Body.String()
	}
	return decodeJSON[sessionJSON](e.t, w.Body.Bytes()), w.Body.String()
}

type joinJSON struct {
	Session sessionJSON `json:"session"`
	RTC     struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	} `json:"rtc"`
}

func (e *togetherEnv) join(c *http.Cookie, id int64, code int) joinJSON {
	e.t.Helper()
	w := e.do("POST", "/api/me/together/"+itoa(id)+"/join", "", c)
	if w.Code != code {
		e.t.Fatalf("join: %d %s (want %d)", w.Code, w.Body, code)
	}
	if code != 200 {
		return joinJSON{}
	}
	return decodeJSON[joinJSON](e.t, w.Body.Bytes())
}

func (e *togetherEnv) adult(name string) (auth.User, *http.Cookie) {
	return e.person(auth.NewUser{Name: name})
}

// app gives uid an app that is told by push (a poll device needs no relay).
func (e *togetherEnv) app(uid int64) {
	e.t.Helper()
	tok, err := auth.NewSessions(e.db).CreateDevice(context.Background(), uid, auth.DeviceInfo{ID: "app", Name: "Phone"})
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.ntf.RegisterPush(context.Background(), auth.TokenHash(tok), uid,
		notify.PushDevice{Platform: notify.PushPoll, Key: make([]byte, 32), Lang: "ru"}); err != nil {
		e.t.Fatal(err)
	}
}

// pushed are the messages waiting in uid's poll outbox.
func (e *togetherEnv) pushed(uid int64) []string {
	e.t.Helper()
	rows, err := e.db.Query(`SELECT json FROM push_outbox WHERE user_id=? ORDER BY id`, uid)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var js string
		if err := rows.Scan(&js); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, js)
	}
	return out
}

func TestTogetherPeopleAdultAndKid(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	mama, mamaC := e.adult("Мама")
	papa, _ := e.adult("Дядя")
	kid, kidC := e.person(auth.NewUser{Name: "Вася", IsKid: true, MaxRating: "12+"})
	fam, _ := e.person(auth.NewUser{Name: "Семья", Family: true})
	hidden := e.mustUser(auth.NewUser{Name: "Скрытник"})
	if _, err := e.db.Exec(`UPDATE users SET hide_progress=1 WHERE id=?`, hidden.ID); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, id := range []int64{kid.ID, mama.ID} {
		if err := e.store.SetFamilyMember(ctx, fam.ID, id, true); err != nil {
			t.Fatal(err)
		}
	}
	adultFilm, _ := e.movie("Брат", "16+", "0123456789abcdef")
	kidsFilm, _ := e.movie("Шрек", "6+", "0123456789abcdef")

	// An adult asks the household: the others who do not hide their progress.
	rows := e.people(mamaC, adultFilm)
	for _, p := range []auth.User{papa, kid, fam} {
		if _, ok := personRow(rows, p.ID); !ok {
			t.Errorf("%s is not offered to an adult: %+v", p.Name, rows)
		}
	}
	if _, ok := personRow(rows, mama.ID); ok {
		t.Error("an adult is offered to itself")
	}
	if _, ok := personRow(rows, hidden.ID); ok {
		t.Error("a profile that hides its progress is offered")
	}
	k, _ := personRow(rows, kid.ID)
	if k.OK || k.Reason != "не подходит по возрасту" || !k.IsKid {
		t.Errorf("a 12+ kid for a 16+ film: %+v", k)
	}
	if p, _ := personRow(rows, papa.ID); !p.OK || p.Reason != "" {
		t.Errorf("an adult for a 16+ film: %+v", p)
	}
	// in English too
	rows = e.people(mamaC, adultFilm, "Accept-Language", "en")
	if k, _ := personRow(rows, kid.ID); k.Reason != "not suitable for this age" {
		t.Errorf("english reason %q", k.Reason)
	}

	// A kid asks only its Families and their members.
	rows = e.people(kidC, kidsFilm)
	var got []int64
	for _, r := range rows {
		got = append(got, r.ID)
		if !r.OK {
			t.Errorf("%+v", r)
		}
	}
	slices.Sort(got)
	if want := idsOf(mama, fam); !slices.Equal(got, want) {
		t.Errorf("a kid is offered %v, want %v (its Family and the Family's members)", got, want)
	}
	// A kid sees nothing of a film it may not see.
	if w := e.do("GET", "/api/me/together/people?item="+itoa(adultFilm), "", kidC); w.Code != 404 {
		t.Errorf("a hidden film: %d %s", w.Code, w.Body)
	}
	// Without a title everybody is ok.
	w := e.do("GET", "/api/me/together/people", "", mamaC)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"ok":false`) || strings.Contains(w.Body.String(), "null") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func (e *togetherEnv) mustUser(nu auth.NewUser) auth.User {
	e.t.Helper()
	u, err := e.store.CreateUser(context.Background(), nu)
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

func TestTogetherCreateRefusesNotAllowed(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	mama, mamaC := e.adult("Мама")
	papa, _ := e.adult("Дядя")
	kid, kidC := e.person(auth.NewUser{Name: "Вася", IsKid: true, MaxRating: "12+"})
	fam, _ := e.person(auth.NewUser{Name: "Семья", Family: true})
	if err := e.store.SetFamilyMember(context.Background(), fam.ID, kid.ID, true); err != nil {
		t.Fatal(err)
	}
	adultFilm, _ := e.movie("Брат", "16+", "0123456789abcdef")
	kidsFilm, _ := e.movie("Шрек", "6+", "0123456789abcdef")

	// the kid is too young for the film: 403 and why
	_, body := e.create(mamaC, adultFilm, idsOf(kid), 403)
	if !strings.Contains(body, "Вася") || !strings.Contains(body, "не подходит по возрасту") {
		t.Errorf("the refusal does not say who and why: %s", body)
	}
	// a profile nobody may ask (not in the kid's Families) is not in the list
	e.create(kidC, kidsFilm, idsOf(papa), 403)
	// nobody to ask, a bad title, a title the caller may not see, a series
	e.create(mamaC, kidsFilm, nil, 400)
	e.create(mamaC, 99999, idsOf(papa), 404)
	e.create(kidC, adultFilm, idsOf(fam), 404)
	e.create(mamaC, kidsFilm, idsOf(mama), 403) // oneself is not in the list
	if n := len(e.mustActive(mama.ID)); n != 0 {
		t.Fatalf("a refused request left %d sessions", n)
	}
	// five profiles do not fit
	extra := []auth.User{papa, kid, fam, e.mustUser(auth.NewUser{Name: "Тётя"}), e.mustUser(auth.NewUser{Name: "Дед"})}
	e.create(mamaC, kidsFilm, idsOf(extra...), 409)
	// and the allowed ones do
	s, _ := e.create(mamaC, kidsFilm, idsOf(papa, kid), 201)
	if s.Item.ID != kidsFilm || s.Item.Title != "Шрек" || s.Host.ID != mama.ID || s.status(mama.ID) != "joined" ||
		s.status(papa.ID) != "invited" || s.status(kid.ID) != "invited" || s.ServerMs == 0 || s.State.ItemID != kidsFilm {
		t.Fatalf("%+v", s)
	}
	// a kid asks its own Family
	e.create(kidC, kidsFilm, idsOf(fam), 201)
}

func (e *togetherEnv) mustActive(user int64) []together.Session {
	e.t.Helper()
	got, err := e.st.Active(context.Background(), user)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

// A token is for the one room and the one profile, signed with the
// secret the admin's block carries.
func TestTogetherJoinReturnsToken(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	_, mamaC := e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	s, _ := e.create(mamaC, film, idsOf(papa), 201)

	// a stranger cannot join, or even tell it exists
	_, otherC := e.adult("Чужой")
	e.join(otherC, s.ID, 404)
	e.join(papaC, 99999, 404)

	j := e.join(papaC, s.ID, 200)
	if j.RTC.URL != "http://example.com/api/together/rtc" {
		t.Errorf("rtc url %q", j.RTC.URL)
	}
	if j.Session.ID != s.ID || j.Session.status(papa.ID) != "joined" {
		t.Errorf("%+v", j.Session)
	}
	parts := strings.Split(j.RTC.Token, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q", j.RTC.Token)
	}
	var secret string
	if err := e.db.QueryRow(`SELECT value FROM settings WHERE key='together_secret'`).Scan(&secret); err != nil || len(secret) != 64 {
		t.Fatalf("secret %q %v", secret, err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if !hmac.Equal(sig, mac.Sum(nil)) {
		t.Error("the token is not signed with the service's secret")
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss, Sub, Name string
		Nbf, Exp       int64
		Video          struct {
			Room     string
			RoomJoin bool
		}
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	var key string
	e.db.QueryRow(`SELECT value FROM settings WHERE key='together_key'`).Scan(&key)
	if c.Iss != key || c.Sub != papa.UID || c.Sub == "" || c.Name != "Дядя" || c.Video.Room != "t"+itoa(s.ID) || !c.Video.RoomJoin {
		t.Errorf("%+v (uid %q)", c, papa.UID)
	}
	if want := int64((togetherTokenTTL + 10*time.Second) / time.Second); c.Exp-c.Nbf != want {
		t.Errorf("lifetime %d, want %d", c.Exp-c.Nbf, want)
	}
	// a title the profile may no longer watch (the session moved on to a 16+ film): refused
	kid, kidC := e.person(auth.NewUser{Name: "Вася", IsKid: true, MaxRating: "12+"})
	adultFilm, _ := e.movie("Брат", "16+", "0123456789abcdef")
	s2, _ := e.create(mamaC, film, idsOf(kid), 201)
	if _, err := e.db.Exec(`UPDATE together_sessions SET item_id=? WHERE id=?`, adultFilm, s2.ID); err != nil {
		t.Fatal(err)
	}
	e.join(kidC, s2.ID, 403)
	if st, _ := e.st.Get(context.Background(), s2.ID); statusIn(st, kid.ID) != together.StatusInvited {
		t.Errorf("a refused join changed the status: %+v", st.Members)
	}
}

func statusIn(s together.Session, user int64) string {
	for _, m := range s.Members {
		if m.UserID == user {
			return m.Status
		}
	}
	return ""
}

func TestTogetherJoinFull(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	mama, mamaC := e.adult("Мама")
	a, aC := e.adult("А")
	b, bC := e.adult("Б")
	c, cC := e.adult("В")
	d, dC := e.adult("Г")
	s, _ := e.create(mamaC, film, idsOf(a, b, c), 201)
	e.join(aC, s.ID, 200)
	e.join(bC, s.ID, 200)
	e.join(cC, s.ID, 200)
	// a fifth cannot be asked
	if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/invite", `{"users":`+idsJSON(idsOf(d))+`}`, mamaC); w.Code != 409 {
		t.Fatalf("invite a fifth: %d %s", w.Code, w.Body)
	}
	// one leaves, a new one is asked and takes the seat: the first cannot come back
	if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/leave", "", cC); w.Code != 204 {
		t.Fatalf("leave: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/invite", `{"users":`+idsJSON(idsOf(d))+`}`, mamaC); w.Code != 204 {
		t.Fatalf("invite: %d %s", w.Code, w.Body)
	}
	e.join(cC, s.ID, 409)
	if st, _ := e.st.Get(context.Background(), s.ID); statusIn(st, c.ID) != together.StatusLeft || statusIn(st, mama.ID) != together.StatusJoined {
		t.Errorf("%+v", st.Members)
	}
	// an invitation that went stale cannot be taken
	e.st.Now = func() time.Time { return time.Now().Add(31 * time.Minute) }
	e.join(dC, s.ID, 410)
}

func TestTogetherStateStale(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	_, eps := e.series("Шрек", "6+", 2)
	film, episode := eps[0], eps[1]
	mama, mamaC := e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	_, strangerC := e.adult("Чужой")
	s, _ := e.create(mamaC, film, idsOf(papa), 201)
	put := func(c *http.Cookie, body string) *httptest.ResponseRecorder {
		return e.do("PUT", "/api/me/together/"+itoa(s.ID)+"/state", body, c)
	}
	// only a joined member puts the state
	if w := put(papaC, `{"itemId":`+itoa(film)+`,"position":5,"rate":1,"playing":true,"atMs":1,"seq":1}`); w.Code != 403 {
		t.Fatalf("an invited one puts: %d %s", w.Code, w.Body)
	}
	if w := put(strangerC, `{"position":5,"rate":1,"seq":1}`); w.Code != 404 {
		t.Fatalf("a stranger puts: %d %s", w.Code, w.Body)
	}
	e.join(papaC, s.ID, 200)
	w := put(mamaC, `{"itemId":`+itoa(film)+`,"position":120.5,"rate":1,"playing":true,"atMs":1700,"by":99,"seq":2}`)
	if got := decodeJSON[together.State](t, w.Body.Bytes()); w.Code != 200 || got.Seq != 2 || got.By != mama.ID || got.Position != 120.5 {
		t.Fatalf("seq 2: %d %s", w.Code, w.Body)
	}
	w = put(papaC, `{"itemId":`+itoa(film)+`,"position":3,"rate":1,"playing":false,"atMs":1800,"seq":1}`)
	if got := decodeJSON[together.State](t, w.Body.Bytes()); w.Code != 409 || got.Seq != 2 || got.Position != 120.5 || !got.Playing {
		t.Fatalf("seq 1 after 2: %d %s", w.Code, w.Body)
	}
	if w := put(papaC, `{"position":-1,"seq":9}`); w.Code != 400 {
		t.Fatalf("a negative position: %d %s", w.Code, w.Body)
	}
	// a late comer reads the held state
	g := decodeJSON[sessionJSON](t, e.do("GET", "/api/me/together/"+itoa(s.ID), "", papaC).Body.Bytes())
	if g.State.Seq != 2 || g.State.Position != 120.5 {
		t.Errorf("%+v", g.State)
	}
	// the next episode moves the session on
	if w := put(mamaC, `{"itemId":`+itoa(episode)+`,"position":0,"rate":1,"playing":true,"atMs":2000,"seq":3}`); w.Code != 200 {
		t.Fatalf("next: %d %s", w.Code, w.Body)
	}
	if g = decodeJSON[sessionJSON](t, e.do("GET", "/api/me/together/"+itoa(s.ID), "", papaC).Body.Bytes()); g.Item.ID != episode {
		t.Errorf("item %d", g.Item.ID)
	}
	// ...but to a title the caller may not see, not
	if w := put(mamaC, `{"itemId":99999,"position":0,"rate":1,"seq":4}`); w.Code != 404 {
		t.Fatalf("a missing title: %d %s", w.Code, w.Body)
	}
	// a seq far above the held one (a clock, not a counter) would shut every
	// later put out for good: refused
	if w := put(mamaC, `{"position":1,"rate":1,"seq":1700000000000}`); w.Code != 400 {
		t.Fatalf("a huge seq: %d %s", w.Code, w.Body)
	}
	if w := put(mamaC, `{"position":1,"rate":1,"seq":4}`); w.Code != 200 {
		t.Fatalf("the next seq after a refused one: %d %s", w.Code, w.Body)
	}
}

// The title moves only to the next or the previous episode of the series
// playing, and only when every profile in the session (joined, or asked and
// not yet out of date) may watch it; the same title is no move at all.
func TestTogetherStateItemChange(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	_, eps := e.series("Сериал", "12+", 3)
	_, other := e.series("Другой", "12+", 2)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	_, mamaC := e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	kid, kidC := e.person(auth.NewUser{Name: "Вася", IsKid: true, MaxRating: "12+"})
	s, _ := e.create(mamaC, eps[0], idsOf(papa, kid), 201)
	e.join(papaC, s.ID, 200) // the kid is asked, not in
	seq := int64(0)
	put := func(c *http.Cookie, item int64, want int) string {
		t.Helper()
		w := e.do("PUT", "/api/me/together/"+itoa(s.ID)+"/state",
			`{"itemId":`+itoa(item)+`,"position":0,"rate":1,"playing":true,"atMs":1,"seq":`+itoa(seq+1)+`}`, c)
		if w.Code != want {
			t.Fatalf("put item %d: %d %s (want %d)", item, w.Code, w.Body, want)
		}
		if w.Code == 200 {
			seq++
		}
		return w.Body.String()
	}
	itemNow := func() int64 {
		t.Helper()
		return decodeJSON[sessionJSON](t, e.do("GET", "/api/me/together/"+itoa(s.ID), "", mamaC).Body.Bytes()).Item.ID
	}
	// not the next one, another series, a movie: 403, and nothing moves
	put(papaC, eps[2], 403)
	put(papaC, other[0], 403)
	put(papaC, film, 403)
	if got := itemNow(); got != eps[0] {
		t.Fatalf("a refused move moved the session to %d", got)
	}
	// a title that is not there or that the caller may not see is not found
	put(papaC, 99999, 404)
	// the same title: no move, no check (the seq still has to be new)
	put(papaC, eps[0], 200)
	// next, and back to the previous one, by any joined member
	put(papaC, eps[1], 200)
	if got := itemNow(); got != eps[1] {
		t.Fatalf("the next episode: %d", got)
	}
	put(papaC, eps[0], 200)
	put(papaC, eps[1], 200)
	// the asked kid may no longer watch it (its limit went down): nobody is moved on
	if _, err := e.db.Exec(`UPDATE users SET max_rating='6+' WHERE id=?`, kid.ID); err != nil {
		t.Fatal(err)
	}
	body := put(papaC, eps[2], 403)
	if !strings.Contains(body, "Вася") || !strings.Contains(body, "не подходит по возрасту") {
		t.Errorf("the refusal does not say who and why: %s", body)
	}
	if got := itemNow(); got != eps[1] {
		t.Fatalf("a refused move moved the session to %d", got)
	}
	// the same title still goes
	put(papaC, eps[1], 200)
	// a kid that said «Позже» is no longer in the session
	if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/decline", "", kidC); w.Code != 204 {
		t.Fatalf("decline: %d %s", w.Code, w.Body)
	}
	put(papaC, eps[2], 200)
	if got := itemNow(); got != eps[2] {
		t.Fatalf("the next episode after the kid left: %d", got)
	}
}

func TestTogetherListAndLeave(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	mama, mamaC := e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	s, _ := e.create(mamaC, film, idsOf(papa), 201)
	list := decodeJSON[[]sessionJSON](t, e.do("GET", "/api/me/together", "", papaC).Body.Bytes())
	if len(list) != 1 || list[0].ID != s.ID || list[0].From == nil || list[0].From.Name != "Мама" || list[0].Item.Title != "Шрек" {
		t.Fatalf("%+v", list)
	}
	if body := e.do("GET", "/api/me/together", "", e.admin).Body.String(); strings.TrimSpace(body) != "[]" {
		t.Errorf("a profile with none gets %q", body)
	}
	// «Позже» takes it off the list; the host sees the answer
	if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/decline", "", papaC); w.Code != 204 {
		t.Fatalf("decline: %d", w.Code)
	}
	if list = decodeJSON[[]sessionJSON](t, e.do("GET", "/api/me/together", "", papaC).Body.Bytes()); len(list) != 0 {
		t.Errorf("declined, still listed: %+v", list)
	}
	g := decodeJSON[sessionJSON](t, e.do("GET", "/api/me/together/"+itoa(s.ID), "", mamaC).Body.Bytes())
	if g.status(papa.ID) != "declined" {
		t.Errorf("%+v", g.Members)
	}
	// a joined member cannot «decline»
	if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/decline", "", mamaC); w.Code != 409 {
		t.Errorf("host declines: %d", w.Code)
	}
	if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/leave", "", mamaC); w.Code != 204 {
		t.Fatalf("leave: %d", w.Code)
	}
	if st, _ := e.st.Get(context.Background(), s.ID); statusIn(st, mama.ID) != together.StatusLeft {
		t.Errorf("%+v", st.Members)
	}
	if w := e.do("GET", "/api/me/together/"+itoa(s.ID), "", e.admin); w.Code != 404 {
		t.Errorf("a stranger reads it: %d", w.Code)
	}
}

func TestTogetherClock(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	before := time.Now().UnixMilli()
	w := e.do("GET", "/api/me/together/clock", "", e.admin)
	got := decodeJSON[struct {
		ServerMs int64 `json:"serverMs"`
	}](t, w.Body.Bytes())
	if w.Code != 200 || got.ServerMs < before || got.ServerMs > time.Now().UnixMilli() {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if e.do("GET", "/api/me/together/clock", "", nil).Code != 401 {
		t.Error("the clock is open without a sign-in")
	}
}

// What the events reach: the profiles they list and nobody else.
func TestTogetherEventsOnlyToMembers(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	_, mamaC := e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	_, strangerC := e.adult("Чужой")
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := func(c *http.Cookie) *bufio.Reader {
		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
		req.AddCookie(c)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return bufio.NewReader(resp.Body)
	}
	papaR, strangerR := open(papaC), open(strangerC)
	deadline := time.Now().Add(5 * time.Second)
	for e.bus.Subscribers() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	s, _ := e.create(mamaC, film, idsOf(papa), 201)
	e.bus.Publish(events.Event{Type: events.DiskWarning + "-sentinel", Data: map[string]string{"x": "y"}})

	typ, data := readEvent(t, papaR)
	if typ != events.TogetherInvited {
		t.Fatalf("the invited one got %s %s", typ, data)
	}
	var ev events.Together
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.SessionID != s.ID || ev.From == nil || ev.From.Name != "Мама" || ev.Item == nil || ev.Item.Title != "Шрек" || !slices.Equal(ev.UserIDs, []int64{papa.ID}) {
		t.Errorf("%+v", ev)
	}
	// the stranger's first event is the sentinel: the invitation passed it by
	if typ, data = readEvent(t, strangerR); typ != events.DiskWarning+"-sentinel" {
		t.Fatalf("a stranger got %s %s", typ, data)
	}
	// and a join is told to the members alone
	if typ, _ = readEvent(t, papaR); typ != events.DiskWarning+"-sentinel" {
		t.Fatalf("%s", typ)
	}
	e.join(papaC, s.ID, 200)
	if typ, data = readEvent(t, papaR); typ != events.TogetherChanged {
		t.Errorf("the join was told as %s %s", typ, data)
	}
	// the stranger still hears nothing of it: the next thing it gets is a later sentinel
	e.bus.Publish(events.Event{Type: events.DiskWarning + "-sentinel", Data: map[string]string{"x": "z"}})
	if typ, data = readEvent(t, strangerR); typ != events.DiskWarning+"-sentinel" || !strings.Contains(data, `"z"`) {
		t.Errorf("a stranger got %s %s", typ, data)
	}
}

func TestTogetherEventVisible(t *testing.T) {
	t.Parallel()
	ev := events.Together{SessionID: 3, UserIDs: []int64{7, 9}}
	for _, typ := range []string{events.TogetherInvited, events.TogetherChanged, events.TogetherEnded} {
		for _, c := range []struct {
			u    auth.User
			want bool
		}{
			{auth.User{ID: 7}, true},
			{auth.User{ID: 9, IsKid: true}, true}, // kids are asked too
			{auth.User{ID: 8}, false},
			{auth.User{ID: 8, IsAdmin: true}, false}, // nor are admins
		} {
			if got := eventVisible(c.u, auth.Session{}, typ, ev); got != c.want {
				t.Errorf("%s for %+v: %v", typ, c.u, got)
			}
		}
		if eventVisible(auth.User{ID: 7}, auth.Session{}, typ, "not the data") {
			t.Errorf("%s: odd data reaches somebody", typ)
		}
	}
}

func TestTogetherSweepPublishesEnded(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	mama, mamaC := e.adult("Мама")
	papa, _ := e.adult("Дядя")
	s, _ := e.create(mamaC, film, idsOf(papa), 201)
	if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/leave", "", mamaC); w.Code != 204 {
		t.Fatal(w.Code)
	}
	ch, cancel := e.bus.Subscribe(func(typ string) bool { return typ == events.TogetherEnded })
	defer cancel()
	e.st.Now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	SweepTogether(context.Background(), e.st, e.bus)
	select {
	case ev := <-ch:
		d, _ := ev.Data.(events.Together)
		slices.Sort(d.UserIDs)
		if d.SessionID != s.ID || !slices.Equal(d.UserIDs, idsOf(mama, papa)) {
			t.Fatalf("%+v", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no together.ended")
	}
	if w := e.do("GET", "/api/me/together/"+itoa(s.ID), "", mamaC); w.Code != 404 {
		t.Errorf("an ended session is read: %d", w.Code)
	}
}

func TestTogetherAPIKeyForbidden(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	key := e.newKey(e.admin, auth.ScopeRead)
	for _, p := range []string{"/api/me/together", "/api/me/together/config", "/api/me/together/people", "/api/me/together/clock"} {
		if w := e.do("GET", p, "", nil, bearer(key)...); w.Code != 403 {
			t.Errorf("GET %s with a key: %d %s", p, w.Code, w.Body)
		}
	}
	if w := e.do("GET", "/api/me/together/config", "", e.admin); w.Code != 200 {
		t.Errorf("signed in: %d", w.Code)
	}
}

func TestTogetherConfigBlockAdminOnly(t *testing.T) {
	e := newTogetherEnv(t)
	now := time.Now()
	togetherNow = func() time.Time { return now }
	t.Cleanup(func() { togetherNow = time.Now })
	_, mamaC := e.adult("Мама")
	type cfg struct {
		Available bool `json:"available"`
		Admin     *struct {
			Block  string `json:"block"`
			Reason string `json:"reason"`
		} `json:"admin"`
	}
	get := func(c *http.Cookie, hdr ...string) (cfg, string) {
		w := e.do("GET", "/api/me/together/config", "", c, hdr...)
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return decodeJSON[cfg](t, w.Body.Bytes()), w.Body.String()
	}
	admin, _ := get(e.admin)
	var key, secret string
	e.db.QueryRow(`SELECT value FROM settings WHERE key='together_key'`).Scan(&key)
	e.db.QueryRow(`SELECT value FROM settings WHERE key='together_secret'`).Scan(&secret)
	if !admin.Available || admin.Admin == nil || admin.Admin.Reason != "" {
		t.Fatalf("%+v", admin)
	}
	for _, want := range []string{"image: livekit/livekit-server:v1.", "network_mode: host", "LIVEKIT_CONFIG", "tcp_port: 7881", "udp_port: 7882",
		"use_external_ip: true", "advertise_internal_ip: true", `"` + key + `": "` + secret + `"`, "mem_limit: 512m", "restart: unless-stopped",
		"VAULT_TOGETHER_RTC_URL: http://host.docker.internal:7880", `"host.docker.internal:host-gateway"`} {
		if !strings.Contains(admin.Admin.Block, want) {
			t.Errorf("the block lacks %q:\n%s", want, admin.Admin.Block)
		}
	}
	if strings.Contains(admin.Admin.Block, ":latest") || strings.Contains(admin.Admin.Block, "livekit-server:v1\n") {
		t.Errorf("the image is not pinned:\n%s", admin.Admin.Block)
	}
	// an ordinary profile learns only whether the service is up
	user, body := get(mamaC)
	if !user.Available || user.Admin != nil || strings.Contains(body, secret) || strings.Contains(body, "admin") {
		t.Errorf("%s", body)
	}
	// the answer of the service holds for 30 s, then it is asked again
	e.setUp(false)
	if c, _ := get(mamaC); !c.Available {
		t.Error("asked again within 30 s")
	}
	now = now.Add(31 * time.Second)
	c, _ := get(mamaC)
	if c.Available {
		t.Error("the service is down and still available")
	}
	if a, _ := get(e.admin); a.Admin == nil || a.Admin.Reason != "Голосовой сервис не отвечает" {
		t.Errorf("%+v", a.Admin)
	}
	if a, _ := get(e.admin, "Accept-Language", "en"); a.Admin.Reason != "The voice service is not answering" {
		t.Errorf("%+v", a.Admin)
	}
}

// Without a voice service (the address is not set: the default) nothing syncs
// and nothing is new: no session can be made, an ordinary profile is told only
// that it is not available, and an administrator, who is shown how to set it
// up in the server's settings, gets the block and the reason all the same.
func TestTogetherVoiceOff(t *testing.T) {
	t.Parallel()
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) {
		d.DB, d.Events, d.Together, d.TogetherRTC = db, &events.Bus{}, &together.Store{DB: db}, ""
	})
	te := &togetherEnv{libEnv: e}
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	papa, papaC := te.adult("Дядя")
	w := e.do("GET", "/api/me/together/config", "", e.admin)
	var c struct {
		Available bool
		Admin     struct{ Block, Reason string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil || c.Available || c.Admin.Reason != "Голосовой сервис выключен" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, want := range []string{"image: livekit/livekit-server:v1.", "VAULT_TOGETHER_RTC_URL: http://host.docker.internal:7880"} {
		if !strings.Contains(c.Admin.Block, want) {
			t.Errorf("the block of a server without the service lacks %q:\n%s", want, c.Admin.Block)
		}
	}
	// nobody else is told anything but that it is not there
	if body := strings.TrimSpace(e.do("GET", "/api/me/together/config", "", papaC).Body.String()); body != `{"available":false}` {
		t.Errorf("an ordinary profile is told %s", body)
	}
	if w := e.do("POST", "/api/me/together", `{"itemId":`+itoa(film)+`,"invite":`+idsJSON(idsOf(papa))+`}`, e.admin); w.Code != 503 {
		t.Errorf("create without voice: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/together/rtc/rtc/validate", "", nil); w.Code != 404 {
		t.Errorf("a proxy to nowhere: %d", w.Code)
	}
}

// A server without the voice service never asks for one: whatever is
// requested, nothing goes to the address, and what an app asks when its event
// stream opens is an empty list (a session left from when it was on included).
func TestTogetherVoiceOffMakesNoRequestAndNoInvitations(t *testing.T) {
	t.Parallel()
	e := newTogetherEnvWith(t, false)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	tetya, tetyaC := e.adult("Тётя")
	dyadya, dyadyaC := e.adult("Дядя")
	if _, err := e.st.Create(context.Background(), tetya.ID, film, idsOf(dyadya)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []*http.Cookie{e.admin, tetyaC, dyadyaC} {
		for range 3 {
			if w := e.do("GET", "/api/me/together/config", "", c); w.Code != 200 || strings.Contains(w.Body.String(), `"available":true`) {
				t.Fatalf("config: %d %s", w.Code, w.Body)
			}
		}
		if body := strings.TrimSpace(e.do("GET", "/api/me/together", "", c).Body.String()); body != "[]" {
			t.Errorf("invitations without the voice service: %s", body)
		}
	}
	if n := len(e.requests()); n != 0 {
		t.Errorf("%d requests reached the voice service address of a server that has none", n)
	}
}

// rtcGet makes the signalling request of a client of the voice service to
// the router at addr over a raw connection and returns it and the reader.
func rtcUpgrade(t *testing.T, addr, uri string, hdr ...string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n"+
		"Sec-WebSocket-Key: "+wsSampleKey+"\r\nAccept-Encoding: gzip\r\nOrigin: http://%s\r\n", uri, addr, addr)
	for i := 0; i+1 < len(hdr); i += 2 {
		req += hdr[i] + ": " + hdr[i+1] + "\r\n"
	}
	if _, err := io.WriteString(conn, req+"\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp, conn, br
}

// The signalling gets through the router's CSRF and gzip layers with no
// session of the core, the prefix cut off and the query kept, and bytes go
// both ways after the 101.
func TestTogetherRTCProxyUpgrade(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	resp, conn, br := rtcUpgrade(t, addr, "/api/together/rtc/rtc?access_token=abc.def&protocol=15&sdk=js",
		"Cookie", "vault_session=secret-cookie", "Authorization", "Bearer core-session-token",
		"Proxy-Authorization", "Basic c2VjcmV0", "X-Api-Key", "k", "Referer", "http://"+addr+"/together/7",
		"X-Forwarded-Host", "evil.example", "User-Agent", "livekit-test/1")
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%d %s %v", resp.StatusCode, b, resp.Header)
	}
	if _, err := io.WriteString(conn, "ping-from-client"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("ping-from-client"))
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping-from-client" {
		t.Fatalf("echo %q %v", buf, err)
	}
	var upgrade seenRequest
	for _, r := range e.requests() {
		if strings.HasPrefix(r.URI, "/rtc?") {
			upgrade = r
		}
	}
	if upgrade.URI != "/rtc?access_token=abc.def&protocol=15&sdk=js" {
		t.Errorf("the service saw %q", upgrade.URI)
	}
	// the core's credentials and everything else the client's HTTP stack
	// adds go no further: the service's token travels in the query
	for _, h := range []string{"Cookie", "Authorization", "Proxy-Authorization", "X-Api-Key", "Referer", "X-Forwarded-Host"} {
		if v := upgrade.Header.Get(h); v != "" {
			t.Errorf("%s reached the voice service: %q", h, v)
		}
	}
	// what the upgrade and the client library need does
	for h, want := range map[string]string{"Upgrade": "websocket", "Sec-Websocket-Version": "13", "Sec-Websocket-Key": wsSampleKey,
		"Origin": "http://" + addr, "User-Agent": "livekit-test/1"} {
		if got := upgrade.Header.Get(h); got != want {
			t.Errorf("%s: the service saw %q, want %q", h, got, want)
		}
	}
	if !strings.Contains(strings.ToLower(upgrade.Header.Get("Connection")), "upgrade") {
		t.Errorf("Connection: %q", upgrade.Header.Get("Connection"))
	}
	if upgrade.XFF != "127.0.0.1" {
		t.Errorf("X-Forwarded-For %q", upgrade.XFF)
	}

	// the validation a client makes after a failed connect, a plain GET
	req, _ := http.NewRequest("GET", srv.URL+"/api/together/rtc/rtc/validate?access_token=abc", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Body.Close()
	if b, _ := io.ReadAll(r2.Body); r2.StatusCode != 200 || string(b) != "valid" {
		t.Errorf("validate %d %q", r2.StatusCode, b)
	}
	// a session of the core is not needed, and not asked for; the service
	// sets no cookie on the core's origin, wipes none of its data, opens it
	// to no other origin and widens no service worker, and what it sends is
	// no page of the origin
	for _, h := range []string{"Set-Cookie", "Clear-Site-Data", "Service-Worker-Allowed", "Access-Control-Allow-Origin"} {
		if v := r2.Header.Values(h); len(v) != 0 {
			t.Errorf("%s from the voice service reached the client: %q", h, v)
		}
	}
	if !slices.Contains(r2.Header.Values("Content-Security-Policy"), "sandbox") {
		t.Errorf("a page of the voice service runs as the core's: %v", r2.Header.Values("Content-Security-Policy"))
	}
}

// The Swift client library takes {origin}/api/together/rtc as a server whose
// address already ends in its own "rtc" and cuts that off, so it asks for
// {prefix}, {prefix}/validate, {prefix}/v1 and {prefix}/v1/validate; and it
// sends the voice token in Authorization, never in the query. Those paths
// reach the service's signalling, the token in the query where the service
// reads it too; a bearer that is no voice token (the core's own session)
// still goes nowhere.
func TestTogetherRTCProxySwiftClient(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	const jwt = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1MSJ9.c2ln"

	// the v0 upgrade at the prefix itself
	resp, _, _ := rtcUpgrade(t, addr, "/api/together/rtc?protocol=16&sdk=swift", "Authorization", "Bearer "+jwt)
	if resp.StatusCode != http.StatusSwitchingProtocols {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("v0 upgrade: %d %s", resp.StatusCode, b)
	}
	for _, c := range []struct{ in, want string }{
		{"/api/together/rtc/v1?join_request=CAES", "/rtc/v1?access_token=" + jwt + "&join_request=CAES"},
		{"/api/together/rtc/v1/validate?join_request=CAES", "/rtc/v1/validate?access_token=" + jwt + "&join_request=CAES"},
		{"/api/together/rtc/validate?protocol=16", "/rtc/validate?access_token=" + jwt + "&protocol=16"},
		// the canonical paths with the header are the same request
		{"/api/together/rtc/rtc/v1?join_request=CAES", "/rtc/v1?access_token=" + jwt + "&join_request=CAES"},
	} {
		req, _ := http.NewRequest("GET", srv.URL+c.in, nil)
		req.Header.Set("Authorization", "Bearer "+jwt)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode == 404 && r.Header.Get("Content-Type") == "application/json" {
			t.Errorf("%s: the core refused it", c.in)
		}
	}
	seen := map[string]seenRequest{}
	for _, r := range e.requests() {
		seen[r.URI] = r
	}
	for _, want := range []string{
		"/rtc?access_token=" + jwt + "&protocol=16&sdk=swift",
		"/rtc/v1?access_token=" + jwt + "&join_request=CAES",
		"/rtc/v1/validate?access_token=" + jwt + "&join_request=CAES",
		"/rtc/validate?access_token=" + jwt + "&protocol=16",
	} {
		r, ok := seen[want]
		if !ok {
			t.Errorf("the service never saw %q (saw %v)", want, slices.Collect(maps.Keys(seen)))
			continue
		}
		if r.Authorization != "" {
			t.Errorf("%s: Authorization reached the service: %q", want, r.Authorization)
		}
	}

	// a token in the query stands; the header does not add a second one
	before := len(e.requests())
	req, _ := http.NewRequest("GET", srv.URL+"/api/together/rtc/rtc/validate?access_token=q.q.q", nil)
	req.Header.Set("Authorization", "Bearer "+jwt)
	if r, err := http.DefaultClient.Do(req); err == nil {
		r.Body.Close()
	}
	if got := e.requests()[before:]; len(got) != 1 || got[0].URI != "/rtc/validate?access_token=q.q.q" {
		t.Errorf("query token: %+v", got)
	}
	// the core's own session token is no voice token: it goes nowhere
	before = len(e.requests())
	req, _ = http.NewRequest("GET", srv.URL+"/api/together/rtc/v1/validate?join_request=CAES", nil)
	req.Header.Set("Authorization", "Bearer core-session-token")
	if r, err := http.DefaultClient.Do(req); err == nil {
		r.Body.Close()
	}
	if got := e.requests()[before:]; len(got) != 1 || got[0].URI != "/rtc/v1/validate?join_request=CAES" || got[0].Authorization != "" {
		t.Errorf("core session token: %+v", got)
	}
}

func TestTogetherRTCProxyOtherPaths404(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/together/rtc/"},
		{"GET", "/api/together/rtc/v1/"},
		{"GET", "/api/together/rtc/v1/x"},
		{"GET", "/api/together/rtc/validate/x"},
		{"GET", "/api/together/rtc/rtc/"},
		{"GET", "/api/together/rtc/rtc/extra"},
		{"GET", "/api/together/rtc/rtc/validate/x"},
		{"GET", "/api/together/rtc/twirp/livekit.RoomService/ListRooms"},
		{"POST", "/api/together/rtc/twirp/livekit.RoomService/DeleteRoom"},
		{"GET", "/api/together/rtc/debug/pprof/"},
		{"GET", "/api/together/rtc/debug/rooms"},
		{"GET", "/api/together/rtc/agent"},
		{"GET", "/api/together/rtc/../rtc"},
		{"GET", "/api/together/rtc//rtc"},
		{"POST", "/api/together/rtc/rtc"},
		{"PUT", "/api/together/rtc/rtc/validate"},
	} {
		before := len(e.requests())
		w := e.do(c.method, c.path, "", nil)
		if w.Code != 404 && w.Code != 405 {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
		if got := e.requests(); len(got) != before {
			t.Errorf("%s %s reached the voice service: %+v", c.method, c.path, got[before:])
		}
	}
	// and a dead service is a plain 502, not a hang or a panic
	e.rtc.Close()
	if w := e.do("GET", "/api/together/rtc/rtc/validate", "", nil); w.Code != 502 {
		t.Errorf("service gone: %d %s", w.Code, w.Body)
	}
}

func TestSecurityHeadersAllowMic(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	for _, p := range []string{"/api/health", "/api/me", "/"} {
		pp := e.do("GET", p, "", e.admin).Header().Get("Permissions-Policy")
		if !strings.Contains(pp, "microphone=(self)") || !strings.Contains(pp, "camera=()") || !strings.Contains(pp, "geolocation=()") {
			t.Errorf("%s: %q", p, pp)
		}
	}
	// the page may open a WebSocket to the voice signalling
	w := e.do("GET", "/", "", nil)
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "connect-src 'self' blob: http: https: ws: wss:") {
		t.Errorf("CSP %q", csp)
	}
}

// An invitation goes out by push at once to the profiles that have an app,
// the ones asked later too; one that has answered in the app is not
// pushed what it has answered.
func TestTogetherInvitationPush(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	_, mamaC := e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	mara, maraC := e.adult("Мара")
	ira, _ := e.adult("Ира")
	for _, u := range []auth.User{papa, mara, ira} {
		e.app(u.ID)
	}
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	s, _ := e.create(mamaC, film, idsOf(papa, mara), 201)
	waits := func(u auth.User) int { // the invitations of u to this session that wait for their push
		var n int
		if err := e.db.QueryRow(`SELECT COUNT(*) FROM notify_events WHERE user_id=? AND key LIKE ? AND topic=? AND push_on=1 AND push_sent_at IS NULL`,
			u.ID, "together:"+itoa(s.ID)+":"+itoa(u.ID)+":%", notify.Together).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if waits(papa) != 1 || waits(mara) != 1 {
		t.Fatalf("waiting: papa %d, mara %d", waits(papa), waits(mara))
	}
	// mara answers before the message goes
	e.join(maraC, s.ID, 200)
	if waits(mara) != 0 {
		t.Error("an answered invitation still waits")
	}
	// a joined member asks one more
	e.join(papaC, s.ID, 200)
	w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/invite", `{"users":`+idsJSON(idsOf(ira))+`}`, papaC)
	if w.Code != 204 {
		t.Fatalf("invite: %d %s", w.Code, w.Body)
	}
	if err := e.ntf.FlushPush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.pushed(mara.ID); len(got) != 0 {
		t.Errorf("mara was pushed %v", got)
	}
	if got := e.pushed(ira.ID); len(got) != 1 || !strings.Contains(got[0], "Дядя зовёт смотреть «Шрек»") ||
		!strings.Contains(got[0], "/together/"+itoa(s.ID)) {
		t.Errorf("ira was pushed %v", got)
	}
	// papa answered by joining: his invitation, not yet sent, is no news
	if got := e.pushed(papa.ID); len(got) != 0 {
		t.Errorf("papa was pushed %v", got)
	}
}

// Asking somebody again (after «Позже», or after an invitation went out of
// date) is a new invitation and goes by push again; answering it keeps its
// message from going, as it did the first.
func TestTogetherReinvitePushes(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	_, mamaC := e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	e.app(papa.ID)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	s, _ := e.create(mamaC, film, idsOf(papa), 201)
	base := "/api/me/together/" + itoa(s.ID)
	flush := func() {
		t.Helper()
		if err := e.ntf.FlushPush(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	reinvite := func() {
		t.Helper()
		if w := e.do("POST", base+"/decline", "", papaC); w.Code != 204 {
			t.Fatalf("decline: %d %s", w.Code, w.Body)
		}
		time.Sleep(5 * time.Millisecond) // the invitations are told apart by their time
		if w := e.do("POST", base+"/invite", `{"users":`+idsJSON(idsOf(papa))+`}`, mamaC); w.Code != 204 {
			t.Fatalf("invite again: %d %s", w.Code, w.Body)
		}
	}
	flush()
	if got := e.pushed(papa.ID); len(got) != 1 {
		t.Fatalf("the first invitation: %v", got)
	}
	reinvite()
	flush()
	if got := e.pushed(papa.ID); len(got) != 2 {
		t.Fatalf("the second invitation was not pushed: %v", got)
	}
	// asked once more, and he comes in before the message goes
	reinvite()
	e.join(papaC, s.ID, 200)
	flush()
	if got := e.pushed(papa.ID); len(got) != 2 {
		t.Fatalf("an answered invitation was pushed: %v", got)
	}
}

// Only the profiles an invitation really adds are told of it: one that is
// in the session already is not asked to join it.
func TestTogetherInvitedOnlyNewlyAsked(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	_, mamaC := e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	ira, _ := e.adult("Ира")
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	s, _ := e.create(mamaC, film, idsOf(papa), 201)
	e.join(papaC, s.ID, 200)
	ch, cancel := e.bus.Subscribe(func(typ string) bool { return typ == events.TogetherInvited })
	defer cancel()
	invite := func(ids ...auth.User) {
		t.Helper()
		if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/invite", `{"users":`+idsJSON(idsOf(ids...))+`}`, mamaC); w.Code != 204 {
			t.Fatalf("invite: %d %s", w.Code, w.Body)
		}
	}
	// nobody new: no banner at all
	invite(papa)
	select {
	case ev := <-ch:
		t.Fatalf("a banner for a member already in: %+v", ev.Data)
	case <-time.After(150 * time.Millisecond):
	}
	// one new among those in: a banner for the new one alone
	invite(papa, ira)
	select {
	case ev := <-ch:
		if d, _ := ev.Data.(events.Together); !slices.Equal(d.UserIDs, []int64{ira.ID}) {
			t.Fatalf("the banner went to %v, want %d alone", d.UserIDs, ira.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no banner for the new one")
	}
	select {
	case ev := <-ch:
		t.Fatalf("a second banner: %+v", ev.Data)
	case <-time.After(150 * time.Millisecond):
	}
}

// The voice probe never holds a lock while it waits for the service: a
// request that gives up goes at once, and requests that come together cost
// the service one probe.
func TestTogetherProbeSingleFlight(t *testing.T) {
	t.Parallel()
	e := newTogetherEnv(t)
	hold := make(chan struct{})
	e.mu.Lock()
	e.hold = hold
	e.mu.Unlock()
	probes := func() int {
		n := 0
		for _, r := range e.requests() {
			if r.URI == "/" {
				n++
			}
		}
		return n
	}
	type answer struct {
		code      int
		available bool
	}
	config := func(ctx context.Context) answer {
		r := httptest.NewRequest("GET", "/api/me/together/config", nil).WithContext(ctx)
		r.RemoteAddr = "192.168.1.20:50000"
		r.AddCookie(e.admin)
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		var out struct {
			Available bool `json:"available"`
		}
		json.Unmarshal(w.Body.Bytes(), &out)
		return answer{w.Code, out.Available}
	}
	var wg sync.WaitGroup
	results := make(chan answer, 3)
	run := func() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- config(context.Background())
		}()
	}
	run() // the one that asks the service, and waits for it
	deadline := time.Now().Add(5 * time.Second)
	for probes() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if probes() != 1 {
		t.Fatal("the probe did not start")
	}
	// one that gives up is let go while the service is still silent
	ctx, cancel := context.WithCancel(context.Background())
	gone := make(chan answer, 1)
	go func() { gone <- config(ctx) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case a := <-gone:
		if a.code != 200 {
			t.Errorf("a request that gave up: %d", a.code)
		}
	case <-time.After(time.Second):
		t.Fatal("a request that gave up waits for the probe of another")
	}
	// the others join the probe on its way
	run()
	run()
	time.Sleep(50 * time.Millisecond)
	close(hold)
	wg.Wait()
	close(results)
	for a := range results {
		if a != (answer{200, true}) {
			t.Errorf("%+v", a)
		}
	}
	if n := probes(); n != 1 {
		t.Errorf("%d probes for requests that came together", n)
	}
}

// A sweep that takes the invitation (or the whole session) between the
// moment a request reads it and the moment it answers it is a not-found
// answer, not a server error.
func TestTogetherAnswerRacesSweep(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, action, sweep string }{
		{"leave, invitation swept", "leave", `DELETE FROM together_members WHERE session_id=? AND user_id=?`},
		{"decline, invitation swept", "decline", `DELETE FROM together_members WHERE session_id=? AND user_id=?`},
		{"leave, session ended", "leave", `UPDATE together_sessions SET ended_at=1 WHERE id=? AND ?>0`},
		{"decline, session ended", "decline", `UPDATE together_sessions SET ended_at=1 WHERE id=? AND ?>0`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTogetherEnv(t)
			_, mamaC := e.adult("Мама")
			papa, papaC := e.adult("Дядя")
			film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
			s, _ := e.create(mamaC, film, idsOf(papa), 201)
			var once sync.Once
			e.st.Now = func() time.Time { // the store is first asked the time when the answer is being written
				once.Do(func() {
					if _, err := e.db.Exec(c.sweep, s.ID, papa.ID); err != nil {
						t.Error(err)
					}
				})
				return time.Now()
			}
			if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/"+c.action, "", papaC); w.Code != 404 {
				t.Errorf("%d %s", w.Code, w.Body)
			}
		})
	}
}

// wsSampleKey is the sample nonce of RFC 6455 section 1.3, as a client sends it.
var wsSampleKey = base64.StdEncoding.EncodeToString([]byte("the sample nonce"))
