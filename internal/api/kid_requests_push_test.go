package api

import (
	"bytes"
	"context"
	"database/sql"
	"net/http"
	"slices"
	"testing"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/notify"
)

// pushReq is the requests env with a notify service and two admins that have
// an app, one adult that has an app and is no admin; the kid asks.
type pushReq struct {
	*reqEnv
	svc    *notify.Service
	admins []int64
	adult  int64
	kidID  int64
	kidC   *http.Cookie
}

func newPushReq(t *testing.T) *pushReq {
	t.Helper()
	p := &pushReq{}
	p.reqEnv = newReqEnv(t, fakeRequests{}, func(d *Deps) {
		p.svc = &notify.Service{DB: d.DB, Users: d.Users, Secret: []byte("s"), RequestsOpen: func(context.Context) bool { return true }}
		d.Notify = p.svc
	})
	ctx := context.Background()
	p.kidC = p.reqEnv.kid("")
	p.kidID = p.profileID("Вася")
	var first int64
	if err := p.db.QueryRow(`SELECT id FROM users WHERE is_admin=1 ORDER BY id LIMIT 1`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	second, err := p.store.CreateUser(ctx, auth.NewUser{Name: "Борис", Password: "password123", IsAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	adult, err := p.store.CreateUser(ctx, auth.NewUser{Name: "Мама", Password: "password123"})
	if err != nil {
		t.Fatal(err)
	}
	p.admins, p.adult = []int64{first, second.ID}, adult.ID
	for _, uid := range []int64{first, second.ID, adult.ID, p.kidID} {
		p.app(uid)
	}
	return p
}

// app gives uid a poll app (no relay is needed for one).
func (p *pushReq) app(uid int64) {
	p.t.Helper()
	tok, err := auth.NewSessions(p.db).CreateDevice(context.Background(), uid, auth.DeviceInfo{ID: "app", Name: "Phone"})
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.svc.RegisterPush(context.Background(), auth.TokenHash(tok), uid,
		notify.PushDevice{Platform: notify.PushPoll, Key: bytes.Repeat([]byte{1}, 32), Lang: "ru"}); err != nil {
		p.t.Fatal(err)
	}
}

// ask has the kid ask for a book and returns the request's id.
func (p *pushReq) ask(title string) int64 {
	p.t.Helper()
	w := p.do("POST", "/api/requests", `{"kind":"book","title":"`+title+`","subtitle":"Автор"}`, p.kidC)
	if w.Code != 200 {
		p.t.Fatalf("ask: %d %s", w.Code, w.Body)
	}
	return decodeJSON[askedRow](p.t, w.Body.Bytes()).ID
}

// pending is who has a request_pending event with key, and whether it is seen.
func (p *pushReq) pending(id int64) map[int64]bool {
	p.t.Helper()
	rows, err := p.db.Query(`SELECT user_id, seen_at IS NOT NULL FROM notify_events WHERE topic='request_pending' AND key=?`, "reqp:"+itoa(id))
	if err != nil {
		p.t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var uid int64
		var seen bool
		if err := rows.Scan(&uid, &seen); err != nil {
			p.t.Fatal(err)
		}
		out[uid] = seen
	}
	return out
}

func (p *pushReq) wantPending(id int64, seen bool) {
	p.t.Helper()
	got := p.pending(id)
	if len(got) != len(p.admins) {
		p.t.Fatalf("request %d: events for %v, want the admins %v", id, got, p.admins)
	}
	for _, a := range p.admins {
		if s, ok := got[a]; !ok || s != seen {
			p.t.Fatalf("request %d: admin %d has the event %v, seen %v; want seen %v", id, a, ok, s, seen)
		}
	}
}

// A kid's request is queued for the admins with an app, once: not for the
// kid, not for an adult who is no admin, and asking again adds nothing.
func TestKidAskQueuesPendingForAdmins(t *testing.T) {
	p := newPushReq(t)
	id := p.ask("Сказки")
	p.wantPending(id, false)
	if again := p.ask("Сказки"); again != id {
		t.Fatalf("asked again: request %d, want %d", again, id)
	}
	p.wantPending(id, false)
	var title string
	var rid int64
	if err := p.db.QueryRow(`SELECT json_extract(data_json, '$.title'), json_extract(data_json, '$.requestId') FROM notify_events WHERE key=? AND user_id=?`,
		"reqp:"+itoa(id), p.admins[0]).Scan(&title, &rid); err != nil || title != "Сказки" || rid != id {
		t.Fatalf("event %q %d %v, want the request's title and id", title, rid, err)
	}
}

// Declining or approving a request ends it for every admin: the others'
// events are seen at once, and another request's stay.
func TestRequestDecidedClearsAllAdmins(t *testing.T) {
	p := newPushReq(t)
	a, b, c := p.ask("Сказки"), p.ask("Муха-Цокотуха"), p.ask("Айболит")
	if w := p.do("POST", "/api/requests/"+itoa(a)+"/decline", `{"reason":"рано"}`, p.admin); w.Code != 200 {
		t.Fatalf("decline: %d %s", w.Code, w.Body)
	}
	p.wantPending(a, true)
	p.wantPending(b, false)
	if w := p.do("POST", "/api/requests/"+itoa(b)+"/approve", "", p.admin); w.Code != 200 {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	p.wantPending(b, true)
	p.wantPending(c, false)
	// a declined request approved after all: nothing new to clear
	if w := p.do("POST", "/api/requests/"+itoa(a)+"/approve", "", p.admin); w.Code != 200 {
		t.Fatalf("approve declined: %d %s", w.Code, w.Body)
	}
	p.wantPending(a, true)
	if w := p.do("POST", "/api/requests/"+itoa(a)+"/decline", "", p.admin); w.Code != http.StatusConflict {
		t.Fatalf("decline an approved one: %d", w.Code)
	}
	p.wantPending(c, false)
}

// An addon that approves the requests of what an admin started getting
// (approveFor) ends them for every admin as well.
func TestRequestDecidedViaAddonPath(t *testing.T) {
	p := newPushReq(t)
	p.addon("dl", "Каталог", []string{"requests"})
	w := p.do("POST", "/api/requests", `{"kind":"music","extId":"mb-1","title":"Группа крови","subtitle":"Кино"}`, p.kidC)
	if w.Code != 200 {
		t.Fatalf("ask: %d %s", w.Code, w.Body)
	}
	album := decodeJSON[askedRow](t, w.Body.Bytes()).ID
	other := p.ask("Сказки")
	p.wantPending(album, false)
	if code, body := p.approve("tok-dl", `{"adminId":`+itoa(p.admins[0])+`,"kind":"music","title":"группа  крови","artist":"КИНО"}`); code != 200 || body != `{"approved":1}`+"\n" {
		t.Fatalf("approve: %d %s", code, body)
	}
	p.wantPending(album, true)
	p.wantPending(other, false)
}

// The push topics of a kid profile are set by its admin, as the letters'
// are: the kid itself is refused, and the admins' topics are never saved
// for a kid. An admin sets its own.
func TestKidPushPrefsAdminOnly(t *testing.T) {
	p := newPushReq(t)
	body := `{"push":{"topics":[{"topic":"episodes","on":false},{"topic":"request_pending","on":true},{"topic":"server_health","on":true}]}}`
	if w := p.do("PUT", "/api/me/notify", body, p.kidC); w.Code != http.StatusForbidden {
		t.Fatalf("the kid's own save: %d, want 403", w.Code)
	}
	if n := rowsOf(t, p.db, `SELECT COUNT(*) FROM notify_push_prefs WHERE user_id=?`, p.kidID); n != 0 {
		t.Fatalf("the refused save wrote %d rows", n)
	}
	path := "/api/users/" + itoa(p.kidID) + "/notify"
	w := p.do("PUT", path, body, p.admin)
	if w.Code != 200 {
		t.Fatalf("admin saves the kid's: %d %s", w.Code, w.Body)
	}
	got := decodeJSON[notifyOut](t, w.Body.Bytes())
	var topics []string
	for _, pt := range got.Push.Topics {
		topics = append(topics, pt.Topic)
		if pt.Topic == "episodes" && pt.On {
			t.Error("episodes is still on for push")
		}
	}
	if !slices.Contains(topics, "episodes") || slices.Contains(topics, "request_pending") || slices.Contains(topics, "server_health") {
		t.Fatalf("the kid's push topics %v", topics)
	}
	if n := rowsOf(t, p.db, `SELECT COUNT(*) FROM notify_push_prefs WHERE user_id=? AND topic IN ('request_pending','server_health')`, p.kidID); n != 0 {
		t.Fatalf("%d admin-topic rows saved for the kid", n)
	}
	// the admin's own topics are listed and saved
	w = p.do("PUT", "/api/me/notify", `{"push":{"topics":[{"topic":"server_health","on":true}]}}`, p.admin)
	if w.Code != 200 {
		t.Fatalf("admin saves its own: %d %s", w.Code, w.Body)
	}
	got = decodeJSON[notifyOut](t, w.Body.Bytes())
	on := map[string]bool{}
	for _, pt := range got.Push.Topics {
		on[pt.Topic] = pt.On
	}
	if v, ok := on["server_health"]; !ok || !v {
		t.Fatalf("the admin's push topics %v, want server_health on", on)
	}
	if v, ok := on["request_pending"]; !ok || !v {
		t.Fatalf("request_pending is %v (listed %v), want on by default", v, ok)
	}
}

// rowsOf is the single number q reads.
func rowsOf(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
