package notify

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// firstAsk is when the invitations of the tests are made, unless a test says otherwise.
var firstAsk = time.Date(2026, 11, 2, 12, 0, 0, 123_000_000, time.UTC)

// invite asks uid to session id for «Дюна» from «Мама».
func (f *fixture) invite(t *testing.T, id, uid int64) { f.inviteAt(t, id, uid, firstAsk) }

// inviteAt is invite, the invitation made at the time at.
func (f *fixture) inviteAt(t *testing.T, id, uid int64, at time.Time) {
	t.Helper()
	if err := f.svc.TogetherInvited(f.ctx, Invitation{SessionID: id, UserID: uid, From: "Мама", Title: "Дюна", InvitedAt: at}); err != nil {
		t.Fatal(err)
	}
}

// An invitation does not wait for the group to settle, goes in the quiet
// hours and past a spent hour, and uses none of the hour up; what waits
// beside it (a regular topic) keeps waiting. Each device has it in its own
// language, and two invitations are two messages.
func TestTogetherPushSkipsSettleAndCap(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	f.pushDevice(t, u, "b", PushFCM, "en")
	f.clock = time.Date(2026, 11, 2, 23, 0, 0, 0, time.UTC) // quiet hours
	for range pushPerHour {
		if _, err := f.db.Exec(`INSERT INTO push_log(user_id, sent_at) VALUES(?,?)`, u.ID, f.clock.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", Data: Data{Title: "Фильм"}})
	f.invite(t, 42, u.ID)
	f.invite(t, 43, u.ID)
	f.flushPush(t) // the very moment they were queued
	got := map[string][]PushMessage{}
	for _, m := range r.visible() {
		got[m.Kid] = append(got[m.Kid], open(t, m))
	}
	if len(got) != 2 {
		t.Fatalf("sent to %d devices, want 2: %+v", len(got), got)
	}
	for kid, ms := range got {
		if len(ms) != 2 {
			t.Fatalf("device %s got %d messages, want one for each invitation", kid, len(ms))
		}
		var ru, en bool
		for _, pm := range ms {
			ru = ru || pm.Title == "Мама зовёт смотреть «Дюна»"
			en = en || pm.Title == "Мама invites you to watch “Дюна”"
			if pm.Body != "Смотреть вместе" && pm.Body != "Watch Together" {
				t.Errorf("body %q", pm.Body)
			}
			if pm.Link != "/together/42" && pm.Link != "/together/43" {
				t.Errorf("link %q", pm.Link)
			}
		}
		if !ru && !en {
			t.Errorf("device %s: %+v", kid, ms)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM push_log`); n != pushPerHour {
		t.Errorf("the invitations used the hour up: %d entries", n)
	}
	if f.pushWaiting(t, u.ID) != 1 {
		t.Errorf("%d events wait, want only the regular one", f.pushWaiting(t, u.ID))
	}
	if b := f.count(t, `SELECT COUNT(*) FROM notify_events WHERE topic=? AND push_sent_at IS NOT NULL`, Together); b != 2 {
		t.Errorf("%d invitations are done, want 2", b)
	}
}

// An invitation goes while it is younger than the session's own (a failed
// try is tried again); one that waited out the time is let go unsent and is
// not tried again, whatever the relay says.
func TestTogetherPushExpires(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	a := f.user(t, "Аня", false, false)
	c := f.user(t, "Вера", false, false)
	f.pushDevice(t, a, "a", PushAPNs, "ru")
	f.pushDevice(t, c, "c", PushAPNs, "ru")

	r.fail["tok-a"] = errors.New("relay down")
	f.invite(t, 1, a.ID)
	f.flushPush(t)
	if r.tries["tok-a"] == 0 || len(r.visible()) != 0 || f.pushWaiting(t, a.ID) != 1 {
		t.Fatalf("first try: %d tries, %d sent, %d waiting", r.tries["tok-a"], len(r.visible()), f.pushWaiting(t, a.ID))
	}
	delete(r.fail, "tok-a")
	f.at(pushTogetherTTL - time.Minute)
	f.flushPush(t)
	if v := r.visible(); len(v) != 1 || open(t, v[0]).Link != "/together/1" {
		t.Fatalf("just inside the time: %+v", v)
	}
	r.reset()

	r.fail["tok-c"] = errors.New("relay down")
	f.invite(t, 2, c.ID)
	f.flushPush(t)
	if r.tries["tok-c"] == 0 || f.pushWaiting(t, c.ID) != 1 {
		t.Fatalf("second invitation's first try: %d tries, %d waiting", r.tries["tok-c"], f.pushWaiting(t, c.ID))
	}
	delete(r.fail, "tok-c")
	f.at(pushTogetherTTL + time.Minute)
	f.flushPush(t)
	if len(r.visible()) != 0 {
		t.Fatalf("an old invitation went: %+v", r.visible())
	}
	if f.pushWaiting(t, c.ID) != 0 {
		t.Error("it still waits")
	}
	if ok, err := f.svc.Enqueue(f.ctx, Event{UserID: c.ID, Topic: Together, Key: TogetherKey(2, c.ID, firstAsk), Data: Data{Title: "x"}}); ok || err != nil {
		t.Errorf("the same invitation queued again: %v %v", ok, err)
	}
}

// A kid hears the topic like an adult: it is among the topics it may turn
// on, on by default, told by push alone and at once, and off when the kid
// turned it off.
func TestKidGetsTogetherTopic(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	f.svc.TogetherOn = func(context.Context) bool { return true }
	kid := f.user(t, "Вася", false, true)
	adult := f.user(t, "Аня", false, false)
	admin := f.user(t, "Боря", true, false)
	f.pushDevice(t, kid, "k", PushAPNs, "ru")
	f.pushDevice(t, adult, "a", PushAPNs, "ru")
	for _, u := range []struct {
		name string
		tops []string
	}{{"kid", f.svc.TopicsFor(f.ctx, kid)}, {"adult", f.svc.TopicsFor(f.ctx, adult)}, {"admin", f.svc.TopicsFor(f.ctx, admin)}} {
		if !slices.Contains(u.tops, Together) {
			t.Errorf("%s topics %v lack %q", u.name, u.tops, Together)
		}
	}
	p, err := f.svc.Prefs(f.ctx, kid.ID)
	if err != nil {
		t.Fatal(err)
	}
	var found PushTopic
	for _, x := range f.svc.PushTopics(f.ctx, kid, p, "ru") {
		if x.Topic == Together {
			found = x
		}
	}
	if found.Title != "Смотреть вместе" || !found.On {
		t.Fatalf("the kid's push topic: %+v", found)
	}
	f.invite(t, 7, kid.ID)
	if m, ok := f.eventMarks(t, kid.ID, TogetherKey(7, kid.ID, firstAsk)); !ok || m != (marks{push: true}) {
		t.Fatalf("marks %+v (%v), want push alone", m, ok)
	}
	f.flushPush(t)
	if v := r.visible(); len(v) != 1 || open(t, v[0]).Title != "Мама зовёт смотреть «Дюна»" {
		t.Fatalf("the kid's message: %+v", v)
	}
	// a kid who turned it off is not asked
	f.setPush(t, kid, PushTopic{Topic: Together, On: false})
	f.invite(t, 8, kid.ID)
	if _, ok := f.eventMarks(t, kid.ID, TogetherKey(8, kid.ID, firstAsk)); ok {
		t.Error("queued for a kid who turned the topic off")
	}
	// an answer given before the message went keeps it from going
	f.invite(t, 9, adult.ID)
	if err := f.svc.TogetherAnswered(f.ctx, 9, adult.ID, firstAsk); err != nil {
		t.Fatal(err)
	}
	r.reset()
	f.flushPush(t)
	if len(r.visible()) != 0 {
		t.Errorf("an answered invitation went: %+v", r.visible())
	}
}

// Asking the same profile to the same session again is a new invitation, told
// again; the answer to one invitation concerns that one alone.
func TestTogetherReinvitationIsNew(t *testing.T) {
	t.Parallel()
	f, r := pushFixture(t)
	u := f.user(t, "Аня", false, false)
	f.pushDevice(t, u, "a", PushAPNs, "ru")
	later := firstAsk.Add(40 * time.Minute)
	if TogetherKey(5, u.ID, firstAsk) == TogetherKey(5, u.ID, later) {
		t.Fatal("two invitations of one profile to one session share a key")
	}
	f.inviteAt(t, 5, u.ID, firstAsk)
	f.flushPush(t)
	if v := r.visible(); len(v) != 1 {
		t.Fatalf("the first invitation: %+v", v)
	}
	// «Позже», and asked again: the first is answered, the second waits
	if err := f.svc.TogetherAnswered(f.ctx, 5, u.ID, firstAsk); err != nil {
		t.Fatal(err)
	}
	f.inviteAt(t, 5, u.ID, later)
	if m, ok := f.eventMarks(t, u.ID, TogetherKey(5, u.ID, later)); !ok || m != (marks{push: true}) {
		t.Fatalf("the second invitation: marks %+v (%v), want it waiting for push", m, ok)
	}
	// answering the first again leaves the second alone
	if err := f.svc.TogetherAnswered(f.ctx, 5, u.ID, firstAsk); err != nil {
		t.Fatal(err)
	}
	f.flushPush(t)
	if v := r.visible(); len(v) != 2 {
		t.Fatalf("the second invitation did not go: %+v", v)
	}
	// and one answered before it goes does not
	f.inviteAt(t, 5, u.ID, later.Add(40*time.Minute))
	if err := f.svc.TogetherAnswered(f.ctx, 5, u.ID, later.Add(40*time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.flushPush(t)
	if v := r.visible(); len(v) != 2 {
		t.Fatalf("an answered invitation went: %+v", v)
	}
}

// A server without Watch Together lists no such topic, to a kid, an adult or
// an admin, and none shows among the push choices of a profile.
func TestTogetherTopicOnlyWhereSetUp(t *testing.T) {
	t.Parallel()
	f, _ := pushFixture(t)
	kid := f.user(t, "Вася", false, true)
	adult := f.user(t, "Аня", false, false)
	admin := f.user(t, "Боря", true, false)
	f.pushDevice(t, adult, "a", PushAPNs, "ru")
	for _, u := range []struct {
		name string
		tops []string
	}{{"kid", f.svc.TopicsFor(f.ctx, kid)}, {"adult", f.svc.TopicsFor(f.ctx, adult)}, {"admin", f.svc.TopicsFor(f.ctx, admin)}} {
		if slices.Contains(u.tops, Together) {
			t.Errorf("%s topics %v hold %q on a server without it", u.name, u.tops, Together)
		}
	}
	p, err := f.svc.Prefs(f.ctx, adult.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range f.svc.PushTopics(f.ctx, adult, p, "ru") {
		if x.Topic == Together {
			t.Errorf("push choices hold %+v on a server without it", x)
		}
	}
	// set up later (the address was added and the server restarted): it appears
	f.svc.TogetherOn = func(context.Context) bool { return true }
	if !slices.Contains(f.svc.TopicsFor(f.ctx, adult), Together) {
		t.Error("not offered where it is set up")
	}
}
