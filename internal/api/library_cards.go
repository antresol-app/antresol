package api

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/antresol-app/antresol/internal/trailers"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/metadata/animeseason"
	"github.com/antresol-app/antresol/internal/metadata/tmdb"
	"github.com/antresol-app/antresol/internal/progress"
	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"
)

// Card is the compact item representation used by shelves, lists and search.
type Card struct {
	ID       int64   `json:"id"`
	Kind     string  `json:"kind"`
	Title    string  `json:"title"`
	Subtitle string  `json:"subtitle"`
	Year     int     `json:"year,omitempty"`
	Poster   string  `json:"poster"`
	Backdrop string  `json:"backdrop"`
	Logo     string  `json:"logo"`
	Progress float64 `json:"progress"` // 0..1
	// Badges: the facts worth a chip for the kind (see badges.go).
	Badges   []string `json:"badges,omitempty"`
	OnServer bool     `json:"onServer"`
	// Watched: the profile finished the movie or episode, or every episode
	// of the series or season in the library (every card of a library
	// title; batched by withCards); a book, audiobook or comic volume
	// read to its end, a comic series every volume of which is read. The
	// apps dim such a card and draw no progress bar.
	Watched bool `json:"watched,omitempty"`
	// Thumb: an episode's own 16:9 picture — its stored still (TMDB's),
	// else a frame of its video (/api/images/frame/{id}); "" on other
	// kinds.
	Thumb    string `json:"thumb,omitempty"`
	SeriesID int64  `json:"seriesId,omitempty"` // episodes, seasons and comic volumes
	// Cards of «Продолжить» for a title that is not in the library (ID 0):
	// the TMDB title, the episode and where to resume. A missing season or
	// episode is 0 (specials are season 0).
	TmdbKind  string  `json:"tmdbKind,omitempty"` // "movie" | "series"
	TmdbID    int     `json:"tmdbId,omitempty"`
	Season    int     `json:"season,omitempty"`
	Episode   int     `json:"episode,omitempty"`
	ResumeSec float64 `json:"resumeSec,omitempty"`
	// DurationSec: a «Продолжить» card's length in seconds (the apps show
	// what is left of it past Progress, the TV apps' «С1 Э2 · 48 мин»); a
	// library episode's card there carries its Season and Episode too.
	DurationSec int `json:"durationSec,omitempty"`
	// Addon cards of «Продолжить» (home.continue, only for
	// /api/home?addons=1; ID 0): AddonID is the addon that sent it, Key its
	// key as "addon:<id>:<key>", Href the app page it opens. TmdbKind,
	// TmdbKind and TmdbID name the title, Season and Episode a series'
	// episode, ResumeSec where to resume.
	AddonID string `json:"addonId,omitempty"`
	Key     string `json:"key,omitempty"`
	Href    string `json:"href,omitempty"`
	// Why: on a «Вышло новое» card, why the profile follows the title (its
	// mark and the list that set it, or its watchlist).
	Why *whyOut `json:"why,omitempty"`
	// Viewer: on a «Продолжить» card of a Family profile, the member whose
	// own watching it is (their place, not the Family's); absent on what
	// the Family itself watched.
	Viewer *cardViewer `json:"viewer,omitempty"`
}

// cardViewer is a Family member whose own place a «Продолжить» card shows:
// the member's profile and where in the card's item they are (0: they have
// not started it, the card is the one after what they finished).
type cardViewer struct {
	UserID     int64  `json:"userId"`
	Name       string `json:"name"`
	Avatar     string `json:"avatar"`
	Photo      string `json:"photo,omitempty"`
	PositionMs int64  `json:"positionMs"`
}

// cacheName is a file of the image cache (metadata.Images.Fetch).
var cacheName = library.ImageCacheName

// imageURL maps a stored artwork reference to a URL the browser may load
// (library.ImageURL).
func imageURL(itemID int64, slot, v string) string { return library.ImageURL(itemID, slot, v) }

type itemMeta struct {
	Logo string `json:"logo"`
	// LogoLang: the ISO 639-1 language of Logo's text ("" textless; nil:
	// not known, an item enriched before it was kept).
	LogoLang *string  `json:"logo_lang"`
	Genres   []string `json:"genres"`
	// GenreIDs: TMDB's ids of Genres (Deps.Genres names them in the viewer's language).
	GenreIDs []int `json:"genreIds"`
	Runtime  int   `json:"runtime"`
	// TmdbLang: the TMDB language of the stored text ("" = the metadata
	// language; Deps.Translations shows it in the viewer's).
	TmdbLang string      `json:"tmdb_lang"`
	Cast     []castEntry `json:"cast"`
	// ImdbID: from TMDB or a .nfo ("tt0816692"; "" = none).
	ImdbID string `json:"imdb_id"`
	// LockData: a movie's local metadata is final (library.Item.Locked).
	LockData bool `json:"lockdata"`
}

type castEntry struct {
	ID        int    `json:"id,omitempty"` // TMDB person id
	Name      string `json:"name"`
	Character string `json:"character,omitempty"`
	Profile   string `json:"profile,omitempty"` // TMDB path of the photo
}

func metaOf(it library.Item) itemMeta {
	var m itemMeta
	if it.MetaJSON != "" {
		if err := json.Unmarshal([]byte(it.MetaJSON), &m); err != nil {
			log.Printf("api: item %d meta_json: %v", it.ID, err) // degrade: card without logo/genres/cast
		}
	}
	return m
}

// lib is the shared state of the library, playback and image handlers.
type lib struct {
	Deps
	guard      *auth.Guard        // the router's one session check
	subJobs    detached[struct{}] // subtitle extractions
	subFollow  subFollowers       // the files being extracted, where their viewers are
	subQueue   subQueue           // the prefetches of whole films, one at a time
	sessions   hlsOwners
	comics     *comicArchives     // open comic volumes of the page API
	langs      langsCache         // «Мои языки» for the badges
	shows      showCache          // series and season badges (showBadges)
	kindleJobs detached[struct{}] // «Отправить на Kindle»
	uploads    detached[struct{}] // indexing of «Добавить книги»
	extAudio   extAudioCache      // external audio tracks described (extaudio)
	voicePlays voicePlays         // the voice each episode's library play goes on in
	// requests is «Попросить» (nil without the database or a catalog):
	// another build's search results and title pages of a kid carry its
	// state, and its admin approves it there.
	requests *kidRequests
	// refreshes runs one on-demand tracking refresh per title at a time:
	// concurrent requests for the title (the guide's episodes and choice)
	// wait for it and share it (ensureFresh).
	refreshes singleflight.Group
	// scans are the rest of those refreshes (the addons' scanners), in the
	// background, one per title (finishInBackground).
	scans detached[struct{}]
	// animeMaps load an anime series' season map (animeSeasonsOf), one per
	// title at a time, outside the request that asked.
	animeMaps detached[*animeseason.Map]
	// trailerKeys are the trailer keys the server listed (nil: no trailer
	// provider, nothing to play)
	trailerKeys *trailers.Listed
	// titleRatings: the age ratings of TMDB titles (the kids' requests' cache
	// when they are on, so the title page, the kids' search and «Продолжить
	// на TV» share it)
	titleRatings *ratingCache
}

func userOf(r *http.Request) auth.User {
	u, _ := auth.UserFrom(r.Context())
	return u
}

// scopeOwner is the profile whose titles a library list keeps: the caller
// with ?scope=mine («Моя медиатека»), else 0 (the shared library: the
// default, so the apps see every title). A kid's profile always sees the
// shared library (filtered by its rating).
func scopeOwner(r *http.Request, u auth.User) int64 {
	if u.IsKid || r.URL.Query().Get("scope") != auth.ScopeMine {
		return 0
	}
	return u.ID
}

// ratingLimit is the profile's effective maximum rating ("" = no limit).
// This is the only place the API derives it (auth.User.RatingLimit).
func ratingLimit(u auth.User) string { return u.RatingLimit() }

// root walks up to the top of an item's hierarchy (library.Repo.Root).
// The parents come from the request's card batch when it has them.
func (h *lib) root(ctx context.Context, it library.Item) (library.Item, error) {
	if batchOf(ctx) == nil {
		return h.Library.Root(ctx, it)
	}
	for i := 0; i < 4 && library.HasRatedParent(it.Kind) && it.ParentID != 0; i++ { // as Repo.Root
		p, err := h.itemByID(ctx, it.ParentID)
		if err != nil {
			return it, err
		}
		it = p
	}
	return it, nil
}

// allowed reports whether the user may see it: library.Repo.Visible, the
// rule shared with Subsonic.
func (h *lib) allowed(ctx context.Context, u auth.User, it library.Item) (bool, error) {
	limit := ratingLimit(u)
	if limit == "" || batchOf(ctx) == nil {
		return h.Library.Visible(ctx, limit, it)
	}
	root, err := h.root(ctx, it) // the parents from the batch
	if err != nil {
		return false, err
	}
	return library.RatingAllowed(limit, root), nil
}

// allowedFor is allowed with the reason a profile may not play it: «нет
// доступа к папке» for a title of an adults-only folder, «детский профиль»
// for a kid's profile, «не подходит по возрасту» for an adult's limit.
func (h *lib) allowedFor(ctx context.Context, u auth.User, it library.Item) (bool, string, error) {
	limit := ratingLimit(u)
	if limit == "" {
		return true, "", nil
	}
	root, err := h.root(ctx, it)
	if err != nil {
		return false, "", err
	}
	switch {
	case library.RatingAllowed(limit, root):
		return true, "", nil
	case root.Adult || it.Adult:
		return false, "нет доступа к папке", nil
	case u.IsKid:
		return false, "детский профиль", nil
	}
	return false, "не подходит по возрасту", nil
}

// item loads an item visible to the user, or writes 404/500 and returns false.
func (h *lib) item(w http.ResponseWriter, r *http.Request, id int64) (library.Item, bool) {
	it, err := h.Library.Item(r.Context(), id)
	if errors.Is(err, library.ErrNotFound) {
		writeErr(w, r, http.StatusNotFound, "Не найдено")
		return it, false
	}
	if err != nil {
		internalErr(w, r, "item", err)
		return it, false
	}
	ok, err := h.allowed(r.Context(), userOf(r), it)
	if err != nil {
		internalErr(w, r, "item access", err)
		return it, false
	}
	if !ok {
		writeErr(w, r, http.StatusNotFound, "Не найдено") // do not reveal hidden items
		return it, false
	}
	return it, true
}

// itemParam loads the item named by the {param} URL parameter.
func (h *lib) itemParam(w http.ResponseWriter, r *http.Request, param string) (library.Item, bool) {
	id, ok := idParam(w, r, param)
	if !ok {
		return library.Item{}, false
	}
	return h.item(w, r, id)
}

// file loads the file named by {fileId} if its item is visible to the user.
func (h *lib) file(w http.ResponseWriter, r *http.Request) (library.File, library.Item, bool) {
	id, ok := idParam(w, r, "fileId")
	if !ok {
		return library.File{}, library.Item{}, false
	}
	return h.fileByID(w, r, id)
}

// fileByID loads file id if its item is visible to the user, or writes
// 404/500 and returns false.
func (h *lib) fileByID(w http.ResponseWriter, r *http.Request, id int64) (library.File, library.Item, bool) {
	f, err := h.Library.FileByID(r.Context(), id)
	if errors.Is(err, library.ErrNotFound) {
		writeErr(w, r, http.StatusNotFound, "Файл не найден")
		return f, library.Item{}, false
	}
	if err != nil {
		internalErr(w, r, "file", err)
		return f, library.Item{}, false
	}
	it, ok := h.item(w, r, f.ItemID)
	return f, it, ok
}

// pathID is the positive id in the path's {name}; 0, false when it is not one.
func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, name), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// idParam is pathID with the 400 answered for a bad one.
func idParam(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, ok := pathID(r, name)
	if !ok {
		writeErr(w, r, http.StatusBadRequest, "Неверный id")
	}
	return id, ok
}

// pageParams is the list page of ?limit= (1..500, else def) and ?offset=.
func pageParams(r *http.Request, def int) (limit, offset int) {
	q := r.URL.Query()
	limit, _ = strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = def
	}
	offset, _ = strconv.Atoi(q.Get("offset"))
	return limit, max(offset, 0)
}

// internalErr answers a failed request with a 500 and logs the error. A
// request whose client has gone is neither: its context is canceled, so
// every query failed with that, and nobody is there to read the answer.
func internalErr(w http.ResponseWriter, r *http.Request, what string, err error) {
	if r.Context().Err() != nil {
		return
	}
	log.Printf("api: %s: %v", what, err)
	writeErr(w, r, http.StatusInternalServerError, "Что-то пошло не так")
}

// logReq logs an error of the work of a request unless the request is
// gone (its client disconnected, which fails what was running with
// "context canceled": one line per query of a card batch otherwise).
func logReq(ctx context.Context, format string, args ...any) {
	if ctx.Err() != nil {
		return
	}
	log.Printf(format, args...)
}

// continueFacts gives a «Продолжить» card of it the episode's numbers
// and the length: the progress row's, else (an episode next up, not
// started) its longest file's.
func (h *lib) continueFacts(ctx context.Context, c *Card, it library.Item, e progress.Entry) {
	if it.Kind == library.KindEpisode {
		c.Season, c.Episode = it.SeasonNo, it.EpisodeNo
	}
	ms := e.DurationMs
	if ms <= 0 || e.Locator != "" {
		ms = 0
		files, err := h.filesOf(ctx, it.ID)
		if err != nil {
			logReq(ctx, "api: continue %d: files: %v", it.ID, err) // degrade: no length on the card
		}
		for _, f := range files {
			ms = max(ms, f.DurationMs)
		}
	}
	c.DurationSec = int(ms / 1000)
}

func ratio(e progress.Entry) float64 {
	if e.Finished {
		return 1
	}
	if e.DurationMs <= 0 {
		return 0
	}
	return min(float64(e.PositionMs)/float64(e.DurationMs), 1)
}

// progressDone is the user's progress (0..1) on an item (the read share of
// a book) and whether the user finished it.
func (h *lib) progressDone(ctx context.Context, uid, itemID int64) (float64, bool) {
	e, err := h.progressEntry(ctx, uid, itemID)
	if err != nil {
		if !errors.Is(err, progress.ErrNotFound) {
			logReq(ctx, "api: progress %d: %v", itemID, err)
		}
		return 0, false
	}
	return ratio(e), e.Finished
}

// episodeThumb is an episode's Card.Thumb: its own stored still, else a
// frame of its video.
func episodeThumb(ep library.Item) string {
	if u := imageURL(ep.ID, "poster", ep.Poster); u != "" {
		return u
	}
	return "/api/images/frame/" + strconv.FormatInt(ep.ID, 10)
}

func episodeLabel(ctx context.Context, season, ep int) string {
	if season == 0 {
		return i18n.T(ctx, "Спецвыпуск %d", ep)
	}
	return i18n.T(ctx, "Сезон %d, серия %d", season, ep)
}

// card builds a Card. Episodes and seasons borrow missing artwork from
// their series and carry the series title in the subtitle.
func (h *lib) card(ctx context.Context, uid int64, it library.Item) Card {
	m := metaOf(it)
	c := Card{ID: it.ID, Kind: it.Kind, Title: it.Title, Year: it.Year, OnServer: true,
		Poster: imageURL(it.ID, "poster", it.Poster), Backdrop: imageURL(it.ID, "backdrop", it.Backdrop),
		Logo: imageURL(it.ID, "logo", m.Logo)}
	switch it.Kind {
	case library.KindMovie:
		tr := h.cachedTranslation(ctx, it, m)
		c.Title = translatedTitle(tr, it.Title)
		h.translatedArt(&c, tr, it.Poster)
		c.Logo = h.viewerLogo(ctx, it, m, tr)
		c.Subtitle = strings.Join(firstN(h.genreNames(ctx, it.Kind, m), 2), " · ")
		c.Progress, c.Watched = h.progressDone(ctx, uid, it.ID)
	case library.KindSeries:
		tr := h.cachedTranslation(ctx, it, m)
		c.Title = translatedTitle(tr, it.Title)
		h.translatedArt(&c, tr, it.Poster)
		c.Logo = h.viewerLogo(ctx, it, m, tr)
		c.Subtitle = strings.Join(firstN(h.genreNames(ctx, it.Kind, m), 2), " · ")
		c.Watched = h.showWatched(ctx, uid, it)
	case library.KindSeason, library.KindEpisode:
		if it.Kind == library.KindEpisode {
			c.Progress, c.Watched = h.progressDone(ctx, uid, it.ID)
			c.Thumb = episodeThumb(it)
		} else {
			c.Watched = h.showWatched(ctx, uid, it)
		}
		s, err := h.root(ctx, it)
		if err != nil {
			logReq(ctx, "api: card %d: series lookup: %v", it.ID, err) // degrade: card without series art/title
			break
		}
		if s.Kind != library.KindSeries {
			break
		}
		sm := metaOf(s)
		st := h.cachedTranslation(ctx, s, sm)
		c.SeriesID = s.ID
		c.Year = s.Year
		// the series' art (in the viewer's language) where the item has none
		var art Card
		art.Poster = imageURL(s.ID, "poster", s.Poster)
		h.translatedArt(&art, st, s.Poster)
		art.Logo = h.viewerLogo(ctx, s, sm, st)
		if c.Poster == "" {
			c.Poster = art.Poster
		}
		if c.Backdrop == "" {
			c.Backdrop = imageURL(s.ID, "backdrop", s.Backdrop)
		}
		if c.Logo == "" {
			c.Logo = art.Logo
		}
		series := translatedTitle(st, s.Title)
		if it.Kind == library.KindEpisode {
			c.Title, _ = translatedEpisode(st, it)
			c.Subtitle = series + " · " + episodeLabel(ctx, it.SeasonNo, it.EpisodeNo)
		} else {
			c.Subtitle = series
		}
	case library.KindAlbum, library.KindArtist, library.KindBook, library.KindAudiobook, library.KindComic, library.KindComicVolume:
		h.mediaCard(ctx, uid, it, &c)
	}
	c.Badges = h.badges(ctx, it)
	c.Title, c.Subtitle = scanLabel(ctx, c.Title), scanLabel(ctx, c.Subtitle)
	return c
}

// translatedArt puts t's poster (TMDB's, in the viewer's language) over
// c's, the stored one, once it is in the image cache
// (tmdb.Translations.Art downloads it in the background: a card never waits
// for the image host, nor shows a picture it may not reach). A local poster
// ("file:") stays, someone chose it. Without Artwork (no TMDB) nothing
// changes. The logo is viewerLogo's.
func (h *lib) translatedArt(c *Card, t *tmdb.Translation, poster string) {
	if t == nil || h.Artwork == nil {
		return
	}
	if u := h.artURL(t.Poster); u != "" && !strings.HasPrefix(poster, "file:") {
		c.Poster = u
	}
}

// viewerLogo is the address of the logo a card of it shows to the viewer
// (ctx's language), "" for none. A logo stands for the title, so it is
// shown only when its text is in the viewer's language or it has none
// (textless); otherwise the apps draw the title as text, in the viewer's
// language. t: TMDB's text in the viewer's language from the cache (nil:
// none, or the stored text is in that language). TMDB's logo in t once
// downloaded, else the stored one when its language fits. Local artwork
// ("file:"), a locked movie and a server without TMDB keep the stored one.
func (h *lib) viewerLogo(ctx context.Context, it library.Item, m itemMeta, t *tmdb.Translation) string {
	stored := imageURL(it.ID, "logo", m.Logo)
	if m.Logo == "" {
		stored = ""
	}
	kind, ok := tmdbKind(it)
	if strings.HasPrefix(m.Logo, "file:") || !ok || h.Translations == nil || h.Artwork == nil {
		return stored
	}
	view := i18n.FromContext(ctx)
	if t == nil && m.LogoLang == nil {
		// a logo kept before its language was: TMDB's art in the viewer's
		// language says which one fits (fetched for the next view if need be)
		if tr, ok := h.Translations.Peek(ctx, kind, int(it.TmdbID), i18n.TMDB(view)); ok {
			t = &tr
		}
	}
	if t != nil && t.Art {
		if u := h.artURL(t.Logo); u != "" {
			return u
		}
	}
	if stored == "" {
		return ""
	}
	if m.LogoLang != nil {
		if *m.LogoLang == "" || *m.LogoLang == view {
			return stored
		}
		return ""
	}
	// not known: the stored text's language, unless TMDB has no logo in
	// the viewer's language at all (then the stored one is another's)
	lang := m.TmdbLang
	if lang == "" {
		lang = h.Translations.Language()
	}
	if primaryLang(lang) != view || t != nil && t.Art && t.Logo == "" {
		return ""
	}
	return stored
}

// artURL is the address of a TMDB poster or logo path ("/abc.png") in the
// image cache, served by /api/images/art/{name}; "" for anything else or
// one not downloaded yet.
func (h *lib) artURL(path string) string {
	name, ok := strings.CutPrefix(path, "/")
	if !ok || !tmdb.ArtFile.MatchString(name) {
		return ""
	}
	if _, ok := h.Artwork.Cached(path); !ok {
		return ""
	}
	return "/api/images/art/" + name
}

// scanLabelPrefixes start the titles the scanner makes itself when a
// file names none («Сезон 2», «Серия 3», «Трек 4», «Том 1 · Глава 5»).
var scanLabelPrefixes = []string{"Сезон", "Серия", "Трек", "Том", "Глава"}

// scanLabel is a title the scanner stored in Russian («Спецвыпуски»,
// «Сезон %d», «Без альбома», «Разные исполнители»…) in the request
// language. Any other title (from tags, files or TMDB) is left as it is,
// even when it happens to read like another catalog key.
func scanLabel(ctx context.Context, s string) string {
	switch s {
	case "Спецвыпуски", "Без альбома", "Разные исполнители", "Неизвестный исполнитель":
		return i18n.Localize(ctx, s)
	}
	for _, p := range scanLabelPrefixes {
		if strings.HasPrefix(s, p+" ") {
			return i18n.Localize(ctx, s)
		}
	}
	return s
}

// bookMeta is what the book, audiobook and comic scanners keep in meta_json.
type bookMeta struct {
	Authors     []string `json:"authors"`
	Narrator    string   `json:"narrator"`
	Series      string   `json:"series"`
	SeriesIndex float64  `json:"series_index"`
	Lang        string   `json:"lang"`
	Writer      string   `json:"writer"`
	Direction   string   `json:"direction"`
	Pages       int      `json:"pages"`
	Volume      float64  `json:"volume"`
	FilesOrder  []int64  `json:"files_order"`
}

func bookMetaOf(it library.Item) bookMeta {
	var m bookMeta
	if it.MetaJSON != "" {
		if err := json.Unmarshal([]byte(it.MetaJSON), &m); err != nil {
			log.Printf("api: item %d meta_json: %v", it.ID, err) // degrade: no authors
		}
	}
	return m
}

// mediaCard fills the music and book parts of a card: album → artist,
// artist → its newest album's cover, book → authors, audiobook → author,
// comic → «N томов», comic_volume → the series title with the volume
// title as subtitle; books, audiobooks and volumes carry the read share.
func (h *lib) mediaCard(ctx context.Context, uid int64, it library.Item, c *Card) {
	m := bookMetaOf(it)
	switch it.Kind {
	case library.KindAlbum:
		if it.ParentID != 0 {
			if ar, err := h.itemByID(ctx, it.ParentID); err == nil {
				c.Subtitle = ar.Title
			} else {
				logReq(ctx, "api: card %d: artist: %v", it.ID, err) // degrade: no subtitle
			}
		}
	case library.KindArtist:
		row, err := h.Library.ArtistInfo(ctx, it)
		if err != nil {
			logReq(ctx, "api: card %d: artist cover: %v", it.ID, err)
		} else if c.Poster == "" {
			c.Poster = row.Cover
		}
	case library.KindBook:
		c.Subtitle = strings.Join(m.Authors, ", ")
		c.Progress, c.Watched = h.progressDone(ctx, uid, it.ID)
	case library.KindAudiobook:
		if len(m.Authors) > 0 {
			c.Subtitle = m.Authors[0]
		}
		c.Progress, c.Watched = h.progressDone(ctx, uid, it.ID)
	case library.KindComic:
		n, err := h.volumeCount(ctx, it.ID)
		if err != nil {
			logReq(ctx, "api: card %d: volumes: %v", it.ID, err)
		}
		c.Subtitle = i18n.Plural(ctx, n, "том", "тома", "томов")
		c.Watched = h.showWatched(ctx, uid, it)
	case library.KindComicVolume:
		c.Subtitle = it.Title
		c.Progress, c.Watched = h.progressDone(ctx, uid, it.ID)
		if it.ParentID == 0 {
			break
		}
		s, err := h.itemByID(ctx, it.ParentID)
		if err != nil {
			logReq(ctx, "api: card %d: series: %v", it.ID, err) // degrade: the volume's own title
			c.Title, c.Subtitle = it.Title, ""
			break
		}
		c.Title, c.SeriesID = s.Title, s.ID
		if c.Poster == "" {
			c.Poster = imageURL(s.ID, "poster", s.Poster)
		}
	}
}

func (h *lib) cards(ctx context.Context, uid int64, items []library.Item) []Card {
	ctx = h.withCards(ctx, uid, items)
	out := make([]Card, 0, len(items))
	for _, it := range items {
		out = append(out, h.card(ctx, uid, it))
	}
	return out
}
