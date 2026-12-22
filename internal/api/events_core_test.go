package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/events"
)

// TestEventVisibilityCore: request.changed reaches the admins and the kid
// it names; every other event reaches everyone (both editions).
func TestEventVisibilityCore(t *testing.T) {
	t.Parallel()
	admin := auth.User{ID: 1, IsAdmin: true}
	kid7 := auth.User{ID: 7, IsKid: true}
	kid8 := auth.User{ID: 8, IsKid: true}
	data := map[string]int64{"id": 1, "userId": 7}
	for _, c := range []struct {
		name string
		u    auth.User
		typ  string
		data any
		want bool
	}{
		{"admin", admin, events.RequestChanged, data, true},
		{"kid it names", kid7, events.RequestChanged, data, true},
		{"other kid", kid8, events.RequestChanged, data, false},
		{"other kid, other event", kid8, events.LibraryUpdated, nil, true},
		{"addons.changed: admin", admin, events.AddonsChanged, nil, true},
		{"addons.changed: adult", auth.User{ID: 9}, events.AddonsChanged, nil, true},
		{"addons.changed: never a kid", kid7, events.AddonsChanged, nil, false},
	} {
		if got := eventVisible(c.u, auth.Session{}, c.typ, c.data); got != c.want {
			t.Errorf("%s: eventVisible = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestAdminEventsCore: the events every edition keeps from other profiles.
func TestAdminEventsCore(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{events.DiskWarning, events.MigrateProgress, events.ImportProgress} {
		if !adminEvents[typ] {
			t.Errorf("%s is not admin-only", typ)
		}
	}
	if adminEvents[events.LibraryUpdated] || adminEvents[events.RequestChanged] {
		t.Error("library.updated and request.changed must reach non-admins")
	}
}

// TestSendtoEventOnlyToThatTV: two TVs of the same profile and its browser
// are subscribed; sendto.offered for one TV reaches that TV's stream alone
// (the others' first event is the one published after it, to everyone).
func TestSendtoEventOnlyToThatTV(t *testing.T) {
	t.Parallel()
	e := newSendEnv(t, nil)
	tvA := e.tv(1, "tv-living", "Living room")
	tvB := e.tv(1, "tv-study", "Study")
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := func(hdr func(*http.Request)) *bufio.Reader {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
		hdr(req)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("subscribe: %v %v", resp, err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return bufio.NewReader(resp.Body)
	}
	streams := map[string]*bufio.Reader{
		"tv A": open(func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tvA) }),
		"tv B": open(func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tvB) }),
		"web":  open(func(r *http.Request) { r.AddCookie(e.admin) }),
	}
	deadline := time.Now().Add(5 * time.Second)
	for e.bus.Subscribers() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	e.bus.Publish(events.Event{Type: events.SendtoOffered, Data: events.Sendto{DeviceKey: auth.DeviceKey("tv-living"), ID: 5}})
	e.bus.Publish(events.Event{Type: events.LibraryUpdated, Data: map[string]any{}})
	for name, want := range map[string]string{"tv A": events.SendtoOffered, "tv B": events.LibraryUpdated, "web": events.LibraryUpdated} {
		typ, data := readEvent(t, streams[name])
		if typ != want {
			t.Fatalf("%s: first event %s %s, want %s", name, typ, data, want)
		}
		if typ == events.SendtoOffered && data != `{"deviceKey":"`+auth.DeviceKey("tv-living")+`","id":5}` {
			t.Fatalf("%s: data %s", name, data)
		}
	}
	// the rule itself: a session of that TV only, and only a TV's
	tv := auth.Session{Device: auth.DeviceInfo{ID: "tv-living", Platform: auth.PlatformTVOS}}
	ev := events.Sendto{DeviceKey: auth.DeviceKey("tv-living"), ID: 5}
	if !eventVisible(auth.User{ID: 1}, tv, events.SendtoCleared, ev) {
		t.Fatal("the TV does not see its own")
	}
	notTV := tv
	notTV.Device.Platform = auth.PlatformIOS
	if eventVisible(auth.User{ID: 1, IsAdmin: true}, notTV, events.SendtoCleared, ev) || eventVisible(auth.User{ID: 1}, tv, events.SendtoCleared, map[string]any{"deviceKey": ev.DeviceKey}) {
		t.Fatal("a phone with the same device id, or a payload of another shape, sees it")
	}
}
