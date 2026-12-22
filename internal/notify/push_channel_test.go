package notify

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
)

// device registers a push device for u (a new app session dev) and returns
// the session's hash.
func (f *fixture) device(t *testing.T, u auth.User, dev string) string {
	t.Helper()
	sess := f.session(t, u, dev)
	if _, err := f.svc.RegisterPush(f.ctx, sess, u.ID, PushDevice{Platform: PushAPNs, Token: "tok-" + dev, Key: pushKey(1), Lang: "ru"}); err != nil {
		t.Fatal(err)
	}
	return sess
}

// marks is how an event stands in each channel: waiting (true) or done.
type marks struct{ mail, chat, push bool }

// eventMarks reads the event of uid with key; ok is false when there is none.
func (f *fixture) eventMarks(t *testing.T, uid int64, key string) (m marks, ok bool) {
	t.Helper()
	var mail, chat, push int
	err := f.db.QueryRow(`SELECT sent_at IS NULL, tg_sent_at IS NULL, push_on=1 AND push_sent_at IS NULL FROM notify_events WHERE user_id=? AND key=?`,
		uid, key).Scan(&mail, &chat, &push)
	if err != nil {
		return marks{}, false
	}
	return marks{mail != 0, chat != 0, push != 0}, true
}

func (f *fixture) enqueue(t *testing.T, uid int64, topic, key string) bool {
	t.Helper()
	ok, err := f.svc.Enqueue(f.ctx, Event{UserID: uid, Topic: topic, Key: key, Data: Data{Title: key}})
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func (f *fixture) setPush(t *testing.T, u auth.User, topics ...PushTopic) Prefs {
	t.Helper()
	p, err := f.svc.Prefs(f.ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	p.Push.Topics = topics
	got, err := f.svc.SetPrefs(f.ctx, u, p)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A profile with only an app (no address, no chat) hears by push: the event
// waits for push alone, mail and Telegram are done from the start.
func TestPushOnlyProfileQueues(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	if f.enqueue(t, u.ID, Available, "before") {
		t.Fatal("queued with no channel at all")
	}
	f.device(t, u, "dev1")
	if !f.enqueue(t, u.ID, Available, "a1") {
		t.Fatal("not queued for a push-only profile")
	}
	m, ok := f.eventMarks(t, u.ID, "a1")
	if !ok || m != (marks{push: true}) {
		t.Fatalf("marks %+v (%v), want only push waiting", m, ok)
	}
	if n := f.count(t, `SELECT push_on FROM notify_events WHERE key='a1'`); n != 1 {
		t.Fatalf("push_on %d", n)
	}
	// no digest goes (no address), and the event stays for push
	f.clock = f.clock.Add(2 * time.Hour)
	f.flush(t)
	if len(f.out.all()) != 0 {
		t.Fatal("a letter to a push-only profile")
	}
	if _, ok := f.eventMarks(t, u.ID, "a1"); !ok {
		t.Fatal("the flush lost the push event")
	}
}

// Without a device everything is as before: push is done from the start.
func TestMailOnlyUnchanged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.subscribe(t, u, "anya@example.com", Prefs{Available: true})
	if !f.enqueue(t, u.ID, Available, "a1") {
		t.Fatal("not queued")
	}
	if f.enqueue(t, u.ID, Episodes, "e1") {
		t.Fatal("queued a topic that is off")
	}
	m, _ := f.eventMarks(t, u.ID, "a1")
	if m != (marks{mail: true}) {
		t.Fatalf("marks %+v, want only mail waiting", m)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM notify_events WHERE push_on=0 AND push_sent_at IS NOT NULL`); n != 1 {
		t.Fatalf("push not done at insert: %d", n)
	}
	f.clock = f.clock.Add(2 * time.Hour)
	f.flush(t)
	if len(f.out.all()) != 1 {
		t.Fatalf("%d letters", len(f.out.all()))
	}
	if f.count(t, `SELECT COUNT(*) FROM notify_events WHERE sent_at IS NULL OR tg_sent_at IS NULL OR (push_on=1 AND push_sent_at IS NULL)`) != 0 {
		t.Fatal("something still waits after the letter")
	}
}

// Mail and push have their own topics: each channel waits only for its own.
func TestChannelTopicsIndependent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.subscribe(t, u, "anya@example.com", Prefs{Episodes: true})
	f.device(t, u, "dev1")
	f.setPush(t, u, PushTopic{Topic: Episodes, On: false})
	f.enqueue(t, u.ID, Episodes, "e1")
	f.enqueue(t, u.ID, Available, "a1")
	if m, _ := f.eventMarks(t, u.ID, "e1"); m != (marks{mail: true}) {
		t.Errorf("episodes: %+v, want mail only", m)
	}
	if m, _ := f.eventMarks(t, u.ID, "a1"); m != (marks{push: true}) {
		t.Errorf("available: %+v, want push only", m)
	}
}

// An addon topic is off for push by default; turned on, its events wait
// for push.
func TestAddonTopicPushOn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addonTopics()
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	f.queue(t, AddonEvent{Addon: "dl", Topic: "news", Key: "n1", Subject: subj("x")}, 0)
	f.setPush(t, u, PushTopic{Topic: dlNews, On: true})
	f.queue(t, AddonEvent{Addon: "dl", Topic: "news", Key: "n2", Subject: subj("x")}, 1)
	f.queue(t, AddonEvent{Addon: "dl", Topic: "news", Key: "n3", UserIDs: []int64{u.ID}, Subject: subj("x")}, 1)
	if m, _ := f.eventMarks(t, u.ID, dlNews+":n2"); m != (marks{push: true}) {
		t.Fatalf("marks %+v", m)
	}
}

func TestSetPrefsPushTopics(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addonTopics()
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	start := f.clock
	f.clock = f.clock.Add(time.Hour)
	p := f.setPush(t, u, PushTopic{Topic: Episodes, On: false}, PushTopic{Topic: dlNews, On: true},
		PushTopic{Topic: Requests, On: true}, PushTopic{Topic: dlDownloads, On: true}) // the last two are not an adult's
	if p.PushOn(Episodes) || !p.PushOn(Available) || !p.PushOn(dlNews) || p.PushOn(dlDownloads) {
		t.Fatalf("push topics after save: episodes %v available %v news %v downloads %v",
			p.PushOn(Episodes), p.PushOn(Available), p.PushOn(dlNews), p.PushOn(dlDownloads))
	}
	if n := f.count(t, `SELECT COUNT(*) FROM notify_push_prefs WHERE user_id=?`, u.ID); n != 2 {
		t.Fatalf("%d rows, want episodes and news only", n)
	}
	if n := f.count(t, `SELECT on_at FROM notify_push_prefs WHERE user_id=? AND topic=?`, u.ID, dlNews); int64(n) != f.clock.Unix() {
		t.Fatalf("on_at %d, want %d", n, f.clock.Unix())
	}
	// the answer lists the profile's topics, in order, titled
	want := map[string]bool{Episodes: false, Available: true, dlNews: true, helloGreet: false}
	if len(p.Push.Topics) != len(want) {
		t.Fatalf("topics %+v", p.Push.Topics)
	}
	for _, pt := range p.Push.Topics {
		if on, ok := want[pt.Topic]; !ok || on != pt.On || pt.Title == "" {
			t.Errorf("topic %+v", pt)
		}
	}
	if len(p.Push.Devices) != 1 || p.Push.Devices[0].Name != "iPhone" || p.Push.Devices[0].Kid == "" {
		t.Errorf("devices %+v", p.Push.Devices)
	}
	// a save without push topics (an older client) changes none
	p.Push.Topics = nil
	if _, err := f.svc.SetPrefs(f.ctx, u, p); err != nil {
		t.Fatal(err)
	}
	if q, _ := f.svc.Prefs(f.ctx, u.ID); q.PushOn(Episodes) || !q.PushOn(dlNews) {
		t.Fatal("a save without push topics changed them")
	}
	// on again: what happened before is no news
	f.clock = f.clock.Add(time.Hour)
	f.setPush(t, u, PushTopic{Topic: Episodes, On: true})
	since, err := f.svc.OnSince(f.ctx, u.ID, Episodes)
	if err != nil || !since.Equal(f.clock) {
		t.Fatalf("on since %v %v, want %v", since, err, f.clock)
	}
	// a default topic: since the first device
	if since, _ := f.svc.OnSince(f.ctx, u.ID, Available); !since.Equal(start) {
		t.Fatalf("available on since %v, want the device's %v", since, start)
	}
}

func TestPushDefaults(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.personalTopic()
	u := f.user(t, "Аня", true, false)
	all := []string{Episodes, Available, Requests, RequestPending, filesMine, ServerHealth, dlNews}
	p, _ := f.svc.Prefs(f.ctx, u.ID)
	for _, topic := range all {
		if p.PushOn(topic) {
			t.Errorf("%s on without a device", topic)
		}
	}
	f.device(t, u, "dev1")
	p, _ = f.svc.Prefs(f.ctx, u.ID)
	want := map[string]bool{Episodes: true, Available: true, Requests: true, RequestPending: true, filesMine: true,
		ServerHealth: false, dlNews: false}
	for topic, on := range want {
		if p.PushOn(topic) != on {
			t.Errorf("%s: %v, want %v", topic, p.PushOn(topic), on)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM notify_push_prefs`); n != 0 {
		t.Fatalf("registering wrote %d push rows", n)
	}
}

// An addon's personal topic is on for push without a row while the addon
// declares it; a topic of another addon, or one the addon no longer
// declares, is off; the profile's own choice wins.
func TestPushPersonalTopicDefault(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	p, _ := f.svc.Prefs(f.ctx, u.ID)
	if p.PushOn(filesMine) {
		t.Fatal("the topic is on while no addon declares it")
	}
	f.personalTopic()
	p, _ = f.svc.Prefs(f.ctx, u.ID)
	if !p.PushOn(filesMine) || p.PushOn("addon:tracker:updates") || p.PushOn(dlNews) {
		t.Fatalf("on: personal %v, ordinary %v, undeclared %v; want true, false, false",
			p.PushOn(filesMine), p.PushOn("addon:tracker:updates"), p.PushOn(dlNews))
	}
	if since, _ := f.svc.OnSince(f.ctx, u.ID, filesMine); since.IsZero() {
		t.Fatal("a personal topic is on since the first device, not never")
	}
	// the profile turns it off, in the settings
	if _, err := f.svc.SetPush(f.ctx, u, []PushTopic{{Topic: filesMine, On: false}}); err != nil {
		t.Fatal(err)
	}
	p, _ = f.svc.Prefs(f.ctx, u.ID)
	if p.PushOn(filesMine) {
		t.Fatal("a personal topic the profile turned off is on")
	}
	got := map[string]bool{}
	for _, tp := range f.svc.PushTopics(f.ctx, u, p, "en") {
		got[tp.Topic] = tp.On
	}
	if on, ok := got[filesMine]; !ok || on {
		t.Fatalf("settings list: personal %v (listed %v), want off and listed", on, ok)
	}
	if on, ok := got["addon:tracker:updates"]; !ok || on {
		t.Fatalf("settings list: ordinary %v (listed %v), want off and listed", on, ok)
	}
	// a kid never hears from addons, whatever the default
	kid := f.user(t, "Кирилл", false, true)
	if topics := f.svc.TopicsFor(f.ctx, kid); slices.Contains(topics, filesMine) {
		t.Fatalf("a kid may turn on %v", topics)
	}
}

// Turning a topic off in one channel, or losing the last device, leaves
// what the other channel waits for.
func TestDropOffKeepsOtherChannel(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.subscribe(t, u, "anya@example.com", Prefs{Episodes: true, Available: true})
	sess := f.device(t, u, "dev1")
	f.enqueue(t, u.ID, Available, "a1")
	f.enqueue(t, u.ID, Episodes, "e1")
	// mail turns available off: push still waits
	f.subscribe(t, u, "anya@example.com", Prefs{Episodes: true})
	if m, ok := f.eventMarks(t, u.ID, "a1"); !ok || m != (marks{push: true}) {
		t.Fatalf("a1 after mail off: %+v %v", m, ok)
	}
	// push turns episodes off: mail still waits
	f.setPush(t, u, PushTopic{Topic: Episodes, On: false})
	if m, ok := f.eventMarks(t, u.ID, "e1"); !ok || m != (marks{mail: true}) {
		t.Fatalf("e1 after push off: %+v %v", m, ok)
	}
	// push turns available off too: nothing waits for a1, it is forgotten
	f.setPush(t, u, PushTopic{Topic: Available, On: false})
	if _, ok := f.eventMarks(t, u.ID, "a1"); ok {
		t.Fatal("a1 kept with no channel waiting")
	}
	// the last device goes: what waited for push is done, mail's stays
	f.setPush(t, u, PushTopic{Topic: Episodes, On: true})
	f.enqueue(t, u.ID, Episodes, "e2")
	if m, _ := f.eventMarks(t, u.ID, "e2"); m != (marks{mail: true, push: true}) {
		t.Fatalf("e2 %+v", m)
	}
	if err := f.svc.UnregisterPush(f.ctx, sess); err != nil {
		t.Fatal(err)
	}
	if m, ok := f.eventMarks(t, u.ID, "e2"); !ok || m != (marks{mail: true}) {
		t.Fatalf("e2 after the last device: %+v %v", m, ok)
	}
}

// A push-only profile that loses its last device (the relay said the token
// is dead) has nothing left waiting.
func TestLastDeviceGoneDropsPushOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	f.enqueue(t, u.ID, Available, "a1")
	if err := f.svc.DropPushToken(f.ctx, PushAPNs, "tok-dev1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.eventMarks(t, u.ID, "a1"); ok {
		t.Fatal("the event waits for a device that is gone")
	}
}

// prune keeps what push still waits for, and keeps a sent event for
// keepSent after its last channel sent it.
func TestPruneRespectsPush(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "anya", false, false)
	day := 24 * time.Hour
	at := func(ago time.Duration) int64 { return f.clock.Add(-ago).Unix() }
	ev := func(key string, created, sent, pushOn, pushSent any) {
		t.Helper()
		if _, err := f.db.Exec(`INSERT INTO notify_events (user_id, topic, key, created_at, sent_at, tg_sent_at, push_on, push_sent_at) VALUES (?,?,?,?,?,?,?,?)`,
			u.ID, "available", key, created, sent, sent, pushOn, pushSent); err != nil {
			t.Fatal(err)
		}
	}
	ev("push-waits", at(20*day), at(91*day), 1, nil)
	ev("push-sent-lately", at(20*day), at(91*day), 1, at(day))
	ev("old-no-push", at(100*day), at(91*day), 0, nil)
	ev("push-waits-too-long", at(31*day), at(31*day), 1, nil)
	if err := f.svc.prune(f.ctx, f.clock); err != nil {
		t.Fatal(err)
	}
	for key, kept := range map[string]bool{"push-waits": true, "push-sent-lately": true, "old-no-push": false, "push-waits-too-long": false} {
		if _, ok := f.eventMarks(t, u.ID, key); ok != kept {
			t.Errorf("%s kept %v, want %v", key, ok, kept)
		}
	}
}

// Removing an addon drops its events that wait only for push.
func TestDropAddonPushOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.addonTopics()
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	f.setPush(t, u, PushTopic{Topic: dlNews, On: true})
	f.queue(t, AddonEvent{Addon: "dl", Topic: "news", Key: "n1", Subject: subj("x")}, 1)
	if err := f.svc.DropAddon(f.ctx, "dl"); err != nil {
		t.Fatal(err)
	}
	if n := f.events(t, dlNews); n != 0 {
		t.Fatalf("%d events of a removed addon", n)
	}
}

// A profile with a device and no notify_prefs row wants its push topics; a
// service profile never does.
func TestWantingPushOnlyProfile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	svc := f.user(t, "Сервис", false, false)
	f.device(t, svc, "dev2")
	if _, err := f.db.Exec(`UPDATE users SET service=1 WHERE id=?`, svc.ID); err != nil {
		t.Fatal(err)
	}
	if f.svc.Wants(f.ctx, Episodes) {
		t.Fatal("wanted with no profile's device")
	}
	f.device(t, u, "dev1")
	w, err := f.svc.wanting(f.ctx, Episodes)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := w[u.ID]; !ok || len(w) != 1 {
		t.Fatalf("wanting %v, want only %d", w, u.ID)
	}
	if w, _ := f.svc.wanting(f.ctx, ServerHealth); len(w) != 0 {
		t.Fatalf("server_health is off by default: %v", w)
	}
	f.setPush(t, u, PushTopic{Topic: Episodes, On: false})
	if f.svc.Wants(f.ctx, Episodes) {
		t.Fatal("wanted with the push topic off")
	}
}

// A kid's first device is no news of the old requests' titles.
func TestKidFirstPushNoBacklog(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	kid := f.user(t, "Маша", false, true)
	f.svc.RequestsOpen = func(context.Context) bool { return true }
	f.subscribe(t, kid, "masha@example.com", Prefs{})
	old := f.arrived(t, "Блуи", f.clock.Add(-29*24*time.Hour))
	month := f.clock.Add(-30 * 24 * time.Hour).UTC().Format("2006-01-02T15:04:05Z")
	f.db.Exec(`INSERT INTO kid_requests(user_id, kind, title_key, tmdb_id, title, status, created_at) VALUES(?, 'movie', 'tmdb:1', 1, 'Блуи', 'approved', ?)`, kid.ID, month)
	f.db.Exec(`INSERT INTO kid_requests(user_id, kind, title_key, tmdb_id, title, status, created_at) VALUES(?, 'movie', 'tmdb:2', 2, 'Свинка Пеппа', 'approved', ?)`, kid.ID, month)
	var fresh int64
	f.svc.Collectors = []func(context.Context) error{f.svc.RequestsInLibrary(func(_ context.Context, _ string, tmdb int, _, _ string) (int64, bool) {
		if tmdb == 1 {
			return old, true
		}
		return fresh, fresh != 0
	})}
	f.device(t, kid, "dev1")
	f.collect(t)
	if n := f.count(t, `SELECT COUNT(*) FROM notify_events WHERE user_id=?`, kid.ID); n != 0 {
		t.Fatalf("stale «Уже в медиатеке» on the first device: %d", n)
	}
	fresh = f.arrived(t, "Свинка Пеппа", f.clock.Add(time.Minute))
	f.collect(t)
	if n := f.count(t, `SELECT COUNT(*) FROM notify_events WHERE user_id=? AND push_on=1 AND push_sent_at IS NULL AND sent_at IS NOT NULL`, kid.ID); n != 1 {
		t.Fatalf("the new title: %d push events", n)
	}
}

// A topic turned off in one channel after another channel, which still has
// it on, already sent the event keeps the row (its key): the collector does
// not queue the same thing again, so nothing is sent twice.
func TestDropOffKeepsWhatAnotherChannelSent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	kid := f.user(t, "Маша", false, true)
	f.svc.RequestsOpen = func(context.Context) bool { return true }
	f.subscribe(t, kid, "masha@example.com", Prefs{Requests: true})
	f.device(t, kid, "dev1")
	f.db.Exec(`INSERT INTO kid_requests(user_id, kind, title_key, tmdb_id, title, status) VALUES(?, 'movie', 'tmdb:1', 1, 'Блуи', 'approved')`, kid.ID)
	var item int64
	f.svc.Collectors = []func(context.Context) error{f.svc.RequestsInLibrary(func(context.Context, string, int, string, string) (int64, bool) {
		return item, item != 0
	})}
	item = f.arrived(t, "Блуи", f.clock.Add(time.Minute))
	f.collect(t)
	key := "req:1:lib"
	if m, ok := f.eventMarks(t, kid.ID, key); !ok || m != (marks{mail: true, push: true}) {
		t.Fatalf("queued %+v %v", m, ok)
	}
	// mail sends it; push turns the topic off before its push went
	f.db.Exec(`UPDATE notify_events SET sent_at=? WHERE key=?`, f.clock.Unix(), key)
	f.setPush(t, kid, PushTopic{Topic: Requests, On: false})
	if m, ok := f.eventMarks(t, kid.ID, key); !ok || m != (marks{}) {
		t.Fatalf("after push off: %+v kept %v, want kept as sent", m, ok)
	}
	f.collect(t)
	if n := f.count(t, `SELECT COUNT(*) FROM notify_events WHERE user_id=?`, kid.ID); n != 1 {
		t.Fatalf("%d events, the request was queued again", n)
	}

	// the mirror: push sent it, mail turns the topic off
	f.setPush(t, kid, PushTopic{Topic: Requests, On: true})
	f.db.Exec(`INSERT INTO kid_requests(user_id, kind, title_key, tmdb_id, title, status) VALUES(?, 'movie', 'tmdb:2', 2, 'Свинка Пеппа', 'approved')`, kid.ID)
	f.clock = f.clock.Add(time.Hour)
	item = f.arrived(t, "Свинка Пеппа", f.clock.Add(time.Minute))
	f.collect(t)
	key2 := "req:2:lib"
	if m, ok := f.eventMarks(t, kid.ID, key2); !ok || m != (marks{mail: true, push: true}) {
		t.Fatalf("second queued %+v %v", m, ok)
	}
	f.db.Exec(`UPDATE notify_events SET push_sent_at=? WHERE key=?`, f.clock.Unix(), key2)
	f.subscribe(t, kid, "masha@example.com", Prefs{})
	if m, ok := f.eventMarks(t, kid.ID, key2); !ok || m != (marks{}) {
		t.Fatalf("after mail off: %+v kept %v, want kept as sent", m, ok)
	}
	f.collect(t)
	if n := f.count(t, `SELECT COUNT(*) FROM notify_events WHERE user_id=?`, kid.ID); n != 2 {
		t.Fatalf("%d events, the second request was queued again", n)
	}
}
