package notify

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/disk"
)

// healthOn turns server_health on for push for u (it is off by default).
func (f *fixture) healthOn(t *testing.T, u auth.User) {
	t.Helper()
	if _, err := f.db.Exec(`INSERT INTO notify_push_prefs(user_id, topic, enabled, on_at) VALUES(?, ?, 1, 0)`, u.ID, ServerHealth); err != nil {
		t.Fatal(err)
	}
}

// events counts the events of topic that uid has.
func (f *fixture) eventsOf(t *testing.T, uid int64, topic string) int {
	t.Helper()
	return f.count(t, `SELECT COUNT(*) FROM notify_events WHERE user_id=? AND topic=?`, uid, topic)
}

// A kid's new request is queued for the admins who have an app and nobody
// else; the same request is queued once. Mail and Telegram never wait for it.
func TestRequestAskedQueuesAdminsOnly(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	a := f.user(t, "Аня", true, false)
	b := f.user(t, "Боря", true, false) // an admin with no app
	c := f.user(t, "Вера", false, false)
	d := f.user(t, "Гена", true, false)
	k := f.user(t, "Вася", false, true)
	f.pushDevice(t, a, "a", PushAPNs, "ru")
	f.pushDevice(t, c, "c", PushAPNs, "ru")
	f.pushDevice(t, d, "d", PushFCM, "en")
	f.pushDevice(t, k, "k", PushAPNs, "ru")
	req := Request{ID: 7, UserID: k.ID, Kind: "movie", Title: "Мультик", Year: 2020}
	for range 2 {
		if err := f.svc.RequestAsked(f.ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	for u, want := range map[int64]int{a.ID: 1, d.ID: 1, b.ID: 0, c.ID: 0, k.ID: 0} {
		if n := f.eventsOf(t, u, RequestPending); n != want {
			t.Errorf("profile %d has %d request_pending events, want %d", u, n, want)
		}
	}
	m, ok := f.eventMarks(t, a.ID, "reqp:7")
	if !ok || m.mail || m.chat || !m.push {
		t.Fatalf("marks %+v (found %v): mail and Telegram are done, push waits", m, ok)
	}
	f.at(30 * time.Second)
	f.flushPush(t)
	if len(r.visible()) != 0 {
		t.Fatal("sent within the minute")
	}
	f.at(31 * time.Second)
	f.flushPush(t)
	got := map[string]PushMessage{}
	for _, m := range r.visible() {
		got[m.Kid] = open(t, m)
	}
	if len(got) != 2 {
		t.Fatalf("sent %d messages, want 2 (the admins with an app)", len(got))
	}
	var ru, en PushMessage
	for _, pm := range got {
		if pm.Title == "Детский запрос" {
			ru = pm
		} else {
			en = pm
		}
	}
	if ru.Body != "Мультик — ждёт решения" || ru.Category != "request" || ru.RequestID != 7 || ru.Link != "/requests" {
		t.Errorf("ru %+v", ru)
	}
	if en.Title != "Kid’s request" || en.Body != "Мультик — waiting for you" || en.Category != "request" || en.RequestID != 7 || en.Link != "/requests" {
		t.Errorf("en %+v", en)
	}
}

// A request answered before its message went is not told as waiting: the
// answer ends it for every admin, the unsent message with it.
func TestDecidedRequestIsNotPushed(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	a, b := f.user(t, "Аня", true, false), f.user(t, "Боря", true, false)
	f.pushDevice(t, a, "a", PushAPNs, "ru")
	f.pushDevice(t, b, "b", PushAPNs, "ru")
	k := f.user(t, "Вася", false, true)
	for _, id := range []int64{7, 8} {
		if err := f.svc.RequestAsked(f.ctx, Request{ID: id, UserID: k.ID, Kind: "movie", Title: "Мультик"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.svc.RequestDecided(f.ctx, 7); err != nil {
		t.Fatal(err)
	}
	for _, u := range []int64{a.ID, b.ID} {
		if !f.seenAt(t, u, "reqp:7") || f.seenAt(t, u, "reqp:8") {
			t.Fatalf("profile %d: marks wrong", u)
		}
	}
	f.at(2 * time.Minute)
	f.flushPush(t)
	sent := r.visible()
	if len(sent) != 2 {
		t.Fatalf("sent %d, want the other request's message to both admins", len(sent))
	}
	for _, m := range sent {
		if pm := open(t, m); pm.RequestID != 8 {
			t.Errorf("sent %+v, want only request 8", pm)
		}
	}
	if err := f.svc.RequestDecided(f.ctx, 99); err != nil {
		t.Fatal(err)
	}
}

// A kid never gets the admins' topics: not in what it may turn on, not saved
// when asked for, not queued for it (nor for an adult who is no admin) even
// with a stray row that has the topic on.
func TestKidNeverGetsServerTopics(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	k := f.user(t, "Вася", false, true)
	adult := f.user(t, "Вера", false, false)
	admin := f.user(t, "Аня", true, false)
	for i, u := range []auth.User{k, adult, admin} {
		f.pushDevice(t, u, string(rune('a'+i)), PushAPNs, "ru")
	}
	f.healthOn(t, admin)
	for _, u := range []auth.User{k, adult} {
		for _, topic := range []string{RequestPending, ServerHealth} {
			if slices.Contains(f.svc.TopicsFor(f.ctx, u), topic) {
				t.Errorf("%s may turn %s on", u.Name, topic)
			}
		}
		in := Prefs{Push: PushPrefs{Topics: []PushTopic{{Topic: RequestPending, On: true}, {Topic: ServerHealth, On: true}, {Topic: Episodes, On: false}}}}
		p, err := f.svc.SetPrefs(f.ctx, u, in)
		if err != nil {
			t.Fatal(err)
		}
		for _, pt := range p.Push.Topics {
			if pt.Topic == RequestPending || pt.Topic == ServerHealth {
				t.Errorf("%s is offered %s", u.Name, pt.Topic)
			}
		}
		if n := f.count(t, `SELECT COUNT(*) FROM notify_push_prefs WHERE user_id=? AND topic IN (?,?)`, u.ID, RequestPending, ServerHealth); n != 0 {
			t.Errorf("%s: %d admin-topic rows saved", u.Name, n)
		}
		f.healthOn(t, u) // a stray row
	}
	for _, topic := range []string{RequestPending, ServerHealth} {
		if !slices.Contains(f.svc.TopicsFor(f.ctx, admin), topic) {
			t.Errorf("an admin may not turn %s on", topic)
		}
	}
	if err := f.svc.RequestAsked(f.ctx, Request{ID: 1, UserID: k.ID, Kind: "movie", Title: "Мультик"}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ServerProblem(f.ctx, "disk_full", "95"); err != nil {
		t.Fatal(err)
	}
	for _, u := range []auth.User{k, adult} {
		for _, topic := range []string{RequestPending, ServerHealth} {
			if n := f.eventsOf(t, u.ID, topic); n != 0 {
				t.Errorf("%s has %d %s events", u.Name, n, topic)
			}
			ok, err := f.svc.Enqueue(f.ctx, Event{UserID: u.ID, Topic: topic, Key: "x:1", Data: Data{Title: "x"}})
			if err != nil || ok {
				t.Errorf("%s: Enqueue(%s) = %v, %v", u.Name, topic, ok, err)
			}
		}
	}
	f.at(11 * time.Minute)
	f.flushPush(t)
	sent := r.visible()
	if len(sent) != 2 {
		t.Fatalf("sent %d messages, want the admin's two", len(sent))
	}
	for _, m := range sent {
		if m.Token != "tok-c" {
			t.Errorf("a message went to %s, which is not the admin's app", m.Token)
		}
	}
}

// request_pending and server_health are told by push and by Telegram at
// once (telegram_instant.go), never by a letter: they are not among the
// topics of a letter. Their switches are the push ones, for Telegram too.
func TestServerTopicsNoLetters(t *testing.T) {
	t.Parallel()
	f, _ := pushFixture(t)
	for _, topic := range AllTopics {
		if topic == RequestPending || topic == ServerHealth {
			t.Errorf("%s is a topic of the letters", topic)
		}
	}
	admin := f.user(t, "Аня", true, false)
	noApp := f.user(t, "Боря", true, false)
	f.subscribe(t, admin, "anya@example.com", Prefs{Episodes: true, Available: true, QuietHours: false})
	f.subscribe(t, noApp, "borya@example.com", Prefs{Episodes: true, Available: true, QuietHours: false})
	for i, u := range []auth.User{admin, noApp} {
		if _, err := f.db.Exec(`UPDATE notify_prefs SET telegram_chat=?, telegram_on=1 WHERE user_id=?`, 555+i, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	f.pushDevice(t, admin, "a", PushAPNs, "ru")
	f.healthOn(t, admin)
	for _, topic := range []string{RequestPending, ServerHealth} {
		w, err := f.svc.wanting(f.ctx, topic)
		if err != nil {
			t.Fatal(err)
		}
		// request_pending is on by default (the admin without an app hears it in
		// Telegram), server_health only where it was turned on
		_, other := w[noApp.ID]
		if _, ok := w[admin.ID]; !ok || other != (topic == RequestPending) {
			t.Errorf("%s: wanted by %v", topic, w)
		}
		p, _ := f.svc.Prefs(f.ctx, admin.ID)
		if p.On(topic) || p.mailWants(topic) || !p.chatWants(topic) || !p.pushWants(topic) {
			t.Errorf("%s: mail %v chat %v push %v", topic, p.mailWants(topic), p.chatWants(topic), p.pushWants(topic))
		}
	}
	k := f.user(t, "Вася", false, true)
	if err := f.svc.RequestAsked(f.ctx, Request{ID: 3, UserID: k.ID, Kind: "movie", Title: "Мультик"}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ServerProblem(f.ctx, "disk_warn", "86"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"reqp:3", "health:disk_warn:2026-11-02"} {
		m, ok := f.eventMarks(t, admin.ID, key)
		if !ok || m.mail || !m.chat || !m.push {
			t.Errorf("%s: marks %+v (found %v), want push and Telegram waiting", key, m, ok)
		}
	}
	if m, ok := f.eventMarks(t, noApp.ID, "reqp:3"); !ok || m.mail || !m.chat || m.push {
		t.Errorf("reqp:3 for the admin without an app: marks %+v (found %v), want Telegram alone", m, ok)
	}
	if _, ok := f.eventMarks(t, noApp.ID, "health:disk_warn:2026-11-02"); ok {
		t.Error("server_health was queued where it is off")
	}
	f.flush(t)
	if len(f.out.all()) != 0 {
		t.Errorf("a letter went: %+v", f.out.all())
	}
}

// A problem is told once a day for each kind, to the admins who turned the
// topic on (it is off by default), in both languages.
func TestServerProblemOncePerDay(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	on := f.user(t, "Аня", true, false)
	off := f.user(t, "Боря", true, false)
	f.pushDevice(t, on, "a", PushAPNs, "ru")
	f.pushDevice(t, off, "b", PushAPNs, "ru")
	en := f.user(t, "Вера", true, false)
	f.pushDevice(t, en, "c", PushFCM, "en")
	f.healthOn(t, on)
	f.healthOn(t, en)
	for range 2 {
		if err := f.svc.ServerProblem(f.ctx, "disk_full", "95"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.svc.ServerProblem(f.ctx, "disk_warn", "86"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ServerProblem(f.ctx, "addon:dl", "Каталог"); err != nil {
		t.Fatal(err)
	}
	if n := f.eventsOf(t, on.ID, ServerHealth); n != 3 {
		t.Fatalf("%d events the same day, want one a kind (3)", n)
	}
	if n := f.eventsOf(t, off.ID, ServerHealth); n != 0 {
		t.Fatalf("an admin with the topic off has %d events", n)
	}
	// the next day it may tell again
	f.at(24 * time.Hour)
	if err := f.svc.ServerProblem(f.ctx, "disk_full", "96"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"health:disk_full:2026-11-02", "health:disk_full:2026-11-03", "health:addon:dl:2026-11-02"} {
		if _, ok := f.eventMarks(t, on.ID, key); !ok {
			t.Errorf("no event %s", key)
		}
	}
	f.at(11 * time.Minute)
	f.flushPush(t)
	var ruBodies, enBodies []string
	for _, m := range r.visible() {
		pm := open(t, m)
		if pm.Category != "" {
			t.Errorf("category %q", pm.Category)
		}
		if m.Token == "tok-c" {
			enBodies = append(enBodies, pm.Title+"|"+pm.Body)
		} else {
			ruBodies = append(ruBodies, pm.Title+"|"+pm.Body)
		}
	}
	slices.Sort(ruBodies)
	slices.Sort(enBodies)
	wantRu := []string{"Сервер|Аддон Каталог не работает", "Сервер|Диск заполнен на 86 %", "Сервер|Диск заполнен на 95 %", "Сервер|Диск заполнен на 96 %"}
	wantEn := []string{"Server|Addon Каталог isn’t working", "Server|Disk is 86% full", "Server|Disk is 95% full", "Server|Disk is 96% full"}
	slices.Sort(wantRu)
	slices.Sort(wantEn)
	// four a day at most: the last message sums up what did not fit
	if len(ruBodies) > pushPerHour || len(enBodies) > pushPerHour {
		t.Fatalf("sent %d and %d", len(ruBodies), len(enBodies))
	}
	for _, got := range [][]string{ruBodies, enBodies} {
		if len(got) == 0 {
			t.Fatal("nothing was sent")
		}
	}
	if !slices.Equal(ruBodies, wantRu) || !slices.Equal(enBodies, wantEn) {
		t.Errorf("ru %q\nen %q", ruBodies, enBodies)
	}
}

// An addon the server updated by itself is told once a version, in the
// reader's language, to the admins with «Состояние сервера» on.
func TestAddonUpdated(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	ru := f.user(t, "Аня", true, false)
	en := f.user(t, "Вера", true, false)
	f.pushDevice(t, ru, "a", PushAPNs, "ru")
	f.pushDevice(t, en, "c", PushFCM, "en")
	f.healthOn(t, ru)
	f.healthOn(t, en)
	for range 2 {
		if err := f.svc.AddonUpdated(f.ctx, "dl", "Каталог", "1.2.0"); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.eventsOf(t, ru.ID, ServerHealth); n != 1 {
		t.Fatalf("%d events, want 1", n)
	}
	f.at(11 * time.Minute)
	f.flushPush(t)
	var got []string
	for _, m := range r.visible() {
		pm := open(t, m)
		got = append(got, pm.Title+"|"+pm.Body)
	}
	slices.Sort(got)
	want := []string{"Server|Extension “Каталог” updated to version 1.2.0", "Сервер|Расширение «Каталог» обновлено до версии 1.2.0"}
	if !slices.Equal(got, want) {
		t.Fatalf("sent %q", got)
	}
}

// The disk's levels become problems of their own kinds, with the fill in
// percent.
func TestDiskProblem(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		u          disk.Usage
		kind, subj string
		ok         bool
		name       string
	}{
		{disk.Usage{Used: 86, Total: 100, Level: disk.LevelWarn}, "disk_warn", "86", true, "warn"},
		{disk.Usage{Used: 957, Total: 1000, Level: disk.LevelFull}, "disk_full", "95", true, "full rounds down"},
		{disk.Usage{Level: disk.LevelWarn}, "disk_warn", "85", true, "warn without sizes"},
		{disk.Usage{Level: disk.LevelFull}, "disk_full", "95", true, "full without sizes"},
		{disk.Usage{Used: 10, Total: 100, Level: disk.LevelOK}, "", "", false, "ok is no problem"},
		{disk.Usage{Offline: "gone", Level: disk.LevelOK}, "", "", false, "offline is not a fill level"},
	} {
		kind, subj, ok := DiskProblem(c.u)
		if kind != c.kind || subj != c.subj || ok != c.ok {
			t.Errorf("%s: %q %q %v, want %q %q %v", c.name, kind, subj, ok, c.kind, c.subj, c.ok)
		}
	}
}

// fakeAfter is a clock for AddonWatch: timers run when time is advanced.
type fakeAfter struct {
	mu     sync.Mutex
	now    time.Duration
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Duration
	f       func()
	stopped bool
	ran     bool
}

func (a *fakeAfter) after(d time.Duration, f func()) func() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	t := &fakeTimer{at: a.now + d, f: f}
	a.timers = append(a.timers, t)
	return func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		was := !t.stopped && !t.ran
		t.stopped = true
		return was
	}
}

func (a *fakeAfter) advance(d time.Duration) {
	a.mu.Lock()
	a.now += d
	var due []*fakeTimer
	for _, t := range a.timers {
		if !t.stopped && !t.ran && t.at <= a.now {
			t.ran = true
			due = append(due, t)
		}
	}
	a.mu.Unlock()
	for _, t := range due {
		t.f()
	}
}

// An addon that is down for ten minutes is told once; one that is back
// sooner is not told at all.
func TestAddonDownAfter10Min(t *testing.T) {
	t.Parallel()
	clock := &fakeAfter{}
	var mu sync.Mutex
	var fired []string
	w := &AddonWatch{After: clock.after, Fire: func(id string) {
		mu.Lock()
		fired = append(fired, id)
		mu.Unlock()
	}}
	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(fired)
	}
	// back within five minutes: nothing
	w.Crashed("dl")
	clock.advance(5 * time.Minute)
	w.Up("dl")
	clock.advance(time.Hour)
	if len(got()) != 0 {
		t.Fatalf("told %v of an addon that came back", got())
	}
	// not back: once, counted from the first crash (restarts that crash again
	// do not start the ten minutes over)
	w.Crashed("dl")
	clock.advance(6 * time.Minute)
	w.Crashed("dl")
	clock.advance(3 * time.Minute)
	if len(got()) != 0 {
		t.Fatalf("told after nine minutes: %v", got())
	}
	clock.advance(time.Minute)
	if !slices.Equal(got(), []string{"dl"}) {
		t.Fatalf("told %v after ten minutes, want [dl]", got())
	}
	clock.advance(time.Hour)
	if len(got()) != 1 {
		t.Fatalf("told again: %v", got())
	}
	// another addon has its own ten minutes; up while nothing waits is no harm
	w.Up("dl")
	w.Crashed("other")
	clock.advance(9 * time.Minute)
	w.Crashed("dl")
	clock.advance(time.Minute)
	if !slices.Equal(got(), []string{"dl", "other"}) {
		t.Fatalf("told %v, want [dl other]", got())
	}
	// a new outage of the first is told again
	clock.advance(10 * time.Minute)
	if !slices.Equal(got(), []string{"dl", "other", "dl"}) {
		t.Fatalf("told %v, want a second outage of dl", got())
	}
}

// What the watch fires becomes the admins' message, «Аддон <имя> не работает».
func TestAddonDownIsServerProblem(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	admin := f.user(t, "Аня", true, false)
	f.pushDevice(t, admin, "a", PushAPNs, "ru")
	f.healthOn(t, admin)
	clock := &fakeAfter{}
	w := &AddonWatch{After: clock.after, Fire: func(id string) {
		if err := f.svc.ServerProblem(f.ctx, "addon:"+id, "Каталог"); err != nil {
			t.Error(err)
		}
	}}
	w.Crashed("dl")
	clock.advance(AddonDownAfter)
	f.at(11 * time.Minute)
	f.flushPush(t)
	v := r.visible()
	if len(v) != 1 {
		t.Fatalf("sent %d", len(v))
	}
	if pm := open(t, v[0]); pm.Title != "Сервер" || pm.Body != "Аддон Каталог не работает" {
		t.Errorf("%+v", pm)
	}
}
