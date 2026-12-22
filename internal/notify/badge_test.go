package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/library"
)

// queuePush queues e for the profile (who has a push device): the push
// channel waits for it.
func (f *fixture) queuePush(t *testing.T, e Event) {
	t.Helper()
	if e.Data.Title == "" {
		e.Data.Title = e.Key
	}
	ok, err := f.svc.Enqueue(f.ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("%s was not queued", e.Key)
	}
}

func (f *fixture) badge(t *testing.T, uid int64) int {
	t.Helper()
	n, err := f.svc.Badge(f.ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *fixture) movie(t *testing.T, title string) int64 {
	t.Helper()
	id, err := f.repo.UpsertMovie(f.ctx, library.MovieInput{Title: title, Year: 2021, Rating: "12+", File: library.FileInput{Path: "/m/" + title + ".mkv"}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// newEpisodes adds n episodes of the series and queues a new-episode event
// for each, as the collector does: the series is the item and the group.
// It returns the series and its last episode.
func (f *fixture) newEpisodes(t *testing.T, uid int64, series string, n int) (seriesID, last int64) {
	t.Helper()
	for i := 1; i <= n; i++ {
		last = f.episode(t, series, "16+", 1, i)
		seriesID = f.seriesOf(t, last)
		f.queuePush(t, Event{UserID: uid, Topic: Episodes, Key: fmt.Sprintf("ep:%s:%d", series, i), ItemID: seriesID, GroupID: seriesID,
			Data: Data{Title: series}})
	}
	return seriesID, last
}

func (f *fixture) seenAt(t *testing.T, uid int64, key string) bool {
	t.Helper()
	return f.count(t, `SELECT seen_at IS NOT NULL FROM notify_events WHERE user_id=? AND key=?`, uid, key) == 1
}

// The group of an event: its series when it has one, else its item, else
// its key (a download has none of them).
func TestGroupOf(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256([]byte("dl:abc"))
	for _, c := range []struct {
		item, group int64
		key, want   string
	}{
		{7, 3, "k", "g3"},
		{7, 0, "k", "i7"},
		{0, 0, "dl:abc", "k" + hex.EncodeToString(sum[:])[:16]},
		{0, 3, "k", "g3"},
		// a tracked title is a group of its own, by a negative id
		{0, -5, "k", "g-5"},
		{7, -5, "k", "g-5"},
	} {
		if got := groupOf(c.item, c.group, c.key); got != c.want {
			t.Errorf("groupOf(%d, %d, %q) = %q, want %q", c.item, c.group, c.key, got, c.want)
		}
	}
}

// Five new episodes of one series and a film are two things on the badge.
func TestBadgeCountsTitlesNotEpisodes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	if n := f.badge(t, u.ID); n != 0 {
		t.Fatalf("badge %d with nothing queued", n)
	}
	f.newEpisodes(t, u.ID, "Тед Лассо", 5)
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d after five episodes of one series, want 1", n)
	}
	m := f.movie(t, "Дюна")
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:dune", ItemID: m, Data: Data{Title: "Дюна"}})
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d, want 2 (the series and the film)", n)
	}
	other := f.user(t, "Боря", false, false)
	f.device(t, other, "dev2")
	if n := f.badge(t, other.ID); n != 0 {
		t.Fatalf("another profile's badge %d", n)
	}
}

// Playing an episode (any report of the player) takes its series off the
// badge, playing the film takes the film; an item with nothing waiting
// changes nothing.
func TestBadgeSeenByPlaying(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	f.prog.OnTouched = func(ctx context.Context, uid, item int64) {
		if err := f.svc.SeenItem(ctx, uid, item); err != nil {
			t.Error(err)
		}
	}
	_, ep1 := f.newEpisodes(t, u.ID, "Тед Лассо", 3)
	_, ep2 := f.newEpisodes(t, u.ID, "Стыд", 1)
	m := f.movie(t, "Дюна")
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:dune", ItemID: m, Data: Data{Title: "Дюна"}})
	if n := f.badge(t, u.ID); n != 3 {
		t.Fatalf("badge %d, want 3", n)
	}
	if err := f.prog.PlayedAt(f.ctx, u.ID, ep1, 5_000, 600_000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d after playing an episode of one series, want 2", n)
	}
	for i := 1; i <= 3; i++ {
		if !f.seenAt(t, u.ID, fmt.Sprintf("ep:Тед Лассо:%d", i)) {
			t.Errorf("episode event %d of the played series is not seen", i)
		}
	}
	if f.seenAt(t, u.ID, "ep:Стыд:1") {
		t.Error("the other series' event is seen")
	}
	if err := f.prog.Save(f.ctx, u.ID, m, 5_000, 6_000_000); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d after playing the film, want 1", n)
	}
	if err := f.prog.Save(f.ctx, u.ID, ep2, 5_000, 600_000); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 0 {
		t.Fatalf("badge %d, want 0", n)
	}
	// another profile playing it changes nothing for this one
	other := f.user(t, "Боря", false, false)
	f.device(t, other, "dev2")
	f.queuePush(t, Event{UserID: other.ID, Topic: Available, Key: "av:dune", ItemID: m, Data: Data{Title: "Дюна"}})
	if err := f.prog.Save(f.ctx, u.ID, m, 6_000, 6_000_000); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, other.ID); n != 1 {
		t.Fatalf("another profile's badge %d, want 1", n)
	}
}

// Events about a series that carry it as their item and no group (a kid's
// request that reached the library, a title back on disk) leave the badge
// with an episode played, as those with a group do, and the memory of the
// profile does not keep hitting afterwards.
func TestBadgeSeenByPlayingSeriesKeyedEvents(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	f.prog.OnTouched = func(ctx context.Context, uid, item int64) {
		if err := f.svc.SeenItem(ctx, uid, item); err != nil {
			t.Error(err)
		}
	}
	ep := f.episode(t, "Тед Лассо", "16+", 1, 1)
	series := f.seriesOf(t, ep)
	other := f.episode(t, "Стыд", "16+", 1, 1)
	f.queuePush(t, Event{UserID: u.ID, Topic: Requests, Key: "req:1:lib", ItemID: series})
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "back:" + fmt.Sprint(series), ItemID: series})
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "back:other", ItemID: f.seriesOf(t, other)})
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d, want 2 (the series, whatever its events say, and the other)", n)
	}
	if err := f.prog.PlayedAt(f.ctx, u.ID, ep, 5_000, 600_000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d after playing an episode, want 1", n)
	}
	for _, key := range []string{"req:1:lib", "back:" + fmt.Sprint(series)} {
		if !f.seenAt(t, u.ID, key) {
			t.Errorf("%s is not seen", key)
		}
	}
	if f.seenAt(t, u.ID, "back:other") {
		t.Error("the other series' event is seen")
	}
	// nothing of that series is left in memory: more reports cost no SQL
	if err := f.prog.PlayedAt(f.ctx, u.ID, ep, 15_000, 600_000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	f.db.Close()
	for i := 0; i < 20; i++ {
		if err := f.svc.SeenItem(f.ctx, u.ID, ep); err != nil {
			t.Fatalf("report %d ran a statement: %v", i, err)
		}
	}
}

// A tracked title's events carry a negative group id and no item: five new
// episodes of it are one thing, opened by its group.
func TestBadgeTrackedTitleIsOneGroup(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	for i := 1; i <= 5; i++ {
		f.queuePush(t, Event{UserID: u.ID, Topic: Episodes, Key: fmt.Sprintf("tr:9:%d", i), GroupID: -9})
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: Episodes, Key: "tr:8:1", GroupID: -8})
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d, want 2 (two tracked titles)", n)
	}
	if err := f.svc.SeenGroup(f.ctx, u.ID, groupOf(0, -9, "")); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d after one title was opened, want 1", n)
	}
}

// The requests waiting are on an admin's badge only while the admin hears
// request_pending by push: the topic on and an app (PushOn says both).
func TestBadgeAdminPendingNeedsTopicAndDevice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	topicOff := f.user(t, "Аня", true, false)
	noApp := f.user(t, "Вера", true, false)
	f.device(t, topicOff, "dev1")
	asked := 0
	f.svc.PendingRequests = func(context.Context) (int, error) { asked++; return 3, nil }
	if n := f.badge(t, topicOff.ID); n != 3 {
		t.Fatalf("badge %d with the topic on (the default), want 3", n)
	}
	if _, err := f.db.Exec(`INSERT INTO notify_push_prefs(user_id, topic, enabled, on_at) VALUES(?, 'request_pending', 0, 0)`, topicOff.ID); err != nil {
		t.Fatal(err)
	}
	f.svc.RequestsChanged(f.ctx)
	asked = 0
	if n := f.badge(t, topicOff.ID); n != 0 || asked != 0 {
		t.Fatalf("badge %d (asked %d) with request_pending off for push, want 0", n, asked)
	}
	if n := f.badge(t, noApp.ID); n != 0 || asked != 0 {
		t.Fatalf("badge %d (asked %d) of an admin with no app, want 0", n, asked)
	}
}

// A thing with no library item (a finished download) is opened by its
// group, which the app sends back from the notification.
func TestBadgeSeenGroup(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.personalTopic()
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	f.queuePush(t, Event{UserID: u.ID, Topic: filesMine, Key: "dl:abc"})
	f.queuePush(t, Event{UserID: u.ID, Topic: filesMine, Key: "dl:def"})
	series, _ := f.newEpisodes(t, u.ID, "Тед Лассо", 2)
	if n := f.badge(t, u.ID); n != 3 {
		t.Fatalf("badge %d, want 3", n)
	}
	if err := f.svc.SeenGroup(f.ctx, u.ID, groupOf(0, 0, "dl:abc")); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d after one download is opened, want 2", n)
	}
	if !f.seenAt(t, u.ID, "dl:abc") || f.seenAt(t, u.ID, "dl:def") {
		t.Fatal("the group opened is not the one marked")
	}
	if err := f.svc.SeenGroup(f.ctx, u.ID, groupOf(series, series, "")); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d after the series is opened by its group, want 1", n)
	}
	// a group nobody has, and one that is not a group
	for _, g := range []string{"g999999", "i999999", "kffffffffffffffff", "", "x1", "g", "gabc"} {
		if err := f.svc.SeenGroup(f.ctx, u.ID, g); err != nil {
			t.Fatalf("group %q: %v", g, err)
		}
	}
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d after groups that are nobody's, want 1", n)
	}
	// another profile's group is its own
	other := f.user(t, "Боря", false, false)
	f.device(t, other, "dev2")
	f.queuePush(t, Event{UserID: other.ID, Topic: filesMine, Key: "dl:abc"})
	if err := f.svc.SeenGroup(f.ctx, u.ID, groupOf(0, 0, "dl:abc")); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, other.ID); n != 1 {
		t.Fatalf("another profile's badge %d, want 1", n)
	}
}

// SeenKeyAll marks the event of that key seen for every profile it went to.
func TestSeenKeyAll(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a, b := f.user(t, "Аня", true, false), f.user(t, "Боря", true, false)
	for i, u := range []auth.User{a, b} {
		f.device(t, u, fmt.Sprint("dev", i))
		f.queuePush(t, Event{UserID: u.ID, Topic: RequestPending, Key: "req:7"})
		f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", ItemID: 1})
	}
	if err := f.svc.SeenKeyAll(f.ctx, "req:7"); err != nil {
		t.Fatal(err)
	}
	for _, u := range []int64{a.ID, b.ID} {
		if !f.seenAt(t, u, "req:7") || f.seenAt(t, u, "av:1") {
			t.Fatalf("profile %d: marks wrong", u)
		}
		if n := f.badge(t, u); n != 1 {
			t.Fatalf("profile %d: badge %d, want 1", u, n)
		}
	}
	if err := f.svc.SeenKeyAll(f.ctx, "nothing"); err != nil {
		t.Fatal(err)
	}
}

// An admin's badge also counts the requests waiting for an answer; asked for
// at most once a minute, and again when a request changed.
func TestBadgeAdminPendingRequests(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.user(t, "Аня", true, false)
	person := f.user(t, "Боря", false, false)
	f.device(t, admin, "dev1")
	f.device(t, person, "dev2")
	pending, asked := 3, 0
	f.svc.PendingRequests = func(context.Context) (int, error) { asked++; return pending, nil }
	f.queuePush(t, Event{UserID: admin.ID, Topic: Available, Key: "av:1", ItemID: 1})
	f.queuePush(t, Event{UserID: person.ID, Topic: Available, Key: "av:1", ItemID: 1})
	if n := f.badge(t, admin.ID); n != 4 {
		t.Fatalf("admin's badge %d, want 4 (one event, three requests)", n)
	}
	if n := f.badge(t, person.ID); n != 1 {
		t.Fatalf("another profile's badge %d, want 1: requests are not its", n)
	}
	pending = 5
	f.clock = f.clock.Add(30 * time.Second)
	if n := f.badge(t, admin.ID); n != 4 || asked != 1 {
		t.Fatalf("badge %d, asked %d: the count is kept for a minute", n, asked)
	}
	f.clock = f.clock.Add(31 * time.Second)
	if n := f.badge(t, admin.ID); n != 6 || asked != 2 {
		t.Fatalf("badge %d, asked %d after a minute, want 6 and 2", n, asked)
	}
	pending = 1
	f.svc.RequestsChanged(f.ctx)
	if n := f.badge(t, admin.ID); n != 2 || asked != 3 {
		t.Fatalf("badge %d, asked %d after a request changed, want 2 and 3", n, asked)
	}
	// a failing count is the badge's error, not a wrong number
	f.svc.PendingRequests = func(context.Context) (int, error) { return 0, context.DeadlineExceeded }
	f.svc.RequestsChanged(f.ctx)
	if _, err := f.svc.Badge(f.ctx, admin.ID); err == nil {
		t.Fatal("no error from a failing count")
	}
	// a server without requests has none to count
	f.svc.PendingRequests = nil
	f.svc.RequestsChanged(f.ctx)
	if n := f.badge(t, admin.ID); n != 1 {
		t.Fatalf("badge %d with no request counter, want 1", n)
	}
}

// The badge counts the topics that are on for push now; request_pending and
// server_health events are never on it; what is older than a month is no
// news.
func TestBadgeIgnoresTopicsOff(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", true, false)
	f.device(t, u, "dev1")
	// server_health is off by default; turn it on (the topic is set
	// directly: the settings screen offers it in a later change)
	if _, err := f.db.Exec(`INSERT INTO notify_push_prefs(user_id, topic, enabled, on_at) VALUES(?, 'server_health', 1, 0)`, u.ID); err != nil {
		t.Fatal(err)
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: ServerHealth, Key: "health:1"})
	f.queuePush(t, Event{UserID: u.ID, Topic: RequestPending, Key: "req:1"})
	if n := f.badge(t, u.ID); n != 0 {
		t.Fatalf("badge %d: server_health and request_pending are not on it", n)
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", ItemID: 11})
	f.queuePush(t, Event{UserID: u.ID, Topic: Episodes, Key: "ep:1", ItemID: 12, GroupID: 12})
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d, want 2", n)
	}
	// a topic turned off for push after its event was queued
	if _, err := f.db.Exec(`INSERT INTO notify_push_prefs(user_id, topic, enabled, on_at) VALUES(?, ?, 0, 0)`, u.ID, Available); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d with Available off for push, want 1", n)
	}
	if _, err := f.db.Exec(`DELETE FROM notify_push_prefs WHERE topic=?`, Available); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d with it on again, want 2", n)
	}
	// a month old
	if _, err := f.db.Exec(`UPDATE notify_events SET created_at=? WHERE key='ep:1'`, f.clock.Add(-31*24*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d with one event over a month old, want 1", n)
	}
	// an event the letters told but push did not wait for (no device then)
	if _, err := f.db.Exec(`UPDATE notify_events SET push_on=0 WHERE key='av:1'`); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 0 {
		t.Fatalf("badge %d with an event push never waited for, want 0", n)
	}
	// a profile without an app has no badge
	nobody := f.user(t, "Боря", false, false)
	if n := f.badge(t, nobody.ID); n != 0 {
		t.Fatalf("badge %d for a profile with no app", n)
	}
}

// What nothing waits for costs no SQL at all (a player reports every ten
// seconds): the profile's unseen things are kept in memory, and an item
// that is not among them is let go.
func TestSeenItemNoWriteWhenNothingUnseen(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	idle := f.user(t, "Боря", false, false)
	f.device(t, u, "dev1")
	f.newEpisodes(t, u.ID, "Тед Лассо", 2)
	played := f.episode(t, "Стыд", "16+", 1, 1) // nothing is waiting for it
	m := f.movie(t, "Дюна")
	// the first calls look things up (the unseen ones, the series)
	for _, it := range []int64{played, m} {
		if err := f.svc.SeenItem(f.ctx, u.ID, it); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.svc.SeenItem(f.ctx, idle.ID, played); err != nil {
		t.Fatal(err)
	}
	// a closed database fails any statement: none may be run now
	f.db.Close()
	for i := 0; i < 100; i++ {
		for _, uid := range []int64{u.ID, idle.ID} {
			for _, it := range []int64{played, m} {
				if err := f.svc.SeenItem(f.ctx, uid, it); err != nil {
					t.Fatalf("call %d ran a statement: %v", i, err)
				}
			}
		}
	}
}

// The unseen things are read from the database when first needed, so a
// restart forgets nothing.
func TestSeenItemAcrossRestart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	_, ep := f.newEpisodes(t, u.ID, "Тед Лассо", 2)
	// a new process: nothing in memory
	fresh := &Service{DB: f.db, Users: f.users, Now: f.svc.Now, Location: f.svc.Location}
	if err := fresh.SeenItem(f.ctx, u.ID, ep); err != nil {
		t.Fatal(err)
	}
	if n, err := fresh.Badge(f.ctx, u.ID); err != nil || n != 0 {
		t.Fatalf("badge %d (%v) after the series was played in a new process", n, err)
	}
}

// An event queued after the profile's unseen things were read is among them,
// and one seen another way leaves them.
func TestSeenItemFindsEventsQueuedLater(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	ep := f.episode(t, "Стыд", "16+", 1, 1)
	series := f.seriesOf(t, ep)
	// the set is read now, and is empty
	if err := f.svc.SeenItem(f.ctx, u.ID, ep); err != nil {
		t.Fatal(err)
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: Episodes, Key: "ep:1", ItemID: series, GroupID: series})
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d, want 1", n)
	}
	if err := f.svc.SeenItem(f.ctx, u.ID, ep); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 0 {
		t.Fatalf("badge %d: the event queued after the set was read was not marked", n)
	}
	// seen by its group, then a new one of the same item, then playing
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:m", ItemID: 777})
	if err := f.svc.SeenItem(f.ctx, u.ID, 777); err != nil {
		t.Fatal(err)
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:n", ItemID: 777})
	if err := f.svc.SeenGroup(f.ctx, u.ID, groupOf(777, 0, "")); err != nil {
		t.Fatal(err)
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:o", ItemID: 777})
	if err := f.svc.SeenItem(f.ctx, u.ID, 777); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 0 {
		t.Fatalf("badge %d, want 0", n)
	}
}

// badgeDirty marks the profiles whose badge may differ from what their
// devices were told; takeDirtyBadges hands them over once.
func TestBadgeDirtyMarks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.personalTopic()
	a := f.user(t, "Аня", true, false)
	b := f.user(t, "Боря", false, false)
	idleAdmin := f.user(t, "Вера", true, false)
	f.device(t, a, "dev1")
	f.device(t, b, "dev2")
	taken := func() []int64 {
		t.Helper()
		got := f.svc.takeDirtyBadges()
		slices.Sort(got)
		return got
	}
	if got := taken(); len(got) != 0 {
		t.Fatalf("dirty %v at the start", got)
	}
	f.queuePush(t, Event{UserID: b.ID, Topic: Available, Key: "av:1", ItemID: 5})
	if got := taken(); !slices.Equal(got, []int64{b.ID}) {
		t.Fatalf("dirty %v after an event was queued for b, want [%d]", got, b.ID)
	}
	if got := taken(); len(got) != 0 {
		t.Fatalf("dirty %v: taken twice", got)
	}
	// an item nothing waits for does not touch the badge
	if err := f.svc.SeenItem(f.ctx, b.ID, 6); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SeenItem(f.ctx, a.ID, 5); err != nil {
		t.Fatal(err)
	}
	if got := taken(); len(got) != 0 {
		t.Fatalf("dirty %v after items nothing waited for", got)
	}
	if err := f.svc.SeenItem(f.ctx, b.ID, 5); err != nil {
		t.Fatal(err)
	}
	if got := taken(); !slices.Equal(got, []int64{b.ID}) {
		t.Fatalf("dirty %v after b opened its event", got)
	}
	f.queuePush(t, Event{UserID: b.ID, Topic: filesMine, Key: "dl:1"})
	taken()
	if err := f.svc.SeenGroup(f.ctx, b.ID, groupOf(0, 0, "dl:1")); err != nil {
		t.Fatal(err)
	}
	if got := taken(); !slices.Equal(got, []int64{b.ID}) {
		t.Fatalf("dirty %v after a group was opened", got)
	}
	if err := f.svc.SeenGroup(f.ctx, b.ID, groupOf(0, 0, "dl:1")); err != nil {
		t.Fatal(err)
	}
	if got := taken(); len(got) != 0 {
		t.Fatalf("dirty %v: a group already seen is no change", got)
	}
	for _, u := range []int64{a.ID, b.ID} {
		f.queuePush(t, Event{UserID: u, Topic: filesMine, Key: "req:9"})
	}
	taken()
	if err := f.svc.SeenKeyAll(f.ctx, "req:9"); err != nil {
		t.Fatal(err)
	}
	if got := taken(); !slices.Equal(got, []int64{a.ID, b.ID}) {
		t.Fatalf("dirty %v after a key was seen by all", got)
	}
	// the requests changed: the admins with an app hear it in their badge
	f.svc.RequestsChanged(f.ctx)
	if got := taken(); !slices.Equal(got, []int64{a.ID}) {
		t.Fatalf("dirty %v after a request changed, want only the admin with an app [%d] (not %d)", got, a.ID, idleAdmin.ID)
	}
}

// A device on a separate history plays under its managed account; the
// events belong to the person, so playing there leaves the person's badge,
// and another person's managed account touches nothing of this one.
func TestSeenPlayedByManagedAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	other := f.user(t, "Боря", false, false)
	f.device(t, other, "dev2")
	child, err := f.users.CreateManaged(f.ctx, u.ID, "Вася")
	if err != nil {
		t.Fatal(err)
	}
	strangerChild, err := f.users.CreateManaged(f.ctx, other.ID, "Петя")
	if err != nil {
		t.Fatal(err)
	}
	f.prog.OnTouched = func(ctx context.Context, uid, item int64) {
		if err := f.svc.SeenPlayed(ctx, uid, item); err != nil {
			t.Error(err)
		}
	}
	_, ep := f.newEpisodes(t, u.ID, "Тед Лассо", 2)
	m := f.movie(t, "Дюна")
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:dune", ItemID: m, Data: Data{Title: "Дюна"}})
	f.queuePush(t, Event{UserID: other.ID, Topic: Available, Key: "av:dune", ItemID: m, Data: Data{Title: "Дюна"}})
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d, want 2", n)
	}
	// somebody else's managed account plays the series: nothing of u's
	if err := f.prog.PlayedAt(f.ctx, strangerChild.ID, ep, 5_000, 600_000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d after another person's managed account played, want 2", n)
	}
	// u's own managed account plays an episode: the series leaves u's badge
	if err := f.prog.PlayedAt(f.ctx, child.ID, ep, 5_000, 600_000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d after the managed account played an episode, want 1", n)
	}
	if err := f.prog.Save(f.ctx, child.ID, m, 5_000, 6_000_000); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 0 {
		t.Fatalf("badge %d after the managed account played the film, want 0", n)
	}
	// the person's own report still works, and the other person keeps theirs
	if n := f.badge(t, other.ID); n != 1 {
		t.Fatalf("another person's badge %d, want 1", n)
	}
	if err := f.prog.Save(f.ctx, other.ID, m, 5_000, 6_000_000); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, other.ID); n != 0 {
		t.Fatalf("the person's own play left the badge at %d, want 0", n)
	}
}

// The badge counts the topics the spec names (episodes, available,
// requests) and an addon's personal topic; another addon's topic may be on
// for push and still not be on the badge.
func TestBadgeCountsOnlyTheNamedTopics(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.personalTopic()
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	const other = "addon:tracker:updates"
	if _, err := f.db.Exec(`INSERT INTO notify_push_prefs(user_id, topic, enabled, on_at) VALUES(?, ?, 1, 0)`, u.ID, other); err != nil {
		t.Fatal(err)
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: other, Key: "up:1"})
	f.queuePush(t, Event{UserID: u.ID, Topic: other, Key: "up:2"})
	if n := f.badge(t, u.ID); n != 0 {
		t.Fatalf("badge %d: another addon's topic is not on it", n)
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: filesMine, Key: "dl:abc"})
	f.queuePush(t, Event{UserID: u.ID, Topic: Requests, Key: "req:5:approved"})
	f.queuePush(t, Event{UserID: u.ID, Topic: Episodes, Key: "ep:1", ItemID: 12, GroupID: 12})
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", ItemID: 11})
	if n := f.badge(t, u.ID); n != 4 {
		t.Fatalf("badge %d, want 4 (a download, a request, a series, a film)", n)
	}
}

// SeenTopic marks seen every event of the topic the profile has (the page
// that shows them was opened), nobody else's and no other topic's.
func TestSeenTopic(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.personalTopic()
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	other := f.user(t, "Боря", false, false)
	f.device(t, other, "dev2")
	for _, v := range []auth.User{u, other} {
		f.queuePush(t, Event{UserID: v.ID, Topic: filesMine, Key: "dl:abc"})
		f.queuePush(t, Event{UserID: v.ID, Topic: filesMine, Key: "dl:def"})
		f.queuePush(t, Event{UserID: v.ID, Topic: Requests, Key: "req:5:approved"})
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: Available, Key: "av:1", ItemID: 11})
	f.svc.takeDirtyBadges()
	if n := f.badge(t, u.ID); n != 4 {
		t.Fatalf("badge %d, want 4", n)
	}
	if err := f.svc.SeenTopic(f.ctx, u.ID, filesMine); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 2 {
		t.Fatalf("badge %d after the downloads page, want 2", n)
	}
	if !f.seenAt(t, u.ID, "dl:abc") || !f.seenAt(t, u.ID, "dl:def") || f.seenAt(t, u.ID, "req:5:approved") || f.seenAt(t, u.ID, "av:1") {
		t.Fatal("marks of the topic's events wrong")
	}
	if got := f.svc.takeDirtyBadges(); !slices.Equal(got, []int64{u.ID}) {
		t.Fatalf("badges to tell %v, want just the caller's", got)
	}
	if n := f.badge(t, other.ID); n != 3 {
		t.Fatalf("another profile's badge %d, want 3", n)
	}
	// nothing to mark, an unknown topic: no error, nothing changes
	for _, topic := range []string{filesMine, "nothing", ""} {
		if err := f.svc.SeenTopic(f.ctx, u.ID, topic); err != nil {
			t.Fatalf("topic %q: %v", topic, err)
		}
	}
	if got := f.svc.takeDirtyBadges(); len(got) != 0 {
		t.Fatalf("badges to tell %v after marks that changed nothing", got)
	}
	if err := f.svc.SeenTopic(f.ctx, u.ID, Requests); err != nil {
		t.Fatal(err)
	}
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d after the requests page, want 1", n)
	}
}

// A topic counts on the badge as a personal one only while its addon
// declares it so.
func TestBadgePersonalTopicNeedsTheDeclaration(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	if ok, err := f.svc.Enqueue(f.ctx, Event{UserID: u.ID, Topic: filesMine, Key: "k:1", Data: Data{Title: "k:1"}}); err != nil || ok {
		t.Fatalf("an event of a topic no addon declares: queued %v, %v; want it not wanted", ok, err)
	}
	f.personalTopic()
	if _, err := f.db.Exec(`INSERT INTO notify_push_prefs(user_id, topic, enabled, on_at) VALUES(?, 'addon:tracker:updates', 1, 0)`, u.ID); err != nil {
		t.Fatal(err)
	}
	f.queuePush(t, Event{UserID: u.ID, Topic: filesMine, Key: "k:2"})
	f.queuePush(t, Event{UserID: u.ID, Topic: "addon:tracker:updates", Key: "up:1"})
	if n := f.badge(t, u.ID); n != 1 {
		t.Fatalf("badge %d, want 1 (the personal topic, not the ordinary one)", n)
	}
	f.svc.SetAddonTopics(nil)
	if n := f.badge(t, u.ID); n != 0 {
		t.Fatalf("badge %d after the addon went, want 0", n)
	}
}
