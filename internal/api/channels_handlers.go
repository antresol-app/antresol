package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/channels"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/imgcache"
	"github.com/antresol-app/antresol/internal/iptv"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/metadata/tmdb"
	"github.com/antresol-app/antresol/internal/screentime"
	"github.com/go-chi/chi/v5"
)

// «ТВ-каналы»: the apps' channel list, guide, editor and live stream
// (/api/channels…, session), and — only with VAULT_IPTV=on — the IPTV
// players' playlist, guide, streams and logos (/iptv/{token}/…, an app
// token in the path).

const iptvProto = "iptv"

type channelsAPI struct {
	svc     *channels.Service
	ext     *iptv.Service // external channels (nil: none)
	lib     *library.Repo
	tokens  *auth.AppTokens
	network *auth.Network
	users   *auth.Store
	screen  *screentime.Service
	dataDir string
	// cards translates programme titles into the viewer's language like
	// the library's cards (nil: the stored text).
	cards *lib
	// relay: the web's relay of external streams (nil: no external channels)
	relay *extRelay
	// links: the external channels an IPTV link sees, kept for a few
	// seconds for its logos (linkSees)
	links extViews
}

func newChannelsAPI(deps Deps, cards *lib) *channelsAPI {
	if cards != nil && deps.Channels.ExternalAudio == nil {
		// the encoder takes a file's external voice-overs as the players
		// get them: probed (cached), fitted, the cleaned ones placed
		deps.Channels.ExternalAudio = func(ctx context.Context, fileID int64, path string, p media.ProbeResult) []media.ExternalAudio {
			var out []media.ExternalAudio
			for _, e := range cards.externalAudio(ctx, library.File{ID: fileID, Path: path}, p.DurationMs, p.StartMs) {
				out = append(out, e.media())
			}
			return out
		}
	}
	if deps.Channels.DataDir == "" {
		deps.Channels.DataDir = deps.DataDir
	}
	if deps.Channels.LLMSource == nil && deps.DB != nil {
		// «ИИ-помощник» of the server settings over VAULT_LLM_*
		deps.Channels.LLMSource = llmSource(deps.DB, deps.SettingsDefaults, deps.Channels.LLM)
	}
	if deps.ExtIPTV != nil && deps.ExtIPTV.Model == nil {
		deps.ExtIPTV.Model = deps.Channels.ModelFor // the external channels' categories
	}
	a := &channelsAPI{svc: deps.Channels, ext: deps.ExtIPTV, lib: deps.Library, tokens: auth.NewAppTokens(deps.DB), network: deps.Network,
		users: deps.Users, screen: deps.ScreenTime, dataDir: deps.DataDir, cards: cards}
	if deps.ExtIPTV != nil && deps.DB != nil {
		a.relay = newExtRelay(deps.DB)
		a.relay.sourceLAN = a.sourceOnLAN
		a.relay.ffmpeg, a.relay.ffprobe = deps.FFmpeg, deps.FFprobe
	}
	return a
}

func viewerOf(u auth.User) channels.Viewer {
	return channels.Viewer{ID: u.ID, MaxRating: u.RatingLimit(), Admin: u.IsAdmin}
}

// mountChannels: the web app's routes (inside the session guard).
func mountChannels(r chi.Router, a *channelsAPI) {
	r = r.With(a.changesView)
	r.Get("/api/channels", a.list)
	r.Get("/api/channels/epg", a.epgGrid)
	r.Put("/api/channels/last", a.setLast)
	r.Get("/api/channels/prefs", a.prefs)
	r.Put("/api/channels/prefs", a.setPrefs)
	r.Put("/api/channels/{id}/favorite", a.favorite(true))
	r.Delete("/api/channels/{id}/favorite", a.favorite(false))
	r.Get("/api/channels/options", a.options)
	r.Get("/api/channels/options/search", a.optionsSearch)
	r.Get("/api/channels/options/folders", a.optionsFolders)
	r.Post("/api/channels/preview", a.preview)
	r.Post("/api/channels/suggest", a.suggest)
	r.With(auth.RequireAdmin).Post("/api/channels/generate", a.generate)
	mountFranchises(r, a)
	mountChannelsFetch(r, a)
	r.Post("/api/channels", a.create)
	r.Put("/api/channels/{id}", a.update)
	r.Delete("/api/channels/{id}", a.remove)
	r.Post("/api/channels/removed/{id}/restore", a.restore)
	r.Get("/api/channels/{id}/guide", a.guide)
	r.Get("/api/channels/{id}/logo.png", a.webLogo)
	r.Post("/api/channels/{id}/logo", a.uploadLogo)
	r.Delete("/api/channels/{id}/logo", a.deleteLogo)
	r.Get("/api/channels/live/quality", a.liveQualityInfo)
	r.Get("/api/channels/live/{id}/{name}", a.webLive)
	if a.ext != nil {
		r.Get("/api/channels/live/ext/{id}/{n}", a.extStream)
		if a.relay != nil {
			r.Get("/api/channels/live/ext/{id}/{n}/relay", a.extRelay)
			r.Get("/api/channels/live/ext/{id}/{n}/relay/{ref}", a.extRelay)
		}
	}
}

// mountIPTVLinks: the profile's IPTV addresses (Deps.IPTV only).
func mountIPTVLinks(r chi.Router, a *channelsAPI) {
	r.Get("/api/channels/iptv", a.iptvLinks)
	r.Post("/api/channels/iptv/reset", a.iptvReset)
}

// mountIPTV: the IPTV players' routes (Deps.IPTV only) (a token in the path, no session).
func mountIPTV(r chi.Router, a *channelsAPI) {
	r.Get("/iptv/{token}/playlist.m3u", a.m3u)
	r.Get("/iptv/{token}/playlist.m3u8", a.m3u)
	r.Get("/iptv/{token}/epg.xml", a.epg)
	r.Get("/iptv/{token}/live/{id}/{name}", a.iptvLive)
	r.Get("/iptv/{token}/logo/{name}", a.iptvLogo)
	r.Get("/iptv/{token}/art/{item}", a.iptvArt)
	if a.ext != nil {
		r.Get("/iptv/{token}/ext/{id}", a.iptvExt)
	}
}

// ---- the web app ----

type programJSON struct {
	// ID is "<channel>-<seq>" of the programme's first schedule entry.
	ID       string    `json:"id"`
	ItemID   int64     `json:"itemId"`
	Kind     string    `json:"kind"` // movie | episode
	Title    string    `json:"title"`
	Subtitle string    `json:"subtitle,omitempty"`
	Overview string    `json:"overview,omitempty"`
	Year     int       `json:"year,omitempty"`
	Rating   string    `json:"rating,omitempty"`
	Genres   []string  `json:"genres,omitempty"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Poster   string    `json:"poster,omitempty"`
	Backdrop string    `json:"backdrop,omitempty"`
	// External: a programme from an online source (not in the library).
	External bool `json:"external,omitempty"`
	// Audio and Subtitles: the live stream's renditions this programme
	// really has (nil: unknown; filled for the one on air and the next).
	Audio     []trackJSON `json:"audio,omitempty"`
	Subtitles []trackJSON `json:"subtitles,omitempty"`
	fileID    int64
}

// trackJSON is a rendition of the live stream as one programme fills it:
// Slot is its place in the run's set ("a<n>" audio-<n>.m3u8, "s<n>"
// subs-<n>.m3u8), Name is the HLS rendition's NAME (clients pick by it),
// Label describes the programme's own track («Русский — LostFilm»).
type trackJSON struct {
	Slot  string `json:"slot"`
	Name  string `json:"name"`
	Label string `json:"label"`
	Lang  string `json:"lang"`
	// CleanedOf: the voice-over this one is the cleaned version of (its name)
	CleanedOf string `json:"cleanedOf,omitempty"`
}

type channelJSON struct {
	ID       int64           `json:"id"`
	Number   int             `json:"number"`
	Name     string          `json:"name"`
	Category string          `json:"category"`
	Personal bool            `json:"personal"`
	Auto     bool            `json:"auto"`
	Enabled  bool            `json:"enabled"`
	CanEdit  bool            `json:"canEdit"`
	Favorite bool            `json:"favorite"`
	Logo     int             `json:"logo"` // the gradient (0…6), IPTV only
	Rules    *channels.Rules `json:"rules,omitempty"`
	Now      *programJSON    `json:"now,omitempty"`
	Next     *programJSON    `json:"next,omitempty"`

	// LogoURL: the uploaded logo (absent: none); PickInfo: the picks
	// described, for the editor (channels_fine.go)
	LogoURL  string `json:"logoUrl,omitempty"`
	LogoAuto bool   `json:"logoAuto,omitempty"` // the logo was found by the server (channels/logo_auto.go)
	// LogoAlt: an external channel's guide icon when LogoURL is another
	// one (its tvg-logo): shown when that one does not load
	LogoAlt  string              `json:"logoAlt,omitempty"`
	PickInfo []channels.PickInfo `json:"pickInfo,omitempty"`

	// External: a channel of an external playlist (internal/iptv); Stream
	// is how to play it (channels_external.go). Absent for own channels.
	External bool        `json:"external,omitempty"`
	Stream   *streamJSON `json:"stream,omitempty"`

	// Categories: the ids of its categories (channels_categories.go; the
	// viewer's list only).
	Categories []string `json:"categories,omitempty"`
}

func (a *channelsAPI) toJSON(ctx context.Context, c channels.Channel, v channels.Viewer, favs map[int64]bool) channelJSON {
	name, cat := a.display(ctx, c)
	j := channelJSON{ID: c.ID, Number: c.Number, Name: name, Category: cat, Personal: c.UserID != 0, Auto: c.AutoKey != "",
		Enabled: c.Enabled, CanEdit: channels.CanEdit(c, v), Logo: channels.LogoIndex(c.ID), Favorite: favs[c.ID], LogoURL: logoURL(c),
		LogoAuto: c.LogoVersion != 0 && c.LogoAuto == channels.LogoAutoFound}
	if j.CanEdit {
		r := c.Rules
		j.Rules = &r
	}
	return j
}

// display is c's name and category in the viewer's language; a series'
// own channel takes the series' title as the library's cards show it.
func (a *channelsAPI) display(ctx context.Context, c channels.Channel) (string, string) {
	name, cat := channels.Display(i18n.FromContext(ctx), c)
	if k, v, ok := strings.Cut(c.AutoKey, ":"); ok && k == "series" && !c.Edited && a.cards != nil && a.lib != nil {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil {
			if it, err := a.lib.Item(ctx, id); err == nil {
				if t := a.cards.programTranslation(ctx, it); t != nil {
					name = translatedTitle(t, name)
				}
			}
		}
	}
	return name, cat
}

// programs merges a channel's entries into programmes (the parts of a
// movie are one) with their descriptions, for u (a kid gets no programme
// an addon gave: kidHides); at most limit of them (0: all).
func (a *channelsAPI) programs(ctx context.Context, u auth.User, es []channels.Entry, limit int) ([]programJSON, error) {
	info, err := a.svc.Describe(ctx, itemIDsOf(es))
	if err != nil {
		return nil, err
	}
	return a.programsOf(ctx, u, es, limit, info, a.lib.Item), nil
}

func itemIDsOf(es []channels.Entry) []int64 {
	ids := make([]int64, len(es))
	for i, e := range es {
		ids[i] = e.ItemID
	}
	return ids
}

// programsOf is programs with the entries' items already described (info,
// from one Describe for however many channels) and item the way to read a
// library item (the guide grid keeps the ones it has read).
func (a *channelsAPI) programsOf(ctx context.Context, u auth.User, es []channels.Entry, limit int, info map[int64]channels.Info, item func(context.Context, int64) (library.Item, error)) []programJSON {
	var out []programJSON
	for i := 0; i < len(es) && (limit <= 0 || len(out) < limit); i++ {
		e := es[i]
		end := e.End
		for i+1 < len(es) && channels.SameProgramme(es[i], es[i+1]) {
			i++
			end = es[i].End
		}
		x, ok := info[e.ItemID]
		if !ok || kidHides(u, x) {
			continue
		}
		p := programJSON{ID: strconv.FormatInt(e.Channel, 10) + "-" + strconv.FormatInt(e.Seq, 10), ItemID: e.ItemID, Kind: x.Kind,
			Year: x.Year, Rating: x.Rating, Start: e.Start, End: end,
			Poster: library.ImageURL(x.ArtItem, "poster", x.ArtPoster), fileID: e.FileID}
		for _, g := range x.Genres {
			p.Genres = append(p.Genres, i18n.Genre(ctx, g))
		}
		if x.External {
			// a title outside the library: its TMDB art through the image cache
			p.External, p.Poster, p.Backdrop = true, tmdbArtURL(x.Poster), tmdbArtURL(x.Backdrop)
		} else if it, err := item(ctx, x.ArtItem); err == nil {
			p.Backdrop = library.ImageURL(it.ID, "backdrop", it.Backdrop)
			a.cards.localizeProgram(ctx, &x, it) // the viewer's language
		}
		p.Title, p.Overview = x.Title, x.Overview
		if x.Kind == library.KindEpisode {
			p.Subtitle = channels.EpisodeLabel(x)
		}
		out = append(out, p)
	}
	return out
}

// withNameLanguage is ctx with the renditions' NAMEs as profile u's master
// playlist has them (its interface language; withTracks, live).
func (a *channelsAPI) withNameLanguage(ctx context.Context, u auth.User) context.Context {
	return channels.WithNameLanguage(ctx, a.guideLanguage(ctx, u.ID))
}

// withTracks fills the renditions of channel ch's programme on air at now
// and the next one (the first two from now on), labelled in the viewer's
// language: those of the run's track set (or the set it would have now)
// the programme really has. Their NAMEs are the profile's master
// playlist's (live: both in the profile's interface language): ctx comes
// from withNameLanguage, made once for all the channels of a request.
func (a *channelsAPI) withTracks(ctx context.Context, ch int64, ps []programJSON, now time.Time) {
	lang := i18n.FromContext(ctx)
	n := 0
	for i := range ps {
		p := &ps[i]
		if !p.End.After(now) {
			continue
		}
		if n++; n > 2 {
			return
		}
		audio, subs, ok, err := a.svc.ProgrammeTracks(ctx, ch, p.fileID, lang)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("channels: tracks of file %d: %v", p.fileID, err)
			}
			continue
		}
		if !ok {
			continue // unknown: absent
		}
		p.Audio, p.Subtitles = make([]trackJSON, 0, len(audio)), make([]trackJSON, 0, len(subs))
		for _, l := range audio {
			p.Audio = append(p.Audio, trackJSON{Slot: l.Slot, Name: l.Name, Label: l.Label, Lang: l.Lang, CleanedOf: l.CleanedOf})
		}
		for _, l := range subs {
			p.Subtitles = append(p.Subtitles, trackJSON{Slot: l.Slot, Name: l.Name, Label: l.Label, Lang: l.Lang})
		}
	}
}

// GET /api/channels: the channels the profile sees with what is on now
// and next, in number order — the starred ones first when the profile
// wants them so (channel_prefs, favoritesFirst in the answer); ?manage=1:
// the channels it may edit (disabled ones too). ?brief=1 (the web's list,
// thousands of rows with a big playlist): now and next without their
// descriptions and tracks — the details pane and the player read those
// from the channel's guide.
func (a *channelsAPI) list(w http.ResponseWriter, r *http.Request) {
	ctx, u := r.Context(), userOf(r)
	v := viewerOf(u)
	manage := r.URL.Query().Get("manage") == "1"
	brief := r.URL.Query().Get("brief") == "1"
	cs, err := a.listed(ctx, u, v, manage)
	if err != nil {
		internalErr(w, r, "channels", err)
		return
	}
	favs, err := a.svc.Store.Favorites(ctx, u.ID)
	if err != nil {
		internalErr(w, r, "channels", err)
		return
	}
	last, err := a.svc.Store.LastChannel(ctx, u.ID)
	if err != nil {
		internalErr(w, r, "channels", err)
		return
	}
	prefs, err := a.svc.Store.Prefs(ctx, u.ID)
	if err != nil {
		internalErr(w, r, "channels", err)
		return
	}
	now := time.Now()
	if !manage && !brief {
		ctx = a.withNameLanguage(ctx, u) // once for every channel's tracks
	}
	out := make([]channelJSON, 0, len(cs))
	for _, c := range cs {
		j := a.toJSON(ctx, c, v, favs)
		if manage {
			j = a.withPicks(ctx, j, c)
		} else if err := a.onAir(ctx, u, c, &j, brief, now); err != nil {
			internalErr(w, r, "channels", err)
			return
		}
		out = append(out, j)
	}
	resp := map[string]any{"canManage": u.IsAdmin, "canCreate": !u.IsKid, "favoritesFirst": prefs.FavoritesFirst}
	var lastChannel any // null unless the last channel is still in the list
	if manage {
		removed, err := a.removedJSON(ctx, v)
		if err != nil {
			internalErr(w, r, "channels", err)
			return
		}
		resp["removed"] = removed
	} else {
		var cats []categoryJSON
		out, cats = a.withExternal(r, u, out, favs, prefs.FavoritesFirst, brief, now)
		for _, j := range out {
			if j.ID == last {
				lastChannel = j.ID
			}
		}
		if cats != nil {
			resp["categories"] = cats
		}
	}
	resp["channels"], resp["lastChannel"] = out, lastChannel
	writeJSON(w, http.StatusOK, resp)
}

// listed are the channels the list shows: the ones u sees, or (manage) the
// ones it may edit.
func (a *channelsAPI) listed(ctx context.Context, u auth.User, v channels.Viewer, manage bool) ([]channels.Channel, error) {
	if !manage {
		return a.svc.Store.Visible(ctx, v)
	}
	all, err := a.svc.Store.All(ctx)
	var cs []channels.Channel
	for _, c := range all {
		// external channels have their own editor (/api/tv/…)
		if !c.External() && channels.CanEdit(c, v) && (c.UserID == 0 || c.UserID == u.ID) {
			cs = append(cs, c)
		}
	}
	return cs, err
}

// onAir sets what is on now and next of channel c in j (brief: without
// descriptions and tracks) and its categories. ctx comes from
// withNameLanguage unless brief.
func (a *channelsAPI) onAir(ctx context.Context, u auth.User, c channels.Channel, j *channelJSON, brief bool, now time.Time) error {
	es, err := a.svc.Store.Range(ctx, c.ID, now, now.Add(4*time.Hour))
	if err != nil {
		return err
	}
	ps, err := a.programs(ctx, u, es, 2) // only now and next are shown
	if err != nil {
		return err
	}
	if brief {
		ps = briefPrograms(ps)
	} else {
		a.withTracks(ctx, c.ID, ps, now)
	}
	if u.IsKid && len(ps) > 0 && ps[0].Start.After(now) {
		// what is on air was left out for the kid: only what is next
		j.Next = &ps[0]
	} else {
		if len(ps) > 0 {
			j.Now = &ps[0]
		}
		if len(ps) > 1 {
			j.Next = &ps[1]
		}
	}
	j.Categories = ownCats(c, j.Category)
	return nil
}

// withExternal adds the external channels u sees to the list out, in number
// order (the starred ones first when favoritesFirst), and returns the
// categories of all of them.
func (a *channelsAPI) withExternal(r *http.Request, u auth.User, out []channelJSON, favs map[int64]bool, favoritesFirst, brief bool, now time.Time) ([]channelJSON, []categoryJSON) {
	ctx := r.Context()
	names, pos := a.sourceNames(ctx)
	xs := sortedExt(a.extFor(r, u, ""))
	progs := a.extProgrammes(ctx, xs, now, now.Add(4*time.Hour))
	for _, x := range xs {
		j := a.extJSON(r, x, favs)
		j.Categories = extCats(x, len(names))
		if ps := progs[x.ChannelID]; len(ps) > 0 {
			if brief {
				ps = briefPrograms(ps[:min(2, len(ps))])
			}
			j.Now = &ps[0]
			if len(ps) > 1 {
				j.Next = &ps[1]
			}
		}
		out = append(out, j)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	if favoritesFirst {
		channels.FavoritesFirst(out, favs, func(c channelJSON) int64 { return c.ID })
	}
	lists := make([][]string, len(out))
	for i, j := range out {
		lists[i] = j.Categories
	}
	cats := a.categoriesOf(r, lists, names, pos)
	for i := range out {
		out[i].Categories = lists[i]
	}
	return out, cats
}

// urlID is the positive id the path's {name} holds.
func urlID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, name), 10, 64)
	return id, err == nil && id > 0
}

func (a *channelsAPI) channelParam(w http.ResponseWriter, r *http.Request) (channels.Channel, bool) {
	id, ok := urlID(r, "id")
	if !ok {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return channels.Channel{}, false
	}
	c, err := a.svc.Store.Get(r.Context(), id)
	if errors.Is(err, channels.ErrNotFound) {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return c, false
	}
	if err != nil {
		internalErr(w, r, "channel", err)
		return c, false
	}
	return c, true
}

// GET /api/channels/{id}/guide?hours=: the schedule from now on.
func (a *channelsAPI) guide(w http.ResponseWriter, r *http.Request) {
	c, ok := a.channelParam(w, r)
	if !ok {
		return
	}
	u := userOf(r)
	x, ok := a.sees(r, u, c)
	if !ok {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return
	}
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours <= 0 || hours > 48 {
		hours = 24
	}
	now := time.Now()
	if c.External() {
		favs, err := a.svc.Store.Favorites(r.Context(), u.ID)
		if err != nil {
			internalErr(w, r, "guide", err)
			return
		}
		ps := a.extProgrammes(r.Context(), []iptv.ExtChannel{x}, now, now.Add(time.Duration(hours)*time.Hour))[c.ID]
		if ps == nil {
			ps = []programJSON{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"channel": a.extJSON(r, x, favs), "programs": ps})
		return
	}
	es, err := a.svc.Store.Range(r.Context(), c.ID, now, now.Add(time.Duration(hours)*time.Hour))
	if err != nil {
		internalErr(w, r, "guide", err)
		return
	}
	ctx := a.withNameLanguage(r.Context(), u)
	ps, err := a.programs(ctx, u, es, 0)
	if err != nil {
		internalErr(w, r, "guide", err)
		return
	}
	a.withTracks(ctx, c.ID, ps, now)
	if ps == nil {
		ps = []programJSON{}
	}
	favs, err := a.svc.Store.Favorites(r.Context(), u.ID)
	if err != nil {
		internalErr(w, r, "guide", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"channel": a.toJSON(r.Context(), c, viewerOf(u), favs), "programs": ps})
}

type optionTitle struct {
	ID       int64  `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Year     int    `json:"year,omitempty"`
	Episodes int    `json:"episodes,omitempty"`
}

type optionProfile struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// GET /api/channels/options: what the editor offers — genres, decades,
// movies and series, and (for admins) the profiles whose library a
// channel may play.
func (a *channelsAPI) options(w http.ResponseWriter, r *http.Request) {
	ctx, u := r.Context(), userOf(r)
	cat := a.svc.Builder.Catalog
	units, err := cat.Units(ctx)
	if err != nil {
		internalErr(w, r, "channel options", err)
		return
	}
	limit := u.RatingLimit()
	var visible []channels.Unit
	for _, x := range units {
		if library.RatingAllowed(limit, library.Item{Kind: x.Kind, Rating: x.Rating}) {
			visible = append(visible, x)
		}
	}
	progs, err := cat.Progs(ctx, visible)
	if err != nil {
		internalErr(w, r, "channel options", err)
		return
	}
	genres := map[string]bool{}
	decades := map[int]bool{}
	titles := []optionTitle{}
	for _, x := range visible {
		if len(progs[x.ID]) == 0 {
			continue
		}
		for _, g := range x.Genres {
			genres[g] = true
		}
		if x.Year >= 1900 {
			decades[x.Year/10*10] = true
		}
		t := optionTitle{ID: x.ID, Kind: x.Kind, Title: x.Title, Year: x.Year}
		if x.Kind == library.KindSeries {
			t.Episodes = len(progs[x.ID])
		}
		titles = append(titles, t)
	}
	sort.Slice(titles, func(i, j int) bool { return strings.ToLower(titles[i].Title) < strings.ToLower(titles[j].Title) })
	type genre struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	gs := []genre{}
	for g := range genres {
		gs = append(gs, genre{Key: g, Name: i18n.Genre(ctx, g)})
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].Name < gs[j].Name })
	ds := []int{}
	for d := range decades {
		ds = append(ds, d)
	}
	sort.Ints(ds)
	profiles := []optionProfile{}
	if u.IsAdmin && a.users != nil {
		us, err := a.users.List(ctx)
		if err != nil {
			internalErr(w, r, "channel options", err)
			return
		}
		for _, p := range us {
			if !p.IsKid {
				profiles = append(profiles, optionProfile{ID: p.ID, Name: p.Name})
			}
		}
	}
	// extrasAvailable: the editor offers «titles outside the library»
	// (Rules.Extras) only where this server can play them
	// the tags beyond genres and decades (channels_tags.go); aiAvailable:
	// «Опишите канал» has a language model behind it, not the words alone
	countries, languages, keywords, yearMin, yearMax := tagOptions(visible)
	writeJSON(w, http.StatusOK, map[string]any{"genres": gs, "decades": ds, "titles": titles, "profiles": profiles,
		"extrasAvailable": !u.IsKid && a.svc.ExtrasReady(ctx),
		"countries":       countries, "languages": languages, "keywords": keywords, "yearMin": yearMin, "yearMax": yearMax,
		"aiAvailable": a.svc.Model(ctx) != nil,
		// fetchAvailable: «С докачкой» (Rules.Fetch), an admin's, where an
		// addon fetches and TMDB names the titles
		"fetchAvailable": u.IsAdmin && !u.IsKid && a.svc.FetchCatalog != nil && a.svc.FetchReady(ctx),
		"fetchGlobalGB":  a.svc.Store.FetchGlobalGB(ctx)})
}

type channelBody struct {
	Name     string         `json:"name"`
	Number   int            `json:"number"`
	Category string         `json:"category"`
	Personal bool           `json:"personal"`
	Enabled  *bool          `json:"enabled"`
	Rules    channels.Rules `json:"rules"`
}

func (a *channelsAPI) storeErr(w http.ResponseWriter, r *http.Request, err error) {
	var inv *channels.Invalid
	switch {
	case errors.As(err, &inv):
		writeErr(w, r, http.StatusBadRequest, inv.Msg)
	case errors.Is(err, channels.ErrNumberTaken):
		writeErr(w, r, http.StatusConflict, "Этот номер уже занят другим каналом")
	default:
		internalErr(w, r, "channel", err)
	}
}

// apply puts the body into c for profile u: a non-admin's channel is its
// own and plays its library or the whole one. A channel's number is the
// administrator's to type (a typed number is kept and pushes the shared
// lineup around for every viewer): another profile's body number is
// ignored, the channel keeps the one it has (a new one gets the next free).
func (b channelBody) apply(c *channels.Channel, u auth.User) {
	c.Name, c.Category, c.Rules = b.Name, b.Category, b.Rules
	if u.IsAdmin {
		c.Number = b.Number
	}
	if b.Enabled != nil {
		c.Enabled = *b.Enabled
	}
	if !u.IsAdmin || b.Personal {
		c.UserID = u.ID
	} else {
		c.UserID = 0
	}
}

// POST /api/channels
func (a *channelsAPI) create(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	if u.IsKid {
		writeErr(w, r, http.StatusForbidden, "Детский профиль не создаёт каналы")
		return
	}
	var b channelBody
	if !decode(w, r, &b) {
		return
	}
	if b.Rules.Fetch != nil && !u.IsAdmin {
		writeErr(w, r, http.StatusForbidden, msgFetchAdmin)
		return
	}
	c := channels.Channel{Enabled: true}
	b.apply(&c, u)
	c.NumberManual = c.Number > 0 // only an administrator's body carries one (apply)
	c, err := a.svc.Store.Create(r.Context(), c)
	if err != nil {
		a.storeErr(w, r, err)
		return
	}
	if err := a.svc.BuildChannel(r.Context(), c); err != nil {
		log.Printf("channels: build %d: %v", c.ID, err)
	}
	if channels.FetchOn(c.Rules) {
		a.svc.FetchKick()
	}
	writeJSON(w, http.StatusCreated, a.withPicks(r.Context(), a.toJSON(r.Context(), c, viewerOf(u), nil), c))
}

// PUT /api/channels/{id}
func (a *channelsAPI) update(w http.ResponseWriter, r *http.Request) {
	c, ok := a.channelParam(w, r)
	if !ok {
		return
	}
	u := userOf(r)
	if !channels.CanEdit(c, viewerOf(u)) {
		writeErr(w, r, http.StatusForbidden, msgChannelAdminOnly)
		return
	}
	if c.External() {
		writeErr(w, r, http.StatusBadRequest, msgExternalEdit)
		return
	}
	var b channelBody
	if !decode(w, r, &b) {
		return
	}
	old, owner := c, c.UserID
	shown, shownCat := a.display(r.Context(), old)
	b.apply(&c, u)
	if u.IsAdmin && owner != 0 && owner != u.ID {
		c.UserID = owner // another profile's channel stays theirs
	}
	// what the client was shown (a generated channel's name and group in the
	// viewer's language) sent back is no change: the stored ones stay
	if b.Name == shown {
		c.Name = old.Name
	}
	if b.Category == shownCat {
		c.Category = old.Category
	}
	// rules the editor has no field for: a body that omits them (an older
	// or cached client rebuilds the rules from its form) keeps the stored
	if len(c.Rules.NotGenres) == 0 {
		c.Rules.NotGenres = old.Rules.NotGenres
	}
	if c.Rules.AudioLang == "" {
		c.Rules.AudioLang = old.Rules.AudioLang
	}
	// fetching is the admin's: another profile's edit keeps it as it was
	if !u.IsAdmin {
		c.Rules.Fetch = old.Rules.Fetch
	}
	// an administrator's edit of a generated channel is kept by the
	// generator; a number, a logo or showing it again is not
	if c.AutoKey != "" && channels.Edits(old, c) {
		c.Edited = true
	}
	c, err := a.svc.Store.Update(r.Context(), c)
	if err != nil {
		a.storeErr(w, r, err)
		return
	}
	if !c.Enabled && a.svc.Live != nil {
		a.svc.Live.Stop(c.ID)
	}
	if c.Enabled {
		if err := a.svc.BuildChannel(r.Context(), c); err != nil {
			log.Printf("channels: build %d: %v", c.ID, err)
		}
	}
	if channels.FetchOn(c.Rules) || channels.FetchOn(old.Rules) {
		a.svc.FetchKick() // the pass names the titles, asks, or lets go
	}
	writeJSON(w, http.StatusOK, a.withPicks(r.Context(), a.toJSON(r.Context(), c, viewerOf(u), nil), c))
}

// DELETE /api/channels/{id}: the channel, its schedule and its number go; a
// generated channel is also remembered as deleted (channel_removed), so the
// generator does not make it again, until POST /api/channels/removed/{id}/restore.
// An external (IPTV) channel is hidden in its source's editor instead.
func (a *channelsAPI) remove(w http.ResponseWriter, r *http.Request) {
	c, ok := a.channelParam(w, r)
	if !ok {
		return
	}
	if !channels.CanEdit(c, viewerOf(userOf(r))) {
		writeErr(w, r, http.StatusForbidden, msgChannelAdminOnly)
		return
	}
	if c.External() {
		writeErr(w, r, http.StatusBadRequest, msgExternalEdit) // the source's editor hides it
		return
	}
	if err := a.svc.Store.Delete(r.Context(), c.ID); err != nil {
		if errors.Is(err, channels.ErrNotFound) { // deleted meanwhile
			writeErr(w, r, http.StatusNotFound, "Канал не найден")
			return
		}
		internalErr(w, r, "channel delete", err)
		return
	}
	if err := a.svc.RemoveLogo(r.Context(), c.ID); err != nil { // its uploaded logo goes with it
		log.Printf("channels: logo of %d: %v", c.ID, err)
	}
	if a.svc.Live != nil {
		a.svc.Live.Stop(c.ID)
	}
	if c.Rules.Fetch != nil {
		a.svc.FetchKick() // the pass lets go of what was fetched for it (the clean-up's rules)
	}
	w.WriteHeader(http.StatusNoContent)
}

type removedJSON struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
	Personal bool   `json:"personal"`
}

// removedJSON lists the deleted generated channels v may give back, in v's language.
func (a *channelsAPI) removedJSON(ctx context.Context, v channels.Viewer) ([]removedJSON, error) {
	rs, err := a.svc.Store.Removed(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]removedJSON, 0, len(rs))
	for _, rm := range rs {
		if !channels.CanRestore(rm, v) {
			continue
		}
		name, cat := a.display(ctx, rm.Channel())
		out = append(out, removedJSON{ID: rm.ID, Name: name, Category: cat, Personal: rm.UserID != 0})
	}
	return out, nil
}

// POST /api/channels/removed/{id}/restore: a deleted generated channel may be
// made again; it is made now when the library has enough for it ({restored}).
func (a *channelsAPI) restore(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := urlID(r, "id")
	if !ok {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return
	}
	rm, err := a.svc.Store.GetRemoved(ctx, id)
	if errors.Is(err, channels.ErrNotFound) {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return
	}
	if err != nil {
		internalErr(w, r, "channel restore", err)
		return
	}
	if !channels.CanRestore(rm, viewerOf(userOf(r))) {
		writeErr(w, r, http.StatusForbidden, msgChannelAdminOnly)
		return
	}
	if err := a.svc.Store.Restore(ctx, id); err != nil && !errors.Is(err, channels.ErrNotFound) {
		internalErr(w, r, "channel restore", err)
		return
	}
	if _, err := a.svc.Generator.Sync(ctx); err != nil {
		internalErr(w, r, "channel restore", err)
		return
	}
	restored := false
	all, err := a.svc.Store.All(ctx)
	if err != nil {
		internalErr(w, r, "channel restore", err)
		return
	}
	for _, c := range all {
		if c.AutoKey == rm.AutoKey && !c.External() {
			restored = true
			if err := a.svc.BuildChannel(ctx, c); err != nil {
				log.Printf("channels: build %d: %v", c.ID, err)
			}
		}
	}
	a.svc.Kick() // the rest of the lineup follows in the background
	writeJSON(w, http.StatusOK, map[string]bool{"restored": restored})
}

// POST /api/channels/generate (admin): the generated channels now;
// ?reset=1 rebuilds the generated set (deleted ones given back, the ones the
// library has not enough for dropped; channels an admin made or edited stay).
func (a *channelsAPI) generate(w http.ResponseWriter, r *http.Request) {
	sync := a.svc.Generator.Sync
	if r.URL.Query().Get("reset") == "1" {
		sync = a.svc.Generator.Reset
	}
	res, err := sync(r.Context())
	if err != nil {
		internalErr(w, r, "channels generate", err)
		return
	}
	if err := a.svc.Refresh(r.Context()); err != nil {
		log.Printf("channels: refresh: %v", err)
	}
	writeJSON(w, http.StatusOK, map[string]int{"created": res.Created, "updated": res.Updated, "dropped": res.Dropped})
}

func (a *channelsAPI) iptvBase(r *http.Request, tok string) string {
	return a.network.Origin(r) + "/iptv/" + tok
}

func (a *channelsAPI) iptvAnswer(w http.ResponseWriter, r *http.Request, tok string) {
	base := a.iptvBase(r, tok)
	writeJSON(w, http.StatusOK, map[string]string{"playlist": base + "/playlist.m3u", "guide": base + "/epg.xml"})
}

// GET /api/channels/iptv: the profile's M3U and XMLTV addresses (the
// token is made on first use).
func (a *channelsAPI) iptvLinks(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	tok, err := a.tokens.Current(r.Context(), u.ID, iptvProto, iptvProto)
	if err == nil && tok == "" {
		tok, err = a.tokens.Issue(r.Context(), u.ID, iptvProto, auth.Device{ID: iptvProto, Name: "IPTV", Client: "IPTV"})
	}
	if err != nil {
		internalErr(w, r, "iptv token", err)
		return
	}
	a.iptvAnswer(w, r, tok)
}

// POST /api/channels/iptv/reset: a new token; the old links stop working.
func (a *channelsAPI) iptvReset(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	tok, err := a.tokens.Issue(r.Context(), u.ID, iptvProto, auth.Device{ID: iptvProto, Name: "IPTV", Client: "IPTV"})
	if err != nil {
		internalErr(w, r, "iptv token", err)
		return
	}
	a.iptvAnswer(w, r, tok)
}

// GET /api/channels/{id}/logo.png
func (a *channelsAPI) webLogo(w http.ResponseWriter, r *http.Request) {
	c, ok := a.channelParam(w, r)
	if !ok {
		return
	}
	if _, ok := a.sees(r, userOf(r), c); !ok && !channels.CanEdit(c, viewerOf(userOf(r))) {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return
	}
	a.serveLogo(w, r, c)
}

// GET /api/channels/live/{id}/{name}: the web player's stream.
func (a *channelsAPI) webLive(w http.ResponseWriter, r *http.Request) {
	a.live(w, r, userOf(r))
}

// live serves a channel's playlist (index.m3u8), subtitle cues or a
// segment to u.
func (a *channelsAPI) live(w http.ResponseWriter, r *http.Request, u auth.User) {
	if a.svc.Live == nil {
		writeErr(w, r, http.StatusServiceUnavailable, "Трансляция каналов недоступна")
		return
	}
	c, ok := a.channelParam(w, r)
	if !ok {
		return
	}
	if !channels.VisibleTo(c, viewerOf(u)) {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return
	}
	ctx := r.Context()
	if u.IsKid {
		// a programme an addon gave may be in the stream (from the kept
		// segments behind the clock to the lead ahead of it): not for a
		// kid (fail closed: a failed look is a refusal too)
		behind, ahead, now := a.svc.Live.Span()
		if on, err := a.addonExtraNear(ctx, c.ID, now.Add(-behind), now.Add(ahead)); err != nil || on {
			writeErr(w, r, http.StatusForbidden, msgAddonKid)
			return
		}
	}
	name := chi.URLParam(r, "name")
	// «Качество»: the run of the quality asked for (?q=, as the film
	// player's menu: auto | original | 1080 | 720 | 480); every URI of
	// its playlists carries the quality it resolved to
	variant, quality := a.liveQuality(r)
	ctx = channels.WithVariant(ctx, variant)
	switch {
	case strings.HasSuffix(name, ".m3u8"):
		a.servePlaylist(ctx, w, r, u, c, name, quality)
	case strings.HasSuffix(name, ".vtt"):
		b, err := a.svc.Live.VTT(ctx, c.ID, name)
		if err != nil {
			noSegment(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Write(b)
	default:
		a.serveSegment(ctx, w, r, u, c, name)
	}
}

func noSegment(w http.ResponseWriter, r *http.Request) {
	writeErr(w, r, http.StatusNotFound, "Фрагмент не найден")
}

// servePlaylist answers a playlist of channel c's run (live).
func (a *channelsAPI) servePlaylist(ctx context.Context, w http.ResponseWriter, r *http.Request, u auth.User, c channels.Channel, name string, quality qualityInfo) {
	if name == "index.m3u8" {
		// the renditions named in the profile's interface language (as its guide names them)
		ctx = a.withNameLanguage(ctx, u)
		// and DEFAULT where the profile's «Мои языки» would pick (a film's defaults)
		if a.cards != nil {
			if p, err := a.cards.prefsFor(ctx, u.ID); err == nil {
				ctx = channels.WithTrackPrefs(ctx, channels.TrackPrefs{AudioLangs: p.AudioLangs, SubMode: p.SubMode, SubLangs: p.SubLangs})
			} else if ctx.Err() == nil {
				log.Printf("channels: playback prefs of profile %d: %v", u.ID, err)
			}
		}
	}
	// every playlist, not the master alone: a player reloads the media
	// playlists for as long as it plays, past the limit or the hours
	if ref := a.screen.Allow(ctx, u, screentime.Video); ref != nil {
		w.Header().Set("X-Vault-Error", "screen-time")
		writeErr(w, r, http.StatusForbidden, ref.Message)
		return
	}
	if name == "index.m3u8" {
		a.screen.Opened(ctx, u, screentime.Video, liveScreenKey(c), 0)
	}
	b, err := a.svc.Live.Playlist(ctx, c.ID, name)
	if errors.Is(err, channels.ErrNoSegment) {
		noSegment(w, r)
		return
	}
	if err != nil {
		a.liveErr(w, r, err)
		return
	}
	// an original that was chosen is said too: without ?q= a remote viewer's
	// next request is «Авто», which is capped and runs a second encoder
	if quality.Applied != qualityOriginal || quality.Selected == qualityOriginal {
		b = withSegmentQuery(b, "q="+quality.Applied)
	}
	if key, keyed := auth.ViaMediaKey(ctx); keyed {
		// AVPlayer fetches the renditions and segments without the
		// app's headers: each one carries the key
		b = withSegmentQuery(b, "mk="+url.QueryEscape(key))
	}
	w.Header().Set("X-Antresol-Quality", quality.Applied)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Write(b)
}

// liveScreenKey is the screen time key of channel c's stream.
func liveScreenKey(c channels.Channel) string { return "channel:" + strconv.FormatInt(c.ID, 10) }

// serveSegment answers a segment of channel c's run (live).
func (a *channelsAPI) serveSegment(ctx context.Context, w http.ResponseWriter, r *http.Request, u auth.User, c channels.Channel, name string) {
	p, dur, err := a.svc.Live.Segment(ctx, c.ID, name)
	if err != nil {
		noSegment(w, r)
		return
	}
	if strings.HasPrefix(name, "seg") {
		// screen time counts the picture (each audio rendition would count it again)
		a.screen.Signal(ctx, u, screentime.Signal{Category: screentime.Video, Key: liveScreenKey(c), Media: time.Duration(dur * float64(time.Second))})
	}
	f, err := os.Open(p)
	if err != nil {
		noSegment(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		noSegment(w, r)
		return
	}
	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

// liveQuality is the quality ?q= asks a channel's stream in (none or
// unknown: «Авто» — the channel's own stream at home, «Качество вне дома»
// outside it, as for a film) and the variant of the channel that plays it.
func (a *channelsAPI) liveQuality(r *http.Request) (channels.Variant, qualityInfo) {
	q := qualityInfo{Selected: r.URL.Query().Get("q")}
	if _, ok := qualityCaps[q.Selected]; !ok && q.Selected != qualityOriginal {
		q.Selected = qualityAuto
	}
	q.Applied = q.Selected
	if a.cards != nil {
		q.Remote = viewerRemote(&a.cards.Deps, r)
	}
	if q.Selected == qualityAuto {
		q.Applied = qualityOriginal
		if q.Remote {
			q.Applied = savedRemoteQuality(&a.cards.Deps, r)
		}
	}
	cp, ok := qualityCaps[q.Applied]
	if !ok {
		return channels.Variant{}, q
	}
	return channels.Variant{Height: cp.height, Bitrate: cp.bitrate}, q
}

// GET /api/channels/live/quality?q=: what the live player's «Качество»
// means right now (as a film's: selected, applied, remote).
func (a *channelsAPI) liveQualityInfo(w http.ResponseWriter, r *http.Request) {
	_, q := a.liveQuality(r)
	writeJSON(w, http.StatusOK, q)
}

// withSegmentQuery adds q to every URI of a live playlist: the segment and
// rendition lines and the URI="…" attributes of the master.
func withSegmentQuery(playlist []byte, q string) []byte {
	lines := strings.Split(string(playlist), "\n")
	for i, l := range lines {
		switch {
		case l != "" && !strings.HasPrefix(l, "#"):
			lines[i] = withQuery(l, q)
		case strings.HasPrefix(l, "#EXT-X-MEDIA:"):
			if a, rest, ok := strings.Cut(l, `URI="`); ok {
				if uri, tail, ok := strings.Cut(rest, `"`); ok {
					lines[i] = a + `URI="` + withQuery(uri, q) + `"` + tail
				}
			}
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func (a *channelsAPI) liveErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, channels.ErrBusy):
		w.Header().Set("Retry-After", "30")
		writeErr(w, r, http.StatusServiceUnavailable, "Сейчас идёт слишком много каналов — попробуйте позже")
	case errors.Is(err, channels.ErrNotReady):
		w.Header().Set("Retry-After", "2")
		writeErr(w, r, http.StatusServiceUnavailable, "Канал запускается — повторите через пару секунд")
	case errors.Is(err, context.Canceled):
	default:
		log.Printf("channels: live: %v", err)
		writeErr(w, r, http.StatusServiceUnavailable, "На канале сейчас нечего показывать")
	}
}

// visibleChannel is the {id} channel when u sees it (else a 404 written).
func (a *channelsAPI) visibleChannel(w http.ResponseWriter, r *http.Request, u auth.User) (channels.Channel, bool) {
	c, ok := a.channelParam(w, r)
	if !ok {
		return c, false
	}
	if _, ok := a.sees(r, u, c); !ok {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return c, false
	}
	return c, true
}

// PUT|DELETE /api/channels/{id}/favorite: star or unstar a channel.
func (a *channelsAPI) favorite(on bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := userOf(r)
		c, ok := a.visibleChannel(w, r, u)
		if !ok {
			return
		}
		if err := a.svc.Store.SetFavorite(r.Context(), u.ID, c.ID, on); err != nil {
			internalErr(w, r, "channel favorite", err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// briefPrograms: copies of ps without their descriptions and tracks
// (GET /api/channels?brief=1).
func briefPrograms(ps []programJSON) []programJSON {
	out := make([]programJSON, len(ps))
	for i, p := range ps {
		p.Overview, p.Audio, p.Subtitles = "", nil, nil
		out[i] = p
	}
	return out
}

// GET /api/channels/prefs: the profile's own choices for its channel list.
func (a *channelsAPI) prefs(w http.ResponseWriter, r *http.Request) {
	p, err := a.svc.Store.Prefs(r.Context(), userOf(r).ID)
	if err != nil {
		internalErr(w, r, "channel prefs", err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// PUT /api/channels/prefs {favoritesFirst}
func (a *channelsAPI) setPrefs(w http.ResponseWriter, r *http.Request) {
	var b channels.Prefs
	if !decode(w, r, &b) {
		return
	}
	if err := a.svc.Store.SetPrefs(r.Context(), userOf(r).ID, b); err != nil {
		internalErr(w, r, "channel prefs", err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// PUT /api/channels/last {channelId}: the channel the profile tuned in
// (a TV's «last channel»; never media progress or history).
func (a *channelsAPI) setLast(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	var b struct {
		ChannelID int64 `json:"channelId"`
	}
	if !decode(w, r, &b) {
		return
	}
	c, err := a.svc.Store.Get(r.Context(), b.ChannelID)
	if errors.Is(err, channels.ErrNotFound) || (err == nil && !a.seesOK(r, u, c)) {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return
	}
	if err != nil {
		internalErr(w, r, "last channel", err)
		return
	}
	if err := a.svc.Store.SetLastChannel(r.Context(), u.ID, c.ID); err != nil {
		internalErr(w, r, "last channel", err)
		return
	}
	if x, ok := a.sees(r, u, c); ok && a.relay != nil && len(x.Streams) > 0 {
		// tuned in to an external channel: have a look at its audio, so that
		// the next time the clients know whether it is silent
		a.relay.warm(x.Streams[0], r.UserAgent())
	}
	w.WriteHeader(http.StatusNoContent)
}

type channelEPGJSON struct {
	ID       int64         `json:"id"`
	Number   int           `json:"number"`
	Name     string        `json:"name"`
	Category string        `json:"category"`
	Favorite bool          `json:"favorite"`
	Programs []programJSON `json:"programs"`

	LogoURL string `json:"logoUrl,omitempty"` // the uploaded logo (absent: none); an external channel's tvg-logo
	LogoAlt string `json:"logoAlt,omitempty"` // an external channel's guide icon when logoUrl is another one
	// External: a channel of an external playlist (its stream: the list's).
	External bool `json:"external,omitempty"`
	// Categories: as the list's (channels_categories.go).
	Categories []string `json:"categories,omitempty"`
}

// GET /api/channels/epg?from=<RFC3339>&hours=<1…24>: the guide grid —
// every channel the profile sees with the programmes overlapping
// [from, from+hours). from is clamped to now − 12 h … now + 47 h.
func (a *channelsAPI) epgGrid(w http.ResponseWriter, r *http.Request) {
	ctx, u := r.Context(), userOf(r)
	v := viewerOf(u)
	now := time.Now()
	from := now.Add(-time.Hour).Truncate(30 * time.Minute)
	if s := r.URL.Query().Get("from"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			writeErr(w, r, http.StatusBadRequest, "Неверное время начала")
			return
		}
		from = t
	}
	if lo := now.Add(-12 * time.Hour); from.Before(lo) {
		from = lo
	}
	if hi := now.Add(47 * time.Hour); from.After(hi) {
		from = hi
	}
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours <= 0 {
		hours = 6
	}
	hours = min(hours, 24)
	to := from.Add(time.Duration(hours) * time.Hour)
	cs, err := a.svc.Store.Visible(ctx, v)
	if err != nil {
		internalErr(w, r, "epg", err)
		return
	}
	favs, err := a.svc.Store.Favorites(ctx, u.ID)
	if err != nil {
		internalErr(w, r, "epg", err)
		return
	}
	out := make([]channelEPGJSON, 0, len(cs))
	tctx := a.withNameLanguage(ctx, u) // once for every channel's tracks
	// the programmes of every channel in one read, described together: a
	// guide of hundreds of channels is not hundreds of queries per channel
	chIDs := make([]int64, len(cs))
	for i, c := range cs {
		chIDs[i] = c.ID
	}
	entries, err := a.svc.Store.RangeOf(ctx, chIDs, from, to)
	if err != nil {
		internalErr(w, r, "epg", err)
		return
	}
	var all []int64
	for _, c := range cs {
		all = append(all, itemIDsOf(entries[c.ID])...)
	}
	info, err := a.svc.Describe(ctx, all)
	if err != nil {
		internalErr(w, r, "epg", err)
		return
	}
	read := map[int64]library.Item{} // the same series art serves many programmes
	item := func(ctx context.Context, id int64) (library.Item, error) {
		if it, ok := read[id]; ok {
			return it, nil
		}
		it, err := a.lib.Item(ctx, id)
		if err == nil {
			read[id] = it
		}
		return it, err
	}
	for _, c := range cs {
		ps := a.programsOf(ctx, u, entries[c.ID], 0, info, item)
		a.withTracks(tctx, c.ID, ps, now)
		if ps == nil {
			ps = []programJSON{}
		}
		name, cat := a.display(ctx, c)
		out = append(out, channelEPGJSON{ID: c.ID, Number: c.Number, Name: name, Category: cat, Favorite: favs[c.ID], Programs: ps, LogoURL: logoURL(c), Categories: ownCats(c, cat)})
	}
	xs := sortedExt(a.extFor(r, u, ""))
	names, pos := a.sourceNames(ctx)
	if len(xs) > 0 {
		progs := a.extProgrammes(ctx, xs, from, to)
		for _, x := range xs {
			ps := progs[x.ChannelID]
			if ps == nil {
				ps = []programJSON{}
			}
			c := x.Channel
			out = append(out, channelEPGJSON{ID: c.ID, Number: c.Number, Name: c.Name, Category: c.Category, Favorite: favs[c.ID], Programs: ps,
				LogoURL: extLogoURL(x), LogoAlt: extLogoAlt(x), External: true, Categories: extCats(x, len(names))})
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	}
	// the same categories as the list's (the most common tags only)
	lists := make([][]string, len(out))
	for i, c := range out {
		lists[i] = c.Categories
	}
	a.categoriesOf(r, lists, names, pos)
	for i := range out {
		out[i].Categories = lists[i]
	}
	if p, err := a.svc.Store.Prefs(ctx, u.ID); err == nil && p.FavoritesFirst {
		channels.FavoritesFirst(out, favs, func(c channelEPGJSON) int64 { return c.ID })
	}
	writeJSON(w, http.StatusOK, map[string]any{"from": from.UTC(), "to": to.UTC(), "channels": out})
}

// ---- IPTV players ----

// iptvUser is the profile of the path's token, or an answer already
// written: an unknown token is 404 (as a path that does not exist), a
// passwordless profile outside the home network 403.
func (a *channelsAPI) iptvUser(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	tok := chi.URLParam(r, "token")
	u, err := a.tokens.LookupProto(r.Context(), tok, iptvProto)
	if errors.Is(err, auth.ErrNotFound) {
		http.NotFound(w, r)
		return u, false
	}
	if err != nil {
		internalErr(w, r, "iptv token", err)
		return u, false
	}
	if !u.HasPassword && !a.network.IsTrusted(r) {
		writeErr(w, r, http.StatusForbidden, auth.MsgRemotePasswordless)
		return u, false
	}
	return u, true
}

// GET /iptv/{token}/playlist.m3u
func (a *channelsAPI) m3u(w http.ResponseWriter, r *http.Request) {
	u, ok := a.iptvUser(w, r)
	if !ok {
		return
	}
	cs, err := a.svc.Store.Visible(r.Context(), viewerOf(u))
	if err != nil {
		internalErr(w, r, "m3u", err)
		return
	}
	a.localizeChannels(i18n.WithLanguage(r.Context(), a.guideLanguage(r.Context(), u.ID)), cs)
	tok := chi.URLParam(r, "token")
	ext := a.iptvExternals(r, u, tok, time.Time{}, time.Time{})
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if err := channels.WriteM3UWith(w, a.iptvBase(r, tok), cs, ext); err != nil {
		log.Printf("channels: m3u: %v", err)
	}
}

// GET /iptv/{token}/epg.xml: now − 12 h … now + 48 h.
func (a *channelsAPI) epg(w http.ResponseWriter, r *http.Request) {
	u, ok := a.iptvUser(w, r)
	if !ok {
		return
	}
	// in the link profile's interface language
	lang := a.guideLanguage(r.Context(), u.ID)
	ctx := i18n.WithLanguage(r.Context(), lang)
	cs, err := a.svc.Store.Visible(ctx, viewerOf(u))
	if err != nil {
		internalErr(w, r, "epg", err)
		return
	}
	a.localizeChannels(ctx, cs)
	now := time.Now()
	g := channels.Guide{Base: a.iptvBase(r, chi.URLParam(r, "token")), Channels: cs, Entries: map[int64][]channels.Entry{}, Lang: lang}
	var ids []int64
	for _, c := range cs {
		es, err := a.svc.Store.Range(ctx, c.ID, now.Add(-12*time.Hour), now.Add(48*time.Hour))
		if err != nil {
			internalErr(w, r, "epg", err)
			return
		}
		g.Entries[c.ID] = es
		for _, e := range es {
			ids = append(ids, e.ItemID)
		}
	}
	if g.Info, err = a.svc.Describe(ctx, ids); err != nil {
		internalErr(w, r, "epg", err)
		return
	}
	for id, es := range g.Entries {
		g.Entries[id] = kidHideEntries(u, es, g.Info)
	}
	a.localizeInfo(ctx, g.Info)
	// external channels: what their guides have, up to a week ahead
	g.External = a.iptvExternals(r, u, chi.URLParam(r, "token"), now.Add(-12*time.Hour), now.Add(iptv.EPGAfter))
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if err := channels.WriteXMLTV(w, g); err != nil {
		log.Printf("channels: epg: %v", err)
	}
}

// GET /iptv/{token}/live/{id}/{name}
func (a *channelsAPI) iptvLive(w http.ResponseWriter, r *http.Request) {
	u, ok := a.iptvUser(w, r)
	if !ok {
		return
	}
	a.live(w, r, u)
}

// GET /iptv/{token}/logo/{id}.png
func (a *channelsAPI) iptvLogo(w http.ResponseWriter, r *http.Request) {
	u, ok := a.iptvUser(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSuffix(chi.URLParam(r, "name"), ".png"), 10, 64)
	c, gerr := a.svc.Store.Get(r.Context(), id)
	if err == nil && gerr == nil && c.External() {
		ok := a.linkSees(r, u, chi.URLParam(r, "token"), c.ID)
		if !ok {
			gerr = channels.ErrNotFound
		}
	} else if err == nil && gerr == nil && !channels.VisibleTo(c, viewerOf(u)) {
		gerr = channels.ErrNotFound
	}
	if err != nil || gerr != nil {
		http.NotFound(w, r)
		return
	}
	a.serveLogo(w, r, c)
}

// GET /iptv/{token}/art/{item}: a programme's poster (the guide's icon),
// 320 px wide.
func (a *channelsAPI) iptvArt(w http.ResponseWriter, r *http.Request) {
	u, ok := a.iptvUser(w, r)
	if !ok {
		return
	}
	id, ok := urlID(r, "item")
	if !ok {
		http.NotFound(w, r)
		return
	}
	it, err := a.lib.Item(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if ok, err := a.lib.Visible(r.Context(), u.RatingLimit(), it); err != nil || !ok {
		http.NotFound(w, r)
		return
	}
	p := posterPath(a.dataDir, it.Poster)
	if p == "" {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	q.Set("w", "320")
	r.URL.RawQuery = q.Encode()
	serveImage(w, r, p, imagesDir(a.dataDir), false)
}

// tmdbArtURL is the address of a TMDB image path ("/abc.jpg") in the image
// cache (/api/images/art/{name}: fetched on its first view); "" for
// anything else.
func tmdbArtURL(path string) string {
	name, ok := strings.CutPrefix(path, "/")
	if !ok || !tmdb.ArtFile.MatchString(name) {
		return ""
	}
	return "/api/images/art/" + name
}

func imagesDir(dataDir string) string { return filepath.Join(dataDir, "images") }

// posterPath is the file of a stored poster value ("" when there is none).
func posterPath(dataDir, v string) string {
	p, err := imgcache.Resolve(imagesDir(dataDir), v)
	if err != nil {
		return ""
	}
	return p
}
