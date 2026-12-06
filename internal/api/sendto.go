package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/events"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/go-chi/chi/v5"
)

// «Продолжить на TV» (sendto): a profile sends the place it is watching to
// a TV of the house; the TV shows an offer and, when «Смотреть» is pressed,
// takes the place over as its own profile's. One offer per TV, for 30 min.
// Only signed-in apps and browsers reach these routes: API keys never do
// (auth keyForbidden).

const (
	// sendtoTTL is how long an offer waits for the TV.
	sendtoTTL = 30 * time.Minute
	// sendtoTVSeen: a TV is offered when it was on within this.
	sendtoTVSeen = 30 * 24 * time.Hour
	// maxSendtoRef caps an online offer's play ref.
	maxSendtoRef = 8 << 10
)

// sendtoNow is the clock of the offers (a variable for the tests).
var sendtoNow = time.Now

// sendItem is a library title an offer carries: a movie or an episode.
type sendItem struct {
	ID int64 `json:"id"`
}

// sendOnline is an addon's title an offer carries: Ref is the x/app play
// ref (x/app/run's play.ref), the only form of it; Title and Poster are
// what the sender showed (Poster: an /api/images/ address or nothing).
type sendOnline struct {
	Addon   string `json:"addon"`
	Way     string `json:"way"`
	Kind    string `json:"kind"`
	TMDBID  int64  `json:"tmdbId"`
	Season  int    `json:"season"`
	Episode int    `json:"episode"`
	Ref     string `json:"ref"`
	Title   string `json:"title"`
	Poster  string `json:"poster"`
}

// sendOffer is what is sent: exactly one of Item and Online (the payload
// of sendto_offers).
type sendOffer struct {
	Item   *sendItem   `json:"item,omitempty"`
	Online *sendOnline `json:"online,omitempty"`
}

// sendtoProfile is a profile as the offers show it.
type sendtoProfile struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
	Photo  string `json:"photo,omitempty"`
}

func sendtoProfileOf(u auth.User) sendtoProfile {
	return sendtoProfile{ID: u.ID, Name: u.Name, Avatar: u.Avatar, Photo: u.Photo}
}

func mountSendto(r chi.Router, h *lib) {
	r.Get("/api/sendto/targets", h.sendtoTargetsList)
	r.Post("/api/sendto", h.sendtoSend)
	r.Get("/api/sendto/pending", h.sendtoPending)
	r.Post("/api/sendto/{id}/accept", h.sendtoAccept)
	r.Post("/api/sendto/{id}/decline", h.sendtoDecline)
}

// deviceLabel is how a device is named to people: its name, else its model.
func deviceLabel(d auth.DeviceInfo) string {
	if d.Name != "" {
		return d.Name
	}
	return d.Model
}

// sendtoTargets are the TVs u may send to: every TV of the server for an
// adult; for a kid only those whose profile now (the freshest session) is
// the kid's own or a Family the kid is a member of. The caller's own
// device is not one.
func (h *lib) sendtoTargets(ctx context.Context, u auth.User) ([]auth.FamilyDevice, error) {
	tvs, err := h.Sessions.TVs(ctx, sendtoNow().Add(-sendtoTVSeen))
	if err != nil {
		return nil, err
	}
	var fams []int64
	if u.IsKid {
		if fams, err = h.Users.FamiliesOf(ctx, u.ID); err != nil {
			return nil, err
		}
	}
	own, _ := auth.SessionFrom(ctx)
	out := tvs[:0]
	for _, d := range tvs {
		if own.Device.ID != "" && d.Device.ID == own.Device.ID {
			continue
		}
		if u.IsKid && d.UserID != u.ID && !slices.Contains(fams, d.UserID) {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

type sendtoTarget struct {
	DeviceKey string        `json:"deviceKey"`
	Name      string        `json:"name"`
	Model     string        `json:"model"`
	Platform  string        `json:"platform"`
	Profile   sendtoProfile `json:"profile"`
	LastSeen  time.Time     `json:"lastSeen"`
	LastUsed  *time.Time    `json:"lastUsed"`
}

// GET /api/sendto/targets → {targets}: the TVs the profile may send to,
// the one it sent to last first, then the one on most recently.
func (h *lib) sendtoTargetsList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userOf(r)
	tvs, err := h.sendtoTargets(ctx, u)
	if err != nil {
		internalErr(w, r, "sendto targets", err)
		return
	}
	used := map[string]time.Time{}
	rows, err := h.DB.QueryContext(ctx, `SELECT device_id, used_at FROM sendto_recent WHERE user_id=?`, u.ID)
	if err != nil {
		internalErr(w, r, "sendto recent", err)
		return
	}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			rows.Close()
			internalErr(w, r, "sendto recent", err)
			return
		}
		used[id] = time.UnixMilli(at).UTC()
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		internalErr(w, r, "sendto recent", err)
		return
	}
	out := []sendtoTarget{}
	for _, d := range tvs {
		t := sendtoTarget{DeviceKey: auth.DeviceKey(d.Device.ID), Name: deviceLabel(d.Device), Model: d.Device.Model,
			Platform: d.Device.Platform, LastSeen: d.LastSeen,
			Profile: sendtoProfile{ID: d.UserID, Name: d.UserName, Avatar: d.UserAvatar, Photo: d.UserPhoto}}
		if at, ok := used[d.Device.ID]; ok {
			t.LastUsed = &at
		}
		out = append(out, t)
	}
	slices.SortStableFunc(out, func(a, b sendtoTarget) int {
		var ua, ub time.Time
		if a.LastUsed != nil {
			ua = *a.LastUsed
		}
		if b.LastUsed != nil {
			ub = *b.LastUsed
		}
		if c := ub.Compare(ua); c != 0 {
			return c
		}
		return b.LastSeen.Compare(a.LastSeen)
	})
	writeJSON(w, http.StatusOK, map[string]any{"targets": out})
}

// canPlay says whether profile u (the TV's) may play what offer carries,
// and if not, why (a catalog key). A library title by the library's rules
// (allowedFor); an addon's title is never a kid's, needs an addon open to
// u (Manifest.OpenTo) and a title within u's limit (titleAllowedFor).
func (h *lib) canPlay(ctx context.Context, u auth.User, offer sendOffer) (bool, string, error) {
	if offer.Item != nil {
		it, err := h.Library.Item(ctx, offer.Item.ID)
		if err != nil {
			return false, "", err
		}
		return h.allowedFor(ctx, u, it)
	}
	o := offer.Online
	if o == nil {
		return false, "", errors.New("sendto: empty offer")
	}
	if u.IsKid {
		return false, "детскому профилю недоступно", nil
	}
	if h.AddonHooks == nil || h.AddonHooks.T == nil {
		return false, "расширение недоступно этому профилю", nil
	}
	in, err := h.AddonHooks.T.Get(ctx, o.Addon)
	if err != nil || !in.Enabled || !in.Manifest.OpenTo(u.IsAdmin) {
		return false, "расширение недоступно этому профилю", nil
	}
	ok, err := h.titleAllowedFor(ctx, u, o.Kind, o.TMDBID)
	if err != nil {
		return false, "", err
	}
	if !ok {
		return false, "не подходит по возрасту", nil
	}
	return true, "", nil
}

// msgSendtoNoRating: TMDB did not tell an addon title's rating, so whether
// the TV's profile may play it is not known.
const msgSendtoNoRating = "Не удалось проверить возрастной рейтинг: TMDB сейчас недоступен. Попробуйте позже"

// senderAddon: may u send a title of addon id to a TV? The rule of the
// addon's own x/app routes (mountAddons: never a kid; an admin, or an
// adult for an addon with access "adults"), on an addon that is installed
// and on, and one that takes a place over (declares family.adopt): else
// the refusal ("" when it may).
func (h *lib) senderAddon(ctx context.Context, u auth.User, id string) string {
	if u.IsKid {
		return msgAddonKid
	}
	if h.AddonHooks == nil || h.AddonHooks.T == nil {
		return "Это расширение вам недоступно"
	}
	in, err := h.AddonHooks.T.Get(ctx, id)
	if err != nil || !in.Enabled || !in.Manifest.OpenTo(u.IsAdmin) {
		return "Это расширение вам недоступно"
	}
	if !in.Manifest.Answers("family.adopt") {
		return "Это расширение не умеет продолжать на TV"
	}
	return ""
}

// refusedOn is the 403 text of a TV that may not play an offer.
func refusedOn(ctx context.Context, device, reason string) string {
	return i18n.T(ctx, "На «%s» нельзя: %s", device, i18n.T(ctx, reason))
}

// sendtoPoster keeps an image of the image cache, given by name or by its
// /api/images/ address, as that address; anything else is dropped.
func sendtoPoster(v string) string {
	name := strings.TrimPrefix(v, "/api/images/")
	if !library.ImageCacheName.MatchString(name) {
		return ""
	}
	return imageURL(0, "poster", name)
}

// checkOnline validates an online offer from a client (false: 400) and
// tidies its text.
func checkOnline(o *sendOnline) bool {
	o.Addon, o.Way, o.Ref = strings.TrimSpace(o.Addon), clip(o.Way, 100), strings.TrimSpace(o.Ref)
	if o.Addon == "" || len(o.Addon) > 100 || o.Ref == "" || len(o.Ref) > maxSendtoRef ||
		(o.Kind != library.KindMovie && o.Kind != library.KindSeries) || o.TMDBID < 0 || o.Season < 0 || o.Episode < 0 {
		return false
	}
	o.Title, o.Poster = clip(o.Title, 300), sendtoPoster(o.Poster)
	return true
}

func (h *lib) publishSendto(typ, deviceID string, id int64) {
	if h.Events != nil {
		h.Events.Publish(events.Event{Type: typ, Data: events.Sendto{DeviceKey: auth.DeviceKey(deviceID), ID: id}})
	}
}

// POST /api/sendto {deviceKey, item {id} | online {addon, way, kind,
// tmdbId, season, episode, ref, title, poster}, positionMs} → {id,
// deviceName, expiresAt}: the TV's offer (its previous one is replaced,
// sendto.cleared), announced to that TV alone (sendto.offered). A TV whose
// profile may not play it is refused at once (403 with the reason).
func (h *lib) sendtoSend(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceKey  string      `json:"deviceKey"`
		Item       *sendItem   `json:"item"`
		Online     *sendOnline `json:"online"`
		PositionMs int64       `json:"positionMs"`
	}
	if !decode(w, r, &in) {
		return
	}
	ctx := r.Context()
	u := userOf(r)
	if (in.Item == nil) == (in.Online == nil) {
		writeErr(w, r, http.StatusBadRequest, "Укажите что-то одно: item или online")
		return
	}
	if in.PositionMs < 0 || (in.Online != nil && !checkOnline(in.Online)) {
		writeErr(w, r, http.StatusBadRequest, "Неверный запрос")
		return
	}
	if in.Item != nil {
		it, err := h.Library.Item(ctx, in.Item.ID)
		if errors.Is(err, library.ErrNotFound) {
			writeErr(w, r, http.StatusNotFound, "Не найдено")
			return
		}
		if err != nil {
			internalErr(w, r, "sendto item", err)
			return
		}
		if ok, err := h.allowed(ctx, u, it); err != nil || !ok {
			if err != nil {
				internalErr(w, r, "sendto item access", err)
				return
			}
			writeErr(w, r, http.StatusNotFound, "Не найдено") // do not reveal hidden items
			return
		}
		if it.Kind != library.KindMovie && it.Kind != library.KindEpisode {
			writeErr(w, r, http.StatusBadRequest, "Это нельзя продолжить на TV")
			return
		}
	} else if msg := h.senderAddon(ctx, u, in.Online.Addon); msg != "" {
		writeErr(w, r, http.StatusForbidden, msg)
		return
	}
	tvs, err := h.sendtoTargets(ctx, u)
	if err != nil {
		internalErr(w, r, "sendto targets", err)
		return
	}
	i := slices.IndexFunc(tvs, func(d auth.FamilyDevice) bool {
		return in.DeviceKey != "" && auth.DeviceKey(d.Device.ID) == in.DeviceKey
	})
	if i < 0 {
		writeErr(w, r, http.StatusNotFound, "Устройство не найдено")
		return
	}
	tv := tvs[i]
	tvUser, err := h.Users.Get(ctx, tv.UserID)
	if err != nil {
		internalErr(w, r, "sendto tv profile", err)
		return
	}
	offer := sendOffer{Item: in.Item, Online: in.Online}
	ok, reason, err := h.canPlay(ctx, tvUser, offer)
	if errors.Is(err, errTMDBDown) {
		log.Printf("api: sendto check: %v", err)
		writeErr(w, r, http.StatusServiceUnavailable, msgSendtoNoRating)
		return
	}
	if err != nil {
		internalErr(w, r, "sendto check", err)
		return
	}
	name := deviceLabel(tv.Device)
	if !ok {
		writeErr(w, r, http.StatusForbidden, refusedOn(ctx, name, reason))
		return
	}
	payload, err := json.Marshal(offer)
	if err != nil {
		internalErr(w, r, "sendto payload", err)
		return
	}
	now := sendtoNow()
	expires := now.Add(sendtoTTL)
	id, old, err := h.storeOffer(ctx, tv.Device.ID, u.ID, string(payload), in.PositionMs, now, expires)
	if err != nil {
		internalErr(w, r, "sendto store", err)
		return
	}
	if old != 0 {
		h.publishSendto(events.SendtoCleared, tv.Device.ID, old)
	}
	h.publishSendto(events.SendtoOffered, tv.Device.ID, id)
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "deviceName": name, "expiresAt": expires.UTC().Truncate(time.Millisecond)})
}

// storeOffer puts the TV's one offer in place of the one it had (old: its
// id, 0 for none), drops expired offers and records that from sent to it
// (dropping the records of sends older than sendtoTVSeen).
func (h *lib) storeOffer(ctx context.Context, deviceID string, from int64, payload string, posMs int64, now, expires time.Time) (id, old int64, err error) {
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM sendto_offers WHERE expires_at <= ?`, now.UnixMilli()); err != nil {
		return 0, 0, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT id FROM sendto_offers WHERE device_id=?`, deviceID).Scan(&old); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sendto_offers WHERE device_id=?`, deviceID); err != nil {
		return 0, 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO sendto_offers(device_id, from_user_id, payload, position_ms, created_at, expires_at) VALUES(?,?,?,?,?,?)`,
		deviceID, from, payload, posMs, now.UnixMilli(), expires.UnixMilli())
	if err != nil {
		return 0, 0, err
	}
	if id, err = res.LastInsertId(); err != nil {
		return 0, 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sendto_recent(user_id, device_id, used_at) VALUES(?,?,?)
		ON CONFLICT(user_id, device_id) DO UPDATE SET used_at=excluded.used_at`, from, deviceID, now.UnixMilli()); err != nil {
		return 0, 0, err
	}
	// a send older than a TV is offered for names no TV that is still on
	if _, err := tx.ExecContext(ctx, `DELETE FROM sendto_recent WHERE used_at < ?`, now.Add(-sendtoTVSeen).UnixMilli()); err != nil {
		return 0, 0, err
	}
	return id, old, tx.Commit()
}

// storedOffer is a row of sendto_offers.
type storedOffer struct {
	ID         int64
	From       int64
	Offer      sendOffer
	PositionMs int64
	Expires    time.Time
}

// tvSession is the caller's session when it is a TV's; otherwise the
// answer (403) is written.
func tvSession(w http.ResponseWriter, r *http.Request) (auth.Session, bool) {
	ss, ok := auth.SessionFrom(r.Context())
	if !ok || !auth.IsTV(ss) || ss.Device.ID == "" {
		writeErr(w, r, http.StatusForbidden, "Это доступно только на ТВ")
		return ss, false
	}
	return ss, true
}

// offerOf is the live offer of the TV deviceID (id 0: whichever it has);
// sql.ErrNoRows when there is none. Expired offers are dropped first.
func (h *lib) offerOf(ctx context.Context, deviceID string, id int64) (storedOffer, error) {
	now := sendtoNow().UnixMilli()
	if _, err := h.DB.ExecContext(ctx, `DELETE FROM sendto_offers WHERE expires_at <= ?`, now); err != nil {
		return storedOffer{}, err
	}
	var o storedOffer
	var payload string
	var exp int64
	err := h.DB.QueryRowContext(ctx, `SELECT id, from_user_id, payload, position_ms, expires_at FROM sendto_offers
		WHERE device_id=? AND (?=0 OR id=?) AND expires_at > ?`, deviceID, id, id, now).Scan(&o.ID, &o.From, &payload, &o.PositionMs, &exp)
	if err != nil {
		return o, err
	}
	if err := json.Unmarshal([]byte(payload), &o.Offer); err != nil {
		return o, err
	}
	o.Expires = time.UnixMilli(exp).UTC()
	return o, nil
}

// GET /api/sendto/pending (a TV's session) → {offer} or 204: the TV's
// offer, unless its profile now may not play it.
func (h *lib) sendtoPending(w http.ResponseWriter, r *http.Request) {
	ss, ok := tvSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	u := userOf(r)
	o, err := h.offerOf(ctx, ss.Device.ID, 0)
	if errors.Is(err, sql.ErrNoRows) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		internalErr(w, r, "sendto pending", err)
		return
	}
	if ok, _, err := h.canPlay(ctx, u, o.Offer); err != nil || !ok {
		if err != nil && !errors.Is(err, library.ErrNotFound) {
			log.Printf("api: sendto pending %d: %v", o.ID, err) // not shown: it cannot be checked
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	from, err := h.Users.Get(ctx, o.From)
	if errors.Is(err, auth.ErrNotFound) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		internalErr(w, r, "sendto sender", err)
		return
	}
	type offerView struct {
		ID         int64         `json:"id"`
		From       sendtoProfile `json:"from"`
		Title      string        `json:"title"`
		Subtitle   string        `json:"subtitle"`
		Poster     string        `json:"poster"`
		Item       *sendItem     `json:"item,omitempty"`
		Online     *sendOnline   `json:"online,omitempty"`
		PositionMs int64         `json:"positionMs"`
		ExpiresAt  time.Time     `json:"expiresAt"`
	}
	v := offerView{ID: o.ID, From: sendtoProfileOf(from), Item: o.Offer.Item, Online: o.Offer.Online,
		PositionMs: o.PositionMs, ExpiresAt: o.Expires}
	if o.Offer.Item != nil {
		it, err := h.Library.Item(ctx, o.Offer.Item.ID)
		if err != nil {
			internalErr(w, r, "sendto pending item", err)
			return
		}
		c := h.card(ctx, auth.HistoryID(ctx), it)
		v.Title, v.Subtitle, v.Poster = c.Title, c.Subtitle, c.Poster
	} else {
		v.Title, v.Poster = o.Offer.Online.Title, o.Offer.Online.Poster
	}
	writeJSON(w, http.StatusOK, map[string]any{"offer": v})
}

// POST /api/sendto/{id}/accept (that TV's session) → {item {id} | online,
// positionMs}: «Смотреть». The TV's profile now is checked again (403 with
// the reason); a library title's place is written to the TV's history as
// of now, an addon's goes to family.adopt; the offer is gone after. Another
// TV's, an expired or an accepted offer is 404.
func (h *lib) sendtoAccept(w http.ResponseWriter, r *http.Request) {
	ss, ok := tvSession(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	ctx := r.Context()
	u := userOf(r)
	o, err := h.offerOf(ctx, ss.Device.ID, id)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, r, http.StatusNotFound, "Предложение не найдено")
		return
	}
	if err != nil {
		internalErr(w, r, "sendto accept", err)
		return
	}
	ok, reason, err := h.canPlay(ctx, u, o.Offer)
	if errors.Is(err, library.ErrNotFound) {
		writeErr(w, r, http.StatusNotFound, "Не найдено")
		return
	}
	if errors.Is(err, errTMDBDown) {
		log.Printf("api: sendto accept check: %v", err)
		writeErr(w, r, http.StatusServiceUnavailable, msgSendtoNoRating)
		return
	}
	if err != nil {
		internalErr(w, r, "sendto accept check", err)
		return
	}
	if !ok {
		writeErr(w, r, http.StatusForbidden, refusedOn(ctx, deviceLabel(ss.Device), reason))
		return
	}
	var out map[string]any
	if it := o.Offer.Item; it != nil {
		var dur int64
		files, err := h.Library.FilesOf(ctx, it.ID)
		if err != nil {
			internalErr(w, r, "sendto accept files", err)
			return
		}
		for _, f := range files {
			dur = max(dur, f.DurationMs)
		}
		if err := h.Progress.WriteAt(ctx, auth.HistoryID(ctx), it.ID, o.PositionMs, dur, sendtoNow()); err != nil {
			internalErr(w, r, "sendto accept write", err)
			return
		}
		out = map[string]any{"item": it, "positionMs": o.PositionMs}
	} else {
		on := o.Offer.Online
		sec := float64(o.PositionMs) / 1000
		who := addonkit.User{ID: u.ID, UID: u.UID, Name: u.Name, IsAdmin: u.IsAdmin, IsKid: u.IsKid, Lang: i18n.FromContext(ctx),
			MaxRating: ratingLimit(u), MaxHeight: remoteMaxHeight(&h.Deps, r), History: addonHistory(ctx)}
		err := h.AddonHooks.FamilyAdopt(ctx, on.Addon, who, addonkit.FamilyAdoptRequest{Kind: on.Kind, TMDBID: on.TMDBID,
			Season: on.Season, Episode: on.Episode, PositionSec: &sec, Ref: on.Ref})
		var refusal *addons.HookRefusal
		if errors.As(err, &refusal) {
			writeErr(w, r, http.StatusConflict, refusal.Message)
			return
		}
		if err != nil {
			log.Printf("api: sendto accept %d: %v", o.ID, err)
			writeErr(w, r, http.StatusBadGateway, "Расширение не ответило")
			return
		}
		out = map[string]any{"online": on, "positionMs": o.PositionMs}
	}
	if h.dropOffer(ctx, ss.Device.ID, o.ID) {
		h.publishSendto(events.SendtoCleared, ss.Device.ID, o.ID)
	}
	writeJSON(w, http.StatusOK, out)
}

// dropOffer deletes offer id of the TV deviceID; true when it was there.
func (h *lib) dropOffer(ctx context.Context, deviceID string, id int64) bool {
	res, err := h.DB.ExecContext(ctx, `DELETE FROM sendto_offers WHERE id=? AND device_id=?`, id, deviceID)
	if err != nil {
		log.Printf("api: sendto drop %d: %v", id, err) // it expires on its own
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// POST /api/sendto/{id}/decline (that TV's session) → 204: «Не сейчас».
func (h *lib) sendtoDecline(w http.ResponseWriter, r *http.Request) {
	ss, ok := tvSession(w, r)
	if !ok {
		return
	}
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	if h.dropOffer(r.Context(), ss.Device.ID, id) {
		h.publishSendto(events.SendtoCleared, ss.Device.ID, id)
	}
	w.WriteHeader(http.StatusNoContent)
}
