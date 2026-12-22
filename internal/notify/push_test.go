package notify

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/antresol-app/antresol/internal/auth"
)

// fakeRelay keeps what would have gone to the relay; fail answers a token
// with an error instead.
type fakeRelay struct {
	mu    sync.Mutex
	sent  []RelayMsg
	fail  map[string]error
	tries map[string]int
}

func (r *fakeRelay) Send(_ context.Context, m RelayMsg) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tries == nil {
		r.tries = map[string]int{}
	}
	r.tries[m.Token]++
	if err := r.fail[m.Token]; err != nil {
		return err
	}
	r.sent = append(r.sent, m)
	return nil
}

// visible are the messages with a notification, badge those without.
func (r *fakeRelay) visible() []RelayMsg   { return r.filter(true) }
func (r *fakeRelay) badgeOnly() []RelayMsg { return r.filter(false) }

func (r *fakeRelay) filter(visible bool) []RelayMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []RelayMsg
	for _, m := range r.sent {
		if (m.Ciphertext != "") == visible {
			out = append(out, m)
		}
	}
	return out
}

func (r *fakeRelay) reset() {
	r.mu.Lock()
	r.sent = nil
	r.mu.Unlock()
}

// pushFixture is a fixture with a fake relay.
func pushFixture(t *testing.T) (*fixture, *fakeRelay) {
	t.Helper()
	f := newFixture(t)
	r := &fakeRelay{fail: map[string]error{}}
	f.svc.Relay = r
	return f, r
}

// pushDevice registers an app of u on platform (token "tok-"+dev, key
// pushKey(1)) speaking lang.
func (f *fixture) pushDevice(t *testing.T, u auth.User, dev, platform, lang string) {
	t.Helper()
	tok := "tok-" + dev
	if platform == PushPoll {
		tok = ""
	}
	if _, err := f.svc.RegisterPush(f.ctx, f.session(t, u, dev), u.ID, PushDevice{Platform: platform, Token: tok, Key: pushKey(1), Lang: lang}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) flushPush(t *testing.T) {
	t.Helper()
	if err := f.svc.FlushPush(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) at(d time.Duration) { f.clock = f.clock.Add(d) }

// open decrypts m with the devices' key.
func open(t *testing.T, m RelayMsg) PushMessage {
	t.Helper()
	pm, err := Open(pushKey(1), m.Kid, m.Ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	return pm
}

// pushWaiting counts uid's events that still wait for push.
func (f *fixture) pushWaiting(t *testing.T, uid int64) int {
	return f.count(t, `SELECT COUNT(*) FROM notify_events WHERE user_id=? AND push_on=1 AND push_sent_at IS NULL`, uid)
}

func TestPushSealOpenRoundTrip(t *testing.T) {
	t.Parallel()
	m := PushMessage{Title: "Сериал", Body: "Вышло 2 серии", Link: "/item/5", Group: "g5", ThreadID: "g5", Category: "request", RequestID: 7,
		Poster: "https://image.tmdb.org/t/p/w185/x.jpg"}
	ct, err := Seal(pushKey(1), "kid1", m)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(ct)
	if err != nil {
		t.Fatal(err)
	}
	js, _ := json.Marshal(m)
	if len(raw) != 12+len(js)+16 {
		t.Errorf("sealed %d bytes, want nonce+%d+tag", len(raw), len(js))
	}
	for _, k := range []string{`"title"`, `"body"`, `"link"`, `"group"`, `"category"`, `"requestId"`, `"threadId"`, `"poster"`} {
		if !strings.Contains(string(js), k) {
			t.Errorf("the JSON has no %s: %s", k, js)
		}
	}
	got, err := Open(pushKey(1), "kid1", ct)
	if err != nil || got != m {
		t.Fatalf("Open = %+v, %v", got, err)
	}
	if _, err := Open(pushKey(1), "kid2", ct); err == nil {
		t.Error("opened with another kid")
	}
	if _, err := Open(pushKey(2), "kid1", ct); err == nil {
		t.Error("opened with another key")
	}
	if _, err := Open(pushKey(1), "kid1", "AAAA"); err == nil {
		t.Error("opened a short ciphertext")
	}
	again, _ := Seal(pushKey(1), "kid1", m)
	if again == ct {
		t.Error("two seals share a nonce")
	}
}

func TestPushWaitsForSettle(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	id := f.movie(t, "Фильм")
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", ItemID: id, Data: Data{Title: "Фильм", Year: 2021, Kind: "movie"}})
	f.at(5 * time.Minute)
	f.flushPush(t)
	if v := r.visible(); len(v) != 0 {
		t.Fatalf("sent before the window: %+v", v)
	}
	f.at(6 * time.Minute)
	f.flushPush(t)
	v := r.visible()
	if len(v) != 1 {
		t.Fatalf("sent %d, want 1", len(v))
	}
	m := open(t, v[0])
	if m.Title != "Фильм (2021)" || m.Link != "/item/"+strconv.FormatInt(id, 10) || m.Group != "i"+strconv.FormatInt(id, 10) {
		t.Errorf("message %+v", m)
	}
	if v[0].Badge != 1 || v[0].Platform != PushAPNs || v[0].Token != "tok-a" {
		t.Errorf("relay message %+v", v[0])
	}
	if f.pushWaiting(t, u.ID) != 0 {
		t.Error("the event still waits")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM push_log WHERE user_id=?`, u.ID); n != 1 {
		t.Errorf("push_log has %d rows", n)
	}
	if n := f.count(t, `SELECT badge_sent FROM push_devices WHERE user_id=?`, u.ID); n != 1 {
		t.Errorf("badge_sent %d after a visible push", n)
	}
	f.at(time.Hour)
	f.flushPush(t)
	if len(r.visible()) != 1 {
		t.Error("sent again")
	}
}

func TestPushSeasonBurstOnePush(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	ru := f.user(t, "Аня", false, false)
	en := f.user(t, "Ben", false, false)
	f.pushDevice(t, ru, "ru", PushAPNs, "ru")
	f.pushDevice(t, en, "en", PushFCM, "en")
	for _, u := range []auth.User{ru, en} {
		for i := 1; i <= 20; i++ {
			f.queuePush(t, Event{UserID: u.ID, Topic: Episodes, Key: fmt.Sprintf("ep:%d", i), ItemID: 77, GroupID: 77,
				Data: Data{Title: "Сериал", Season: 1, Episode: i}})
		}
	}
	f.at(11 * time.Minute)
	f.flushPush(t)
	v := r.visible()
	if len(v) != 2 {
		t.Fatalf("sent %d, want one per profile", len(v))
	}
	for _, m := range v {
		pm := open(t, m)
		want := "Новых серий: 20 (S01E01–E20)"
		if m.Token == "tok-en" {
			want = "20 new episodes (S01E01–E20)"
		}
		if pm.Title != "Сериал" || !strings.Contains(pm.Body, want) || pm.Group != "g77" {
			t.Errorf("%s: %+v, want body with %q", m.Token, pm, want)
		}
	}
	// one episode
	f.queuePush(t, Event{UserID: ru.ID, Topic: Episodes, Key: "ep:s2e5", ItemID: 78, GroupID: 78, Data: Data{Title: "Другой", Season: 2, Episode: 5}})
	f.at(11 * time.Minute)
	f.flushPush(t)
	v = r.visible()
	if pm := open(t, v[len(v)-1]); pm.Body != "Новая серия: S02E05" {
		t.Errorf("one episode: %q", pm.Body)
	}
}

func TestPushTrickleNotStarved(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	for i := 0; i <= 6; i++ {
		f.queuePush(t, Event{UserID: u.ID, Topic: Episodes, Key: fmt.Sprintf("ep:%d", i), ItemID: 5, GroupID: 5, Data: Data{Title: "S", Season: 1, Episode: i + 1}})
		f.flushPush(t)
		if i < 6 && len(r.visible()) != 0 {
			t.Fatalf("sent at %d min", i*5)
		}
		f.at(5 * time.Minute)
	}
	// the 7th episode came at 30 minutes: the oldest is 30 minutes old
	if len(r.visible()) != 1 {
		t.Fatalf("not sent 30 minutes after the first episode (%d)", len(r.visible()))
	}
}

func TestPushQuietHours(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.clock = time.Date(2026, 11, 2, 22, 40, 0, 0, time.UTC)
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.clock = time.Date(2026, 11, 2, 23, 0, 0, 0, time.UTC)
	f.flushPush(t)
	f.clock = time.Date(2026, 11, 3, 7, 59, 0, 0, time.UTC)
	f.flushPush(t)
	if len(r.visible()) != 0 {
		t.Fatal("sent in the quiet hours")
	}
	f.clock = time.Date(2026, 11, 3, 8, 1, 0, 0, time.UTC)
	f.flushPush(t)
	if len(r.visible()) != 1 {
		t.Fatal("not sent in the morning")
	}
}

func TestPushHourlyCap(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	for i := 1; i <= 6; i++ {
		f.at(time.Second)
		f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: fmt.Sprintf("av:%d", i), Data: Data{Title: fmt.Sprintf("Фильм %d", i)}})
	}
	f.at(11 * time.Minute)
	f.flushPush(t)
	v := r.visible()
	if len(v) != 4 {
		t.Fatalf("sent %d, want 4", len(v))
	}
	for i, m := range v[:3] {
		if pm := open(t, m); pm.Title != fmt.Sprintf("Фильм %d", i+1) || pm.Group == "" {
			t.Errorf("message %d: %+v", i, pm)
		}
	}
	sum := open(t, v[3])
	if sum.Body != "3 новости" || sum.Link != "/" || sum.Group != "" {
		t.Errorf("summary %+v", sum)
	}
	if f.pushWaiting(t, u.ID) != 0 {
		t.Error("the summary left events waiting")
	}
	f.at(5 * time.Minute)
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:7", Data: Data{Title: "Седьмой"}})
	f.at(11 * time.Minute)
	f.flushPush(t)
	if len(r.visible()) != 4 {
		t.Fatal("the seventh went past the cap")
	}
	f.at(44 * time.Minute) // an hour after the four
	f.flushPush(t)
	if v := r.visible(); len(v) != 5 || open(t, v[4]).Title != "Седьмой" {
		t.Fatalf("the seventh after the hour: %d sent", len(v))
	}
}

// With one slot left and several groups ready, one summary tells them all.
func TestPushLastSlotSummary(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Ben", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "en")
	for i := 0; i < 3; i++ {
		if _, err := f.db.Exec(`INSERT INTO push_log(user_id, sent_at) VALUES(?,?)`, u.ID, f.clock.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 2; i++ {
		f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: fmt.Sprintf("av:%d", i), Data: Data{Title: "T"}})
	}
	f.at(11 * time.Minute)
	f.flushPush(t)
	v := r.visible()
	if len(v) != 1 || open(t, v[0]).Body != "2 updates" {
		t.Fatalf("sent %+v", v)
	}
	if f.pushWaiting(t, u.ID) != 0 {
		t.Error("events wait after the summary")
	}
}

func TestPushDropsStale(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	f.addonTopics()
	adult := f.user(t, "Аня", false, false)
	gone := f.user(t, "Боря", false, false)
	f.pushDevice(t, adult, "a", PushAPNs, "ru")
	sess := f.session(t, gone, "g")
	if _, err := f.svc.RegisterPush(f.ctx, sess, gone.ID, PushDevice{Platform: PushAPNs, Token: "tok-g", Key: pushKey(1)}); err != nil {
		t.Fatal(err)
	}
	// an admin-only topic queued for someone who is not an admin
	if _, err := f.svc.insert(f.ctx, Event{UserID: adult.ID, Topic: RequestPending, Key: "reqp:1", Data: Data{Title: "x"}}); err != nil {
		t.Fatal(err)
	}
	// an event whose relay failures began six hours ago
	f.queuePush(t, Event{UserID: adult.ID, Topic: Available, Key: "old", Data: Data{Title: "old"}})
	if _, err := f.db.Exec(`UPDATE notify_events SET push_first_try_at=?, push_tries=3 WHERE key='old'`, f.clock.Add(-6*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	// a profile whose device went with its session (the database's cascade)
	f.queuePush(t, Event{UserID: gone.ID, Topic: Available, Key: "g1", Data: Data{Title: "g"}})
	if _, err := f.db.Exec(`DELETE FROM sessions WHERE token=?`, sess); err != nil {
		t.Fatal(err)
	}
	f.flushPush(t)
	if v := r.visible(); len(v) != 0 {
		t.Fatalf("sent %+v", v)
	}
	if n := f.pushWaiting(t, adult.ID) + f.pushWaiting(t, gone.ID); n != 0 {
		t.Errorf("%d stale events still wait", n)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM push_log`); n != 0 {
		t.Errorf("logged %d pushes", n)
	}
}

// A profile made a kid after the event was queued hears no addon topic.
func TestPushRechecksAudience(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	f.addonTopics()
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.setPush(t, u, PushTopic{Topic: dlNews, On: true})
	f.queue(t, AddonEvent{Addon: "dl", Topic: "news", Key: "n1", Subject: subj("Новость")}, 1)
	if _, err := f.db.Exec(`UPDATE users SET is_kid=1 WHERE id=?`, u.ID); err != nil {
		t.Fatal(err)
	}
	f.at(11 * time.Minute)
	f.flushPush(t)
	if len(r.visible()) != 0 || f.pushWaiting(t, u.ID) != 0 {
		t.Fatal("an addon topic went to a kid, or still waits")
	}
}

func TestPushCollapseIDShort(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.queuePush(t, Event{UserID: u.ID, Topic: Episodes, Key: "ep:1", ItemID: 9, GroupID: -42, Data: Data{Title: "S", Season: 1, Episode: 1}})
	f.at(11 * time.Minute)
	f.flushPush(t)
	v := r.visible()
	if len(v) != 1 {
		t.Fatalf("sent %d", len(v))
	}
	sum := sha256.Sum256([]byte(strconv.FormatInt(u.ID, 10) + ":g-42"))
	if want := hex.EncodeToString(sum[:])[:32]; v[0].CollapseID != want {
		t.Errorf("collapse id %q, want %q", v[0].CollapseID, want)
	}
	// the relay learns no group, only its hash
	if v[0].ThreadID != v[0].CollapseID || len(v[0].CollapseID) > 64 {
		t.Errorf("relay thread %q", v[0].ThreadID)
	}
	if pm := open(t, v[0]); pm.ThreadID != "g-42" || pm.Group != "g-42" {
		t.Errorf("message thread %q group %q", pm.ThreadID, pm.Group)
	}
}

func TestPushTruncates(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	f.addonTopics()
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.setPush(t, u, PushTopic{Topic: dlNews, On: true})
	long := strings.Repeat("я", 300)
	f.queue(t, AddonEvent{Addon: "dl", Topic: "news", Key: "n1", Subject: subj(long), Body: subj(strings.Repeat("ж", 900))}, 1)
	f.at(11 * time.Minute)
	f.flushPush(t)
	v := r.visible()
	if len(v) != 1 {
		t.Fatalf("sent %d", len(v))
	}
	pm := open(t, v[0])
	if n := utf8.RuneCountInString(pm.Title); n > 120 || n < 100 || !strings.HasSuffix(pm.Title, "…") {
		t.Errorf("title of %d characters", n)
	}
	if n := utf8.RuneCountInString(pm.Body); n > 500 || n < 400 {
		t.Errorf("body of %d characters", n)
	}
	if got := pushTrim("Короткий", 120); got != "Короткий" {
		t.Errorf("short trimmed: %q", got)
	}
}

// The relay takes a ciphertext of 3000 characters at most. The text is cut
// by characters (120, 500), but JSON writes «<», «>» and «&» in six bytes
// and an emoji takes four, and the base64 of it a third more again: a
// message that would not fit has its text cut shorter, whatever it is made
// of, and still arrives.
func TestPushFitsTheRelay(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ title, body string }{
		"markup":  {strings.Repeat("<", 200), strings.Repeat("<>&", 400)},
		"emoji":   {strings.Repeat("🎬", 200), strings.Repeat("🍿", 900)},
		"russian": {strings.Repeat("я", 300), strings.Repeat("ж", 900)},
	} {
		t.Run(name, func(t *testing.T) {
			f, r := pushFixture(t)
			f.addonTopics()
			u := f.user(t, "Аня", false, false)
			f.pushDevice(t, u, "a", PushAPNs, "ru")
			f.setPush(t, u, PushTopic{Topic: dlNews, On: true})
			f.queue(t, AddonEvent{Addon: "dl", Topic: "news", Key: "n1", Subject: subj(c.title), Body: subj(c.body)}, 1)
			f.at(11 * time.Minute)
			f.flushPush(t)
			v := r.visible()
			if len(v) != 1 {
				t.Fatalf("sent %d messages, want 1 (waiting %d)", len(v), f.pushWaiting(t, u.ID))
			}
			if n := len(v[0].Ciphertext); n > 3000 {
				t.Fatalf("ciphertext of %d characters, the relay takes 3000", n)
			}
			pm := open(t, v[0])
			if pm.Title == "" || pm.Body == "" {
				t.Fatalf("message lost its text: %+v", pm)
			}
			if utf8.RuneCountInString(pm.Title) > 120 || utf8.RuneCountInString(pm.Body) > 500 {
				t.Errorf("title of %d and body of %d characters", utf8.RuneCountInString(pm.Title), utf8.RuneCountInString(pm.Body))
			}
			// what was cut ends in «…»; what is left is the beginning of the text
			if want := strings.TrimSuffix(pm.Body, "…"); !strings.HasPrefix(c.body, want) {
				t.Errorf("body %q is not the beginning of the text", pm.Body)
			}
		})
	}
}

// A message whose text is cut away and still does not fit is refused, not
// sent half: it is the relay's 400 that would have refused it.
func TestSealFit(t *testing.T) {
	t.Parallel()
	key := pushKey(1)
	m := PushMessage{Title: strings.Repeat("<", 120), Body: strings.Repeat("&", 500), Link: "/item/5", Group: "g5", ThreadID: "g5"}
	ct, err := sealFit(key, "kid1", m)
	if err != nil {
		t.Fatal(err)
	}
	if len(ct) > maxPushCipher {
		t.Fatalf("%d characters, at most %d", len(ct), maxPushCipher)
	}
	got, err := Open(key, "kid1", ct)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != m.Title {
		t.Errorf("the title was cut while the body had room to give: %q", got.Title)
	}
	if !strings.HasSuffix(got.Body, "…") || len(got.Body) >= len(m.Body) || got.Link != m.Link || got.Group != m.Group {
		t.Errorf("message %+v", got)
	}
	// one that fits is untouched
	short := PushMessage{Title: "Сериал", Body: "Вышло 2 серии", Link: "/item/5"}
	ct, err = sealFit(key, "kid1", short)
	if err != nil {
		t.Fatal(err)
	}
	if got, err = Open(key, "kid1", ct); err != nil || got != short {
		t.Fatalf("short message %+v, %v", got, err)
	}
	// text cut away entirely and still too big: an error
	huge := PushMessage{Title: "t", Body: "b", Link: strings.Repeat("a", 4000)}
	if _, err := sealFit(key, "kid1", huge); !errors.Is(err, ErrPushTooBig) {
		t.Fatalf("a link of 4000 characters: %v, want ErrPushTooBig", err)
	}
}

func TestPushPollOutbox(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "p", PushPoll, "en")
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Film"}})
	f.at(11 * time.Minute)
	f.flushPush(t)
	if len(r.sent) != 0 {
		t.Fatalf("a poll device went to the relay: %+v", r.sent)
	}
	var js string
	if err := f.db.QueryRow(`SELECT json FROM push_outbox WHERE user_id=?`, u.ID).Scan(&js); err != nil {
		t.Fatal(err)
	}
	var m PushMessage
	if err := json.Unmarshal([]byte(js), &m); err != nil || m.Title != "Film" || m.Body != "What you wanted to watch is here" {
		t.Fatalf("outbox %s (%v)", js, err)
	}
	if f.pushWaiting(t, u.ID) != 0 || f.count(t, `SELECT COUNT(*) FROM push_log`) != 1 {
		t.Error("not marked sent")
	}
	// kept a week
	if _, err := f.db.Exec(`INSERT INTO push_outbox(user_id, json, created_at) VALUES(?,?,?)`, u.ID, "{}", f.clock.Add(-8*24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.prune(f.ctx, f.clock); err != nil {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM push_outbox`); n != 1 {
		t.Errorf("outbox has %d rows after prune, want the fresh one", n)
	}
}

func TestPushRequestPendingFast(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	admin := f.user(t, "Админ", true, false)
	f.pushDevice(t, admin, "a", PushAPNs, "ru")
	if err := f.svc.EnqueueAdmins(f.ctx, Event{Topic: RequestPending, Key: "reqp:1", Data: Data{Title: "Мультик", Path: "/requests"}}); err != nil {
		t.Fatal(err)
	}
	f.at(30 * time.Second)
	f.flushPush(t)
	if len(r.visible()) != 0 {
		t.Fatal("sent within the minute")
	}
	f.at(31 * time.Second)
	f.flushPush(t)
	v := r.visible()
	if len(v) != 1 {
		t.Fatalf("sent %d after a minute", len(v))
	}
	if pm := open(t, v[0]); pm.Category != "request" || pm.Title != "Детский запрос" || pm.Body != "Мультик — ждёт решения" || pm.Link != "/requests" {
		t.Errorf("%+v", pm)
	}
}

func TestPushNoRelayMarksDone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.flushPush(t)
	if f.pushWaiting(t, u.ID) != 0 {
		t.Fatal("waits for a relay that is not there")
	}
	if n := f.count(t, `SELECT COUNT(*) FROM push_log`); n != 0 {
		t.Errorf("logged %d", n)
	}
	// a poll device needs no relay
	p := f.user(t, "Боря", false, false)
	f.pushDevice(t, p, "p", PushPoll, "ru")
	f.queuePush(t, Event{UserID: p.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.flushPush(t)
	if f.pushWaiting(t, p.ID) != 1 {
		t.Fatal("a poll device's event was dropped without a relay")
	}
	f.at(11 * time.Minute)
	f.flushPush(t)
	if f.count(t, `SELECT COUNT(*) FROM push_outbox WHERE user_id=?`, p.ID) != 1 {
		t.Error("nothing in the outbox")
	}
}

func TestPushRestartNoDuplicates(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.at(11 * time.Minute)
	f.flushPush(t)
	if len(r.visible()) != 1 {
		t.Fatal("not sent")
	}
	f.svc = &Service{DB: f.db, Users: f.users, Relay: r, Now: func() time.Time { return f.clock }, Location: time.UTC}
	f.at(time.Hour)
	f.flushPush(t)
	if len(r.visible()) != 1 {
		t.Fatal("sent again after a restart")
	}
	if len(r.badgeOnly()) != 0 {
		t.Fatal("a badge it already has was sent again after a restart")
	}
}

func TestPushGoneDropsDevice(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.pushDevice(t, u, "b", PushFCM, "ru")
	r.fail["tok-a"] = fmt.Errorf("%w: status 410", ErrPushGone)
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.at(11 * time.Minute)
	f.flushPush(t)
	if v := r.visible(); len(v) != 1 || v[0].Token != "tok-b" {
		t.Fatalf("sent %+v", v)
	}
	if d := f.pushDevices(t, u.ID); len(d) != 1 || d[0].Token != "tok-b" {
		t.Fatalf("devices %+v", d)
	}
	if f.pushWaiting(t, u.ID) != 0 {
		t.Error("still waits though one device took it")
	}
	// the last device dead: nothing waits for it
	r.fail["tok-b"] = fmt.Errorf("%w: status 410", ErrPushGone)
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:2", Data: Data{Title: "Другой"}})
	f.at(11 * time.Minute)
	f.flushPush(t)
	if d := f.pushDevices(t, u.ID); len(d) != 0 {
		t.Fatalf("devices %+v", d)
	}
	if f.pushWaiting(t, u.ID) != 0 {
		t.Error("waits for a device that is gone")
	}
}

func TestPushRelayFailureRetries(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	r.fail["tok-a"] = fmt.Errorf("%w: status 503", ErrPushRetry)
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.at(11 * time.Minute)
	f.flushPush(t)
	var tries, next int64
	if err := f.db.QueryRow(`SELECT push_tries, push_next_at FROM notify_events WHERE key='av:1'`).Scan(&tries, &next); err != nil {
		t.Fatal(err)
	}
	if tries != 1 || next <= f.clock.Unix() || f.pushWaiting(t, u.ID) != 1 {
		t.Fatalf("tries %d next %d", tries, next)
	}
	if f.count(t, `SELECT COUNT(*) FROM push_log`) != 0 {
		t.Error("a failed push counted against the cap")
	}
	delete(r.fail, "tok-a")
	f.at(3 * time.Minute)
	f.flushPush(t)
	if len(r.visible()) != 1 || f.pushWaiting(t, u.ID) != 0 {
		t.Fatal("not sent on the retry")
	}
}

// A shutdown during a send is no failure of the relay.
func TestPushCancelledIsNoFailure(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	r.fail["tok-a"] = context.Canceled
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.at(11 * time.Minute)
	if err := f.svc.FlushPush(f.ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if n := f.count(t, `SELECT push_tries FROM notify_events WHERE key='av:1'`); n != 0 || f.pushWaiting(t, u.ID) != 1 {
		t.Fatalf("tries %d", n)
	}
}

func TestBadgeOnlyPushDebounced(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.pushDevice(t, u, "p", PushPoll, "ru")
	f.flushPush(t) // a fresh start: the badge 0 is news to a device that was told nothing
	r.reset()
	f.at(time.Minute)
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "1"}})
	f.flushPush(t)
	b := r.badgeOnly()
	if len(b) != 1 || b[0].Badge != 1 || b[0].Ciphertext != "" || b[0].Token != "tok-a" {
		t.Fatalf("badge-only %+v", b)
	}
	f.at(10 * time.Second)
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:2", Data: Data{Title: "2"}})
	f.flushPush(t)
	if len(r.badgeOnly()) != 1 {
		t.Fatal("a second badge-only within the minute")
	}
	f.at(50 * time.Second)
	f.flushPush(t)
	b = r.badgeOnly()
	if len(b) != 2 || b[1].Badge != 2 {
		t.Fatalf("badge-only after the minute %+v", b)
	}
	f.at(time.Minute)
	f.flushPush(t)
	if len(r.badgeOnly()) != 2 {
		t.Fatal("the same badge sent again")
	}
	if len(r.visible()) != 0 {
		t.Fatal("a visible push before the window")
	}
}

func TestBadgeOnlyIgnoresQuietHoursAndCap(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.clock = time.Date(2026, 11, 2, 23, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		if _, err := f.db.Exec(`INSERT INTO push_log(user_id, sent_at) VALUES(?,?)`, u.ID, f.clock.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "1"}})
	f.at(15 * time.Minute)
	f.flushPush(t)
	if len(r.visible()) != 0 {
		t.Fatal("a visible push in the quiet hours")
	}
	if b := r.badgeOnly(); len(b) != 1 || b[0].Badge != 1 {
		t.Fatalf("badge-only %+v", b)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM push_log`); n != 4 {
		t.Errorf("the badge-only push was logged: %d", n)
	}
}

// An addon topic missing from the list for a moment (the addon off, the
// list not read) leaves its events waiting; they go when it is back.
func TestPushUndeclaredAddonWaits(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	f.addonTopics()
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.setPush(t, u, PushTopic{Topic: dlNews, On: true})
	f.queue(t, AddonEvent{Addon: "dl", Topic: "news", Key: "n1", Subject: subj("Новость")}, 1)
	f.svc.SetAddonTopics(func(context.Context) []AddonTopic { return nil })
	f.at(11 * time.Minute)
	f.flushPush(t)
	if len(r.visible()) != 0 || f.pushWaiting(t, u.ID) != 1 {
		t.Fatal("an undeclared addon topic's event was sent or dropped")
	}
	f.addonTopics()
	f.at(time.Minute)
	f.flushPush(t)
	if v := r.visible(); len(v) != 1 || open(t, v[0]).Title != "Новость" || f.pushWaiting(t, u.ID) != 0 {
		t.Fatalf("not sent once declared again: %d", len(v))
	}
}

// A device took the message, then the shutdown came: the events are sent
// (no second message after the restart).
func TestPushDeliveredThenCancelled(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.pushDevice(t, u, "b", PushFCM, "ru")
	r.fail["tok-b"] = context.Canceled
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.at(11 * time.Minute)
	if err := f.svc.FlushPush(f.ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if f.pushWaiting(t, u.ID) != 0 || f.count(t, `SELECT COUNT(*) FROM push_log`) != 1 {
		t.Fatal("the message one device took still waits, or is not counted")
	}
}

// A number the relay refuses is not tried every minute: it is given up
// until the number changes.
func TestBadgeOnlyRejectedGivesUp(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	r.fail["tok-a"] = fmt.Errorf("%w: status 400", ErrPushRejected)
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "1"}})
	f.flushPush(t)
	if r.tries["tok-a"] != 1 {
		t.Fatalf("tried %d", r.tries["tok-a"])
	}
	f.at(2 * time.Minute)
	f.flushPush(t)
	if r.tries["tok-a"] != 1 {
		t.Fatalf("a refused number tried again: %d", r.tries["tok-a"])
	}
	if n := f.count(t, `SELECT badge_sent FROM push_devices WHERE user_id=?`, u.ID); n != 1 {
		t.Errorf("badge_sent %d", n)
	}
}

// A message no device's key seals is refused: done, not tried again.
func TestPushUnsealableIsRejected(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	if _, err := f.db.Exec(`UPDATE push_devices SET key=x'00' WHERE user_id=?`, u.ID); err != nil {
		t.Fatal(err)
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.at(11 * time.Minute)
	f.flushPush(t)
	if len(r.visible()) != 0 || f.pushWaiting(t, u.ID) != 0 {
		t.Fatal("an unsealable message still waits")
	}
	if n := f.count(t, `SELECT push_tries FROM notify_events WHERE key='av:1'`); n != 0 {
		t.Errorf("counted as a relay failure: %d", n)
	}
}
