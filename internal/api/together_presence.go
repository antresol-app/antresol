package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/events"
	"github.com/antresol-app/antresol/internal/together"
)

// Being in a session is being in its voice room. An app closed without
// «Выйти» says nothing to the core, but it drops out of the voice service's
// room; each sweep asks the service who is in each live session's room, and a
// joined member who has been out of it long enough is marked left, as their
// own leave would. When nobody is left in, the session ends.

const (
	// togetherAwayGrace is how long a joined member may be out of the room
	// (a reconnect, an app switched away, a phone call) before they are left.
	togetherAwayGrace = 90 * time.Second
	// togetherJoinGrace is how long after joining a member is never counted
	// out: the app needs that long to reach the room the first time.
	togetherJoinGrace = 2 * time.Minute
	// togetherAskWait is how long the voice service gets to answer one question.
	togetherAskWait = 5 * time.Second
)

// TogetherPresence asks the voice service who is in the sessions' rooms. It
// keeps, in memory, since when each joined member has been seen out (a
// restart of the core only starts the count again).
type TogetherPresence struct {
	rtc         *url.URL
	key, secret string
	users       *auth.Store
	client      *http.Client

	away    map[[2]int64]time.Time // {session, user} → first round they were out
	failing bool                   // the last round could not ask the service
}

// NewTogetherPresence is the check for the voice service at rtc, with the
// key and secret of the server's settings; nil when rtc is no address.
func NewTogetherPresence(ctx context.Context, db *sql.DB, users *auth.Store, rtc string) (*TogetherPresence, error) {
	u, ok := voiceURL(rtc)
	if !ok || db == nil || users == nil {
		return nil, nil
	}
	key, err := auth.LoadOrCreateSetting(ctx, db, "together_key", 12)
	if err != nil {
		return nil, err
	}
	secret, err := auth.LoadOrCreateSetting(ctx, db, "together_secret", 32)
	if err != nil {
		return nil, err
	}
	return &TogetherPresence{rtc: u, key: key, secret: secret, users: users,
		client: &http.Client{Transport: togetherTransport, Timeout: togetherAskWait,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		away: map[[2]int64]time.Time{}}, nil
}

// togetherIdentity is a profile's identity in the voice room.
func togetherIdentity(u auth.User) string {
	if u.UID != "" {
		return u.UID
	}
	return "u" + strconv.FormatInt(u.ID, 10)
}

// twirpError is the voice service's error answer.
type twirpError struct {
	Code string `json:"code"`
	Msg  string `json:"msg"`
}

// inRoom is the identities in room. A room the service does not have (nobody
// has come in yet, or the last one went) is empty. Anything else that is not
// a clear answer is an error.
func (p *TogetherPresence) inRoom(ctx context.Context, room string, now time.Time) (map[string]bool, error) {
	tok, err := together.AdminToken(p.key, p.secret, room, time.Minute, now)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]string{"room": room})
	ctx, cancel := context.WithTimeout(ctx, togetherAskWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.rtc.String()+"/twirp/livekit.RoomService/ListParticipants", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		var te twirpError
		if json.Unmarshal(raw, &te) == nil && te.Code == "not_found" {
			return map[string]bool{}, nil
		}
		return nil, fmt.Errorf("list participants of %s: %d %s", room, resp.StatusCode, bytes.TrimSpace(raw))
	}
	var out struct {
		Participants []struct {
			Identity string `json:"identity"`
		} `json:"participants"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("list participants of %s: %w", room, err)
	}
	in := map[string]bool{}
	for _, pt := range out.Participants {
		in[pt.Identity] = true
	}
	return in, nil
}

// departure is the members of one session to mark left.
type departure struct {
	id    int64
	users []int64
}

// round asks the voice service about every live session first and changes
// nothing unless it answered for all of them: a service that is down or
// misconfigured must never empty the sessions.
func (p *TogetherPresence) round(ctx context.Context, st *together.Store) ([]departure, time.Time, error) {
	now := st.Clock()
	sessions, err := st.Present(ctx)
	if err != nil {
		return nil, now, err
	}
	var out []departure
	seen := map[[2]int64]bool{}
	for _, s := range sessions {
		in, err := p.inRoom(ctx, s.Room, now)
		if err != nil {
			return nil, now, err
		}
		var gone []int64
		for _, m := range s.Members {
			if m.Status != together.StatusJoined {
				continue
			}
			k := [2]int64{s.ID, m.UserID}
			u, err := p.users.Get(ctx, m.UserID)
			switch {
			case errors.Is(err, auth.ErrNotFound):
				// the profile is gone: nobody can be in the room for it
			case err != nil:
				return nil, now, err
			case in[togetherIdentity(u)]:
				continue // there: not counted out
			}
			if now.Sub(m.JoinedAt) < togetherJoinGrace {
				continue // just come (or come back): the count starts after
			}
			seen[k] = true
			since, ok := p.away[k]
			if !ok {
				since = now
				p.away[k] = now
			}
			if now.Sub(since) >= togetherAwayGrace {
				gone = append(gone, m.UserID)
			}
		}
		if len(gone) > 0 {
			out = append(out, departure{s.ID, gone})
		}
	}
	// whoever is in again, has left, or whose session went starts afresh
	for k := range p.away {
		if !seen[k] {
			delete(p.away, k)
		}
	}
	return out, now, nil
}

// Check is one round: the members out of their room for togetherAwayGrace
// are left (together.changed), a session with nobody in it ends
// (together.ended). The service not answering changes nothing (logged once).
func (p *TogetherPresence) Check(ctx context.Context, st *together.Store, bus *events.Bus) {
	gone, now, err := p.round(ctx, st)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// the count of who is out starts again once the service answers:
		// nobody could be in the room while it was not there
		clear(p.away)
		if !p.failing {
			p.failing = true
			log.Printf("api: together presence: the voice service cannot be asked, nobody is let go: %v", err)
		}
		return
	}
	if p.failing {
		p.failing = false
		log.Printf("api: together presence: the voice service answers again")
	}
	for _, d := range gone {
		left, ended, err := st.Depart(ctx, d.id, d.users, now)
		if errors.Is(err, together.ErrNotFound) {
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("api: together presence: session %d: %v", d.id, err)
			}
			continue
		}
		for _, u := range left {
			delete(p.away, [2]int64{d.id, u})
		}
		if len(left) == 0 || bus == nil {
			continue
		}
		s, err := st.Get(ctx, d.id)
		if err != nil {
			continue
		}
		if ended {
			publishTogetherEnded(bus, s)
			continue
		}
		bus.Publish(events.Event{Type: events.TogetherChanged, Data: events.Together{SessionID: s.ID, UserIDs: audience(s, left...)}})
	}
}
