package notify

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
)

// pushKey is a valid 32-byte device key; n tells keys apart.
func pushKey(n byte) []byte { return bytes.Repeat([]byte{n}, 32) }

// session signs u in on an app (device id dev) and returns the hash the
// sessions table keeps for it.
func (f *fixture) session(t *testing.T, u auth.User, dev string) string {
	t.Helper()
	tok, err := auth.NewSessions(f.db).CreateDevice(f.ctx, u.ID, auth.DeviceInfo{ID: dev, Name: "iPhone"})
	if err != nil {
		t.Fatal(err)
	}
	return auth.TokenHash(tok)
}

func (f *fixture) pushDevices(t *testing.T, uid int64) []PushDevice {
	t.Helper()
	got, err := f.svc.PushDevices(f.ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestRegisterPushReplacesSameSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	sess := f.session(t, u, "dev1")

	first, err := f.svc.RegisterPush(f.ctx, sess, u.ID, PushDevice{Platform: "apns", Token: "tok-1", Key: pushKey(1), Lang: "ru"})
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(first) {
		t.Fatalf("kid %q is not 16 random bytes in hex", first)
	}
	second, err := f.svc.RegisterPush(f.ctx, sess, u.ID, PushDevice{Platform: "apns", Token: "tok-2", Key: pushKey(2), Lang: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatalf("the second registration kept the kid %q", first)
	}
	got := f.pushDevices(t, u.ID)
	if len(got) != 1 {
		t.Fatalf("%d devices after a second registration of one session, want 1: %+v", len(got), got)
	}
	d := got[0]
	if d.Kid != second || d.Token != "tok-2" || d.Lang != "en" || d.Platform != "apns" || d.SessionToken != sess || d.UserID != u.ID {
		t.Errorf("device %+v is not the second registration (kid %s)", d, second)
	}
	if !bytes.Equal(d.Key, pushKey(2)) {
		t.Errorf("key %x is not the second one", d.Key)
	}
	if !d.CreatedAt.Equal(f.clock) {
		t.Errorf("created at %v, want the service clock %v", d.CreatedAt, f.clock)
	}
}

// A session that registers again (a refreshed token or key) keeps the moment
// it first registered, which its poll feed starts from; another session's
// device has its own.
func TestRegisterPushKeepsCreatedAtOfTheSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	sess := f.session(t, u, "dev1")
	first := f.clock
	if _, err := f.svc.RegisterPush(f.ctx, sess, u.ID, PushDevice{Platform: "fcm", Token: "tok-1", Key: pushKey(1)}); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(3 * time.Hour)
	if _, err := f.svc.RegisterPush(f.ctx, sess, u.ID, PushDevice{Platform: "fcm", Token: "tok-1", Key: pushKey(2)}); err != nil {
		t.Fatal(err)
	}
	other := f.session(t, u, "dev2")
	if _, err := f.svc.RegisterPush(f.ctx, other, u.ID, PushDevice{Platform: PushPoll, Key: pushKey(3)}); err != nil {
		t.Fatal(err)
	}
	got := f.pushDevices(t, u.ID)
	if len(got) != 2 || !got[0].CreatedAt.Equal(first) || !got[1].CreatedAt.Equal(f.clock) {
		t.Fatalf("devices created at %v and %v, want %v (kept) and %v (new)", got[0].CreatedAt, got[1].CreatedAt, first, f.clock)
	}
	if !bytes.Equal(got[0].Key, pushKey(2)) {
		t.Errorf("the first device's key %x is not the second registration's", got[0].Key)
	}
}

func TestPushDeviceGoneWithSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	sess := f.session(t, u, "dev1")
	if _, err := f.svc.RegisterPush(f.ctx, sess, u.ID, PushDevice{Platform: "fcm", Token: "tok", Key: pushKey(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`DELETE FROM sessions WHERE token=?`, sess); err != nil {
		t.Fatal(err)
	}
	if got := f.pushDevices(t, u.ID); len(got) != 0 {
		t.Fatalf("the device outlived its session: %+v", got)
	}
}

// Signing in again on the same app replaces its session (CreateDevice), and
// the registration of the old one goes with it: the new session registers
// afresh.
func TestPushDeviceGoneWhenSessionReplaced(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	old := f.session(t, u, "dev1")
	if _, err := f.svc.RegisterPush(f.ctx, old, u.ID, PushDevice{Platform: "apns", Token: "tok", Key: pushKey(1)}); err != nil {
		t.Fatal(err)
	}
	fresh := f.session(t, u, "dev1")
	if fresh == old {
		t.Fatal("signing in again kept the session")
	}
	if got := f.pushDevices(t, u.ID); len(got) != 0 {
		t.Fatalf("the old registration outlived the replaced session: %+v", got)
	}
}

func TestPushTokenMovesBetweenProfiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.user(t, "Аня", false, false)
	b := f.user(t, "Боря", false, false)
	sa, sb := f.session(t, a, "dev1"), f.session(t, b, "dev1")

	if _, err := f.svc.RegisterPush(f.ctx, sa, a.ID, PushDevice{Platform: "apns", Token: "T", Key: pushKey(1)}); err != nil {
		t.Fatal(err)
	}
	// the same token under another platform is another device
	if _, err := f.svc.RegisterPush(f.ctx, f.session(t, a, "dev2"), a.ID, PushDevice{Platform: "apns-sandbox", Token: "T", Key: pushKey(3)}); err != nil {
		t.Fatal(err)
	}
	kb, err := f.svc.RegisterPush(f.ctx, sb, b.ID, PushDevice{Platform: "apns", Token: "T", Key: pushKey(2)})
	if err != nil {
		t.Fatal(err)
	}
	got := f.pushDevices(t, a.ID)
	if len(got) != 1 || got[0].Platform != "apns-sandbox" {
		t.Fatalf("A has %+v, want only the sandbox device: the install's token moved to B", got)
	}
	if got := f.pushDevices(t, b.ID); len(got) != 1 || got[0].Kid != kb {
		t.Fatalf("B has %+v, want the device with kid %s", got, kb)
	}
}

// Poll devices have no token; two of them never take each other's place.
func TestPushPollDevicesDoNotShareEmptyToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.user(t, "Аня", false, false)
	b := f.user(t, "Боря", false, false)
	if _, err := f.svc.RegisterPush(f.ctx, f.session(t, a, "dev1"), a.ID, PushDevice{Platform: "poll", Key: pushKey(1)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RegisterPush(f.ctx, f.session(t, b, "dev1"), b.ID, PushDevice{Platform: "poll", Key: pushKey(2)}); err != nil {
		t.Fatal(err)
	}
	if len(f.pushDevices(t, a.ID)) != 1 || len(f.pushDevices(t, b.ID)) != 1 {
		t.Fatal("a poll device was dropped by another poll device's registration")
	}
}

func TestRegisterPushRejects(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	sess := f.session(t, u, "dev1")
	good, err := f.svc.RegisterPush(f.ctx, sess, u.ID, PushDevice{Platform: "apns", Token: "kept", Key: pushKey(1)})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		d    PushDevice
		want error
	}{
		{"web", PushDevice{Platform: "web", Token: "t", Key: pushKey(1)}, ErrBadPlatform},
		{"empty platform", PushDevice{Token: "t", Key: pushKey(1)}, ErrBadPlatform},
		{"key of 31 bytes", PushDevice{Platform: "apns", Token: "t", Key: pushKey(1)[:31]}, ErrBadKey},
		{"key of 33 bytes", PushDevice{Platform: "fcm", Token: "t", Key: append(pushKey(1), 1)}, ErrBadKey},
		{"no key", PushDevice{Platform: "apns", Token: "t"}, ErrBadKey},
		{"empty token for apns", PushDevice{Platform: "apns", Key: pushKey(1)}, ErrBadPushToken},
		{"empty token for apns-sandbox", PushDevice{Platform: "apns-sandbox", Key: pushKey(1)}, ErrBadPushToken},
		{"empty token for fcm", PushDevice{Platform: "fcm", Key: pushKey(1)}, ErrBadPushToken},
		{"token over 4096", PushDevice{Platform: "fcm", Token: strings.Repeat("x", 4097), Key: pushKey(1)}, ErrBadPushToken},
	}
	for _, c := range cases {
		if _, err := f.svc.RegisterPush(f.ctx, sess, u.ID, c.d); !errors.Is(err, c.want) {
			t.Errorf("%s: error %v, want %v", c.name, err, c.want)
		}
	}
	// a refused registration leaves the session's earlier one as it was
	if got := f.pushDevices(t, u.ID); len(got) != 1 || got[0].Kid != good || got[0].Token != "kept" {
		t.Fatalf("after refusals: %+v, want the first registration", got)
	}

	for _, d := range []PushDevice{
		{Platform: "poll", Key: pushKey(1)},
		{Platform: "fcm", Token: strings.Repeat("x", 4096), Key: pushKey(1)},
	} {
		if _, err := f.svc.RegisterPush(f.ctx, sess, u.ID, d); err != nil {
			t.Errorf("%s with a %d-byte token: %v", d.Platform, len(d.Token), err)
		}
	}
}

// A registration is of a session of that profile: another profile's session
// or none at all is refused and stores nothing, and it takes nothing away: A's
// device at the token a refused registration names is still there (the
// deletes of the registration are rolled back).
func TestRegisterPushNeedsTheProfilesSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	a := f.user(t, "Аня", false, false)
	b := f.user(t, "Боря", false, false)
	sa := f.session(t, a, "dev1")
	d := PushDevice{Platform: "apns", Token: "T", Key: pushKey(1)}
	kept, err := f.svc.RegisterPush(f.ctx, sa, a.ID, d)
	if err != nil {
		t.Fatal(err)
	}
	// B asks for A's token T with A's session
	if _, err := f.svc.RegisterPush(f.ctx, sa, b.ID, d); !errors.Is(err, auth.ErrNotFound) {
		t.Errorf("another profile's session: %v, want auth.ErrNotFound", err)
	}
	if _, err := f.svc.RegisterPush(f.ctx, "no-such-session", b.ID, d); !errors.Is(err, auth.ErrNotFound) {
		t.Errorf("no session: %v, want auth.ErrNotFound", err)
	}
	if got := f.pushDevices(t, a.ID); len(got) != 1 || got[0].Kid != kept || got[0].Token != "T" || got[0].SessionToken != sa {
		t.Fatalf("A has %+v after refused registrations of its token, want the device with kid %s", got, kept)
	}
	if got := f.pushDevices(t, b.ID); len(got) != 0 {
		t.Fatalf("a refused registration stored a device for B: %+v", got)
	}
}

func TestUnregisterPush(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	s1, s2 := f.session(t, u, "dev1"), f.session(t, u, "dev2")
	for i, s := range []string{s1, s2} {
		if _, err := f.svc.RegisterPush(f.ctx, s, u.ID, PushDevice{Platform: "fcm", Token: "t" + strconv.Itoa(i), Key: pushKey(byte(i))}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.svc.UnregisterPush(f.ctx, s1); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.UnregisterPush(f.ctx, s1); err != nil {
		t.Fatalf("unregistering twice: %v", err)
	}
	got := f.pushDevices(t, u.ID)
	if len(got) != 1 || got[0].SessionToken != s2 {
		t.Fatalf("after unregistering the first session: %+v, want the second one's device", got)
	}
}

func TestDropPushToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	for i, d := range []PushDevice{
		{Platform: "apns", Token: "T", Key: pushKey(1)},
		{Platform: "fcm", Token: "T", Key: pushKey(2)},
		{Platform: "poll", Key: pushKey(3)},
	} {
		if _, err := f.svc.RegisterPush(f.ctx, f.session(t, u, "dev"+strconv.Itoa(i)), u.ID, d); err != nil {
			t.Fatal(err)
		}
	}
	// an empty token names no device: poll devices stay
	if err := f.svc.DropPushToken(f.ctx, "poll", ""); err != nil {
		t.Fatal(err)
	}
	if got := f.pushDevices(t, u.ID); len(got) != 3 {
		t.Fatalf("dropping an empty token removed devices: %+v", got)
	}
	if err := f.svc.DropPushToken(f.ctx, "apns", "T"); err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, d := range f.pushDevices(t, u.ID) {
		left = append(left, d.Platform)
	}
	sort.Strings(left)
	if strings.Join(left, ",") != "fcm,poll" {
		t.Fatalf("left %v, want fcm and poll", left)
	}
}

// What the push channel waits for is what came after the migration: the
// events a profile had before it count as sent (0102 did the same for
// Telegram), whether or not their letter went.
func TestMigrationBackfillsPushSent(t *testing.T) {
	t.Parallel()
	const pushMigration = "0123_push.sql"
	dir := filepath.Join("..", "db", "migrations")
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	type mig struct {
		ver  int
		file string
	}
	var all []mig
	pushVer := 0
	for _, e := range files {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		ver, err := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if err != nil {
			t.Fatal(err)
		}
		if e.Name() == pushMigration {
			pushVer = ver
		}
		all = append(all, mig{ver, filepath.Join(dir, e.Name())})
	}
	if pushVer == 0 {
		t.Fatalf("no migration named %s", pushMigration)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ver < all[j].ver })

	// a database as it was just before the push migration
	old, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	apply := func(m mig) {
		t.Helper()
		body, err := os.ReadFile(m.file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(string(body)); err != nil {
			t.Fatalf("%s: %v", m.file, err)
		}
	}
	for _, m := range all {
		if m.ver < pushVer {
			apply(m)
		}
	}
	for _, q := range []string{
		`INSERT INTO users(id, name, avatar) VALUES (1, 'Аня', 'a')`,
		// one letter went, one waits (an address not confirmed yet)
		`INSERT INTO notify_events(user_id, topic, key, created_at, sent_at) VALUES (1, 'episodes', 'sent', 1000, 2000)`,
		`INSERT INTO notify_events(user_id, topic, key, created_at, sent_at) VALUES (1, 'episodes', 'waits', 1500, NULL)`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range all {
		if m.ver >= pushVer {
			apply(m)
		}
	}

	rows, err := old.Query(`SELECT key, push_sent_at, push_tries, push_next_at, push_first_try_at, seen_at, push_on FROM notify_events ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[string]int64{"sent": 2000, "waits": 1500}
	n := 0
	for rows.Next() {
		var key string
		var sent, first, seen sql.NullInt64
		var tries, next, on int
		if err := rows.Scan(&key, &sent, &tries, &next, &first, &seen, &on); err != nil {
			t.Fatal(err)
		}
		n++
		if !sent.Valid || sent.Int64 != want[key] {
			t.Errorf("%s: push_sent_at %v, want %d (sent_at, else created_at)", key, sent, want[key])
		}
		if tries != 0 || next != 0 || first.Valid || seen.Valid || on != 0 {
			t.Errorf("%s: tries %d, next %d, first %v, seen %v, on %d: not the defaults", key, tries, next, first, seen, on)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("%d events, want 2", n)
	}

	// an event queued after the migration waits for its push
	if _, err := old.Exec(`INSERT INTO notify_events(user_id, topic, key, created_at) VALUES (1, 'episodes', 'new', 3000)`); err != nil {
		t.Fatal(err)
	}
	var sent sql.NullInt64
	if err := old.QueryRow(`SELECT push_sent_at FROM notify_events WHERE key='new'`).Scan(&sent); err != nil {
		t.Fatal(err)
	}
	if sent.Valid {
		t.Errorf("a new event is already pushed (%d)", sent.Int64)
	}
}
