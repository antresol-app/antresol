package api

import (
	"context"
	"log"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/channels"
	"github.com/antresol-app/antresol/internal/iptv"
	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"
)

// «ТВ»: external channels (internal/iptv) in the viewer's list, guide,
// grid and IPTV links. A viewer sees those of its set (its IPTV link's,
// its app device's, its profile's default, else «all my channels»), never
// through the own channels' visibility; the stream is the provider's URL
// unless the source hides provider addresses (then a redirect of
// Antresol). Watching them writes nothing but favourites and the last
// channel, as with own channels.

// streamJSON: how a client plays an external channel. URL is the
// provider's (absolute), or Antresol's redirect (a path) when the source
// hides provider addresses. Unsupported: platforms that cannot play it as
// given ("web": headers a browser cannot send, or http from an https page).
// Relay: the web's same-origin relay of the stream (a path; the web plays
// it where "web" is unsupported, and after the direct streams otherwise:
// a provider without CORS). The apps keep URL.
type streamJSON struct {
	URL   string `json:"url"`
	Relay string `json:"relay,omitempty"`
	// RemuxAudio: the stream's audio is one clients cannot decode (MP2,
	// AC-3 ...), so the direct URL is silent; the relay plays it with the
	// audio converted to AAC. The web takes the relay then ("web" is in
	// Unsupported); an app that can send the headers the relay needs may
	// do the same.
	RemuxAudio bool `json:"remuxAudio,omitempty"`
	// AudioCodec: with RemuxAudio, the first audio codec the relay converts
	// (ffprobe's name: "mp2", "ac3", "eac3", "dts"...; absent when it named
	// none). An app that decodes that codec itself (AC-3 and E-AC-3 on Apple
	// devices) plays the provider's stream as it is; one that does not know
	// it, or has no list of its own, goes by RemuxAudio alone.
	AudioCodec string `json:"audioCodec,omitempty"`
	// Format: hls | ts (a raw MPEG-TS stream: the web transmuxes it) | ""
	// (unknown), by the provider's URL (iptv.StreamFormat); the relay's
	// answer is the same stream.
	Format      string         `json:"format,omitempty"`
	UserAgent   string         `json:"userAgent,omitempty"`
	Referrer    string         `json:"referrer,omitempty"`
	Fallbacks   []fallbackJSON `json:"fallbacks"`
	Unsupported []string       `json:"unsupported"`
}

type fallbackJSON struct {
	URL         string   `json:"url"`
	Relay       string   `json:"relay,omitempty"`
	RemuxAudio  bool     `json:"remuxAudio,omitempty"`
	AudioCodec  string   `json:"audioCodec,omitempty"`
	Format      string   `json:"format,omitempty"`
	UserAgent   string   `json:"userAgent,omitempty"`
	Referrer    string   `json:"referrer,omitempty"`
	Unsupported []string `json:"unsupported"`
}

// changesView drops the kept views of the external channels after a request
// that writes: its handler may have changed a channel (name, number, logo,
// sources, sets).
func (a *channelsAPI) changesView(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.ext != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
			defer a.ext.Store.Changed()
		}
		next.ServeHTTP(w, r)
	})
}

// extFor: the external channels u sees in the request's set (token: an
// IPTV link's; "": the session's device).
func (a *channelsAPI) extFor(r *http.Request, u auth.User, token string) map[int64]iptv.ExtChannel {
	if a.ext == nil {
		return nil
	}
	ctx := r.Context()
	dev := ""
	if token == "" {
		if s, ok := auth.SessionFrom(ctx); ok {
			dev = s.Device.ID
		}
	}
	m, err := a.ext.Visible(ctx, viewerOf(u), a.ext.SetFor(ctx, u.ID, dev, token))
	if err != nil {
		log.Printf("channels: external: %v", err)
		return nil
	}
	return m
}

type extViewKey struct {
	uid   int64
	token string
}

type extView struct {
	at  time.Time
	ids map[int64]bool
}

// extViewTTL is how long extViews reuses what an IPTV link sees.
const extViewTTL = 10 * time.Second

// extViews keeps the external channels an IPTV link sees. A player asks
// for every logo of its playlist at once, and building the view of all the
// channels for each one costs N views of N channels for N logos: the view
// is kept for extViewTTL and callers that come together share one build.
// (A channel the link gained or lost shows in its logo within that time.)
// The zero value is ready.
type extViews struct {
	cache boundedCache[extViewKey, extView]
	loads singleflight.Group
	now   func() time.Time // nil: time.Now
}

func (v *extViews) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

// sees: the link k sees channel id. load builds the view (a nil one is a
// failure: it answers no, and is not kept).
func (v *extViews) sees(k extViewKey, id int64, load func() map[int64]bool) bool {
	if c, ok := v.cache.get(k); ok && v.clock().Sub(c.at) < extViewTTL {
		return c.ids[id]
	}
	got, _, _ := v.loads.Do(strconv.FormatInt(k.uid, 10)+"/"+k.token, func() (any, error) {
		ids := load()
		c := extView{at: v.clock(), ids: ids}
		if ids != nil {
			v.cache.put(k, c, 256)
		}
		return c, nil
	})
	return got.(extView).ids[id]
}

// linkSees: the IPTV link of u sees the external channel id (see extViews).
func (a *channelsAPI) linkSees(r *http.Request, u auth.User, token string, id int64) bool {
	return a.links.sees(extViewKey{u.ID, token}, id, func() map[int64]bool {
		// not the first caller's request: its client may go and fail the build for the rest
		m := a.extFor(r.Clone(context.WithoutCancel(r.Context())), u, token)
		if m == nil {
			return nil
		}
		ids := make(map[int64]bool, len(m))
		for cid := range m {
			ids[cid] = true
		}
		return ids
	})
}

// sees: u sees channel c (an own channel by its rules, an external one in
// its set).
func (a *channelsAPI) sees(r *http.Request, u auth.User, c channels.Channel) (iptv.ExtChannel, bool) {
	if !c.External() {
		return iptv.ExtChannel{}, channels.VisibleTo(c, viewerOf(u))
	}
	x, ok := a.extFor(r, u, "")[c.ID]
	return x, ok
}

// sortedExt: the channels of m by number.
func sortedExt(m map[int64]iptv.ExtChannel) []iptv.ExtChannel {
	out := make([]iptv.ExtChannel, 0, len(m))
	for _, x := range m {
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Channel.Number < out[j].Channel.Number })
	return out
}

func unsupportedOf(r *http.Request, network *auth.Network, s iptv.Stream) []string {
	out := []string{}
	https := strings.HasPrefix(network.Origin(r), "https:")
	if s.UserAgent != "" || s.Referrer != "" || (https && strings.HasPrefix(strings.ToLower(s.URL), "http:")) {
		// (a hidden http address too: the browser would follow the redirect to it)
		out = append(out, "web")
	}
	return out
}

// extStreamPath is the app's redirect to stream n of an external channel.
func extStreamPath(id int64, n int) string {
	return "/api/channels/live/ext/" + strconv.FormatInt(id, 10) + "/" + strconv.Itoa(n)
}

func (a *channelsAPI) streamOf(r *http.Request, x iptv.ExtChannel) *streamJSON {
	if len(x.Streams) == 0 {
		return nil
	}
	url := func(i int, s iptv.Stream) string {
		if s.HideURL {
			return extStreamPath(x.ChannelID, i)
		}
		return s.URL
	}
	relay := func(i int) string {
		if a.relay == nil {
			return ""
		}
		return extRelayPath(x.ChannelID, i)
	}
	// mend: what a client is told of a stream whose audio gets converted
	mend := func(s iptv.Stream, unsupported []string) (bool, string, []string) {
		if a.relay == nil {
			return false, "", unsupported
		}
		mended, codec := a.relay.mended(s)
		if !mended {
			return false, "", unsupported
		}
		if !slices.Contains(unsupported, "web") {
			unsupported = append(unsupported, "web")
		}
		return true, codec, unsupported
	}
	p := x.Streams[0]
	j := &streamJSON{URL: url(0, p), Relay: relay(0), Format: iptv.StreamFormat(p.URL), UserAgent: p.UserAgent, Referrer: p.Referrer, Fallbacks: []fallbackJSON{}, Unsupported: unsupportedOf(r, a.network, p)}
	j.RemuxAudio, j.AudioCodec, j.Unsupported = mend(p, j.Unsupported)
	for i, s := range x.Streams[1:] {
		f := fallbackJSON{URL: url(i+1, s), Relay: relay(i + 1), Format: iptv.StreamFormat(s.URL), UserAgent: s.UserAgent, Referrer: s.Referrer, Unsupported: unsupportedOf(r, a.network, s)}
		f.RemuxAudio, f.AudioCodec, f.Unsupported = mend(s, f.Unsupported)
		j.Fallbacks = append(j.Fallbacks, f)
	}
	return j
}

// extJSON is an external channel of the list.
func (a *channelsAPI) extJSON(r *http.Request, x iptv.ExtChannel, favs map[int64]bool) channelJSON {
	c := x.Channel
	j := channelJSON{ID: c.ID, Number: c.Number, Name: c.Name, Category: c.Category, Enabled: c.Enabled,
		Logo: channels.LogoIndex(c.ID), Favorite: favs[c.ID], LogoURL: extLogoURL(x), LogoAlt: extLogoAlt(x), External: true, Stream: a.streamOf(r, x)}
	return j
}

// extLogoURL: the uploaded logo, else the playlist's tvg-logo, else its
// guide channel's icon (iptv guideLogos), else none.
func extLogoURL(x iptv.ExtChannel) string {
	if u := logoURL(x.Channel); u != "" {
		return u
	}
	return x.Logo
}

// extLogoAlt: the guide channel's icon where the logo is another one (a
// tvg-logo): the web shows it when that one does not load.
func extLogoAlt(x iptv.ExtChannel) string {
	if u := extLogoURL(x); x.GuideLogo != "" && x.GuideLogo != u {
		return x.GuideLogo
	}
	return ""
}

// extProgrammes: the programmes of chans overlapping [from, to), as the
// apps get them.
func (a *channelsAPI) extProgrammes(ctx context.Context, chans []iptv.ExtChannel, from, to time.Time) map[int64][]programJSON {
	keys := map[int64][]iptv.EPGKey{}
	for _, x := range chans {
		if len(x.EPGKeys) > 0 {
			keys[x.ChannelID] = x.EPGKeys
		}
	}
	out := map[int64][]programJSON{}
	if len(keys) == 0 {
		return out
	}
	ps, err := a.ext.Programmes(ctx, keys, from, to)
	if err != nil {
		log.Printf("channels: external programmes: %v", err)
		return out
	}
	for ch, list := range ps {
		for _, p := range list {
			out[ch] = append(out[ch], extProgramJSON(p))
		}
	}
	return out
}

func extProgramJSON(p iptv.Programme) programJSON {
	j := programJSON{ID: "x" + strconv.FormatInt(p.EPGURLID, 10) + "-" + strconv.FormatInt(p.Start.UnixMilli(), 10), Kind: "external",
		Title: p.Title, Subtitle: p.SubTitle, Overview: p.Desc, Start: p.Start, End: p.End, Poster: p.Icon}
	if p.Category != "" {
		j.Genres = []string{p.Category}
	}
	return j
}

// iptvExternals: the external channels of an IPTV link with their stream
// lines (from, to: the programmes for epg.xml; zero: none).
func (a *channelsAPI) iptvExternals(r *http.Request, u auth.User, tok string, from, to time.Time) []channels.External {
	m := a.extFor(r, u, tok)
	xs := sortedExt(m)
	var progs map[int64][]iptv.Programme
	if !from.IsZero() {
		keys := map[int64][]iptv.EPGKey{}
		for _, x := range xs {
			keys[x.ChannelID] = x.EPGKeys
		}
		var err error
		if progs, err = a.ext.Programmes(r.Context(), keys, from, to); err != nil {
			log.Printf("channels: external programmes: %v", err)
		}
	}
	base := a.iptvBase(r, tok)
	out := make([]channels.External, 0, len(xs))
	for _, x := range xs {
		if len(x.Streams) == 0 {
			continue
		}
		s := x.Streams[0]
		e := channels.External{Channel: x.Channel, TvgID: x.TvgID, Logo: x.Logo, URL: s.URL, UserAgent: s.UserAgent, Referrer: s.Referrer}
		if s.HideURL {
			e.URL = base + "/ext/" + strconv.FormatInt(x.ChannelID, 10)
		}
		for _, p := range progs[x.ChannelID] {
			e.Programmes = append(e.Programmes, channels.ExternalProgramme{Start: p.Start, End: p.End, Title: p.Title, SubTitle: p.SubTitle,
				Desc: p.Desc, Category: p.Category, Icon: p.Icon})
		}
		out = append(out, e)
	}
	return out
}

// redirectStream answers a 302 to stream n of external channel {id} of
// m (404 when the viewer's set does not have it).
func redirectStream(w http.ResponseWriter, r *http.Request, m map[int64]iptv.ExtChannel, n int) {
	id, valid := urlID(r, "id")
	x, ok := m[id]
	if !valid || !ok || n < 0 || n >= len(x.Streams) {
		writeErr(w, r, http.StatusNotFound, "Канал не найден")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, x.Streams[n].URL, http.StatusFound)
}

// GET /api/channels/live/ext/{id}/{n}: an app's stream n of an external
// channel whose source hides provider addresses (302).
func (a *channelsAPI) extStream(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(chi.URLParam(r, "n"))
	if err != nil {
		n = -1
	}
	redirectStream(w, r, a.extFor(r, userOf(r), ""), n)
}

// GET /iptv/{token}/ext/{id}: an IPTV player's stream of an external
// channel whose source hides provider addresses (302 to the primary).
func (a *channelsAPI) iptvExt(w http.ResponseWriter, r *http.Request) {
	u, ok := a.iptvUser(w, r)
	if !ok {
		return
	}
	m := a.extFor(r, u, chi.URLParam(r, "token"))
	id, _ := urlID(r, "id")
	if _, ok := m[id]; !ok {
		writeErr(w, r, http.StatusForbidden, "Канал не найден")
		return
	}
	redirectStream(w, r, m, 0)
}

func (a *channelsAPI) seesOK(r *http.Request, u auth.User, c channels.Channel) bool {
	_, ok := a.sees(r, u, c)
	return ok
}
