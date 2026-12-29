package api

import (
	"bufio"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/events"
)

// An open event stream ends at a heartbeat once its sign-in is revoked or
// the profile's rights changed, and only then.
func TestEventsEndWithTheSignIn(t *testing.T) {
	old := sseHeartbeat
	sseHeartbeat = 20 * time.Millisecond
	defer func() { sseHeartbeat = old }()
	for _, c := range []struct {
		name, end string
		scope     string // of the API key the stream is opened with ("": the session)
	}{
		{"session revoked", `DELETE FROM sessions`, ""},
		{"key revoked", `DELETE FROM api_keys`, auth.ScopeAdmin},
		{"an administrator's read key revoked", `DELETE FROM api_keys`, auth.ScopeRead},
		{"no longer an administrator", `UPDATE users SET is_admin=0`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			bus := &events.Bus{}
			e := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.Events, d.DB = bus, db })
			srv := httptest.NewServer(e.h)
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/events", nil)
			if c.scope != "" {
				req.Header.Set("Authorization", "Bearer "+e.newKey(e.admin, c.scope))
			} else {
				req.AddCookie(e.admin)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			// several heartbeats pass while nothing changed
			body := bufio.NewReader(resp.Body)
			for pings := 0; pings < 3; {
				line, err := body.ReadString('\n')
				if err != nil {
					t.Fatalf("the stream of a valid sign-in ended: %v", err)
				}
				if line == ": ping\n" {
					pings++
				}
			}
			if _, err := e.db.Exec(c.end); err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(io.Discard, body); err != nil {
				t.Fatalf("the stream did not end: %v", err)
			}
		})
	}
}
