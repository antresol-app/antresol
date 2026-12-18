package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/events"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/notify"
	"github.com/antresol-app/antresol/internal/together"
	"github.com/go-chi/chi/v5"
)

// «Смотреть вместе» (together): up to four profiles of this server watch one
// title in step, with voice. The core keeps the session (internal/together:
// who, what, the last position), decides who may come and hands out the
// voice room's token; the voice service (a LiveKit server beside the core)
// carries the voice and, as data messages, the clients' own sync and
// reactions. Only signed-in apps and browsers reach these routes: API keys
// never do (auth keyForbidden), the token is a credential.

const (
	// togetherTokenTTL is how long a voice token lasts.
	togetherTokenTTL = 6 * time.Hour
	// togetherProbeEvery is how long an answer of the voice service holds:
	// GET /api/me/together/config asks again after it.
	togetherProbeEvery = 30 * time.Second
	// togetherProbeWait is how long the voice service gets to answer.
	togetherProbeWait = 2 * time.Second
	// togetherImage is the voice service's image, the version pinned: the
	// signalling paths and the config below are those of this one.
	togetherImage = "livekit/livekit-server:v1.14.1"
)

// togetherNow is the clock of the routes (a variable for the tests).
var togetherNow = time.Now

// togetherAPI is the routes of «Смотреть вместе».
type togetherAPI struct {
	h           *lib
	st          *together.Store
	key, secret string   // the voice service's API key and secret (settings)
	rtc         *url.URL // the voice service as the core reaches it; nil: off (the default)

	mu      sync.Mutex // the voice probe below; never held while it waits for the service
	probeAt time.Time
	probeOK bool
	flight  *probeFlight // the probe on its way, nil when there is none

	diagLimit togetherDiagLimit // POST …/diag: one report per profile and session every few seconds
}

// probeFlight is a probe of the voice service that is under way: the ones
// that need its answer wait on done (the answer is ok), none asks again.
type probeFlight struct {
	done chan struct{}
	ok   bool
}

// newTogether is the routes' state; nil when the feature is not wired.
func newTogether(h *lib) *togetherAPI {
	if h.Together == nil || h.DB == nil || h.Users == nil || h.Progress == nil {
		return nil
	}
	ctx := context.Background()
	key, err := auth.LoadOrCreateSetting(ctx, h.DB, "together_key", 12)
	if err != nil {
		log.Printf("api: together key: %v", err)
		return nil
	}
	secret, err := auth.LoadOrCreateSetting(ctx, h.DB, "together_secret", 32)
	if err != nil {
		log.Printf("api: together secret: %v", err)
		return nil
	}
	t := &togetherAPI{h: h, st: h.Together, key: key, secret: secret}
	if u, ok := voiceURL(h.TogetherRTC); ok {
		t.rtc = u
	}
	return t
}

// voiceURL is the voice service's address; false for none or a bad one.
func voiceURL(s string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimRight(s, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, false
	}
	return u, true
}

func mountTogether(r chi.Router, h *lib) {
	t := newTogether(h)
	if t == nil {
		return
	}
	r.Get("/api/me/together/config", t.config)
	r.Get("/api/me/together/people", t.people)
	r.Get("/api/me/together/clock", t.clock)
	r.Get("/api/me/together", t.list)
	r.Post("/api/me/together", t.create)
	r.Get("/api/me/together/{id}", t.get)
	r.Post("/api/me/together/{id}/join", t.join)
	r.Post("/api/me/together/{id}/leave", t.leave)
	r.Post("/api/me/together/{id}/decline", t.decline)
	r.Post("/api/me/together/{id}/invite", t.invite)
	r.Put("/api/me/together/{id}/state", t.putState)
	r.Post("/api/me/together/{id}/diag", t.diag)
}

// available says whether the voice service answered GET / lately (asked
// again every togetherProbeEvery, by the request that finds the answer old).
// Requests that come while it is being asked wait for that one answer, none
// holds a lock for it, and one that gives up (its client went away) is let
// go at once with the last answer there was.
func (t *togetherAPI) available(ctx context.Context) bool {
	if t.rtc == nil {
		return false
	}
	t.mu.Lock()
	if !t.probeAt.IsZero() && togetherNow().Sub(t.probeAt) < togetherProbeEvery {
		ok := t.probeOK
		t.mu.Unlock()
		return ok
	}
	f, last := t.flight, t.probeOK
	if f == nil {
		f = &probeFlight{done: make(chan struct{})}
		t.flight = f
		go t.probe(f)
	}
	t.mu.Unlock()
	select {
	case <-f.done:
		return f.ok
	case <-ctx.Done():
		return last
	}
}

// probe asks the voice service once, for everybody waiting on f, and keeps
// the answer (a request's own context is not its: the others wait for it).
func (t *togetherAPI) probe(f *probeFlight) {
	ok := t.ping(context.Background())
	t.mu.Lock()
	t.probeOK, t.probeAt, t.flight = ok, togetherNow(), nil
	t.mu.Unlock()
	f.ok = ok
	close(f.done)
}

func (t *togetherAPI) ping(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), togetherProbeWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.rtc.String()+"/", nil)
	if err != nil {
		return false
	}
	resp, err := togetherClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode/100 == 2
}

// on writes the refusal and returns false when the feature has no voice
// service to use (VAULT_TOGETHER_RTC_URL unset, the default): without it
// nothing syncs.
func (t *togetherAPI) on(w http.ResponseWriter, r *http.Request) bool {
	if t.rtc == nil {
		writeErr(w, r, http.StatusServiceUnavailable, "Голосовой сервис не настроен")
		return false
	}
	return true
}

// composeBlock is what an admin adds to the compose file: the voice service
// and the two lines the server itself takes. The keys are quoted: a hex
// string of digits and one e would be a number to YAML.
//
// advertise_internal_ip: many home routers do not loop a LAN client back to
// the public address (no hairpin NAT). The voice service checks its public
// address from the inside, the check fails there, and without this setting it
// then advertises only the public address, which devices at home cannot
// reach. With it both the public and the LAN address are offered.
func (t *togetherAPI) composeBlock() string {
	return fmt.Sprintf(`# The voice service, beside the Antresol service in the compose file:
  together-voice:
    image: %s
    network_mode: host
    environment:
      LIVEKIT_CONFIG: |
        port: 7880
        rtc:
          tcp_port: 7881
          udp_port: 7882
          use_external_ip: true
          advertise_internal_ip: true
        keys:
          %q: %q
    mem_limit: 512m
    restart: unless-stopped

# In the Antresol service, to reach it:
    environment:
      VAULT_TOGETHER_RTC_URL: http://host.docker.internal:7880
    extra_hosts:
      - "host.docker.internal:host-gateway"
`, togetherImage, t.key, t.secret)
}

// GET /api/me/together/config → {available, admin?: {block, reason}}:
// whether the voice service is up (the button is shown only then, and only to
// whoever is told so); an admin also gets the block to add to compose and what
// is wrong, whether or not the feature is on: it is the settings' card that
// shows how to turn it on, nothing else asks. No probe goes out where the
// address is not set.
func (t *togetherAPI) config(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	avail := t.available(ctx)
	out := map[string]any{"available": avail}
	if userOf(r).IsAdmin {
		reason := ""
		switch {
		case t.rtc == nil:
			reason = i18n.T(ctx, "Голосовой сервис выключен")
		case !avail:
			reason = i18n.T(ctx, "Голосовой сервис не отвечает")
		}
		out["admin"] = map[string]string{"block": t.composeBlock(), "reason": reason}
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/me/together/clock → {serverMs}: the server's clock, for the
// clients' estimate of their offset from it.
func (t *togetherAPI) clock(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]int64{"serverMs": togetherNow().UnixMilli()})
}

// togetherPerson is a profile that may be asked: ok says whether it may
// watch the title (and Reason, why not).
type togetherPerson struct {
	sendtoProfile
	IsKid  bool   `json:"isKid"`
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

// candidates are the profiles of this server u may ask: an adult asks the
// household («Семья смотрит», family); a kid only the Family profiles it is
// a member of and their members (as sendtoTargets lets it reach only those
// Families' TVs). Never u itself, a managed account or a service profile.
func (t *togetherAPI) candidates(ctx context.Context, u auth.User) ([]auth.User, error) {
	var from []auth.User
	if u.IsKid {
		fams, err := t.h.Users.FamiliesOf(ctx, u.ID)
		if err != nil || len(fams) == 0 {
			return nil, err
		}
		allowed := slices.Clone(fams)
		for _, f := range fams {
			ids, err := t.h.Users.FamilyMembers(ctx, f)
			if err != nil {
				return nil, err
			}
			allowed = append(allowed, ids...)
		}
		all, err := t.h.Users.ListAll(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range all {
			if slices.Contains(allowed, o.ID) {
				from = append(from, o)
			}
		}
	} else {
		var err error
		if from, err = t.h.family(ctx, u); err != nil {
			return nil, err
		}
	}
	var out []auth.User
	for _, o := range from {
		if o.ID != u.ID && o.OwnerID == 0 && !o.Service {
			out = append(out, o)
		}
	}
	return out, nil
}

// peopleFor is candidates with whether each may watch it (it nil: all may).
func (t *togetherAPI) peopleFor(ctx context.Context, u auth.User, it *library.Item) ([]togetherPerson, error) {
	cands, err := t.candidates(ctx, u)
	if err != nil {
		return nil, err
	}
	out := make([]togetherPerson, 0, len(cands))
	for _, c := range cands {
		p := togetherPerson{sendtoProfile: sendtoProfileOf(c), IsKid: c.IsKid, OK: true}
		if it != nil {
			ok, reason, err := t.h.allowedFor(ctx, c, *it)
			if err != nil {
				return nil, err
			}
			if !ok {
				if reason == "детский профиль" {
					// allowedFor's word for a kid held back by its rating:
					// the grey avatar says what a person understands
					reason = "не подходит по возрасту"
				}
				p.OK, p.Reason = false, i18n.T(ctx, reason)
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// watchable loads item id when u may see it and it can be watched together
// (a movie or an episode), or writes the answer and returns false.
func (t *togetherAPI) watchable(w http.ResponseWriter, r *http.Request, id int64) (library.Item, bool) {
	it, ok := t.h.item(w, r, id)
	if !ok {
		return it, false
	}
	if it.Kind != library.KindMovie && it.Kind != library.KindEpisode {
		writeErr(w, r, http.StatusBadRequest, "Это нельзя смотреть вместе")
		return it, false
	}
	return it, true
}

// GET /api/me/together/people?item=<id> → [{id, name, avatar, photo, isKid,
// ok, reason?}]: whom the caller may ask, and whether each may watch the
// title (reason: why not, in the caller's language).
func (t *togetherAPI) people(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var it *library.Item
	if q := r.URL.Query().Get("item"); q != "" {
		id, err := strconv.ParseInt(q, 10, 64)
		if err != nil || id <= 0 {
			writeErr(w, r, http.StatusBadRequest, "Неверный id")
			return
		}
		item, ok := t.watchable(w, r, id)
		if !ok {
			return
		}
		it = &item
	}
	out, err := t.peopleFor(ctx, userOf(r), it)
	if err != nil {
		internalErr(w, r, "together people", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// togetherItem is the title of a session: Title is the series and the
// episode for an episode.
type togetherItem struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Poster string `json:"poster"`
}

type togetherMember struct {
	sendtoProfile
	Status string `json:"status"`
}

// togetherView is a session as its member sees it.
type togetherView struct {
	ID   int64         `json:"id"`
	Item togetherItem  `json:"item"`
	Host sendtoProfile `json:"host"`
	// From is who asked the caller, while the invitation stands.
	From     *sendtoProfile   `json:"from,omitempty"`
	Members  []togetherMember `json:"members"`
	State    together.State   `json:"state"`
	ServerMs int64            `json:"serverMs"`
}

// itemView is the title as viewer sees it: without text when it may not see it.
func (t *togetherAPI) itemView(ctx context.Context, viewer auth.User, id int64) togetherItem {
	out := togetherItem{ID: id}
	it, err := t.h.Library.Item(ctx, id)
	if err != nil {
		return out
	}
	if ok, err := t.h.allowed(ctx, viewer, it); err != nil || !ok {
		return out
	}
	c := t.h.card(ctx, auth.HistoryID(ctx), it)
	out.Title, out.Poster = c.Title, c.Poster
	if it.Kind == library.KindEpisode && c.Subtitle != "" {
		out.Title = c.Subtitle
	}
	return out
}

func (t *togetherAPI) view(ctx context.Context, viewer auth.User, s together.Session) togetherView {
	v := togetherView{ID: s.ID, Item: t.itemView(ctx, viewer, s.ItemID), Members: []togetherMember{},
		State: s.State, ServerMs: togetherNow().UnixMilli()}
	if h, err := t.h.Users.Get(ctx, s.HostID); err == nil {
		v.Host = sendtoProfileOf(h)
	}
	for _, m := range s.Members {
		p, err := t.h.Users.Get(ctx, m.UserID)
		if err != nil {
			continue
		}
		v.Members = append(v.Members, togetherMember{sendtoProfile: sendtoProfileOf(p), Status: m.Status})
		if m.UserID == viewer.ID && m.Status == together.StatusInvited && m.InvitedBy != 0 {
			if by, err := t.h.Users.Get(ctx, m.InvitedBy); err == nil {
				f := sendtoProfileOf(by)
				v.From = &f
			}
		}
	}
	return v
}

// audience is who a change of session s is told to: its joined and invited
// members, and also.
func audience(s together.Session, also ...int64) []int64 {
	ids := slices.Clone(also)
	for _, m := range s.Members {
		if (m.Status == together.StatusJoined || m.Status == together.StatusInvited) && !slices.Contains(ids, m.UserID) {
			ids = append(ids, m.UserID)
		}
	}
	return ids
}

func (t *togetherAPI) publish(typ string, s together.Session, ids []int64, from *events.TogetherPerson, item *events.TogetherItem) {
	if t.h.Events == nil || len(ids) == 0 {
		return
	}
	t.h.Events.Publish(events.Event{Type: typ, Data: events.Together{SessionID: s.ID, From: from, Item: item, UserIDs: ids}})
}

// announceChange tells the session's members (and u) that its roster changed.
func (t *togetherAPI) announceChange(s together.Session, u auth.User) {
	t.publish(events.TogetherChanged, s, audience(s, u.ID), nil, nil)
}

// session is the session the caller is a member of (any status), or the
// answer (404: no such session, ended, or not theirs: nobody learns
// another's) is written.
func (t *togetherAPI) session(w http.ResponseWriter, r *http.Request) (together.Session, together.Member, bool) {
	id, ok := idParam(w, r, "id")
	if !ok {
		return together.Session{}, together.Member{}, false
	}
	s, err := t.st.Get(r.Context(), id)
	if err != nil && !errors.Is(err, together.ErrNotFound) {
		internalErr(w, r, "together session", err)
		return s, together.Member{}, false
	}
	if err == nil && !s.Ended {
		for _, m := range s.Members {
			if m.UserID == userOf(r).ID {
				return s, m, true
			}
		}
	}
	writeErr(w, r, http.StatusNotFound, "Не найдено")
	return s, together.Member{}, false
}

// POST /api/me/together {itemId, invite: [userId]} → 201 session: opens a
// session on the title, the caller in it, and asks the profiles (each one
// the caller may ask, and each allowed the title: else 403 with why).
func (t *togetherAPI) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ItemID int64   `json:"itemId"`
		Invite []int64 `json:"invite"`
	}
	if !decode(w, r, &in) || !t.on(w, r) {
		return
	}
	ctx, u := r.Context(), userOf(r)
	if in.ItemID <= 0 {
		writeErr(w, r, http.StatusBadRequest, "Неверный запрос")
		return
	}
	if len(in.Invite) == 0 {
		writeErr(w, r, http.StatusBadRequest, "Выберите, кого позвать")
		return
	}
	it, ok := t.watchable(w, r, in.ItemID)
	if !ok {
		return
	}
	if !t.mayAsk(w, r, u, &it, in.Invite) {
		return
	}
	s, err := t.st.Create(ctx, u.ID, it.ID, in.Invite)
	if errors.Is(err, together.ErrFull) {
		writeErr(w, r, http.StatusConflict, "В сеансе не больше четырёх участников")
		return
	}
	if err != nil {
		internalErr(w, r, "together create", err)
		return
	}
	t.announceInvited(ctx, s, u, asked(s))
	writeJSON(w, http.StatusCreated, t.view(ctx, u, s))
}

// mayAsk checks that every profile of ids is one u may ask and may watch it;
// else the 403 is written and it returns false.
func (t *togetherAPI) mayAsk(w http.ResponseWriter, r *http.Request, u auth.User, it *library.Item, ids []int64) bool {
	ctx := r.Context()
	people, err := t.peopleFor(ctx, u, it)
	if err != nil {
		internalErr(w, r, "together people", err)
		return false
	}
	for _, id := range ids {
		i := slices.IndexFunc(people, func(p togetherPerson) bool { return p.ID == id })
		switch {
		case i < 0:
			writeErr(w, r, http.StatusForbidden, "Этого профиля нет среди тех, кого можно позвать")
			return false
		case !people[i].OK:
			writeErr(w, r, http.StatusForbidden, i18n.T(ctx, "Позвать «%s» нельзя: %s", people[i].Name, people[i].Reason))
			return false
		}
	}
	return true
}

// asked are the profiles of s whose invitation stands (those a new session
// asks, once each).
func asked(s together.Session) []int64 {
	var ids []int64
	for _, m := range s.Members {
		if m.Status == together.StatusInvited {
			ids = append(ids, m.UserID)
		}
	}
	return ids
}

// invitedAt is when uid was asked to s (the zero time: it is not a member).
func invitedAt(s together.Session, uid int64) time.Time {
	for _, m := range s.Members {
		if m.UserID == uid {
			return m.InvitedAt
		}
	}
	return time.Time{}
}

// announceInvited tells ids, the profiles that u has just asked to session
// s (and nobody else: not those in it already), of it.
func (t *togetherAPI) announceInvited(ctx context.Context, s together.Session, u auth.User, ids []int64) {
	if len(ids) == 0 {
		return
	}
	it := t.itemView(ctx, u, s.ItemID)
	from := events.TogetherPerson{ID: u.ID, Name: u.Name, Avatar: u.Avatar, Photo: u.Photo}
	t.publish(events.TogetherInvited, s, slices.Clone(ids), &from, &events.TogetherItem{ID: it.ID, Title: it.Title, Poster: it.Poster})
	// and by push, at once, for the ones with an app (the open ones have the banner)
	for _, id := range ids {
		if err := t.h.Notify.TogetherInvited(ctx, notify.Invitation{SessionID: s.ID, UserID: id, From: u.Name, Title: it.Title,
			InvitedAt: invitedAt(s, id)}); err != nil {
			log.Printf("api: together push to %d: %v", id, err)
		}
	}
}

// answered keeps the push of an invitation (the profile's, made at
// invitedAt) that has not gone yet from going when its profile has answered
// in the app.
func (t *togetherAPI) answered(ctx context.Context, sessionID, uid int64, invitedAt time.Time) {
	if err := t.h.Notify.TogetherAnswered(ctx, sessionID, uid, invitedAt); err != nil {
		log.Printf("api: together push of %d: %v", uid, err)
	}
}

// GET /api/me/together → [session]: the sessions the caller is in or asked
// to (an invitation lives 30 min); an app asks it when its event stream
// opens. Where there is no voice service there are none, and the database is
// not asked.
func (t *togetherAPI) list(w http.ResponseWriter, r *http.Request) {
	ctx, u := r.Context(), userOf(r)
	if t.rtc == nil {
		writeJSON(w, http.StatusOK, []togetherView{})
		return
	}
	ss, err := t.st.Active(ctx, u.ID)
	if err != nil {
		internalErr(w, r, "together list", err)
		return
	}
	out := make([]togetherView, 0, len(ss))
	for _, s := range ss {
		out = append(out, t.view(ctx, u, s))
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /api/me/together/{id} → session: for its members only.
func (t *togetherAPI) get(w http.ResponseWriter, r *http.Request) {
	s, _, ok := t.session(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, t.view(r.Context(), userOf(r), s))
}

// POST /api/me/together/{id}/join → {session, rtc: {url, token}}: the caller
// comes in (an invitation, or back after leaving) when it still may watch
// the title; rtc is where and with what to join the voice room. 409: the
// session is full; 410: the invitation is out of date.
func (t *togetherAPI) join(w http.ResponseWriter, r *http.Request) {
	s, m, ok := t.session(w, r)
	if !ok || !t.on(w, r) {
		return
	}
	ctx, u := r.Context(), userOf(r)
	it, err := t.h.Library.Item(ctx, s.ItemID)
	if errors.Is(err, library.ErrNotFound) {
		writeErr(w, r, http.StatusNotFound, "Не найдено")
		return
	}
	if err != nil {
		internalErr(w, r, "together join item", err)
		return
	}
	allowed, reason, err := t.h.allowedFor(ctx, u, it)
	if err != nil {
		internalErr(w, r, "together join access", err)
		return
	}
	if !allowed {
		writeErr(w, r, http.StatusForbidden, i18n.T(ctx, "Этот тайтл вам недоступен: %s", i18n.T(ctx, reason)))
		return
	}
	switch err := t.st.SetStatus(ctx, s.ID, u.ID, together.StatusJoined); {
	case errors.Is(err, together.ErrFull):
		writeErr(w, r, http.StatusConflict, "Сеанс заполнен")
		return
	case errors.Is(err, together.ErrExpired):
		writeErr(w, r, http.StatusGone, "Приглашение устарело")
		return
	case errors.Is(err, together.ErrNotFound), errors.Is(err, together.ErrNotMember):
		writeErr(w, r, http.StatusNotFound, "Не найдено")
		return
	case err != nil:
		internalErr(w, r, "together join", err)
		return
	}
	t.answered(ctx, s.ID, u.ID, m.InvitedAt)
	if s, err = t.st.Get(ctx, s.ID); err != nil {
		internalErr(w, r, "together join", err)
		return
	}
	token, err := together.RoomToken(t.key, t.secret, s.Room, togetherIdentity(u), u.Name, togetherTokenTTL, togetherNow())
	if err != nil {
		internalErr(w, r, "together token", err)
		return
	}
	t.announceChange(s, u)
	writeJSON(w, http.StatusOK, map[string]any{
		"session": t.view(ctx, u, s),
		"rtc":     map[string]string{"url": t.h.Network.Origin(r) + togetherRTCPrefix, "token": token},
	})
}

// POST /api/me/together/{id}/leave → 204. The others go on; the last to go
// closes the session (after two quiet minutes: a blink of the network is
// not leaving).
func (t *togetherAPI) leave(w http.ResponseWriter, r *http.Request) {
	t.setStatus(w, r, together.StatusLeft)
}

// POST /api/me/together/{id}/decline → 204: «Позже» on an invitation.
func (t *togetherAPI) decline(w http.ResponseWriter, r *http.Request) {
	t.setStatus(w, r, together.StatusDeclined)
}

func (t *togetherAPI) setStatus(w http.ResponseWriter, r *http.Request, status string) {
	s, m, ok := t.session(w, r)
	if !ok {
		return
	}
	ctx, u := r.Context(), userOf(r)
	if status == together.StatusDeclined && m.Status == together.StatusJoined {
		writeErr(w, r, http.StatusConflict, "Вы уже в сеансе")
		return
	}
	if m.Status != status {
		switch err := t.st.SetStatus(ctx, s.ID, u.ID, status); {
		case errors.Is(err, together.ErrNotFound), errors.Is(err, together.ErrNotMember):
			// a sweep took the invitation, or ended the session, since it was read
			writeErr(w, r, http.StatusNotFound, "Не найдено")
			return
		case err != nil:
			internalErr(w, r, "together "+status, err)
			return
		}
		t.answered(ctx, s.ID, u.ID, m.InvitedAt)
		if after, err := t.st.Get(ctx, s.ID); err == nil {
			t.announceChange(after, u)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/me/together/{id}/invite {users: [userId]} → 204: a joined member
// asks more profiles (the same checks as at the start; 409: no room).
func (t *togetherAPI) invite(w http.ResponseWriter, r *http.Request) {
	s, m, ok := t.session(w, r)
	if !ok {
		return
	}
	var in struct {
		Users []int64 `json:"users"`
	}
	if !decode(w, r, &in) {
		return
	}
	ctx, u := r.Context(), userOf(r)
	if m.Status != together.StatusJoined {
		writeErr(w, r, http.StatusForbidden, "Вы не в сеансе")
		return
	}
	if len(in.Users) == 0 {
		writeErr(w, r, http.StatusBadRequest, "Выберите, кого позвать")
		return
	}
	it, err := t.h.Library.Item(ctx, s.ItemID)
	if err != nil {
		internalErr(w, r, "together invite item", err)
		return
	}
	if !t.mayAsk(w, r, u, &it, in.Users) {
		return
	}
	added, err := t.st.Invite(ctx, s.ID, u.ID, in.Users)
	switch {
	case errors.Is(err, together.ErrFull):
		writeErr(w, r, http.StatusConflict, "В сеансе не больше четырёх участников")
		return
	case errors.Is(err, together.ErrNotFound), errors.Is(err, together.ErrNotMember):
		writeErr(w, r, http.StatusNotFound, "Не найдено")
		return
	case err != nil:
		internalErr(w, r, "together invite", err)
		return
	}
	after, err := t.st.Get(ctx, s.ID)
	if err != nil {
		internalErr(w, r, "together invite", err)
		return
	}
	if len(added) > 0 {
		// the ones asked now get the invitation, the others in the session the news of it
		t.announceInvited(ctx, after, u, added)
		t.publish(events.TogetherChanged, after, slices.DeleteFunc(audience(after, u.ID), func(id int64) bool { return slices.Contains(added, id) }), nil, nil)
	}
	w.WriteHeader(http.StatusNoContent)
}

// PUT /api/me/together/{id}/state {itemId, position, rate, playing, atMs,
// seq} → 200 state, or 409 with the state held when seq is not above it:
// the picture's place as the caller last put it, for a late comer or a
// client that comes back. Only a joined member puts it. A new itemId moves
// everyone on to that title: only to the next or the previous episode of
// the series playing, and only when every profile in the session may watch
// it (403 and why otherwise); a seq far above the held one is 400.
func (t *togetherAPI) putState(w http.ResponseWriter, r *http.Request) {
	s, _, ok := t.session(w, r)
	if !ok {
		return
	}
	var st together.State
	if !decode(w, r, &st) {
		return
	}
	ctx, u := r.Context(), userOf(r)
	if st.ItemID != 0 && st.ItemID != s.ItemID && !t.mayMove(w, r, s, st.ItemID) {
		return
	}
	got, err := t.st.PutState(ctx, s.ID, u.ID, st)
	switch {
	case errors.Is(err, together.ErrStale):
		writeJSON(w, http.StatusConflict, got)
	case errors.Is(err, together.ErrInvalid):
		writeErr(w, r, http.StatusBadRequest, "Неверное состояние просмотра")
	case errors.Is(err, together.ErrNotMember):
		writeErr(w, r, http.StatusForbidden, "Вы не в сеансе")
	case errors.Is(err, together.ErrNotFound):
		writeErr(w, r, http.StatusNotFound, "Не найдено")
	case err != nil:
		internalErr(w, r, "together state", err)
	default:
		writeJSON(w, http.StatusOK, got)
	}
}

// mayMove says whether session s may move on to title id, as the caller's
// put asks, and writes the refusal when it may not: the title is the next or
// the previous episode of the one playing (the caller may not drag everyone
// to any title it can see), and every profile in the session (joined, or
// asked and not yet out of date) is allowed it.
func (t *togetherAPI) mayMove(w http.ResponseWriter, r *http.Request, s together.Session, id int64) bool {
	to, ok := t.watchable(w, r, id)
	if !ok {
		return false
	}
	ctx := r.Context()
	near, err := t.neighbours(ctx, s.ItemID, to.ID)
	if err != nil {
		internalErr(w, r, "together state", err)
		return false
	}
	if !near {
		writeErr(w, r, http.StatusForbidden, "Можно перейти только к соседней серии")
		return false
	}
	for _, m := range t.st.Seated(s) {
		p, err := t.h.Users.Get(ctx, m.UserID)
		if errors.Is(err, auth.ErrNotFound) {
			continue
		}
		if err != nil {
			internalErr(w, r, "together state", err)
			return false
		}
		allowed, reason, err := t.h.allowedFor(ctx, p, to)
		if err != nil {
			internalErr(w, r, "together state access", err)
			return false
		}
		if !allowed {
			if reason == "детский профиль" {
				reason = "не подходит по возрасту" // as peopleFor says it
			}
			writeErr(w, r, http.StatusForbidden, i18n.T(ctx, "Эту серию нельзя включить: «%s» — %s", p.Name, i18n.T(ctx, reason)))
			return false
		}
	}
	return true
}

// neighbours says whether a and b are episodes of one series, one right
// after the other.
func (t *togetherAPI) neighbours(ctx context.Context, a, b int64) (bool, error) {
	for _, p := range [][2]int64{{a, b}, {b, a}} {
		next, ok, err := t.h.Progress.EpisodeAfter(ctx, p[0])
		if err != nil {
			return false, err
		}
		if ok && next == p[1] {
			return true, nil
		}
	}
	return false, nil
}

// RunTogetherSweep ends the sessions nobody is in any more and forgets the
// old invitations, every period until ctx is done; the members of a session
// it ended are told (together.ended). With presence, each round first lets go
// the members who are no longer in the voice room (TogetherPresence).
func RunTogetherSweep(ctx context.Context, st *together.Store, bus *events.Bus, presence *TogetherPresence, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if presence != nil {
				presence.Check(ctx, st, bus)
			}
			SweepTogether(ctx, st, bus)
		}
	}
}

// SweepTogether is one round of RunTogetherSweep.
func SweepTogether(ctx context.Context, st *together.Store, bus *events.Bus) {
	ended, err := st.Sweep(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("api: together sweep: %v", err)
		}
		return
	}
	for _, id := range ended {
		s, err := st.Get(ctx, id)
		if err != nil || bus == nil {
			continue
		}
		publishTogetherEnded(bus, s)
	}
}

// publishTogetherEnded tells the members of ended session s (all but those
// who declined) that it is over.
func publishTogetherEnded(bus *events.Bus, s together.Session) {
	var ids []int64
	for _, m := range s.Members {
		if m.Status != together.StatusDeclined {
			ids = append(ids, m.UserID)
		}
	}
	if len(ids) > 0 {
		bus.Publish(events.Event{Type: events.TogetherEnded, Data: events.Together{SessionID: s.ID, UserIDs: ids}})
	}
}
