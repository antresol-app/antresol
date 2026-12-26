package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/channels"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/iptv"
	"github.com/go-chi/chi/v5"
)

// «ТВ»: external IPTV sources, their editor, sets and devices (admin,
// /api/tv/…). Secrets (a source's URL, an Xtream password) are written
// here and never read back: answers carry iptv.Mask of them only.

type iptvAdmin struct {
	ca       *channelsAPI
	svc      *iptv.Service
	sessions *auth.Sessions
	// links: IPTV links may be made (Deps.IPTV)
	links bool
}

func mountIPTVAdmin(r chi.Router, a *iptvAdmin) {
	r.Post("/api/channels/opened", a.opened) // any profile: «ТВ» opened
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAdmin, a.ca.changesView)
		r.Get("/api/tv/sources", a.sources)
		r.Post("/api/tv/sources", a.createSource)
		r.Put("/api/tv/sources/{id}", a.updateSource)
		r.Delete("/api/tv/sources/{id}", a.deleteSource)
		r.Post("/api/tv/sources/{id}/refresh", a.refreshSource(false))
		r.Post("/api/tv/sources/{id}/confirm", a.refreshSource(true))
		r.Post("/api/tv/sources/{id}/reject", a.rejectDrop)
		r.Get("/api/tv/sources/{id}/channels", a.sourceChannels)
		r.Put("/api/tv/sources/{id}/members/{memberId}/variant", a.setVariant)
		r.Post("/api/tv/epg/{id}/refresh", a.refreshEPG)
		r.Get("/api/tv/epg/search", a.epgSearch)
		r.Patch("/api/tv/channels", a.patchChannels)
		r.Patch("/api/tv/groups", a.patchGroup)
		r.Put("/api/tv/channels/{id}/epg", a.bindEPG)
		r.Delete("/api/tv/channels/{id}/epg", a.unbindEPG)
		r.Get("/api/tv/categories", a.categories)
		r.Post("/api/tv/categories/retry", a.retryCategories)
		r.Get("/api/tv/sets", a.sets)
		r.Post("/api/tv/sets", a.saveSet)
		r.Put("/api/tv/sets/{id}", a.saveSet)
		r.Delete("/api/tv/sets/{id}", a.deleteSet)
		r.Get("/api/tv/devices", a.devices)
		r.Put("/api/tv/devices/assign", a.assign)
		r.Post("/api/tv/links", a.createLink)
		r.Delete("/api/tv/links/{linkId}", a.deleteLink)
		r.Get("/api/tv/settings", a.settings)
		r.Put("/api/tv/settings", a.putSettings)
	})
}

// Messages of the admin API.
const (
	msgSourceNotFound = "Источник каналов не найден"
	msgBadSourceURL   = "Укажите адрес плейлиста: http:// или https://"
	msgBadEPGURL      = "Укажите адрес телепрограммы: http:// или https://"
	msgXtreamOff      = "Xtream выключен в настройках ТВ"
	msgXtreamFields   = "Укажите сервер, логин и пароль Xtream"
	msgBadInterval    = "Интервал обновления: выключено, 6, 12, 24 часа или 3 дня"
	msgSourceName     = "Укажите название источника"
	msgNoChannels     = "Выберите каналы"
	msgOneNumber      = "Номер задаётся одному каналу"
	msgSetNotFound    = "Набор не найден"
	msgLinkNotFound   = "Ссылка не найдена"
	msgSetName        = "Укажите название набора"
	msgUnknownProfile = "Профиль не найден"
	msgUnknownDevice  = "Устройство не найдено"
	msgGuideNotFound  = "Телепрограмма не найдена"
	msgLinksOff       = "IPTV-ссылки выключены на этом сервере"
	msgExternalEdit   = "Внешний канал меняется в редакторе источников"
	msgBadLangs       = "Языки — коды ISO 639-1"
	msgNoMember       = "Канал не найден в этом плейлисте"
	msgVariantSelf    = "Канал не может быть вариантом самого себя"
)

// Why codes: what the web localizes (whyText carries the text).
var whyCodes = map[string]string{
	iptv.WhyAdult:         "preset-adult",
	iptv.WhyTimeshift:     "preset-timeshift",
	iptv.WhySourceDefault: "source-default",
	iptv.WhyManual:        "manual",
	iptv.WhyVariant:       "preset-variant",
	iptv.WhyLanguage:      "preset-language",
}

func whyCode(w string) string {
	if c, ok := whyCodes[w]; ok {
		return c
	}
	return ""
}

var refreshIntervals = []int{0, 6, 12, 24, 72}

func optTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// ---- sources ----

type presetsJSON struct {
	Timeshift bool `json:"timeshift"`
	Adult     bool `json:"adult"`
	Variants  bool `json:"variants"`
}

// presetsBody: a client that does not know a preset keeps it (absent).
type presetsBody struct {
	Timeshift bool  `json:"timeshift"`
	Adult     bool  `json:"adult"`
	Variants  *bool `json:"variants"`
}

type xtreamJSON struct {
	Server string `json:"server"`
	User   string `json:"user"`
}

type countsJSON struct {
	Total  int `json:"total"`
	Shown  int `json:"shown"`
	Hidden int `json:"hidden"`
	New    int `json:"new"`
}

type epgURLJSON struct {
	ID            int64      `json:"id"`
	URL           string     `json:"url"` // masked
	Auto          bool       `json:"auto"`
	Position      int        `json:"position"`
	RefreshHours  int        `json:"refreshHours"`
	RefreshOnOpen bool       `json:"refreshOnOpen"`
	LastOK        *time.Time `json:"lastOk"`
	LastTry       *time.Time `json:"lastTry"`
	LastError     string     `json:"lastError"`
	Matched       int        `json:"matched"`
}

type sourceJSON struct {
	ID            int64        `json:"id"`
	Name          string       `json:"name"`
	Kind          string       `json:"kind"`
	URL           string       `json:"url"` // masked, "" for xtream
	Xtream        *xtreamJSON  `json:"xtream"`
	DefaultShown  *bool        `json:"defaultShown"`
	HideURLs      bool         `json:"hideUrls"`
	Presets       presetsJSON  `json:"presets"`
	RefreshHours  int          `json:"refreshHours"`
	RefreshOnOpen bool         `json:"refreshOnOpen"`
	Position      int          `json:"position"`
	Profiles      []int64      `json:"profiles"`
	Langs         []string     `json:"langs"`
	LastOK        *time.Time   `json:"lastOk"`
	LastTry       *time.Time   `json:"lastTry"`
	LastError     string       `json:"lastError"`
	PendingDrop   int          `json:"pendingDrop"`
	Counts        countsJSON   `json:"counts"`
	EPG           []epgURLJSON `json:"epg"`
}

// newWindow: an entry first seen within it, after the source's first
// import, is «new».
const newWindow = 7 * 24 * time.Hour

func isNew(m iptv.Member, firstImport, now time.Time) bool {
	return m.FirstSeen.After(firstImport) && now.Sub(m.FirstSeen) < newWindow
}

func firstImport(ms []iptv.Member) time.Time {
	var t time.Time
	for _, m := range ms {
		if !m.FirstSeen.IsZero() && (t.IsZero() || m.FirstSeen.Before(t)) {
			t = m.FirstSeen
		}
	}
	return t
}

func (a *iptvAdmin) sourceJSON(ctx context.Context, src iptv.Source) (sourceJSON, error) {
	j := sourceJSON{ID: src.ID, Name: src.Name, Kind: src.Kind, DefaultShown: src.DefaultShown, HideURLs: src.HideURLs,
		Presets: presetsJSON{src.PresetTimeshift, src.PresetAdult, src.PresetVariants}, RefreshHours: src.RefreshHours, RefreshOnOpen: src.RefreshOnOpen,
		Position: src.Position, Profiles: src.Profiles, LastOK: optTime(src.LastOK), LastTry: optTime(src.LastTry),
		LastError: i18n.Localize(ctx, src.LastErr), PendingDrop: src.PendingDrop, EPG: []epgURLJSON{}}
	if j.Profiles == nil {
		j.Profiles = []int64{}
	}
	if j.Langs = src.Langs; j.Langs == nil {
		j.Langs = []string{}
	}
	if src.Kind == iptv.KindXtream {
		j.Xtream = &xtreamJSON{Server: iptv.StripCreds(src.XtreamServer), User: src.XtreamUser}
		if j.Xtream.Server == "<invalid url>" {
			j.Xtream.Server = iptv.Mask(src.XtreamServer)
		}
	} else if raw, err := a.svc.Seal.Open(src.URLEnc); err == nil {
		j.URL = iptv.Mask(raw)
	} else {
		j.URL = "***"
	}
	ms, err := a.svc.Store.Members(ctx, src.ID)
	if err != nil {
		return j, err
	}
	first, now := firstImport(ms), time.Now()
	matched := map[int64]int{}
	for _, m := range ms {
		if !m.Present {
			continue
		}
		j.Counts.Total++
		if m.Shown {
			j.Counts.Shown++
		} else {
			j.Counts.Hidden++
		}
		if isNew(m, first, now) {
			j.Counts.New++
		}
		if m.EPGID != "" {
			matched[m.EPGURLID]++
		}
	}
	es, err := a.svc.Store.EPGURLs(ctx, src.ID)
	if err != nil {
		return j, err
	}
	for _, e := range es {
		raw, err := a.svc.Seal.Open(e.URLEnc)
		masked := "***"
		if err == nil {
			masked = iptv.Mask(raw)
		}
		n := matched[e.ID]
		if len(es) == 1 {
			n += matched[0]
		}
		j.EPG = append(j.EPG, epgURLJSON{ID: e.ID, URL: masked, Auto: e.Auto, Position: e.Position, RefreshHours: e.RefreshHours,
			RefreshOnOpen: e.RefreshOnOpen, LastOK: optTime(e.LastOK), LastTry: optTime(e.LastTry), LastError: i18n.Localize(ctx, e.LastErr), Matched: n})
	}
	return j, nil
}

// categoriesJSON: how far the AI helper is with the external channels'
// categories (iptv.CategoryProgress).
type categoriesJSON struct {
	Done  int `json:"done"`
	Total int `json:"total"`
	// Aside: channels it could not answer for (asked again later).
	Aside   int    `json:"aside"`
	Stopped string `json:"stopped"` // "", answer|noAnswer|limit|key|unavailable
	Running bool   `json:"running"`
}

// categoryProgress: nil when no model is there for the categories.
func (a *iptvAdmin) categoryProgress(ctx context.Context) (*categoriesJSON, error) {
	p, ok, err := a.svc.CategoryProgress(ctx)
	if !ok || err != nil {
		return nil, err
	}
	return &categoriesJSON{Done: p.Done, Total: p.Total, Aside: p.Aside, Stopped: p.Stopped, Running: p.Running}, nil
}

// askModel goes on with the model's work in the background.
func (a *iptvAdmin) askModel(ctx context.Context) {
	bg := context.WithoutCancel(ctx)
	go func() {
		a.svc.Categorize(bg)
		a.svc.AskVariants(bg)
	}()
}

// tryNow: the admin acted by hand, so a model sitting out after a failure is
// asked again.
func (a *iptvAdmin) tryNow() {
	aiRuntimeFor(a.svc.Store.DB).thaw()
}

// POST /api/tv/categories/retry: the pause after a failure ends and what was
// set aside is asked again; 202 {categories}.
func (a *iptvAdmin) retryCategories(w http.ResponseWriter, r *http.Request) {
	a.tryNow()
	a.svc.RetryAI()
	p, err := a.categoryProgress(r.Context())
	if err != nil {
		internalErr(w, r, "iptv categories", err)
		return
	}
	if p != nil {
		p.Running, p.Aside = true, 0
		a.askModel(r.Context())
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"categories": p})
}

// GET /api/tv/sources: {sources, xtreamEnabled, categories?}
func (a *iptvAdmin) sources(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	srcs, err := a.svc.Store.Sources(ctx)
	if err != nil {
		internalErr(w, r, "iptv sources", err)
		return
	}
	out := []sourceJSON{}
	for _, src := range srcs {
		j, err := a.sourceJSON(ctx, src)
		if err != nil {
			internalErr(w, r, "iptv sources", err)
			return
		}
		out = append(out, j)
	}
	res := map[string]any{"sources": out, "xtreamEnabled": a.svc.Store.XtreamEnabled(ctx)}
	p, err := a.categoryProgress(ctx)
	if err != nil {
		internalErr(w, r, "iptv sources", err)
		return
	}
	if p != nil {
		res["categories"] = p
	}
	writeJSON(w, http.StatusOK, res)
}

type epgBody struct {
	ID            int64  `json:"id"`
	URL           string `json:"url"` // "" keeps the stored one
	RefreshHours  *int   `json:"refreshHours"`
	RefreshOnOpen bool   `json:"refreshOnOpen"`
}

type sourceBody struct {
	Name   *string `json:"name"`
	Kind   string  `json:"kind"`
	URL    string  `json:"url"` // "" keeps the stored one
	Xtream *struct {
		Server   string `json:"server"`
		User     string `json:"user"`
		Password string `json:"password"` // "" keeps the stored one
	} `json:"xtream"`
	// DefaultShown: absent keeps; null: by the playlist's size.
	DefaultShown  optBool      `json:"defaultShown"`
	HideURLs      *bool        `json:"hideUrls"`
	Presets       *presetsBody `json:"presets"`
	RefreshHours  *int         `json:"refreshHours"`
	RefreshOnOpen *bool        `json:"refreshOnOpen"`
	Position      *int         `json:"position"`
	Profiles      *[]int64     `json:"profiles"`
	// Langs: the languages kept (ISO 639-1; [] all).
	Langs *[]string  `json:"langs"`
	EPG   *[]epgBody `json:"epg"`
}

// optBool is a JSON field that may be absent (Set false), null or a bool.
type optBool struct {
	Set   bool
	Value *bool
}

func (o *optBool) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.Value = nil
		return nil
	}
	var v bool
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	o.Value = &v
	return nil
}

func httpURL(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// apply writes the body into src; it answers a refusal's message ("" ok).
func (a *iptvAdmin) apply(ctx context.Context, b sourceBody, src *iptv.Source, create bool) (string, error) {
	if b.Name != nil {
		src.Name = strings.TrimSpace(*b.Name)
	}
	if create {
		src.Kind = b.Kind
		if src.Kind == "" {
			src.Kind = iptv.KindM3U
		}
		src.PresetAdult, src.PresetTimeshift, src.PresetVariants, src.RefreshHours = true, true, true, 24
		// no name, or the address pasted as one: the host («akciatv.org»);
		// the first good refresh puts the playlist's own title there
		if src.Name == "" || httpURL(src.Name) {
			if src.Kind == iptv.KindXtream && b.Xtream != nil {
				src.Name = iptv.DefaultSourceName(b.Xtream.Server)
			} else {
				src.Name = iptv.DefaultSourceName(b.URL)
			}
		}
	}
	switch src.Kind {
	case iptv.KindM3U:
		if b.URL != "" || create {
			if !httpURL(b.URL) {
				return msgBadSourceURL, nil
			}
			enc, err := a.svc.Seal.Seal(strings.TrimSpace(b.URL))
			if err != nil {
				return "", err
			}
			src.URLEnc = enc
		}
	case iptv.KindXtream:
		if !a.svc.Store.XtreamEnabled(ctx) {
			return msgXtreamOff, nil
		}
		if b.Xtream != nil {
			src.XtreamServer, src.XtreamUser = strings.TrimSpace(b.Xtream.Server), strings.TrimSpace(b.Xtream.User)
			if b.Xtream.Password != "" {
				enc, err := a.svc.Seal.Seal(b.Xtream.Password)
				if err != nil {
					return "", err
				}
				src.XtreamPassEnc = enc
			}
		}
		if src.XtreamServer == "" || src.XtreamUser == "" || len(src.XtreamPassEnc) == 0 {
			return msgXtreamFields, nil
		}
	default:
		return msgBadSourceURL, nil
	}
	if src.Name == "" {
		return msgSourceName, nil
	}
	if b.DefaultShown.Set {
		src.DefaultShown = b.DefaultShown.Value
	}
	if b.HideURLs != nil {
		src.HideURLs = *b.HideURLs
	}
	if b.Presets != nil {
		src.PresetTimeshift, src.PresetAdult = b.Presets.Timeshift, b.Presets.Adult
		if b.Presets.Variants != nil {
			src.PresetVariants = *b.Presets.Variants
		}
	}
	if b.RefreshHours != nil {
		if !slices.Contains(refreshIntervals, *b.RefreshHours) {
			return msgBadInterval, nil
		}
		src.RefreshHours = *b.RefreshHours
	}
	if b.RefreshOnOpen != nil {
		src.RefreshOnOpen = *b.RefreshOnOpen
	}
	if b.Position != nil {
		src.Position = *b.Position
	}
	if b.Profiles != nil {
		src.Profiles = *b.Profiles
	}
	if b.Langs != nil {
		var langs []string
		for _, l := range *b.Langs {
			l = strings.ToLower(strings.TrimSpace(l))
			if len(l) != 2 || strings.Trim(l, "abcdefghijklmnopqrstuvwxyz") != "" {
				return msgBadLangs, nil
			}
			if !slices.Contains(langs, l) {
				langs = append(langs, l)
			}
		}
		src.Langs = langs
	}
	if b.EPG != nil {
		for _, e := range *b.EPG {
			if e.URL != "" && !httpURL(e.URL) || e.ID == 0 && e.URL == "" {
				return msgBadEPGURL, nil
			}
			if e.RefreshHours != nil && !slices.Contains(refreshIntervals, *e.RefreshHours) {
				return msgBadInterval, nil
			}
		}
	}
	return "", nil
}

// saveEPG writes the body's guide URLs of a source: listed ones in their
// order (new ones added), an admin's own not listed removed; the
// playlist's own (auto) stay unless listed.
func (a *iptvAdmin) saveEPG(ctx context.Context, srcID int64, list []epgBody) error {
	have, err := a.svc.Store.EPGURLs(ctx, srcID)
	if err != nil {
		return err
	}
	byID := map[int64]iptv.EPGURL{}
	for _, e := range have {
		byID[e.ID] = e
	}
	listed := map[int64]bool{}
	for i, b := range list {
		e, ok := byID[b.ID]
		if b.ID != 0 && !ok {
			continue // another source's, or gone
		}
		if !ok {
			e = iptv.EPGURL{SourceID: srcID, RefreshHours: 24}
		}
		if b.URL != "" {
			enc, err := a.svc.Seal.Seal(strings.TrimSpace(b.URL))
			if err != nil {
				return err
			}
			e.URLEnc, e.Auto, e.LastOK, e.LastErr = enc, false, time.Time{}, ""
		}
		if b.RefreshHours != nil {
			e.RefreshHours = *b.RefreshHours
		}
		e.RefreshOnOpen, e.Position = b.RefreshOnOpen, i
		e, err = a.svc.Store.SaveEPGURL(ctx, e)
		if err != nil {
			return err
		}
		listed[e.ID] = true
	}
	for _, e := range have {
		if !listed[e.ID] && !e.Auto {
			if err := a.svc.Store.DeleteEPGURL(ctx, e.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *iptvAdmin) writeSource(w http.ResponseWriter, r *http.Request, code int, src iptv.Source, extra map[string]any) {
	j, err := a.sourceJSON(r.Context(), src)
	if err != nil {
		internalErr(w, r, "iptv source", err)
		return
	}
	if extra == nil {
		writeJSON(w, code, j)
		return
	}
	extra["source"] = j
	writeJSON(w, code, extra)
}

// POST /api/tv/sources
func (a *iptvAdmin) createSource(w http.ResponseWriter, r *http.Request) {
	var b sourceBody
	if !decode(w, r, &b) {
		return
	}
	ctx := r.Context()
	var src iptv.Source
	msg, err := a.apply(ctx, b, &src, true)
	if err != nil {
		internalErr(w, r, "iptv source", err)
		return
	}
	if msg != "" {
		writeErr(w, r, http.StatusBadRequest, msg)
		return
	}
	if b.Position == nil {
		all, err := a.svc.Store.Sources(ctx)
		if err != nil {
			internalErr(w, r, "iptv source", err)
			return
		}
		for _, s := range all {
			src.Position = max(src.Position, s.Position+1)
		}
	}
	if src, err = a.svc.Store.SaveSource(ctx, src); err != nil {
		internalErr(w, r, "iptv source", err)
		return
	}
	if b.EPG != nil {
		if err := a.saveEPG(ctx, src.ID, *b.EPG); err != nil {
			internalErr(w, r, "iptv source", err)
			return
		}
	}
	a.writeSource(w, r, http.StatusCreated, src, nil)
}

func (a *iptvAdmin) sourceParam(w http.ResponseWriter, r *http.Request) (iptv.Source, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, r, http.StatusNotFound, msgSourceNotFound)
		return iptv.Source{}, false
	}
	src, err := a.svc.Store.Source(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, r, http.StatusNotFound, msgSourceNotFound)
		return src, false
	}
	if err != nil {
		internalErr(w, r, "iptv source", err)
		return src, false
	}
	return src, true
}

// PUT /api/tv/sources/{id}
func (a *iptvAdmin) updateSource(w http.ResponseWriter, r *http.Request) {
	src, ok := a.sourceParam(w, r)
	if !ok {
		return
	}
	var b sourceBody
	if !decode(w, r, &b) {
		return
	}
	ctx := r.Context()
	msg, err := a.apply(ctx, b, &src, false)
	if err != nil {
		internalErr(w, r, "iptv source", err)
		return
	}
	if msg != "" {
		writeErr(w, r, http.StatusBadRequest, msg)
		return
	}
	if src, err = a.svc.Store.SaveSource(ctx, src); err != nil {
		internalErr(w, r, "iptv source", err)
		return
	}
	if b.EPG != nil {
		if err := a.saveEPG(ctx, src.ID, *b.EPG); err != nil {
			internalErr(w, r, "iptv source", err)
			return
		}
	}
	// the rules (presets, default, order) apply at once
	if err := a.svc.Sync(ctx); err != nil {
		internalErr(w, r, "iptv source", err)
		return
	}
	a.writeSource(w, r, http.StatusOK, src, nil)
}

// DELETE /api/tv/sources/{id}
func (a *iptvAdmin) deleteSource(w http.ResponseWriter, r *http.Request) {
	src, ok := a.sourceParam(w, r)
	if !ok {
		return
	}
	if err := a.svc.DeleteSource(r.Context(), src.ID); err != nil {
		internalErr(w, r, "iptv source", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type resultJSON struct {
	Total       int `json:"total"`
	New         int `json:"new"`
	Lost        int `json:"lost"`
	Shown       int `json:"shown"`
	Hidden      int `json:"hidden"`
	PendingDrop int `json:"pendingDrop"`
}

// POST /api/tv/sources/{id}/refresh (confirm: …/confirm, accepting the
// pending drop): {ok, error?, result, source}; the source's guides are
// refreshed after it in the background.
func (a *iptvAdmin) refreshSource(confirm bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		src, ok := a.sourceParam(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		a.tryNow()
		a.svc.ResumeAI() // by hand: the pause after a model's failure ends
		res, err := a.svc.RefreshSource(ctx, src.ID, confirm)
		out := map[string]any{"ok": err == nil, "result": resultJSON(res)}
		if err != nil {
			out["error"] = i18n.Localize(ctx, iptv.ErrText(err))
		}
		guides := err == nil && res.PendingDrop == 0
		go func() {
			bg := context.WithoutCancel(ctx)
			if guides {
				a.svc.RefreshSourceEPGs(bg, src.ID)
			}
			a.svc.Categorize(bg) // the new channels' categories, not at the next tick
		}()
		src, gerr := a.svc.Store.Source(ctx, src.ID)
		if gerr != nil {
			internalErr(w, r, "iptv source", gerr)
			return
		}
		a.writeSource(w, r, http.StatusOK, src, out)
	}
}

// POST /api/tv/sources/{id}/reject: the pending drop is refused, the list
// stays as it was.
func (a *iptvAdmin) rejectDrop(w http.ResponseWriter, r *http.Request) {
	src, ok := a.sourceParam(w, r)
	if !ok {
		return
	}
	src, err := a.svc.RejectDrop(r.Context(), src.ID)
	if err != nil {
		internalErr(w, r, "iptv source", err)
		return
	}
	a.writeSource(w, r, http.StatusOK, src, nil)
}

// POST /api/tv/epg/{id}/refresh: started in the background (202); the
// result is the guide's lastOk/lastError in GET /api/tv/sources.
func (a *iptvAdmin) refreshEPG(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if ok {
		_, err := a.svc.Store.EPGURL(r.Context(), id)
		ok = err == nil
	}
	if !ok {
		writeErr(w, r, http.StatusNotFound, msgGuideNotFound)
		return
	}
	go func() {
		if err := a.svc.RefreshEPG(context.WithoutCancel(r.Context()), id); err != nil {
			log.Printf("iptv: guide %d: %s", id, iptv.ErrText(err))
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]bool{"started": true})
}

// ---- the editor ----

type memberEPGJSON struct {
	XMLID    string `json:"xmlId"`
	EPGURLID int64  `json:"epgUrlId"`
	How      string `json:"how"` // tvg-id|name|norm-name|manual|""
	Manual   bool   `json:"manual"`
}

type memberJSON struct {
	MemberID     int64         `json:"memberId"`
	ChannelID    int64         `json:"channelId"`
	Name         string        `json:"name"`         // the channel's (the editor's)
	ProviderName string        `json:"providerName"` // the playlist's
	TvgID        string        `json:"tvgId"`
	Group        string        `json:"group"` // the playlist's group-title
	Logo         string        `json:"logo"`
	Shown        bool          `json:"shown"`
	Number       int           `json:"number"`
	NumberManual bool          `json:"numberManual"`
	Category     string        `json:"category"`
	EPG          memberEPGJSON `json:"epg"`
	Why          string        `json:"why"`
	WhyText      string        `json:"whyText"`
	Present      bool          `json:"present"`
	New          bool          `json:"new"`
	// Lang: the entry's language (iptv.EntryLang; "" unknown); GroupAdult:
	// its group is an adult one (the admin's word, else its title).
	Lang       string `json:"lang"`
	GroupAdult bool   `json:"groupAdult"`
	// Variant: the entry's group of variants of one channel (nil: none,
	// and no word of the admin on it).
	Variant *memberVariantJSON `json:"variant,omitempty"`
}

// memberVariantJSON: the group, best first (the first shown one leads),
// how it was made (rules|ai|admin), and the admin's word on this entry
// (own|with|"").
type memberVariantJSON struct {
	Members []variantPeerJSON `json:"members"`
	How     string            `json:"how"`
	Manual  string            `json:"manual"`
}

type variantPeerJSON struct {
	MemberID int64  `json:"memberId"`
	Name     string `json:"name"`
}

type groupJSON struct {
	Name  string `json:"name"`
	Total int    `json:"total"`
	Shown int    `json:"shown"`
}

// GET /api/tv/sources/{id}/channels?q=&group=&state=all|shown|hidden|new|gone&offset=&limit=
// (no limit: every row): the source's entries, groups counted over the
// present ones.
func (a *iptvAdmin) sourceChannels(w http.ResponseWriter, r *http.Request) {
	src, ok := a.sourceParam(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	ms, err := a.svc.Store.Members(ctx, src.ID)
	if err != nil {
		internalErr(w, r, "iptv channels", err)
		return
	}
	rows, err := a.externalRows(ctx)
	if err != nil {
		internalErr(w, r, "iptv channels", err)
		return
	}
	qv := r.URL.Query()
	q := strings.ToLower(strings.TrimSpace(qv.Get("q")))
	group, state := qv.Get("group"), qv.Get("state")
	offset, _ := strconv.Atoi(qv.Get("offset"))
	limit, _ := strconv.Atoi(qv.Get("limit"))
	if limit <= 0 || limit > iptv.MaxEntries {
		limit = iptv.MaxEntries
	}
	variants, err := a.svc.Variants(ctx, src, ms)
	if err != nil {
		internalErr(w, r, "iptv channels", err)
		return
	}
	byID := make(map[int64]iptv.Member, len(ms))
	for _, m := range ms {
		byID[m.ID] = m
	}
	langs, err := a.svc.MemberLangs(ctx, ms)
	if err != nil {
		internalErr(w, r, "iptv channels", err)
		return
	}
	first, now := firstImport(ms), time.Now()
	groups := []groupJSON{}
	gi := map[string]int{}
	out := []memberJSON{}
	total := 0
	for _, m := range ms {
		nw := m.Present && isNew(m, first, now)
		if m.Present {
			i, ok := gi[m.Group]
			if !ok {
				i = len(groups)
				gi[m.Group] = i
				groups = append(groups, groupJSON{Name: m.Group})
			}
			groups[i].Total++
			if m.Shown {
				groups[i].Shown++
			}
		}
		switch state {
		case "shown":
			ok = m.Present && m.Shown
		case "hidden":
			ok = m.Present && !m.Shown
		case "new":
			ok = nw
		case "gone":
			ok = !m.Present
		default:
			ok = m.Present
		}
		c := rows[m.ChannelID]
		if !ok || (group != "" && m.Group != group) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(m.Name+"\n"+c.Name+"\n"+m.TvgID), q) {
			continue
		}
		total++
		if total <= offset || len(out) >= limit {
			continue
		}
		out = append(out, memberJSON{MemberID: m.ID, ChannelID: m.ChannelID, Name: c.Name, ProviderName: m.Name, TvgID: m.TvgID, Group: m.Group,
			Logo: m.Logo, Shown: m.Shown, Number: c.Number, NumberManual: c.NumberManual, Category: c.Category,
			EPG: memberEPGJSON{XMLID: m.EPGID, EPGURLID: m.EPGURLID, How: m.EPGHow, Manual: m.EPGManual},
			Why: whyCode(m.Why), WhyText: i18n.Localize(ctx, m.Why), Present: m.Present, New: nw,
			Lang: langs[m.ID], GroupAdult: src.AdultGroup(m.Group),
			Variant: variantJSON(m, variants[m.ID], byID)})
	}
	a.guideLogos(ctx, src.ID, out)
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups, "channels": out, "total": total})
}

// guideLogos shows an entry without a tvg-logo with its guide channel's
// icon, as the channel lists do (iptv guideLogos): a playlist without logos
// whose guide has them (19.11) showed none here.
func (a *iptvAdmin) guideLogos(ctx context.Context, sourceID int64, out []memberJSON) {
	es, err := a.svc.Store.EPGURLs(ctx, sourceID)
	if err != nil {
		return
	}
	keysOf := func(e memberEPGJSON) []iptv.EPGKey {
		if e.XMLID == "" {
			return nil
		}
		if e.EPGURLID != 0 {
			return []iptv.EPGKey{{EPGURLID: e.EPGURLID, XMLID: e.XMLID}}
		}
		var ks []iptv.EPGKey
		for _, g := range es {
			ks = append(ks, iptv.EPGKey{EPGURLID: g.ID, XMLID: e.XMLID})
		}
		return ks
	}
	var keys []iptv.EPGKey
	for _, m := range out {
		if m.Logo == "" {
			keys = append(keys, keysOf(m.EPG)...)
		}
	}
	icons, err := a.svc.GuideIcons(ctx, keys)
	if err != nil {
		return
	}
	for i, m := range out {
		if m.Logo != "" {
			continue
		}
		for _, k := range keysOf(m.EPG) {
			if icon := icons[k]; icon != "" {
				out[i].Logo = icon
				break
			}
		}
	}
}

// variantJSON: an entry's group of variants and the admin's word on it.
func variantJSON(m iptv.Member, g iptv.VariantInfo, byID map[int64]iptv.Member) *memberVariantJSON {
	word := ""
	if m.Manual != nil {
		switch w := m.Manual.Variant; {
		case w == iptv.VariantOwn:
			word = "own"
		case strings.HasPrefix(w, iptv.VariantWith):
			word = "with"
		}
	}
	if len(g.Members) == 0 && word == "" {
		return nil
	}
	v := &memberVariantJSON{Members: []variantPeerJSON{}, How: g.How, Manual: word}
	for _, id := range g.Members {
		v.Members = append(v.Members, variantPeerJSON{MemberID: id, Name: byID[id].Name})
	}
	return v
}

// PUT /api/tv/sources/{id}/members/{memberId}/variant {mode, with}: the
// admin's word on an entry's variants — "own" (a channel of its own, never
// a variant), "with" (a variant of the channel of entry with, of the same
// playlist), "auto" (the rules and the AI helper decide). 204.
func (a *iptvAdmin) setVariant(w http.ResponseWriter, r *http.Request) {
	src, ok := a.sourceParam(w, r)
	if !ok {
		return
	}
	var b struct {
		Mode string `json:"mode"`
		With int64  `json:"with"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx := r.Context()
	ms, err := a.svc.Store.Members(ctx, src.ID)
	if err != nil {
		internalErr(w, r, "iptv variant", err)
		return
	}
	id, _ := strconv.ParseInt(chi.URLParam(r, "memberId"), 10, 64)
	var m, other *iptv.Member
	for i := range ms {
		switch ms[i].ID {
		case id:
			m = &ms[i]
		case b.With:
			other = &ms[i]
		}
	}
	if m == nil {
		writeErr(w, r, http.StatusNotFound, msgNoMember)
		return
	}
	word := ""
	switch b.Mode {
	case "auto":
	case "own":
		word = iptv.VariantOwn
	case "with":
		if b.With == id {
			writeErr(w, r, http.StatusBadRequest, msgVariantSelf)
			return
		}
		if other == nil || !other.Present {
			writeErr(w, r, http.StatusNotFound, msgNoMember)
			return
		}
		word = iptv.VariantWith + other.Ident
	default:
		writeErr(w, r, http.StatusBadRequest, "Не удалось разобрать запрос")
		return
	}
	if err := a.svc.SetVariant(ctx, *m, word); err != nil {
		internalErr(w, r, "iptv variant", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *iptvAdmin) externalRows(ctx context.Context) (map[int64]channels.Channel, error) {
	all, err := a.ca.svc.Store.All(ctx)
	if err != nil {
		return nil, err
	}
	out := map[int64]channels.Channel{}
	for _, c := range all {
		if c.External() {
			out[c.ID] = c
		}
	}
	return out, nil
}

// PATCH /api/tv/channels {channelIds, shown?, category?, name?, number?, reset?}:
// the admin's decision for every entry of those channels (category, name:
// "" back to the playlist's; number: one channel only, 0 back to automatic;
// reset: every manual decision dropped). Answers {updated}.
func (a *iptvAdmin) patchChannels(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ChannelIDs []int64 `json:"channelIds"`
		Shown      *bool   `json:"shown"`
		Category   *string `json:"category"`
		Name       *string `json:"name"`
		Number     *int    `json:"number"`
		Reset      bool    `json:"reset"`
	}
	if !decode(w, r, &b) {
		return
	}
	if len(b.ChannelIDs) == 0 {
		writeErr(w, r, http.StatusBadRequest, msgNoChannels)
		return
	}
	ctx := r.Context()
	if b.Number != nil {
		if len(b.ChannelIDs) != 1 {
			writeErr(w, r, http.StatusBadRequest, msgOneNumber)
			return
		}
		if *b.Number < 0 || *b.Number > 99999 {
			writeErr(w, r, http.StatusBadRequest, "Номер канала — от 1 до 99999")
			return
		}
		if *b.Number > 0 {
			var other int64
			err := a.svc.Store.DB.QueryRowContext(ctx, `SELECT id FROM channels WHERE number=? AND id<>? AND number_manual=1`, *b.Number, b.ChannelIDs[0]).Scan(&other)
			if err == nil {
				writeErr(w, r, http.StatusConflict, "Этот номер уже занят другим каналом")
				return
			}
		}
	}
	n := 0
	for _, id := range b.ChannelIDs {
		ms, err := a.svc.Store.ChannelMembers(ctx, id)
		if err != nil {
			internalErr(w, r, "iptv channels", err)
			return
		}
		for _, m := range ms {
			d := iptv.Decision{}
			if m.Manual != nil && !b.Reset {
				d = *m.Manual
			}
			if b.Shown != nil {
				v := *b.Shown
				d.Shown = &v
			}
			if b.Category != nil {
				d.Group = strings.TrimSpace(*b.Category)
			}
			if b.Name != nil {
				d.Name = strings.TrimSpace(*b.Name)
			}
			if b.Number != nil {
				d.Number = *b.Number
			}
			var dp *iptv.Decision
			if d != (iptv.Decision{}) {
				dp = &d
			}
			if err := a.svc.Store.SetManual(ctx, m.ID, dp); err != nil {
				internalErr(w, r, "iptv channels", err)
				return
			}
			n++
		}
	}
	if err := a.svc.Sync(ctx); err != nil {
		internalErr(w, r, "iptv channels", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"updated": n})
}

// PATCH /api/tv/groups {sourceId, group, shown}: show or hide a whole
// group of a source's playlist (a manual decision per entry). With
// all:true instead of a group: every present entry the source's default
// decided (a big playlist's channels, hidden so as not to flood the
// guide); the adult and timeshift presets keep theirs. With lang:<code>
// instead of a group: every present entry in that language
// (iptv.EntryLang, as the source's page shows it). {sourceId, group,
// adult}: the admin's word on the group being an adult one (the adult
// preset and category follow it; the word that agrees with the group's
// title is no word: back to automatic), shown untouched.
func (a *iptvAdmin) patchGroup(w http.ResponseWriter, r *http.Request) {
	var b struct {
		SourceID int64  `json:"sourceId"`
		Group    string `json:"group"`
		Lang     string `json:"lang"`
		All      bool   `json:"all"`
		Shown    bool   `json:"shown"`
		Adult    *bool  `json:"adult"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx := r.Context()
	if b.Adult != nil {
		if _, err := a.svc.Store.Source(ctx, b.SourceID); err != nil {
			writeErr(w, r, http.StatusNotFound, msgSourceNotFound)
			return
		}
		word := b.Adult
		if *word == iptv.IsAdultGroup(b.Group) {
			word = nil
		}
		if err := a.svc.Store.SetAdultGroup(ctx, b.SourceID, b.Group, word); err != nil {
			internalErr(w, r, "iptv groups", err)
			return
		}
		if err := a.svc.Sync(ctx); err != nil {
			internalErr(w, r, "iptv groups", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"adult": *b.Adult})
		return
	}
	ms, err := a.svc.Store.Members(ctx, b.SourceID)
	if err != nil {
		internalErr(w, r, "iptv groups", err)
		return
	}
	var langs map[int64]string
	if b.Lang != "" {
		if langs, err = a.svc.MemberLangs(ctx, ms); err != nil {
			internalErr(w, r, "iptv groups", err)
			return
		}
	}
	n := 0
	for _, m := range ms {
		switch {
		case b.All:
			if !m.Present || m.Manual != nil || m.Why != iptv.WhySourceDefault {
				continue
			}
		case b.Lang != "":
			if !m.Present || langs[m.ID] != b.Lang {
				continue
			}
		case m.Group != b.Group:
			continue
		}
		d := iptv.Decision{}
		if m.Manual != nil {
			d = *m.Manual
		}
		v := b.Shown
		d.Shown = &v
		if err := a.svc.Store.SetManual(ctx, m.ID, &d); err != nil {
			internalErr(w, r, "iptv groups", err)
			return
		}
		n++
	}
	if err := a.svc.Sync(ctx); err != nil {
		internalErr(w, r, "iptv groups", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"updated": n})
}

type xmlChannelJSON struct {
	EPGURLID int64    `json:"epgUrlId"`
	SourceID int64    `json:"sourceId"`
	XMLID    string   `json:"xmlId"`
	Names    []string `json:"names"`
	Icon     string   `json:"icon"`
}

// GET /api/tv/epg/search?q=: guide channels whose id or a display-name
// contains q (at most 50).
func (a *iptvAdmin) epgSearch(w http.ResponseWriter, r *http.Request) {
	res, err := a.svc.SearchGuide(r.Context(), r.URL.Query().Get("q"), 50)
	if err != nil {
		internalErr(w, r, "iptv epg search", err)
		return
	}
	out := []xmlChannelJSON{}
	for _, c := range res {
		out = append(out, xmlChannelJSON{EPGURLID: c.EPGURLID, SourceID: c.SourceID, XMLID: c.XMLID, Names: c.Names, Icon: c.Icon})
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out})
}

// PUT /api/tv/channels/{id}/epg {epgUrlId, xmlId}: the channel's guide by
// hand (wins the automatic binding, survives renames); its guide is
// refreshed in the background for the programmes.
func (a *iptvAdmin) bindEPG(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	var b struct {
		EPGURLID int64  `json:"epgUrlId"`
		XMLID    string `json:"xmlId"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx := r.Context()
	if _, err := a.svc.Store.EPGURL(ctx, b.EPGURLID); err != nil || strings.TrimSpace(b.XMLID) == "" {
		writeErr(w, r, http.StatusBadRequest, msgGuideNotFound)
		return
	}
	if !a.setEPG(w, r, id, b.EPGURLID, strings.TrimSpace(b.XMLID)) {
		return
	}
	go func() {
		if err := a.svc.RefreshEPG(context.WithoutCancel(ctx), b.EPGURLID); err != nil {
			log.Printf("iptv: guide %d: %s", b.EPGURLID, iptv.ErrText(err))
		}
	}()
	w.WriteHeader(http.StatusNoContent)
}

// DELETE /api/tv/channels/{id}/epg: back to the automatic binding (made
// again on the guide's next refresh).
func (a *iptvAdmin) unbindEPG(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	if a.setEPG(w, r, id, 0, "") {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *iptvAdmin) setEPG(w http.ResponseWriter, r *http.Request, channelID, epgURLID int64, xmlID string) bool {
	ctx := r.Context()
	ms, err := a.svc.Store.ChannelMembers(ctx, channelID)
	if err != nil {
		internalErr(w, r, "iptv epg", err)
		return false
	}
	if len(ms) == 0 {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return false
	}
	for _, m := range ms {
		var err error
		if xmlID == "" {
			// manual off: an automatic call may bind it again
			_, err = a.svc.Store.DB.ExecContext(ctx, `UPDATE iptv_members SET epg_id='', epg_url_id=0, epg_how='', epg_manual=0 WHERE id=?`, m.ID)
		} else {
			err = a.svc.Store.SetMemberEPG(ctx, m.ID, epgURLID, xmlID, "manual", true)
		}
		if err != nil {
			internalErr(w, r, "iptv epg", err)
			return false
		}
	}
	return true
}

// GET /api/tv/categories: every category in use (own and external
// channels; equal names are one), for «Перенести в категорию».
func (a *iptvAdmin) categories(w http.ResponseWriter, r *http.Request) {
	all, err := a.ca.svc.Store.All(r.Context())
	if err != nil {
		internalErr(w, r, "iptv categories", err)
		return
	}
	seen := map[string]bool{}
	out := []string{}
	lang := i18n.FromContext(r.Context())
	for _, c := range all {
		cat := c.Category
		if !c.External() {
			_, cat = channels.Display(lang, c)
		}
		cat = strings.TrimSpace(cat)
		if k := strings.ToLower(cat); cat != "" && !seen[k] {
			seen[k] = true
			out = append(out, cat)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	writeJSON(w, http.StatusOK, map[string]any{"categories": out})
}

// ---- sets ----

// GET /api/tv/sets
func (a *iptvAdmin) sets(w http.ResponseWriter, r *http.Request) {
	sets, err := a.svc.Store.Sets(r.Context())
	if err != nil {
		internalErr(w, r, "iptv sets", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sets": sets})
}

// POST /api/tv/sets, PUT /api/tv/sets/{id}: {name, sources, hiddenGroups, hiddenChannels}
func (a *iptvAdmin) saveSet(w http.ResponseWriter, r *http.Request) {
	var b iptv.Set
	if !decode(w, r, &b) {
		return
	}
	b.ID = 0
	code := http.StatusCreated
	if chi.URLParam(r, "id") != "" {
		id, ok := pathID(r, "id")
		if !ok {
			writeErr(w, r, http.StatusNotFound, msgSetNotFound)
			return
		}
		b.ID, code = id, http.StatusOK
	}
	if strings.TrimSpace(b.Name) == "" {
		writeErr(w, r, http.StatusBadRequest, msgSetName)
		return
	}
	set, err := a.svc.Store.SaveSet(r.Context(), b)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, r, http.StatusNotFound, msgSetNotFound)
		return
	}
	if err != nil {
		internalErr(w, r, "iptv set", err)
		return
	}
	writeJSON(w, code, set)
}

// DELETE /api/tv/sets/{id}
func (a *iptvAdmin) deleteSet(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r, "id")
	if err := a.svc.Store.DeleteSet(r.Context(), id); err != nil {
		internalErr(w, r, "iptv set", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- devices and links ----

type deviceJSON struct {
	UserID  int64  `json:"userId"`
	Profile string `json:"profile"`
	Kind    string `json:"kind"` // app | iptv | web (a browser: read-only, always «Все мои каналы»)
	// DeviceID: an app's device as auth.DeviceKey names it (its own id
	// never leaves the server: the TVs of «Продолжить на TV» are known by
	// it); iptv and web: "".
	DeviceID   string     `json:"deviceId"`
	LinkID     string     `json:"linkId"` // iptv: the link's id; app: ""
	Name       string     `json:"name"`
	Client     string     `json:"client"` // ios|ipados|tvos|macos|android|androidtv|web|iptv|other
	ClientName string     `json:"clientName"`
	LastSeen   *time.Time `json:"lastSeen"`
	SetID      int64      `json:"setId"` // 0: «Все мои каналы» (the profile's default when it has one: defaultSetId)
	// DefaultSetID: the profile's default set (0: all my channels).
	DefaultSetID int64 `json:"defaultSetId"`
	// Playlist, Guide: an IPTV link's addresses.
	Playlist string `json:"playlist,omitempty"`
	Guide    string `json:"guide,omitempty"`
}

// clientOf guesses the app's platform from what it said at login.
func clientOf(name, model, client string) (code, text string) {
	s := strings.ToLower(name + " " + model + " " + client)
	switch {
	case strings.Contains(s, "apple tv") || strings.Contains(s, "appletv") || strings.Contains(s, "tvos"):
		return "tvos", "Apple TV"
	case strings.Contains(s, "ipad"):
		return "ipados", "iPad"
	case strings.Contains(s, "iphone") || strings.Contains(s, "ios"):
		return "ios", "iPhone"
	case strings.Contains(s, "mac"):
		return "macos", "Mac"
	case strings.Contains(s, "android") && strings.Contains(s, "tv"):
		return "androidtv", "Android TV"
	case strings.Contains(s, "android"):
		return "android", "Android"
	}
	return "other", strings.TrimSpace(model)
}

func linkID(token string) string {
	h := sha256.Sum256([]byte("iptv-link:" + token))
	return hex.EncodeToString(h[:8])
}

// browserWindow: a browser seen within it is listed among the devices.
const browserWindow = 30 * 24 * time.Hour

// GET /api/tv/devices: every profile's app devices and IPTV links with
// their sets, then the browsers of every profile seen in the last 30 days
// (one row per profile, browser and system; read-only: a browser always
// gets «Все мои каналы»).
func (a *iptvAdmin) devices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	asg, err := a.svc.Store.Assignments(ctx)
	if err != nil {
		internalErr(w, r, "iptv devices", err)
		return
	}
	out := []deviceJSON{}
	apps, err := a.sessions.NativeDevices(ctx)
	if err != nil {
		internalErr(w, r, "iptv devices", err)
		return
	}
	for _, s := range apps {
		d := deviceJSON{UserID: s.UserID, Profile: s.Profile, Kind: "app", DeviceID: auth.DeviceKey(s.DeviceID), Name: s.Name, LastSeen: optTime(s.LastSeen),
			SetID: asg[s.UserID][s.DeviceID], DefaultSetID: asg[s.UserID][""]}
		d.Client, d.ClientName = clientOf(s.Name, s.Model, "")
		out = append(out, d)
	}
	links, err := a.ca.tokens.ByProto(ctx, iptvProto)
	if err != nil {
		internalErr(w, r, "iptv devices", err)
		return
	}
	for _, k := range links {
		base := a.ca.iptvBase(r, k.Token)
		out = append(out, deviceJSON{UserID: k.UserID, Profile: k.Profile, Kind: "iptv", LinkID: linkID(k.Token), Name: k.Device, Client: "iptv", ClientName: "IPTV",
			LastSeen: optTime(k.LastSeen), SetID: k.SetID, DefaultSetID: asg[k.UserID][""], Playlist: base + "/playlist.m3u", Guide: base + "/epg.xml"})
	}
	browsers, err := a.sessions.RecentBrowsers(ctx, time.Now().Add(-browserWindow))
	if err != nil {
		internalErr(w, r, "iptv devices", err)
		return
	}
	for _, b := range browsers {
		name := strings.Join(slices.DeleteFunc([]string{b.Name, b.Model}, func(s string) bool { return s == "" }), " · ")
		out = append(out, deviceJSON{UserID: b.UserID, Profile: b.Profile, Kind: "web", Name: name, Client: "web", ClientName: name, LastSeen: optTime(b.LastSeen)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}

// PUT /api/tv/devices/assign {userId, deviceId, setId} (deviceId: the key
// GET /api/tv/devices gave; "": the profile's default) or {linkId, setId}: setId 0 is «Все мои каналы».
func (a *iptvAdmin) assign(w http.ResponseWriter, r *http.Request) {
	var b struct {
		UserID   int64  `json:"userId"`
		DeviceID string `json:"deviceId"`
		LinkID   string `json:"linkId"`
		SetID    int64  `json:"setId"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx := r.Context()
	if b.SetID != 0 {
		if _, err := a.svc.Store.Set(ctx, b.SetID); err != nil {
			writeErr(w, r, http.StatusBadRequest, msgSetNotFound)
			return
		}
	}
	if b.LinkID != "" {
		tok, err := a.findLink(ctx, b.LinkID)
		if err != nil {
			internalErr(w, r, "iptv assign", err)
			return
		}
		if tok == "" {
			writeErr(w, r, http.StatusNotFound, msgUnknownDevice)
			return
		}
		if err := a.svc.Store.SetTokenSet(ctx, tok, b.SetID); err != nil {
			internalErr(w, r, "iptv assign", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if _, err := a.ca.users.GetPerson(ctx, b.UserID); err != nil { // never a managed account
		writeErr(w, r, http.StatusBadRequest, msgUnknownProfile)
		return
	}
	deviceID := ""
	if b.DeviceID != "" {
		apps, err := a.sessions.NativeDevices(ctx)
		if err != nil {
			internalErr(w, r, "iptv assign", err)
			return
		}
		i := slices.IndexFunc(apps, func(s auth.ProfileDevice) bool {
			return s.UserID == b.UserID && auth.DeviceKey(s.DeviceID) == b.DeviceID
		})
		if i < 0 {
			writeErr(w, r, http.StatusNotFound, msgUnknownDevice)
			return
		}
		deviceID = apps[i].DeviceID
	}
	if err := a.svc.Store.AssignSet(ctx, b.UserID, deviceID, b.SetID); err != nil {
		internalErr(w, r, "iptv assign", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *iptvAdmin) findLink(ctx context.Context, id string) (string, error) {
	links, err := a.ca.tokens.ByProto(ctx, iptvProto)
	if err != nil {
		return "", err
	}
	for _, k := range links {
		if linkID(k.Token) == id {
			return k.Token, nil
		}
	}
	return "", nil
}

// POST /api/tv/links {userId, setId, name}: a new IPTV link of the
// profile with that set → {linkId, playlist, guide}.
func (a *iptvAdmin) createLink(w http.ResponseWriter, r *http.Request) {
	if !a.links {
		writeErr(w, r, http.StatusConflict, msgLinksOff)
		return
	}
	var b struct {
		UserID int64  `json:"userId"`
		SetID  int64  `json:"setId"`
		Name   string `json:"name"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx := r.Context()
	if _, err := a.ca.users.GetPerson(ctx, b.UserID); err != nil { // never a managed account
		writeErr(w, r, http.StatusBadRequest, msgUnknownProfile)
		return
	}
	if b.SetID != 0 {
		if _, err := a.svc.Store.Set(ctx, b.SetID); err != nil {
			writeErr(w, r, http.StatusBadRequest, msgSetNotFound)
			return
		}
	}
	name := clip(strings.TrimSpace(b.Name), 100)
	if name == "" {
		name = "IPTV"
	}
	// a device id of its own: links of one profile do not replace each other
	tok, err := a.ca.tokens.Issue(ctx, b.UserID, iptvProto, auth.Device{ID: "iptv-link-" + strconv.FormatInt(time.Now().UnixNano(), 36), Name: name, Client: "IPTV"})
	if err != nil {
		internalErr(w, r, "iptv link", err)
		return
	}
	if err := a.svc.Store.SetTokenSet(ctx, tok, b.SetID); err != nil {
		internalErr(w, r, "iptv link", err)
		return
	}
	base := a.ca.iptvBase(r, tok)
	writeJSON(w, http.StatusCreated, map[string]string{"linkId": linkID(tok), "playlist": base + "/playlist.m3u", "guide": base + "/epg.xml"})
}

// DELETE /api/tv/links/{linkId}: revokes an IPTV link (the TV's playlist
// and guide stop working).
func (a *iptvAdmin) deleteLink(w http.ResponseWriter, r *http.Request) {
	tok, err := a.findLink(r.Context(), chi.URLParam(r, "linkId"))
	if err != nil || tok == "" {
		writeErr(w, r, http.StatusNotFound, msgLinkNotFound)
		return
	}
	if err := a.ca.tokens.Revoke(r.Context(), tok); err != nil {
		internalErr(w, r, "iptv link", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GET|PUT /api/tv/settings {xtreamEnabled}
func (a *iptvAdmin) settings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"xtreamEnabled": a.svc.Store.XtreamEnabled(r.Context())})
}

func (a *iptvAdmin) putSettings(w http.ResponseWriter, r *http.Request) {
	var b struct {
		XtreamEnabled bool `json:"xtreamEnabled"`
	}
	if !decode(w, r, &b) {
		return
	}
	if err := a.svc.Store.SetXtreamEnabled(r.Context(), b.XtreamEnabled); err != nil {
		internalErr(w, r, "iptv settings", err)
		return
	}
	a.settings(w, r)
}

// POST /api/channels/opened: a client opened «ТВ» (refreshes «при
// открытии» in the background). 204.
func (a *iptvAdmin) opened(w http.ResponseWriter, r *http.Request) {
	a.svc.OnOpen(r.Context())
	w.WriteHeader(http.StatusNoContent)
}
