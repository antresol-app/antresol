package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

// session of the device d signed in as userID, looked up by its token.
func signInDevice(t *testing.T, ss *Sessions, userID int64, d DeviceInfo) Session {
	t.Helper()
	ctx := context.Background()
	tok, err := ss.CreateDevice(ctx, userID, d)
	if err != nil {
		t.Fatal(err)
	}
	_, sess, err := ss.LookupSession(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func TestIsTVNeedsPlatform(t *testing.T) {
	s, ss, _ := newStoresDB(t)
	u, err := s.CreateFirstAdmin(context.Background(), "Papa", "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, platform, model string
		want                bool
	}{
		{"dev-tvos-01", "tvos", "AppleTV14,1", true},
		{"dev-andtv-1", "androidtv", "Chromecast", true},
		// an old app: the model says "Apple TV", but it never said it is one
		{"dev-old-001", "", "AppleTV14,1", false},
		{"dev-phone-1", "ios", "iPhone17,1", false},
		{"dev-pad-001", "ipados", "iPad14,1", false},
		{"dev-droid-1", "android", "Pixel", false},
		{"dev-web-001", "web", "", false},
	} {
		sess := signInDevice(t, ss, u.ID, DeviceInfo{ID: c.id, Name: "d", Model: c.model, Platform: c.platform})
		if got := IsTV(sess); got != c.want {
			t.Errorf("platform %q model %q: IsTV = %v, want %v", c.platform, c.model, got, c.want)
		}
	}
}

func TestCreateDeviceKeepsPlatform(t *testing.T) {
	ctx := context.Background()
	s, ss, d := newStoresDB(t)
	u, _ := s.CreateFirstAdmin(ctx, "Papa", "secret-pass")
	dev := DeviceInfo{ID: "tv-000001", Name: "Гостиная", Model: "AppleTV14,1", Version: "2.0", Platform: "tvos"}
	tok, err := ss.CreateDevice(ctx, u.ID, dev)
	if err != nil {
		t.Fatal(err)
	}
	_, sess, err := ss.LookupSession(ctx, tok)
	if err != nil || sess.Device != dev {
		t.Fatalf("lookup %+v %v", sess, err)
	}
	// the lists carry it too
	if list, err := ss.Devices(ctx, u.ID); err != nil || len(list) != 1 || list[0].Device.Platform != "tvos" {
		t.Fatalf("devices %+v %v", list, err)
	}
	if list, err := ss.AllDevices(ctx); err != nil || len(list) != 1 || list[0].Device.Platform != "tvos" {
		t.Fatalf("all devices %+v %v", list, err)
	}
	// signing in again replaces the session and its platform
	dev.Platform = "androidtv"
	tok, err = ss.CreateDevice(ctx, u.ID, dev)
	if err != nil {
		t.Fatal(err)
	}
	if _, sess, err := ss.LookupSession(ctx, tok); err != nil || sess.Device.Platform != "androidtv" {
		t.Fatalf("second sign-in %+v %v", sess, err)
	}
	// an unknown platform (a newer app) signs in, kept as "other": not a TV
	dev.Platform = "macos"
	tok, err = ss.CreateDevice(ctx, u.ID, dev)
	if err != nil {
		t.Fatalf("unknown platform: %v", err)
	}
	if _, sess, err := ss.LookupSession(ctx, tok); err != nil || sess.Device.Platform != PlatformOther || IsTV(sess) {
		t.Fatalf("unknown platform session %+v %v", sess, err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sessions WHERE device_id=?`, dev.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows after the third sign-in: %d %v", n, err)
	}
	// a device that names none keeps "" (an older app)
	if _, err := ss.CreateDevice(ctx, u.ID, DeviceInfo{ID: "old-000001", Name: "x"}); err != nil {
		t.Fatal(err)
	}
}

func TestSetPlatform(t *testing.T) {
	ctx := context.Background()
	s, ss, _ := newStoresDB(t)
	u, _ := s.CreateFirstAdmin(ctx, "Papa", "secret-pass")
	other, _ := s.CreateUser(ctx, NewUser{Name: "Boris"})
	sess := signInDevice(t, ss, u.ID, DeviceInfo{ID: "tv-000001", Name: "TV", Model: "AppleTV14,1"})
	if IsTV(sess) {
		t.Fatal("a device that has not said so is a TV")
	}
	if err := ss.SetPlatform(ctx, u.ID, sess.ID, "tvos"); err != nil {
		t.Fatal(err)
	}
	if list, _ := ss.Devices(ctx, u.ID); len(list) != 1 || list[0].Device.Platform != "tvos" {
		t.Fatalf("after set: %+v", list)
	}
	if err := ss.SetPlatform(ctx, u.ID, sess.ID, ""); err != nil { // "" is a platform too
		t.Fatalf("clear: %v", err)
	}
	if err := ss.SetPlatform(ctx, u.ID, sess.ID, "visionos"); err != nil {
		t.Fatalf("unknown: %v", err)
	}
	if list, _ := ss.Devices(ctx, u.ID); len(list) != 1 || list[0].Device.Platform != PlatformOther {
		t.Fatalf("after an unknown one: %+v", list)
	}
	// somebody else's session, a browser's session: not found
	if err := ss.SetPlatform(ctx, other.ID, sess.ID, "tvos"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other profile: %v", err)
	}
	web, _ := ss.CreateBrowser(ctx, u.ID, "Safari", "macOS")
	_, ws, _ := ss.LookupSession(ctx, web)
	if err := ss.SetPlatform(ctx, u.ID, ws.ID, "tvos"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("browser: %v", err)
	}
}

func TestTVsLastSeen30Days(t *testing.T) {
	ctx := context.Background()
	s, ss, d := newStoresDB(t)
	papa, _ := s.CreateFirstAdmin(ctx, "Papa", "secret-pass")
	anna, _ := s.CreateUser(ctx, NewUser{Name: "Anna"})
	age := func(sess Session, ago time.Duration) {
		t.Helper()
		if _, err := d.Exec(`UPDATE sessions SET last_seen=? WHERE rowid=?`, time.Now().Add(-ago).UTC().Format(time.RFC3339), sess.ID); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-30 * 24 * time.Hour)
	day := 24 * time.Hour

	living := signInDevice(t, ss, papa.ID, DeviceInfo{ID: "tv-living-1", Name: "Гостиная", Model: "AppleTV14,1", Platform: "tvos"})
	age(living, 2*day)
	// the same TV, a second profile, fresher
	livingAnna := signInDevice(t, ss, anna.ID, DeviceInfo{ID: "tv-living-1", Name: "Гостиная", Model: "AppleTV14,1", Platform: "tvos"})
	age(livingAnna, time.Hour)
	// a TV not seen for 31 days
	stale := signInDevice(t, ss, papa.ID, DeviceInfo{ID: "tv-stale-01", Name: "Дача", Platform: "androidtv"})
	age(stale, 31*day)
	// a TV 29 days ago still counts
	edge := signInDevice(t, ss, papa.ID, DeviceInfo{ID: "tv-edge-001", Name: "Кухня", Platform: "androidtv"})
	age(edge, 29*day)
	// not offered: an old app (no platform), a phone, a browser
	signInDevice(t, ss, papa.ID, DeviceInfo{ID: "tv-old-0001", Name: "Старый", Model: "AppleTV11,1"})
	signInDevice(t, ss, papa.ID, DeviceInfo{ID: "phone-0001", Name: "Phone", Platform: "ios"})
	if _, err := ss.CreateBrowser(ctx, papa.ID, "Safari", "macOS"); err != nil {
		t.Fatal(err)
	}

	got, err := ss.TVs(ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, tv := range got {
		ids = append(ids, tv.Device.ID)
	}
	if len(got) != 2 || ids[0] != "tv-living-1" || ids[1] != "tv-edge-001" {
		t.Fatalf("TVs %v", ids)
	}
	// one row per device, the freshest profile's
	if got[0].UserID != anna.ID || got[0].UserName != "Anna" || got[0].ID != livingAnna.ID {
		t.Fatalf("the living-room TV: %+v", got[0])
	}
	if got[0].Device.Platform != "tvos" || got[0].LastSeen.IsZero() {
		t.Fatalf("the living-room TV's session: %+v", got[0].Session)
	}
	// a wider window brings the stale one back, the freshest first
	got, err = ss.TVs(ctx, time.Time{})
	if err != nil || len(got) != 3 || got[2].Device.ID != "tv-stale-01" {
		t.Fatalf("TVs since ever: %+v %v", got, err)
	}
}

// A device's freshest session decides: an app that stopped saying it is a TV
// is not offered, whatever an older session said.
func TestTVsFreshestSessionDecides(t *testing.T) {
	ctx := context.Background()
	s, ss, d := newStoresDB(t)
	papa, _ := s.CreateFirstAdmin(ctx, "Papa", "secret-pass")
	anna, _ := s.CreateUser(ctx, NewUser{Name: "Anna"})
	old := signInDevice(t, ss, papa.ID, DeviceInfo{ID: "tv-living-1", Platform: "tvos"})
	if _, err := d.Exec(`UPDATE sessions SET last_seen=? WHERE rowid=?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), old.ID); err != nil {
		t.Fatal(err)
	}
	signInDevice(t, ss, anna.ID, DeviceInfo{ID: "tv-living-1"})
	if got, err := ss.TVs(ctx, time.Time{}); err != nil || len(got) != 0 {
		t.Fatalf("TVs %+v %v", got, err)
	}
}

func TestDeviceKey(t *testing.T) {
	sum := sha256.Sum256([]byte("sendto:tv-living-1"))
	want := hex.EncodeToString(sum[:])[:16]
	if got := DeviceKey("tv-living-1"); got != want || len(got) != 16 {
		t.Fatalf("DeviceKey = %q, want %q", got, want)
	}
	if DeviceKey("tv-living-1") == DeviceKey("tv-living-2") || strings.ToLower(want) != want {
		t.Fatal("keys collide or are not lower-case hex")
	}
}

func TestPairingCarriesPlatform(t *testing.T) {
	ctx := context.Background()
	p, ss, u, _ := newPairingsTest(t)
	tv := DeviceInfo{ID: "tv-000009", Name: "Гостиная", Model: "AppleTV14,1", Version: "2.0", Platform: "tvos"}
	st, err := p.Start(ctx, tv, "192.168.1.30", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	info, err := p.Lookup(ctx, st.Code)
	if err != nil || info.Device != tv {
		t.Fatalf("lookup %+v %v", info, err)
	}
	if err := p.Approve(ctx, st.Code, u.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	got, err := p.Poll(ctx, st.Secret)
	if err != nil || got.Status != PairDone {
		t.Fatalf("poll %+v %v", got, err)
	}
	_, sess, err := ss.LookupSession(ctx, got.Token)
	if err != nil || sess.Device != tv || !IsTV(sess) {
		t.Fatalf("session %+v %v", sess, err)
	}
	// an unknown platform opens a request too, kept as "other"
	other := tv
	other.ID, other.Platform = "box-0000001", "visionos"
	st, err = p.Start(ctx, other, "192.168.1.30", false, 0)
	if err != nil {
		t.Fatalf("unknown platform: %v", err)
	}
	var plat string
	if err := p.db.QueryRowContext(ctx, `SELECT platform FROM device_pairings WHERE device_id=?`, other.ID).Scan(&plat); err != nil || plat != PlatformOther {
		t.Fatalf("pairing platform %q %v", plat, err)
	}
}

// A profile switch on the TV names the TV's profile at once: a new sign-in
// is used now, and so is a kept session that says its platform again.
func TestTVsProfileSwitchIsImmediate(t *testing.T) {
	ctx := context.Background()
	s, ss, d := newStoresDB(t)
	papa, _ := s.CreateFirstAdmin(ctx, "Papa", "secret-pass")
	anna, _ := s.CreateUser(ctx, NewUser{Name: "Anna"})
	tv := DeviceInfo{ID: "tv-living-1", Platform: "tvos"}
	papaSess := signInDevice(t, ss, papa.ID, tv)
	// Papa's session was used a minute ago (inside the 5-min throttle)
	ago := func(id int64, d0 time.Duration) {
		t.Helper()
		if _, err := d.Exec(`UPDATE sessions SET last_seen=? WHERE rowid=?`, time.Now().Add(-d0).UTC().Format(time.RFC3339), id); err != nil {
			t.Fatal(err)
		}
	}
	ago(papaSess.ID, time.Minute)
	// switch to Anna: a new sign-in
	annaSess := signInDevice(t, ss, anna.ID, tv)
	if got, err := ss.TVs(ctx, time.Time{}); err != nil || len(got) != 1 || got[0].UserID != anna.ID {
		t.Fatalf("after Anna signs in: %+v %v", got, err)
	}
	// back to Papa with the token the TV kept: the app says its platform
	ago(annaSess.ID, 30*time.Second)
	if err := ss.SetPlatform(ctx, papa.ID, papaSess.ID, "tvos"); err != nil {
		t.Fatal(err)
	}
	if got, err := ss.TVs(ctx, time.Time{}); err != nil || len(got) != 1 || got[0].UserID != papa.ID {
		t.Fatalf("after Papa's kept session says it: %+v %v", got, err)
	}
}
