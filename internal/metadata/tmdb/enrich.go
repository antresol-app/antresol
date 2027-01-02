package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/metadata"
)

const (
	missRetry = 7 * 24 * time.Hour // re-search titles TMDB did not know
	epsRetry  = 24 * time.Hour     // re-check series episodes still lacking titles
	// castRev marks the items' stored cast (meta cast_rev): one kept by an
	// older revision is asked for once more. 1: a series' cast of all its
	// seasons, people's ids.
	castRev = float64(1)

	imageRetry    = 24 * time.Hour // retry failed images after this long
	maxImageTries = 5

	errRetry     = 24 * time.Hour // ask again about a title TMDB answered badly
	maxItemFails = 3              // bad answers in a row that end a run
)

// Image sizes: posters/logos w500, backdrops w1280, episode stills w500.
const (
	sizePoster   = "w500"
	sizeBackdrop = "w1280"
	sizeLogo     = "w500"
	sizeStill    = "w500"
	// the thumbnail of notification letters (meta poster_url)
	sizeNotifyPoster = "w185"
)

// Enricher fills library items with TMDB metadata. Local artwork
// ("file:..." posters) and other non-empty fields are never overwritten,
// and a locked movie (library.Item.Locked) gets nothing at all.
type Enricher struct {
	Client *Client
	Repo   *library.Repo
	Images *metadata.Images
	Log    *slog.Logger

	mu     sync.Mutex
	probed bool // image host probe memo, reset per EnrichPending run
	hostOK bool
}

func (e *Enricher) log() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.Default()
}

// errOffline marks failures that should stop the whole run quietly.
var errOffline = errors.New("tmdb unreachable")

// errItem marks a bad answer about one title (a 5xx, an unexpected status,
// an unreadable body): it is stamped tmdb_err and left for errRetry.
var errItem = errors.New("tmdb bad answer")

// errLocal marks local storage failures (disk, permissions): the run stops,
// but this is not a network condition.
var errLocal = errors.New("local storage error")

type imgVerdict int

const (
	imgItemLocal imgVerdict = iota // this image failed, the host is fine
	imgOffline                     // image host unreachable
	imgLocalErr                    // local I/O failure
)

// hostReachable probes the image host once per run (any HTTP answer counts).
func (e *Enricher) hostReachable(ctx context.Context) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.probed {
		return e.hostOK
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ok := false
	if req, err := http.NewRequestWithContext(pctx, http.MethodGet, e.Client.imageRoot(), nil); err == nil {
		if resp, err := (&http.Client{}).Do(req); err == nil {
			resp.Body.Close()
			ok = true
		}
	}
	if ctx.Err() == nil { // do not memoize a cancelled probe
		e.probed, e.hostOK = true, ok
	}
	return ok
}

// classifyImage decides what an Images.Fetch failure means.
func (e *Enricher) classifyImage(ctx context.Context, err error) imgVerdict {
	var bad *metadata.BadImageError
	var loc *metadata.LocalError
	switch {
	case errors.As(err, &bad):
		return imgItemLocal
	case errors.As(err, &loc):
		return imgLocalErr
	case e.hostReachable(ctx):
		return imgItemLocal // e.g. one image timed out, host answers
	}
	return imgOffline
}

// EnrichPending enriches movies and series that have no TMDB metadata yet
// and fills episode titles of known series. No connection, a refused key or
// a rate limit is logged and ends the run with the items left pending; a bad
// answer about one title puts off that title alone, maxItemFails of them in a
// row end the run. Only context and local storage errors are returned.
func (e *Enricher) EnrichPending(ctx context.Context) error {
	e.mu.Lock()
	e.probed = false
	e.mu.Unlock()
	items, _, err := e.Repo.List(ctx, library.ListQuery{})
	if err != nil {
		return err
	}
	bare, err := e.Repo.NewestBareEpisodes(ctx)
	if err != nil {
		return err
	}
	fails := 0
	for _, it := range items {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if it.Kind != library.KindMovie && it.Kind != library.KindSeries {
			continue
		}
		// the lock and meta below are one reading of the item: a mark read
		// here must never be written back after it was removed
		if it.Locked() {
			continue
		}
		meta := parseMeta(it.MetaJSON)
		var err error
		if pending(meta, it) || episodesCame(meta, bare[it.ID]) {
			err = e.enrichItem(ctx, it, meta)
			// only a title TMDB was asked about ends a row of failures
			if !errors.Is(err, errItem) {
				fails = 0
			}
		}
		// the cast's photos, so the page shows them with no network
		if err == nil && e.Images != nil && photosPending(meta) {
			err = e.cachePhotos(ctx, it, meta)
		}
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, errLocal):
			e.log().Error("tmdb: local storage error, run aborted", "err", err)
			return err
		case errors.Is(err, errOffline):
			e.log().Warn("tmdb: unreachable, run aborted (items not yet processed stay pending)", "err", err)
			return nil
		case errors.Is(err, errItem):
			fails++
			e.log().Warn("tmdb: bad answer, title retried in 24 h", "item", it.ID, "title", it.Title, "err", err)
			if err := e.Repo.UpdateMetadata(ctx, it.ID, func(_ library.Item, m map[string]any) library.Metadata {
				m["tmdb_err"] = time.Now().UTC().Format(time.RFC3339)
				return library.Metadata{}
			}); err != nil && ctx.Err() == nil {
				e.log().Warn("tmdb: save", "item", it.ID, "err", err)
			}
			if fails >= maxItemFails {
				e.log().Warn("tmdb: repeated bad answers, run aborted")
				return nil
			}
		default:
			e.log().Warn("tmdb: enrich failed", "item", it.ID, "title", it.Title, "err", err)
		}
	}
	return nil
}

func parseMeta(s string) map[string]any {
	m := map[string]any{}
	if s != "" {
		_ = json.Unmarshal([]byte(s), &m)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m
}

func metaTime(m map[string]any, k string) time.Time {
	s, _ := m[k].(string)
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func pending(meta map[string]any, it library.Item) bool {
	if t := metaTime(meta, "tmdb_err"); !t.IsZero() && time.Since(t) < errRetry {
		return false
	}
	at := metaTime(meta, "tmdb_at")
	if at.IsZero() {
		return true
	}
	// the cast kept before castRev: once more, for the full one
	if meta["tmdb_miss"] != true && castOld(meta) {
		return true
	}
	if meta["images_incomplete"] == true {
		tries, _ := meta["images_tries"].(float64)
		return tries < maxImageTries && time.Since(at) > imageRetry
	}
	if meta["tmdb_miss"] == true {
		return time.Since(at) > missRetry
	}
	// enriched before genre ids were kept: once more, for them
	if _, ok := meta["genreIds"]; !ok {
		return true
	}
	// enriched before the IMDb id was kept (the ratings need it): once more
	if _, ok := meta["imdb_id"]; !ok {
		return true
	}
	// enriched before the countries were kept (channels by country): once more
	if _, ok := meta["countries"]; !ok {
		return true
	}
	// Enriched series: new episodes may still lack titles.
	return it.Kind == library.KindSeries && time.Since(metaTime(meta, "eps_at")) > epsRetry
}

func castOld(meta map[string]any) bool {
	rev, _ := meta["cast_rev"].(float64)
	return rev < castRev
}

// episodesCame: an episode without its text or picture was added after the
// series' episodes were last asked about. A season comes file by file, so
// those after the first do not wait epsRetry; one TMDB knows nothing of is
// asked about once, then waits it.
func episodesCame(meta map[string]any, newest time.Time) bool {
	if t := metaTime(meta, "tmdb_err"); !t.IsZero() && time.Since(t) < errRetry {
		return false
	}
	at := metaTime(meta, "eps_at")
	return !at.IsZero() && !newest.Before(at)
}

func metaStr(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatInt(int64(v), 10)
	}
	return ""
}

// resolve finds the TMDB id: nfo tmdb id, then external ids, then title search.
func (e *Enricher) resolve(ctx context.Context, it library.Item, meta map[string]any) (int, error) {
	if it.TmdbID != 0 {
		return int(it.TmdbID), nil
	}
	kind := "tv"
	if it.Kind == library.KindMovie {
		kind = "movie"
	}
	for _, src := range []string{"tvdb_id", "imdb_id"} {
		if kind == "movie" && src == "tvdb_id" {
			continue
		}
		if v := metaStr(meta, src); v != "" {
			id, err := e.Client.Find(ctx, kind, src, v)
			if err == nil {
				return id, nil
			}
			if !errors.Is(err, ErrNotFound) {
				return 0, wrapNet(err)
			}
		}
	}
	var queries []string
	seen := map[string]bool{}
	for _, t := range []string{it.Title, it.OriginalTitle} {
		if t = strings.TrimSpace(t); t != "" && !seen[t] {
			seen[t] = true
			queries = append(queries, t)
		}
	}
	for _, q := range queries {
		for _, year := range []int{it.Year, 0} {
			var rs []Result
			var err error
			if kind == "movie" {
				rs, err = e.Client.SearchMovie(ctx, q, year)
			} else {
				rs, err = e.Client.SearchTV(ctx, q, year)
			}
			if err != nil {
				return 0, wrapNet(err)
			}
			if len(rs) > 0 {
				return pickResult(rs, it.Year), nil
			}
			if it.Year == 0 {
				break // the year-less pass was just done
			}
		}
	}
	return 0, ErrNotFound
}

// wrapNet sorts a client error that is not ErrNotFound: errItem when TMDB
// answered badly about what was asked, errOffline when no other request would
// fare better (no connection, a refused key, a rate limit).
func wrapNet(err error) error {
	if errors.Is(err, ErrNotFound) {
		return err
	}
	var se *StatusError
	var de *metadata.DecodeError
	switch {
	case errors.As(err, &se):
		switch se.Code {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		default:
			return fmt.Errorf("%w: %v", errItem, err)
		}
	case errors.As(err, &de):
		return fmt.Errorf("%w: %v", errItem, err)
	}
	return fmt.Errorf("%w: %v", errOffline, err)
}

func (e *Enricher) enrichItem(ctx context.Context, it library.Item, meta map[string]any) error {
	id, err := e.resolve(ctx, it, meta)
	if errors.Is(err, ErrNotFound) {
		return e.markMiss(ctx, it, meta)
	}
	if err != nil {
		return err
	}
	// a cast asked for again is in the language of the text already kept
	dctx := ctx
	if l := metaStr(meta, "tmdb_lang"); l != "" && castOld(meta) {
		dctx = WithLanguage(ctx, l)
	}
	var d Details
	if it.Kind == library.KindMovie {
		d, err = e.Client.Movie(dctx, id)
	} else {
		d, err = e.Client.TV(dctx, id)
	}
	if errors.Is(err, ErrNotFound) {
		return e.markMiss(ctx, it, meta)
	}
	if err != nil {
		return wrapNet(err)
	}

	m := library.Metadata{TmdbID: int64(d.ID)}
	if it.OriginalTitle == "" {
		m.OriginalTitle = d.OriginalTitle
	}
	if it.Year == 0 {
		m.Year = d.Year
	}
	if it.Overview == "" {
		m.Overview = d.Overview
	}
	if it.Rating == "" {
		m.Rating = d.Rating
	}

	// Image failures are item-local: log, mark for a delayed retry, go on.
	imgFailed := false
	var imgAbort error // offline or local: stop before saving anything
	fetch := func(size, p string) string {
		if p == "" {
			return ""
		}
		name, err := e.Images.Fetch(ctx, e.Client.ImageURL(size, p))
		if err != nil {
			switch e.classifyImage(ctx, err) {
			case imgItemLocal:
				imgFailed = true
				e.log().Warn("tmdb: image failed", "item", it.ID, "err", err)
			case imgLocalErr:
				if imgAbort == nil {
					imgAbort = fmt.Errorf("%w: %v", errLocal, err)
				}
			default:
				if imgAbort == nil {
					imgAbort = fmt.Errorf("%w: image host: %v", errOffline, err)
				}
			}
			return ""
		}
		return name
	}
	if it.Poster == "" {
		m.Poster = fetch(sizePoster, d.Poster)
	}
	if it.Backdrop == "" {
		m.Backdrop = fetch(sizeBackdrop, d.Backdrop)
	}
	// the poster's own address: notification letters link it (no copy of
	// the cached file leaves the server)
	if d.Poster != "" {
		meta["poster_url"] = e.Client.ImageURL(sizeNotifyPoster, d.Poster)
	}
	if metaStr(meta, "logo") == "" {
		if l := fetch(sizeLogo, d.Logo); l != "" {
			meta["logo"] = l
			// the logo's language: a viewer reading another one gets the
			// title as text, not this logo (api: viewerLogo)
			meta["logo_lang"] = d.LogoLang
		}
	}
	if _, ok := meta["genres"]; !ok && len(d.Genres) > 0 {
		meta["genres"] = d.Genres
	}
	// the ids name the genres in any language (GenreNames); always the
	// current ones, [] when TMDB lists none (so the item is not asked again)
	ids := d.GenreIDs
	if ids == nil {
		ids = []int{}
	}
	meta["genreIds"] = ids
	// channels pick by them: always the current ones, [] when TMDB has none
	// (so the item is not asked again)
	meta["countries"] = nonNil(d.Countries)
	meta["keywords"] = nonNil(d.Keywords)
	if d.OriginalLanguage != "" {
		meta["orig_lang"] = d.OriginalLanguage
	}
	// kept once, then replaced when castRev asks (TMDB listing nobody keeps
	// what there was); the new actors' photos are fetched anew
	if _, ok := meta["cast"]; (!ok || castOld(meta)) && len(d.Cast) > 0 {
		meta["cast"] = d.Cast
		delete(meta, "cast_photos_at")
		delete(meta, "cast_photos_incomplete")
		delete(meta, "cast_photos_tries")
	}
	meta["cast_rev"] = castRev
	// the IMDb id (IMDb and Rotten Tomatoes ratings); one from a .nfo is
	// kept; "" when TMDB knows none (so the item is not asked again)
	if metaStr(meta, "imdb_id") == "" {
		meta["imdb_id"] = d.IMDbID
	}
	if _, ok := meta["runtime"]; !ok && d.Runtime > 0 {
		meta["runtime"] = d.Runtime
	}
	// the language of the text kept above (pages in another one show
	// Translations over it); an item enriched before is taken to be in the
	// current metadata language
	if _, ok := meta["tmdb_lang"]; !ok {
		meta["tmdb_lang"] = e.Client.language(ctx)
	}
	if imgAbort != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Nothing saved, tries untouched: the item stays pending for the next run.
		return imgAbort
	}
	delete(meta, "tmdb_miss")
	delete(meta, "tmdb_err")
	meta["tmdb_at"] = time.Now().UTC().Format(time.RFC3339)
	if imgFailed {
		tries, _ := meta["images_tries"].(float64)
		meta["images_incomplete"] = true
		meta["images_tries"] = tries + 1
	} else {
		delete(meta, "images_incomplete")
		delete(meta, "images_tries")
	}
	var netErr error
	if it.Kind == library.KindSeries {
		if err := e.enrichEpisodes(ctx, it.ID, d.ID); err != nil {
			if errors.Is(err, errOffline) || errors.Is(err, errItem) || errors.Is(err, errLocal) || ctx.Err() != nil {
				netErr = err // logged once by EnrichPending
			} else {
				e.log().Warn("tmdb: episodes failed", "series", it.ID, "err", err)
			}
		} else {
			meta["eps_at"] = time.Now().UTC().Format(time.RFC3339)
		}
	}
	b, _ := json.Marshal(meta)
	m.MetaJSON = string(b)
	if locked, err := e.save(ctx, it.ID, m, meta); locked || err != nil {
		return err
	}
	if err := e.Repo.AddTitles(ctx, it.ID, d.AltTitles); err != nil {
		return err
	}
	return netErr
}

func (e *Enricher) markMiss(ctx context.Context, it library.Item, meta map[string]any) error {
	meta["tmdb_miss"] = true
	delete(meta, "tmdb_err")
	meta["tmdb_at"] = time.Now().UTC().Format(time.RFC3339)
	b, _ := json.Marshal(meta)
	_, err := e.save(ctx, it.ID, library.Metadata{MetaJSON: string(b)}, meta)
	return err
}

// save writes what TMDB said about an item. locked: it was locked while TMDB
// was asked, nothing is written, and the cast leaves meta so that its photos
// are not fetched next.
func (e *Enricher) save(ctx context.Context, id int64, m library.Metadata, meta map[string]any) (locked bool, err error) {
	err = e.Repo.SetMetadata(ctx, id, m)
	if errors.Is(err, library.ErrLocked) {
		delete(meta, "cast")
		return true, nil
	}
	return false, err
}

func isPlaceholder(title string, ep int) bool {
	return title == "" || title == fmt.Sprintf("Серия %d", ep)
}

// enrichEpisodes fills titles, overviews and stills of a series' episodes
// from TMDB season details, touching only empty fields.
func (e *Enricher) enrichEpisodes(ctx context.Context, seriesID int64, tvID int) error {
	seasons, err := e.Repo.Children(ctx, seriesID)
	if err != nil {
		return err
	}
	var bad error // the first season TMDB answered badly about
	badRow := 0
	for _, s := range seasons {
		if s.Kind != library.KindSeason {
			continue
		}
		eps, err := e.Repo.Children(ctx, s.ID)
		if err != nil {
			return err
		}
		need := false
		for _, ep := range eps {
			if isPlaceholder(ep.Title, ep.EpisodeNo) || ep.Overview == "" || ep.Poster == "" {
				need = true
				break
			}
		}
		if !need {
			continue
		}
		sd, err := e.Client.Season(ctx, tvID, s.SeasonNo)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			err = wrapNet(err)
			if !errors.Is(err, errItem) {
				return err
			}
			// the other seasons are still asked, unless they all fail
			if bad == nil {
				bad = err
			}
			if badRow++; badRow >= maxItemFails {
				break
			}
			continue
		}
		badRow = 0
		byNo := map[int]Episode{}
		for _, x := range sd.Episodes {
			byNo[x.Number] = x
		}
		for _, ep := range eps {
			x, ok := byNo[ep.EpisodeNo]
			if !ok {
				continue
			}
			var m library.Metadata
			if isPlaceholder(ep.Title, ep.EpisodeNo) {
				m.Title = x.Name
			}
			if ep.Overview == "" {
				m.Overview = x.Overview
			}
			if ep.Poster == "" && x.Still != "" {
				name, err := e.Images.Fetch(ctx, e.Client.ImageURL(sizeStill, x.Still))
				if err == nil {
					m.Poster = name
				} else {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					switch e.classifyImage(ctx, err) {
					case imgLocalErr:
						return fmt.Errorf("%w: %v", errLocal, err)
					case imgOffline:
						return fmt.Errorf("%w: image host: %v", errOffline, err)
					}
					e.log().Warn("tmdb: still failed", "episode", ep.ID, "err", err)
				}
			}
			if m == (library.Metadata{}) {
				continue
			}
			if err := e.Repo.SetMetadata(ctx, ep.ID, m); err != nil {
				return err
			}
		}
	}
	return bad
}

// pickResult prefers the first result whose year is within one of want.
func pickResult(rs []Result, want int) int {
	if want != 0 {
		for _, r := range rs {
			if r.Year != 0 && r.Year >= want-1 && r.Year <= want+1 {
				return r.ID
			}
		}
	}
	return rs[0].ID
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
