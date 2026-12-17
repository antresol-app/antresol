package api

import (
	"context"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/metadata/tmdb"
)

// Translator is TMDB's text of library titles in the viewer's language
// (tmdb.Translations): the scan stores titles, overviews, cast and
// episodes in the metadata language only.
type Translator interface {
	// Language is the TMDB tag of the stored text (the metadata language).
	Language() string
	// Peek is the cached text, never asking TMDB (cards).
	Peek(ctx context.Context, kind string, id int, tag string) (tmdb.Translation, bool)
	// Get waits a short while for TMDB when the cache lacks the text or
	// the seasons (item pages); false: none, the stored text stays.
	Get(ctx context.Context, kind string, id int, tag string, seasons []int) (tmdb.Translation, bool)
	// Has: a fresh cached text with the seasons is there (nothing asked
	// or fetched: the TV guide's warmer).
	Has(ctx context.Context, kind string, id int, tag string, seasons []int) bool
}

// translationTarget is the TMDB kind and the language a title's text is
// wanted in: ok false when the item is not a TMDB title or its stored text
// already is in the viewer's language.
func (h *lib) translationTarget(ctx context.Context, it library.Item, m itemMeta) (kind, tag string, ok bool) {
	if h.Translations == nil {
		return "", "", false
	}
	if kind, ok = tmdbKind(it); !ok {
		return "", "", false
	}
	tag = i18n.TMDB(i18n.FromContext(ctx))
	stored := m.TmdbLang
	if stored == "" {
		stored = h.Translations.Language()
	}
	if primaryLang(stored) == primaryLang(tag) {
		return "", "", false
	}
	return kind, tag, true
}

// tmdbKind is TMDB's kind of a movie or series it ("movie" | "tv"); ok
// false: not a TMDB title, or a locked movie (library.Item.Locked), whose
// stored text and art every language shows.
func tmdbKind(it library.Item) (string, bool) {
	if it.TmdbID <= 0 || it.Locked() {
		return "", false
	}
	switch it.Kind {
	case library.KindMovie:
		return "movie", true
	case library.KindSeries:
		return "tv", true
	}
	return "", false
}

func primaryLang(tag string) string {
	p, _, _ := strings.Cut(strings.ToLower(tag), "-")
	return p
}

// translation is a movie's or series' text in the viewer's language for
// its page (the seasons' episodes too), fetched now if need be; nil: show
// the stored text.
func (h *lib) translation(ctx context.Context, it library.Item, seasons []int) *tmdb.Translation {
	kind, tag, ok := h.translationTarget(ctx, it, metaOf(it))
	if !ok {
		return nil
	}
	t, ok := h.Translations.Get(ctx, kind, int(it.TmdbID), tag, seasons)
	if !ok {
		return nil
	}
	return &t
}

// cachedTranslation is translation for cards: only what is cached.
func (h *lib) cachedTranslation(ctx context.Context, it library.Item, m itemMeta) *tmdb.Translation {
	kind, tag, ok := h.translationTarget(ctx, it, m)
	if !ok {
		return nil
	}
	t, ok := h.Translations.Peek(ctx, kind, int(it.TmdbID), tag)
	if !ok {
		return nil
	}
	return &t
}

// translatedTitle is the title in t, else stored.
func translatedTitle(t *tmdb.Translation, stored string) string {
	if t != nil && t.Title != "" {
		return t.Title
	}
	return stored
}

// translatedEpisode is an episode's name and overview in t, else the
// stored ones.
func translatedEpisode(t *tmdb.Translation, ep library.Item) (title, overview string) {
	title, overview = ep.Title, ep.Overview
	if t == nil {
		return
	}
	if e, ok := t.Episode(ep.SeasonNo, ep.EpisodeNo); ok {
		if e.Name != "" {
			title = e.Name
		}
		if e.Overview != "" {
			overview = e.Overview
		}
	}
	return
}

// pageTranslation is translation for the page of it: a movie, a series
// (with its seasons), or a season or episode of a series (with its own
// season); nil: none.
func (h *lib) pageTranslation(ctx context.Context, it library.Item, seasons []library.Item) *tmdb.Translation {
	if h.Translations == nil {
		return nil
	}
	root := it
	var nums []int
	switch it.Kind {
	case library.KindMovie:
	case library.KindSeries:
		for _, s := range seasons {
			nums = append(nums, s.SeasonNo)
		}
	case library.KindSeason, library.KindEpisode:
		s, err := h.root(ctx, it)
		if err != nil || s.Kind != library.KindSeries {
			return nil
		}
		root, nums = s, []int{it.SeasonNo}
	default:
		return nil
	}
	return h.translation(ctx, root, nums)
}

// offLibraryText puts TMDB's title and logo in the viewer's language (the
// cached text, fetched for the next view when missing) on a card of a title
// outside the library that names it by its TMDB id: an addon's
// «Продолжить», a tracked title. The title the card came with is in
// whatever language its source keeps; the logo is TMDB's in the viewer's
// language or textless, never another (viewerLogo). Without a cached text
// the card keeps its title and shows no logo; a poster is added only to a
// card without one.
func (h *lib) offLibraryText(ctx context.Context, c *Card) {
	if h.Translations == nil || c.TmdbID <= 0 {
		return
	}
	var kind string
	switch c.TmdbKind {
	case library.KindMovie:
		kind = "movie"
	case library.KindSeries:
		kind = "tv"
	default:
		return
	}
	t, ok := h.Translations.Peek(ctx, kind, c.TmdbID, i18n.TMDB(i18n.FromContext(ctx)))
	if !ok {
		return
	}
	if t.Title != "" {
		c.Title = t.Title
	}
	if h.Artwork == nil || !t.Art {
		return
	}
	if u := h.artURL(t.Logo); u != "" {
		c.Logo = u
	}
	if c.Poster == "" {
		c.Poster = h.artURL(t.Poster)
	}
}

// translationWarmEvery: how often the library's text is looked over for
// the warmer (tmdb.Translations.SetWarm); a title's text lives 30 days.
const translationWarmEvery = 6 * time.Hour

// translationWarmer is a Translator that can fetch ahead (tmdb.Translations).
type translationWarmer interface {
	SetWarm(list func(ctx context.Context) []tmdb.WarmTitle, period time.Duration)
}

// warmTitles are the library's movies and series (newest first) in every
// interface language (a profile without a choice of its own may read either,
// by its device), the stored language too: that text brings the logo in it
// (viewerLogo). The warmer skips what is cached already. Locked movies keep
// their own text.
func (h *lib) warmTitles(ctx context.Context) []tmdb.WarmTitle {
	if h.DB == nil {
		return nil
	}
	langs := i18n.Languages
	rows, err := h.DB.QueryContext(ctx, `SELECT kind, tmdb_id, meta_json FROM items
		WHERE kind IN ('movie','series') AND tmdb_id > 0 ORDER BY added_at DESC`)
	if err != nil {
		logReq(ctx, "api: translation warmer: %v", err)
		return nil
	}
	defer rows.Close()
	var out []tmdb.WarmTitle
	for rows.Next() {
		var it library.Item
		if err := rows.Scan(&it.Kind, &it.TmdbID, &it.MetaJSON); err != nil {
			logReq(ctx, "api: translation warmer: %v", err)
			return nil
		}
		kind, ok := tmdbKind(it)
		if !ok {
			continue
		}
		for _, l := range langs {
			out = append(out, tmdb.WarmTitle{Kind: kind, ID: int(it.TmdbID), Tag: i18n.TMDB(l)})
		}
	}
	if err := rows.Err(); err != nil {
		logReq(ctx, "api: translation warmer: %v", err)
	}
	return out
}
