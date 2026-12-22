package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// relayServer is a relay that answers every push with status and keeps the
// last request it got.
type relayServer struct {
	*httptest.Server
	method, path, ctype, agent string
	body                       []byte
}

func newRelayServer(t *testing.T, status int) *relayServer {
	t.Helper()
	rs := &relayServer{}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs.method, rs.path, rs.ctype, rs.agent = r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("User-Agent")
		rs.body, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
	}))
	t.Cleanup(rs.Close)
	return rs
}

func TestRelayStatuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		want   error
	}{
		{http.StatusAccepted, nil},
		{http.StatusGone, ErrPushGone},
		{http.StatusBadRequest, ErrPushRejected},
		{http.StatusTooManyRequests, ErrPushRetry},
		{http.StatusInternalServerError, ErrPushRetry},
		{http.StatusServiceUnavailable, ErrPushRetry},
		// not in the contract: the relay is misconfigured or in the way, which
		// a later try may find mended
		{http.StatusUnauthorized, ErrPushRetry},
		{http.StatusNotFound, ErrPushRetry},
	} {
		rs := newRelayServer(t, tc.status)
		err := NewHTTPRelay(rs.URL, nil).Send(context.Background(), RelayMsg{Platform: PushAPNs, Token: "t", Kid: "k"})
		if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("status %d: %v, want %v", tc.status, err, tc.want)
		}
		if tc.want != nil {
			// the other two kinds are not mistaken for it
			for _, other := range []error{ErrPushGone, ErrPushRejected, ErrPushRetry} {
				if other != tc.want && errors.Is(err, other) {
					t.Errorf("status %d: %v is also %v", tc.status, err, other)
				}
			}
		}
	}
}

// A connection that is dropped, one refused and a relay that is too slow are
// all worth another try.
func TestRelayNetworkFailureRetries(t *testing.T) {
	t.Parallel()
	drop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer drop.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	url := gone.URL
	gone.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer slow.Close()

	for name, r := range map[string]Relay{
		"dropped": NewHTTPRelay(drop.URL, nil),
		"refused": NewHTTPRelay(url, nil),
		"slow":    NewHTTPRelay(slow.URL, &http.Client{Timeout: 50 * time.Millisecond}),
	} {
		if err := r.Send(context.Background(), RelayMsg{Platform: PushFCM, Token: "t", Kid: "k"}); !errors.Is(err, ErrPushRetry) {
			t.Errorf("%s: %v, want ErrPushRetry", name, err)
		}
	}
}

// A send cut short by the caller is no failure of the relay.
func TestRelayCancelledIsNotRetry(t *testing.T) {
	t.Parallel()
	rs := newRelayServer(t, http.StatusAccepted)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := NewHTTPRelay(rs.URL, nil).Send(ctx, RelayMsg{Platform: PushAPNs, Token: "t", Kid: "k"})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrPushRetry) {
		t.Fatalf("%v, want the context's error alone", err)
	}
}

func TestRelayBodyShape(t *testing.T) {
	t.Parallel()
	rs := newRelayServer(t, http.StatusAccepted)
	// a trailing slash on the address changes nothing
	r := NewHTTPRelay(rs.URL+"/", nil)

	full := RelayMsg{Platform: PushAPNsSandbox, Token: "tok", Kid: "kid1", Ciphertext: "Y2lwaGVy", Badge: 3, CollapseID: "c0ffee", ThreadID: "g7"}
	if err := r.Send(context.Background(), full); err != nil {
		t.Fatal(err)
	}
	if rs.method != http.MethodPost || rs.path != "/v1/push" || !strings.HasPrefix(rs.ctype, "application/json") {
		t.Fatalf("request %s %s (%s)", rs.method, rs.path, rs.ctype)
	}
	if !strings.HasPrefix(rs.agent, "Antresol") || strings.Contains(rs.agent, "Go-http-client") {
		t.Fatalf("user agent %q", rs.agent)
	}
	var got map[string]any
	if err := json.Unmarshal(rs.body, &got); err != nil {
		t.Fatalf("%v: %s", err, rs.body)
	}
	want := map[string]any{"platform": "apns-sandbox", "token": "tok", "kid": "kid1", "ciphertext": "Y2lwaGVy", "badge": 3.0, "collapseId": "c0ffee", "threadId": "g7"}
	if len(got) != len(want) {
		t.Fatalf("fields %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}

	// badge only: no ciphertext at all, and a badge of 0 still goes (it
	// clears the number on the icon)
	if err := r.Send(context.Background(), RelayMsg{Platform: PushFCM, Token: "tok", Kid: "kid1"}); err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := json.Unmarshal(rs.body, &got); err != nil {
		t.Fatal(err)
	}
	if _, has := got["ciphertext"]; has {
		t.Errorf("an empty ciphertext is sent: %s", rs.body)
	}
	if b, has := got["badge"]; !has || b != 0.0 {
		t.Errorf("badge %v (%v): %s", b, has, rs.body)
	}
	for _, k := range []string{"platform", "token", "kid"} {
		if _, has := got[k]; !has {
			t.Errorf("%s missing: %s", k, rs.body)
		}
	}
}

func TestRelayDefaultTimeout(t *testing.T) {
	t.Parallel()
	r := NewHTTPRelay("http://relay.example", nil).(*httpRelay)
	if r.hc == nil || r.hc.Timeout != 15*time.Second {
		t.Fatalf("client %+v, want a 15 s timeout", r.hc)
	}
	own := &http.Client{Timeout: time.Minute}
	if NewHTTPRelay("http://relay.example", own).(*httpRelay).hc != own {
		t.Fatal("the given client is not used")
	}
}

func TestRelayOffEnv(t *testing.T) {
	// the setting, the default it falls back to, and whether push is on
	for _, tc := range []struct {
		setting, def string
		on           bool
	}{
		{"", "", false},
		{"off", "", false},
		{" OFF ", "https://relay.example", false},
		{"https://relay.example", "", true},
		{"http://127.0.0.1:8080/", "", true},
		{"", "https://relay.example", true},
		{"", "off", false},
		// an address that cannot be one is no relay (and is logged)
		{"relay.example", "", false},
		{"ftp://relay.example", "", false},
		{"https://", "", false},
	} {
		got := relayFor(tc.setting, tc.def, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if (got != nil) != tc.on {
			t.Errorf("relayFor(%q, %q) = %v, want on=%v", tc.setting, tc.def, got, tc.on)
		}
	}
	if DefaultPushRelay != "" {
		t.Errorf("DefaultPushRelay = %q: push is off until the owner names an address", DefaultPushRelay)
	}

	t.Setenv(PushRelayEnv, "off")
	if RelayFromEnv() != nil {
		t.Error("off in the environment still gives a relay")
	}
	t.Setenv(PushRelayEnv, "")
	if RelayFromEnv() != nil {
		t.Error("an empty environment gives a relay, the default is none")
	}
	t.Setenv(PushRelayEnv, "https://relay.example")
	if RelayFromEnv() == nil {
		t.Error("an address in the environment gives no relay")
	}
}

// pushEvent queues an event for u (who has a push device) and returns its id.
func (f *fixture) pushEvent(t *testing.T, u int64, key string) int64 {
	t.Helper()
	if !f.enqueue(t, u, Available, key) {
		t.Fatal("not queued")
	}
	var id int64
	if err := f.db.QueryRow(`SELECT id FROM notify_events WHERE user_id=? AND key=?`, u, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

type pushRetryState struct {
	sent               *int64
	tries, next, first int64
}

func (f *fixture) retryState(t *testing.T, id int64) pushRetryState {
	t.Helper()
	var sent, first *int64
	var s pushRetryState
	if err := f.db.QueryRow(`SELECT push_sent_at, push_tries, push_next_at, push_first_try_at FROM notify_events WHERE id=?`, id).
		Scan(&sent, &s.tries, &s.next, &first); err != nil {
		t.Fatal(err)
	}
	s.sent = sent
	if first != nil {
		s.first = *first
	}
	return s
}

// Each failure of the relay doubles the wait, from two minutes up to an
// hour; the event keeps waiting for push.
func TestPushRetryBackoffAndGiveUp(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	id := f.pushEvent(t, u.ID, "a1")
	other := f.pushEvent(t, u.ID, "a2")

	start := f.clock
	for i, wantWait := range []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute,
		time.Hour, time.Hour, time.Hour} {
		if err := f.svc.pushFailed(f.ctx, []int64{id}, ErrPushRetry); err != nil {
			t.Fatal(err)
		}
		st := f.retryState(t, id)
		if st.sent != nil {
			t.Fatalf("failure %d: given up after %s", i+1, f.clock.Sub(start))
		}
		if st.tries != int64(i+1) {
			t.Errorf("failure %d: tries %d", i+1, st.tries)
		}
		if st.first != start.Unix() {
			t.Errorf("failure %d: first try %d, want the first failure's time %d", i+1, st.first, start.Unix())
		}
		if st.next != f.clock.Add(wantWait).Unix() {
			t.Errorf("failure %d: next try in %v, want %v", i+1, time.Duration(st.next-f.clock.Unix())*time.Second, wantWait)
		}
		f.clock = time.Unix(st.next, 0).UTC()
	}
	// an event that did not fail is untouched
	if st := f.retryState(t, other); st.tries != 0 || st.next != 0 || st.sent != nil || st.first != 0 {
		t.Errorf("a bystander changed: %+v", st)
	}

	// an event already done is not woken or counted
	f.clock = start
	done := f.pushEvent(t, u.ID, "a3")
	if _, err := f.db.Exec(`UPDATE notify_events SET push_sent_at=? WHERE id=?`, start.Unix()-5, done); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.pushFailed(f.ctx, []int64{done}, ErrPushRetry); err != nil {
		t.Fatal(err)
	}
	if st := f.retryState(t, done); st.tries != 0 || st.sent == nil || *st.sent != start.Unix()-5 {
		t.Errorf("a sent event changed: %+v", st)
	}
}

// Several events fail together; each keeps its own count.
func TestPushRetryManyAtOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	a, b := f.pushEvent(t, u.ID, "a1"), f.pushEvent(t, u.ID, "a2")
	if err := f.svc.pushFailed(f.ctx, []int64{a}, ErrPushRetry); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Minute)
	if err := f.svc.pushFailed(f.ctx, []int64{a, b}, ErrPushRetry); err != nil {
		t.Fatal(err)
	}
	sa, sb := f.retryState(t, a), f.retryState(t, b)
	if sa.tries != 2 || sb.tries != 1 {
		t.Fatalf("tries %d and %d", sa.tries, sb.tries)
	}
	if sa.next != f.clock.Add(4*time.Minute).Unix() || sb.next != f.clock.Add(2*time.Minute).Unix() {
		t.Errorf("next tries %d and %d", sa.next-f.clock.Unix(), sb.next-f.clock.Unix())
	}
	if sa.first == sb.first {
		t.Errorf("both have the same first try %d", sa.first)
	}
	if err := f.svc.pushFailed(f.ctx, nil, ErrPushRetry); err != nil {
		t.Fatalf("no events: %v", err)
	}
}

// Six hours after the first failure the event is dropped: marked done with
// nothing sent. The waiting for quiet hours before the first try is not
// counted.
func TestPushGiveUpFromFirstTry(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	day := func(d, h, m int) time.Time { return time.Date(2026, 11, d, h, m, 0, 0, time.UTC) }

	f.clock = day(2, 23, 0) // the evening, quiet hours begin
	id := f.pushEvent(t, u.ID, "a1")

	f.clock = day(3, 8, 0) // quiet hours end: the first try, and it fails
	if err := f.svc.pushFailed(f.ctx, []int64{id}, ErrPushRetry); err != nil {
		t.Fatal(err)
	}
	if st := f.retryState(t, id); st.sent != nil || st.first != day(3, 8, 0).Unix() {
		t.Fatalf("after the first failure: %+v (nine hours after the event, not yet given up)", st)
	}

	f.clock = day(3, 13, 59)
	if err := f.svc.pushFailed(f.ctx, []int64{id}, ErrPushRetry); err != nil {
		t.Fatal(err)
	}
	if st := f.retryState(t, id); st.sent != nil {
		t.Fatalf("given up at 13:59, 5 h 59 min after the first failure: %+v", st)
	}

	f.clock = day(3, 14, 1)
	if err := f.svc.pushFailed(f.ctx, []int64{id}, ErrPushRetry); err != nil {
		t.Fatal(err)
	}
	st := f.retryState(t, id)
	if st.sent == nil || *st.sent != f.clock.Unix() {
		t.Fatalf("not given up at 14:01: %+v", st)
	}
	if n := f.count(t, `SELECT COUNT(*) FROM notify_events WHERE push_on=1 AND push_sent_at IS NULL`); n != 0 {
		t.Errorf("%d events still wait for push", n)
	}
}

// Exactly six hours is the end.
func TestPushGiveUpBoundary(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	id := f.pushEvent(t, u.ID, "a1")
	if err := f.svc.pushFailed(f.ctx, []int64{id}, ErrPushRetry); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(6*time.Hour - time.Second)
	if err := f.svc.pushFailed(f.ctx, []int64{id}, ErrPushRetry); err != nil {
		t.Fatal(err)
	}
	if st := f.retryState(t, id); st.sent != nil {
		t.Fatalf("given up a second early: %+v", st)
	}
	f.clock = f.clock.Add(time.Second)
	if err := f.svc.pushFailed(f.ctx, []int64{id}, ErrPushRetry); err != nil {
		t.Fatal(err)
	}
	if st := f.retryState(t, id); st.sent == nil {
		t.Fatalf("not given up after six hours: %+v", st)
	}
}

// A refusal is final: done at once, and said in the log. A dead token is the
// caller's (it drops the device); the events are left as they are.
func TestPushFailedRejectedAndGone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var logged bytes.Buffer
	f.svc.Log = slog.New(slog.NewTextHandler(&logged, nil))
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	rejected, gone, untouched := f.pushEvent(t, u.ID, "a1"), f.pushEvent(t, u.ID, "a2"), f.pushEvent(t, u.ID, "a3")

	if err := f.svc.pushFailed(f.ctx, []int64{rejected}, ErrPushRejected); err != nil {
		t.Fatal(err)
	}
	st := f.retryState(t, rejected)
	if st.sent == nil || *st.sent != f.clock.Unix() || st.tries != 0 {
		t.Errorf("rejected: %+v, want done now, no retry", st)
	}
	if !strings.Contains(logged.String(), "level=WARN") {
		t.Errorf("the refusal is not logged as a warning: %q", logged.String())
	}

	if err := f.svc.pushFailed(f.ctx, []int64{gone}, ErrPushGone); err != nil {
		t.Fatal(err)
	}
	if st := f.retryState(t, gone); st.sent != nil || st.tries != 0 || st.next != 0 {
		t.Errorf("gone: %+v, want it left to the caller", st)
	}
	if st := f.retryState(t, untouched); st.sent != nil || st.tries != 0 {
		t.Errorf("a bystander changed: %+v", st)
	}
}

// What the relay's error wraps is what decides: a refusal with the reason
// attached is still a refusal, an error of no known kind is a failure to
// try again.
func TestPushFailedKinds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	u := f.user(t, "Аня", false, false)
	f.device(t, u, "dev1")
	wrapped, unknown := f.pushEvent(t, u.ID, "a1"), f.pushEvent(t, u.ID, "a2")
	if err := f.svc.pushFailed(f.ctx, []int64{wrapped}, errors.Join(errors.New("status 400: bad token"), ErrPushRejected)); err != nil {
		t.Fatal(err)
	}
	if st := f.retryState(t, wrapped); st.sent == nil {
		t.Errorf("wrapped refusal not final: %+v", st)
	}
	if err := f.svc.pushFailed(f.ctx, []int64{unknown}, errors.New("something else")); err != nil {
		t.Fatal(err)
	}
	if st := f.retryState(t, unknown); st.sent != nil || st.tries != 1 {
		t.Errorf("unknown error: %+v, want a retry", st)
	}
}
