package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/go-chi/chi/v5"
)

// Sign-in on a TV by QR code (auth.Pairings). The TV starts a request and
// polls it without a session; a signed-in profile looks the code up and
// approves or denies it (the phone app with its Bearer token, or the web
// page /pair?code=… the phone's camera opens). The TV's token is the native
// token of POST /api/auth/token, for the approved profile.
//
// Who may approve for whom is pairRule (pairing_rules.go): every profile
// signs a TV in to itself (a kid too: it only gets the kid profile on the
// TV); an admin may sign it in to any profile (setting up a kid's TV); a
// Family is opened by its adult members and by an admin, never by a kid. A
// profile without a password is refused for a TV that asked from outside the
// home network: its native token would not work there anyway (auth.Guard).
//
// A request may be bound to a profile (pair/start's userId: a TV that is
// already signed in switches profile): lookup then offers that one only and
// approve signs the TV in to it, whatever an older app sends in userId.
type pairingAPI struct {
	pairs    *auth.Pairings
	users    *auth.Store
	net      *auth.Network
	throttle *auth.Throttle
	serverID string
	me       *authAPI // the /api/me shape of the TV's answer
}

// pairPollInterval is how often the TV is asked to poll, in seconds.
const pairPollInterval = 2

// pairBusyRetry: Retry-After of a start refused for too many open requests.
const pairBusyRetry = 30 * time.Second

const (
	msgPairGone    = "Код не найден или устарел"
	msgPairBusy    = "Слишком много открытых запросов на вход. Попробуйте через минуту"
	msgPairDenied  = "Вход отклонён"
	msgPairExpired = "Код устарел"
	msgPairKid     = "Детский профиль может подтвердить вход только в свой профиль"
	msgPairBadUser = "Нет такого профиля"
	// pairRule's refusal of a kid; its other refusals name a profile, and are
	// literals there, so that the catalog test checks their verbs
	msgPairKidFamily = "Детский профиль не может открыть «Семью»"
)

// mountPairing mounts /api/auth/pair/*: start and poll are open, lookup,
// approve, deny and hint-seen need a session (guard).
func mountPairing(r chi.Router, deps Deps, guard *auth.Guard, requestsOpen func(context.Context) bool) {
	th := deps.Throttle
	if th == nil {
		th = auth.NewThrottle()
	}
	p := &pairingAPI{
		pairs: auth.NewPairings(deps.DB, deps.Sessions), users: deps.Users, net: deps.Network, throttle: th, serverID: deps.ServerID,
		me: &authAPI{users: deps.Users, sessions: deps.Sessions, net: deps.Network,
			libraryOnly: deps.LibraryOnly || libraryEdition, requestsOpen: requestsOpen},
	}
	r.Post("/api/auth/pair/start", p.start)
	r.Post("/api/auth/pair/poll", p.poll)
	r.Group(func(r chi.Router) {
		r.Use(guard.Require)
		r.Post("/api/auth/pair/lookup", p.lookup)
		r.Post("/api/auth/pair/approve", p.approve)
		r.Post("/api/auth/pair/deny", p.deny)
		r.Post("/api/auth/pair/hint-seen", p.hintSeen)
	})
}

func (p *pairingAPI) start(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Device deviceBody `json:"device"`
		UserID int64      `json:"userId"` // the profile the TV asks to sign in as (0: none)
	}
	if !decode(w, r, &in) {
		return
	}
	if !checkDevice(w, r, in.Device) {
		return
	}
	if in.UserID != 0 { // Start does not check: only a person's profile can be asked for
		t, err := p.users.GetPerson(r.Context(), in.UserID)
		if errors.Is(err, auth.ErrNotFound) || (err == nil && t.Service) {
			writeErr(w, r, http.StatusBadRequest, msgPairBadUser)
			return
		}
		if err != nil {
			internalErr(w, r, "pair start", err)
			return
		}
	}
	st, err := p.pairs.Start(r.Context(), in.Device.info(), p.net.ClientKey(r), !p.net.IsTrusted(r), in.UserID)
	if errors.Is(err, auth.ErrPairingBusy) {
		w.Header().Set("Retry-After", strconv.Itoa(int(pairBusyRetry/time.Second)))
		writeErr(w, r, http.StatusTooManyRequests, msgPairBusy)
		return
	}
	if err != nil {
		internalErr(w, r, "pair start", err)
		return
	}
	q := url.Values{"code": {st.Code}}
	if p.serverID != "" {
		q.Set("sid", p.serverID)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"code":      st.Code,
		"secret":    st.Secret,
		"expiresAt": st.ExpiresAt.UTC().Format(time.RFC3339),
		"interval":  pairPollInterval,
		"url":       p.net.Origin(r) + "/pair?" + q.Encode(),
		"serverId":  p.serverID,
	})
}

func (p *pairingAPI) poll(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Secret string `json:"secret"`
	}
	if !decode(w, r, &in) {
		return
	}
	key := "pair:poll:" + p.net.ClientKey(r)
	if wait := p.throttle.Wait(key); wait > 0 {
		tooMany(w, r, wait)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	res, err := p.pairs.Poll(r.Context(), in.Secret)
	if errors.Is(err, auth.ErrPairingGone) {
		p.throttle.Fail(key) // a guessed secret
		writeJSON(w, http.StatusGone, map[string]string{"status": auth.PairExpired, "error": i18n.Localize(r.Context(), msgPairExpired)})
		return
	}
	if err != nil {
		internalErr(w, r, "pair poll", err)
		return
	}
	exp := res.ExpiresAt.UTC().Format(time.RFC3339)
	switch res.Status {
	case auth.PairPending:
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "expiresAt": exp, "interval": pairPollInterval})
	case auth.PairDone:
		log.Printf("auth: a device signed in to profile %d by QR from %s", res.User.ID, p.net.ClientKey(r))
		writeJSON(w, http.StatusOK, map[string]any{"status": "approved", "token": res.Token, "user": p.me.meOf(r, res.User)})
	case auth.PairDenied:
		writeJSON(w, http.StatusGone, map[string]string{"status": "denied", "error": i18n.Localize(r.Context(), msgPairDenied)})
	default:
		writeJSON(w, http.StatusGone, map[string]string{"status": auth.PairExpired, "error": i18n.Localize(r.Context(), msgPairExpired)})
	}
}

// codeKeys are the throttle keys of a profile trying codes: the address
// and the profile (codes are short, guesses must stay slow).
func (p *pairingAPI) codeKeys(r *http.Request, u auth.User) []string {
	return []string{"pair:code:" + p.net.ClientKey(r), fmt.Sprintf("pair:code:user:%d", u.ID)}
}

// open looks the code of a signed-in request up, answering for it when it
// is throttled or not open (ok false).
func (p *pairingAPI) open(w http.ResponseWriter, r *http.Request, code string) (auth.PairingInfo, bool) {
	keys := p.codeKeys(r, userOf(r))
	if wait := p.throttle.Wait(keys...); wait > 0 {
		tooMany(w, r, wait)
		return auth.PairingInfo{}, false
	}
	info, err := p.pairs.Lookup(r.Context(), code)
	if errors.Is(err, auth.ErrPairingGone) {
		p.throttle.Fail(keys...)
		writeErr(w, r, http.StatusNotFound, msgPairGone)
		return auth.PairingInfo{}, false
	}
	if err != nil {
		internalErr(w, r, "pair lookup", err)
		return auth.PairingInfo{}, false
	}
	return info, true
}

type pairCode struct {
	Code   string `json:"code"`
	UserID int64  `json:"userId"` // approve: the profile to sign in (0: the caller's)
}

func (p *pairingAPI) lookup(w http.ResponseWriter, r *http.Request) {
	var in pairCode
	if !decode(w, r, &in) {
		return
	}
	info, ok := p.open(w, r, in.Code)
	if !ok {
		return
	}
	ctx, u := r.Context(), userOf(r)
	out := map[string]any{
		"code":      auth.NormalizePairingCode(in.Code),
		"device":    map[string]string{"name": info.Device.Name, "model": info.Device.Model, "version": info.Device.Version},
		"remote":    info.Remote,
		"createdAt": info.CreatedAt.UTC().Format(time.RFC3339),
		"expiresAt": info.ExpiresAt.UTC().Format(time.RFC3339),
	}
	if info.TargetID != 0 {
		t, err := p.users.GetPerson(ctx, info.TargetID)
		if errors.Is(err, auth.ErrNotFound) { // deleted a moment ago: the request ends with it
			writeErr(w, r, http.StatusNotFound, msgPairGone)
			return
		}
		if err != nil {
			internalErr(w, r, "pair lookup", err)
			return
		}
		out["target"] = pairTargetOf(t)
	}
	choices, selected, err := p.choices(ctx, u, info)
	if errors.Is(err, auth.ErrNotFound) {
		writeErr(w, r, http.StatusNotFound, msgPairGone)
		return
	}
	if err != nil {
		internalErr(w, r, "pair lookup", err)
		return
	}
	hint, err := p.hint(ctx, u, info)
	if err != nil {
		internalErr(w, r, "pair lookup", err)
		return
	}
	out["choices"], out["selected"], out["hint"] = choices, selected, hint
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// hintSeen records that u's app showed the «create a Family» hint (lookup's
// "hint"): lookup itself never does, so that an app that cannot show it does
// not use it up.
func (p *pairingAPI) hintSeen(w http.ResponseWriter, r *http.Request) {
	err := p.users.MarkFamilyHintSeen(r.Context(), userOf(r).ID)
	if errors.Is(err, auth.ErrNotFound) { // deleted a moment ago, with its session
		writeErr(w, r, http.StatusNotFound, "Профиль не найден")
		return
	}
	if err != nil {
		internalErr(w, r, "pair hint-seen", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (p *pairingAPI) approve(w http.ResponseWriter, r *http.Request) {
	var in pairCode
	if !decode(w, r, &in) {
		return
	}
	u := userOf(r)
	// the code first: its guesses are throttled whatever else is asked
	info, ok := p.open(w, r, in.Code)
	if !ok {
		return
	}
	target, ok := p.approveTarget(w, r, u, in.UserID, info)
	if !ok {
		return
	}
	reason, msg, err := pairRule(r.Context(), p.users, u, target, info.Remote)
	if err != nil {
		internalErr(w, r, "pair approve", err)
		return
	}
	if reason != "" {
		if reason == reasonRemotePasswordless {
			w.Header().Set("X-Vault-Error", "remote-passwordless")
		}
		writeErr(w, r, http.StatusForbidden, msg)
		return
	}
	err = p.pairs.Approve(r.Context(), in.Code, target.ID, u.ID)
	if errors.Is(err, auth.ErrPairingGone) { // decided or expired a moment ago
		writeErr(w, r, http.StatusNotFound, msgPairGone)
		return
	}
	if err != nil {
		internalErr(w, r, "pair approve", err)
		return
	}
	log.Printf("auth: profile %d approved a QR sign-in for profile %d", u.ID, target.ID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "userId": target.ID})
}

// approveTarget is the profile u's approval of the request signs the TV in
// to; false: the answer is written. A bound request signs in the profile it
// is bound to (picked 0 or that one: an app that does not know of binding
// sends 0); another is 409. An unbound one signs in the picked profile (0:
// u itself), never a managed account.
func (p *pairingAPI) approveTarget(w http.ResponseWriter, r *http.Request, u auth.User, picked int64, info auth.PairingInfo) (auth.User, bool) {
	ctx := r.Context()
	if info.TargetID == 0 {
		if picked == 0 || picked == u.ID {
			return u, true
		}
		t, err := p.users.GetPerson(ctx, picked) // never a managed account
		if err != nil {
			storeErr(w, r, err)
			return auth.User{}, false
		}
		return t, true
	}
	t, err := p.users.GetPerson(ctx, info.TargetID)
	if errors.Is(err, auth.ErrNotFound) { // deleted a moment ago: the request ends with it
		writeErr(w, r, http.StatusNotFound, msgPairGone)
		return auth.User{}, false
	}
	if err != nil {
		internalErr(w, r, "pair approve", err)
		return auth.User{}, false
	}
	if picked != 0 && picked != t.ID {
		writeErr(w, r, http.StatusConflict, i18n.T(ctx, "Телевизор ждёт вход в «%s»", t.Name))
		return auth.User{}, false
	}
	return t, true
}

func (p *pairingAPI) deny(w http.ResponseWriter, r *http.Request) {
	var in pairCode
	if !decode(w, r, &in) {
		return
	}
	if _, ok := p.open(w, r, in.Code); !ok {
		return
	}
	err := p.pairs.Deny(r.Context(), in.Code, userOf(r).ID)
	if errors.Is(err, auth.ErrPairingGone) {
		writeErr(w, r, http.StatusNotFound, msgPairGone)
		return
	}
	if err != nil {
		internalErr(w, r, "pair deny", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
