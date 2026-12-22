package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/events"
	"github.com/antresol-app/antresol/internal/together"
)

// listParticipants stands in for the voice service's RoomService: the token
// must be the server's, signed with its secret, admin of the room asked.
func (e *togetherEnv) listParticipants(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Room string `json:"room"`
	}
	body, _ := io.ReadAll(r.Body)
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(body, &in) != nil {
		http.Error(w, `{"code":"malformed","msg":"bad request"}`, http.StatusBadRequest)
		return
	}
	var secret string
	if err := e.db.QueryRow(`SELECT value FROM settings WHERE key='together_secret'`).Scan(&secret); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(tok, ".")
	mac := hmac.New(sha256.New, []byte(secret))
	if len(parts) == 3 {
		mac.Write([]byte(parts[0] + "." + parts[1]))
	}
	var claims struct {
		Video struct {
			Room      string `json:"room"`
			RoomAdmin bool   `json:"roomAdmin"`
			RoomList  bool   `json:"roomList"`
			RoomJoin  bool   `json:"roomJoin"`
		} `json:"video"`
	}
	ok := len(parts) == 3 && base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) == parts[2]
	if ok {
		raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
		ok = json.Unmarshal(raw, &claims) == nil && claims.Video.RoomAdmin && claims.Video.Room == in.Room && !claims.Video.RoomJoin
	}
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"code":"unauthenticated","msg":"permissions denied"}`)
		return
	}
	e.mu.Lock()
	fail, ids, there := e.roomsFail, e.rooms[in.Room], e.rooms[in.Room] != nil
	e.mu.Unlock()
	if fail {
		http.Error(w, `{"code":"internal","msg":"boom"}`, http.StatusInternalServerError)
		return
	}
	if !there {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","msg":"room not found"}`)
		return
	}
	type pt struct {
		Identity string `json:"identity"`
	}
	out := struct {
		Participants []pt `json:"participants"`
	}{}
	for _, id := range ids {
		out.Participants = append(out.Participants, pt{id})
	}
	json.NewEncoder(w).Encode(out)
}

// setRoom puts who is in room (nil: no such room).
func (e *togetherEnv) setRoom(room string, users ...auth.User) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.rooms == nil {
		e.rooms = map[string][]string{}
	}
	ids := []string{}
	for _, u := range users {
		ids = append(ids, togetherIdentity(u))
	}
	e.rooms[room] = ids
}

func (e *togetherEnv) presence() *TogetherPresence {
	e.t.Helper()
	p, err := NewTogetherPresence(context.Background(), e.db, e.store, e.rtc.URL)
	if err != nil || p == nil {
		e.t.Fatal(p, err)
	}
	return p
}

// at sets the store's clock to d after now.
func (e *togetherEnv) at(base time.Time, d time.Duration) {
	e.st.Now = func() time.Time { return base.Add(d) }
}

func (e *togetherEnv) status(id, user int64) string {
	e.t.Helper()
	s, err := e.st.Get(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, m := range s.Members {
		if m.UserID == user {
			return m.Status
		}
	}
	return ""
}

// presenceSession is a session of mama's with papa joined.
func presenceSession(t *testing.T) (e *togetherEnv, s sessionJSON, mama, papa auth.User, mamaC *http.Cookie) {
	e = newTogetherEnv(t)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	mama, mamaC = e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	s, _ = e.create(mamaC, film, idsOf(papa), 201)
	e.join(papaC, s.ID, 200)
	return e, s, mama, papa, mamaC
}

func TestTogetherPresenceAbsentMemberLeft(t *testing.T) {
	t.Parallel()
	e, s, mama, papa, _ := presenceSession(t)
	room := "t" + itoa(s.ID)
	e.setRoom(room, mama) // papa closed the app
	ch, cancel := e.bus.Subscribe(func(typ string) bool { return typ == events.TogetherChanged })
	defer cancel()
	p, base := e.presence(), time.Now()
	ctx := context.Background()
	e.at(base, togetherJoinGrace)
	p.Check(ctx, e.st, e.bus)
	e.at(base, togetherJoinGrace+togetherAwayGrace-time.Second)
	p.Check(ctx, e.st, e.bus)
	if got := e.status(s.ID, papa.ID); got != together.StatusJoined {
		t.Fatalf("let go before the grace: %s", got)
	}
	e.at(base, togetherJoinGrace+togetherAwayGrace)
	p.Check(ctx, e.st, e.bus)
	if got := e.status(s.ID, papa.ID); got != together.StatusLeft {
		t.Fatalf("papa: %s", got)
	}
	if got := e.status(s.ID, mama.ID); got != together.StatusJoined {
		t.Fatalf("mama, in the room: %s", got)
	}
	select {
	case ev := <-ch:
		d, _ := ev.Data.(events.Together)
		if d.SessionID != s.ID || !slices.Contains(d.UserIDs, mama.ID) || !slices.Contains(d.UserIDs, papa.ID) {
			t.Fatalf("%+v", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no together.changed")
	}
}

func TestTogetherPresenceBackInTime(t *testing.T) {
	t.Parallel()
	e, s, mama, papa, _ := presenceSession(t)
	room := "t" + itoa(s.ID)
	p, base := e.presence(), time.Now()
	ctx := context.Background()
	e.setRoom(room, mama)
	e.at(base, togetherJoinGrace)
	p.Check(ctx, e.st, e.bus)
	e.setRoom(room, mama, papa) // a reconnect
	e.at(base, togetherJoinGrace+time.Minute)
	p.Check(ctx, e.st, e.bus)
	e.setRoom(room, mama)
	e.at(base, togetherJoinGrace+togetherAwayGrace+time.Second)
	p.Check(ctx, e.st, e.bus)
	if got := e.status(s.ID, papa.ID); got != together.StatusJoined {
		t.Fatalf("the count did not start again: %s", got)
	}
}

func TestTogetherPresenceNewcomerKept(t *testing.T) {
	t.Parallel()
	e, s, mama, papa, _ := presenceSession(t)
	p, base := e.presence(), time.Now()
	ctx := context.Background()
	e.setRoom("t"+itoa(s.ID), mama)
	for d := time.Duration(0); d < togetherJoinGrace; d += 30 * time.Second {
		e.at(base, d)
		p.Check(ctx, e.st, e.bus)
	}
	if got := e.status(s.ID, papa.ID); got != together.StatusJoined {
		t.Fatalf("a newcomer let go: %s", got)
	}
}

func TestTogetherPresenceServiceErrorChangesNothing(t *testing.T) {
	t.Parallel()
	e, s, mama, papa, _ := presenceSession(t)
	p, base := e.presence(), time.Now()
	ctx := context.Background()
	e.mu.Lock()
	e.roomsFail = true
	e.mu.Unlock()
	for d := togetherJoinGrace; d < togetherJoinGrace+10*time.Minute; d += 30 * time.Second {
		e.at(base, d)
		p.Check(ctx, e.st, e.bus)
	}
	// the service back: the count starts again, nobody goes at once
	e.mu.Lock()
	e.roomsFail = false
	e.mu.Unlock()
	e.at(base, togetherJoinGrace+10*time.Minute)
	p.Check(ctx, e.st, e.bus)
	for _, u := range []auth.User{mama, papa} {
		if got := e.status(s.ID, u.ID); got != together.StatusJoined {
			t.Fatalf("%s: %s", u.Name, got)
		}
	}
	// and a service that is not there at all changes nothing either
	e.rtc.Close()
	e.at(base, togetherJoinGrace+time.Hour)
	p.Check(ctx, e.st, e.bus)
	if got := e.status(s.ID, papa.ID); got != together.StatusJoined {
		t.Fatalf("papa: %s", got)
	}
}

func TestTogetherPresenceAllGoneEnds(t *testing.T) {
	t.Parallel()
	e, s, mama, papa, mamaC := presenceSession(t)
	if w := e.do("POST", "/api/me/together/"+itoa(s.ID)+"/leave", "", mamaC); w.Code != 204 {
		t.Fatal(w.Code)
	}
	// papa's app is closed; his room is gone (no such room: not_found)
	ch, cancel := e.bus.Subscribe(func(typ string) bool { return typ == events.TogetherEnded })
	defer cancel()
	p, base := e.presence(), time.Now()
	ctx := context.Background()
	e.at(base, togetherJoinGrace)
	p.Check(ctx, e.st, e.bus)
	e.at(base, togetherJoinGrace+togetherAwayGrace)
	p.Check(ctx, e.st, e.bus)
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
	if got, _ := e.st.Get(ctx, s.ID); !got.Ended {
		t.Fatal("the session lives on")
	}
}

func TestAdminTokenGrant(t *testing.T) {
	t.Parallel()
	tok, err := together.AdminToken("k", "s", "t1", time.Minute, time.Unix(1000, 0))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
	if want := `{"iss":"k","nbf":990,"exp":1060,"video":{"room":"t1","roomAdmin":true,"roomList":true}}`; string(raw) != want {
		t.Fatalf("%s", raw)
	}
}
