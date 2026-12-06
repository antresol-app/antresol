package api

import (
	"encoding/base64"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/notify"
	"github.com/go-chi/chi/v5"
)

// Push for the apps (internal/notify), always for the calling profile, a
// kid's too (what a kid hears is the topics' business, not the device's):
//
//   - POST /api/me/push/device {platform, token, key, lang}: the app of this
//     session asks to be told by push; key is 32 bytes in base64 (standard)
//     that the app made and keeps, the messages are encrypted with it.
//     Answers {kid}. Only a native app's session may (a browser's: 400): the
//     device goes with its session. A second call replaces the first.
//     lang is "ru" or "en", else the profile's language is used.
//   - DELETE /api/me/push/device: this session's device is let go (204, also
//     when it has none); DELETE /api/me/push/devices/{kid}: one of the
//     profile's devices by its kid (204; another profile's: 404).
//   - PUT /api/me/push/topics {topics: [{topic, on}]}: the profile's push
//     topics alone, for an app that knows nothing of the letters: the topics
//     it lists are changed (those the profile may turn on), no other, and the
//     address, the letters' topics and the quiet hours are left as they are
//     (PUT /api/me/notify replaces the whole object). Answers the push
//     object of GET /api/me/notify ({devices, topics}). A kid's are its
//     admin's to set (403), as the letters' are.
//   - GET /api/me/push/config: {enabled, poll}: enabled is a relay that
//     carries messages to the phones; poll is always true, an app without
//     Google's services fetches its messages with /api/me/push/feed.
//   - GET /api/me/push/feed?after=<id>: {items: [{id, message, createdAt}],
//     badge}: the messages that wait for this session's poll device after
//     that id, the oldest first, at most notify.MaxFeed (the app asks again
//     from the last id); only those made since the device was registered (a
//     new install starts clean); no items for a session without a poll
//     device.
//   - GET /api/me/badge: {count}, the number on the app icon; POST
//     /api/me/badge/seen {itemId} (the app played the title), {group} (the
//     notification was opened) or {topic} (the page that shows the events of
//     a topic was opened: «my requests», the downloads; every event of the
//     caller's in that topic) marks what it tells as seen; exactly one of
//     the three; 204.
func mountPush(r chi.Router, h *lib) {
	r.Post("/api/me/push/device", h.pushRegister)
	r.Delete("/api/me/push/device", h.pushUnregister)
	r.Delete("/api/me/push/devices/{kid}", h.pushUnregisterKid)
	r.Put("/api/me/push/topics", h.kidLockedNotify(h.savePushTopics))
	r.Get("/api/me/push/config", h.pushConfig)
	r.Get("/api/me/push/feed", h.pushFeed)
	r.Get("/api/me/badge", h.badge)
	r.Post("/api/me/badge/seen", h.badgeSeen)
}

// sessionHash is the hash the sessions table (and so push_devices) knows
// the caller's session by; "" for a request with no session token (an API
// key).
func sessionHash(r *http.Request) string {
	tok := auth.TokenFrom(r.Context())
	if tok == "" {
		return ""
	}
	return auth.TokenHash(tok)
}

// pushLangOf is the language an app names for its messages: "ru" or "en",
// else "" (the profile's).
func pushLangOf(s string) string {
	switch s = strings.TrimSpace(s); s {
	case i18n.RU, i18n.EN:
		return s
	}
	return ""
}

func (h *lib) pushRegister(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Platform string `json:"platform"`
		Token    string `json:"token"`
		Key      string `json:"key"`
		Lang     string `json:"lang"`
	}
	if !decode(w, r, &in) {
		return
	}
	sess, _ := auth.SessionFrom(r.Context())
	hash := sessionHash(r)
	if sess.Kind != auth.KindNative || hash == "" {
		writeErr(w, r, http.StatusBadRequest, "Push-уведомления включаются только в приложении")
		return
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.Key))
	if err != nil {
		key = nil // refused below as a key of the wrong length
	}
	kid, err := h.Notify.RegisterPush(r.Context(), hash, userOf(r).ID, notify.PushDevice{
		Platform: in.Platform, Token: in.Token, Key: key, Lang: pushLangOf(in.Lang)})
	switch {
	case err == nil:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"kid": kid})
	case errors.Is(err, notify.ErrBadPlatform):
		writeErr(w, r, http.StatusBadRequest, "Неизвестная платформа push-уведомлений")
	case errors.Is(err, notify.ErrBadKey):
		writeErr(w, r, http.StatusBadRequest, "Ключ push-уведомлений — 32 байта в base64")
	case errors.Is(err, notify.ErrBadPushToken):
		writeErr(w, r, http.StatusBadRequest, "Не указан токен push-уведомлений или он слишком длинный")
	case errors.Is(err, auth.ErrNotFound):
		writeErr(w, r, http.StatusNotFound, "Профиль не найден")
	default:
		internalErr(w, r, "push register", err)
	}
}

func (h *lib) pushUnregister(w http.ResponseWriter, r *http.Request) {
	if hash := sessionHash(r); hash != "" {
		if err := h.Notify.UnregisterPush(r.Context(), hash); err != nil {
			internalErr(w, r, "push unregister", err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *lib) pushUnregisterKid(w http.ResponseWriter, r *http.Request) {
	devs, err := h.Notify.PushDevices(r.Context(), userOf(r).ID)
	if err != nil {
		internalErr(w, r, "push devices", err)
		return
	}
	i := slices.IndexFunc(devs, func(d notify.PushDevice) bool { return d.Kid == chi.URLParam(r, "kid") })
	if i < 0 {
		writeErr(w, r, http.StatusNotFound, "Устройство не найдено")
		return
	}
	if err := h.Notify.UnregisterPush(r.Context(), devs[i].SessionToken); err != nil {
		internalErr(w, r, "push unregister", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *lib) savePushTopics(w http.ResponseWriter, r *http.Request, uid int64) {
	var in struct {
		Topics []notify.PushTopic `json:"topics"`
	}
	if !decode(w, r, &in) {
		return
	}
	u, err := h.Users.Get(r.Context(), uid)
	if err != nil {
		storeErr(w, r, err)
		return
	}
	p, err := h.Notify.SetPush(r.Context(), u, in.Topics)
	if err != nil {
		internalErr(w, r, "save push topics", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, p)
}

func (h *lib) pushConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Enabled bool `json:"enabled"`
		Poll    bool `json:"poll"`
	}{Enabled: h.Notify.Relay != nil, Poll: true})
}

func (h *lib) pushFeed(w http.ResponseWriter, r *http.Request) {
	ctx, uid := r.Context(), userOf(r).ID
	var after int64
	if s := r.URL.Query().Get("after"); s != "" {
		var err error
		if after, err = strconv.ParseInt(s, 10, 64); err != nil || after < 0 {
			writeErr(w, r, http.StatusBadRequest, "Неверный id")
			return
		}
	}
	devs, err := h.Notify.PushDevices(ctx, uid)
	if err != nil {
		internalErr(w, r, "push devices", err)
		return
	}
	items := []notify.FeedItem{}
	hash := sessionHash(r)
	if i := slices.IndexFunc(devs, func(d notify.PushDevice) bool {
		return hash != "" && d.Platform == notify.PushPoll && d.SessionToken == hash
	}); i >= 0 {
		if items, err = h.Notify.PushFeed(ctx, uid, after, devs[i].CreatedAt); err != nil {
			internalErr(w, r, "push feed", err)
			return
		}
	}
	n, err := h.Notify.Badge(ctx, uid)
	if err != nil {
		internalErr(w, r, "badge", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Items []notify.FeedItem `json:"items"`
		Badge int               `json:"badge"`
	}{items, n})
}

func (h *lib) badge(w http.ResponseWriter, r *http.Request) {
	n, err := h.Notify.Badge(r.Context(), userOf(r).ID)
	if err != nil {
		internalErr(w, r, "badge", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]int{"count": n})
}

func (h *lib) badgeSeen(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ItemID int64  `json:"itemId"`
		Group  string `json:"group"`
		Topic  string `json:"topic"`
	}
	if !decode(w, r, &in) {
		return
	}
	group, topic := strings.TrimSpace(in.Group), strings.TrimSpace(in.Topic)
	given := 0
	for _, ok := range []bool{in.ItemID != 0, group != "", topic != ""} {
		if ok {
			given++
		}
	}
	if in.ItemID < 0 || given != 1 || len(topic) > maxSeenTopic {
		writeErr(w, r, http.StatusBadRequest, "Укажите одно из трёх: itemId, group или topic")
		return
	}
	var err error
	switch {
	case in.ItemID > 0:
		err = h.Notify.SeenItem(r.Context(), userOf(r).ID, in.ItemID)
	case group != "":
		err = h.Notify.SeenGroup(r.Context(), userOf(r).ID, group)
	default:
		err = h.Notify.SeenTopic(r.Context(), userOf(r).ID, topic)
	}
	if err != nil {
		internalErr(w, r, "badge seen", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// maxSeenTopic is the longest topic a client may name in badge/seen.
const maxSeenTopic = 200
