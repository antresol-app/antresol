package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"sync"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/metadata/tmdb"
	"github.com/antresol-app/antresol/internal/progress"
	"github.com/go-chi/chi/v5"
)

// TitleSource is the part of *tmdb.Client the title page uses.
type TitleSource interface {
	Movie(ctx context.Context, id int) (tmdb.Details, error)
	TV(ctx context.Context, id int) (tmdb.Details, error)
	ImageURL(size, p string) string
}

// TitleInfo is the page of a TMDB movie or series that is not in the
// library yet (any signed-in profile; kids as kidMaySee lets them). Its keys
// are a search result's (tmdbId … libraryItemId) and the title's own.
type TitleInfo struct {
	TMDBID   int    `json:"tmdbId"`
	ExtID    string `json:"extId"` // always "": a TMDB title
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"` // always ""
	Year     int    `json:"year"`
	Poster   string `json:"poster"`
	// Logo: TMDB's logo with text in the viewer's language, else a textless
	// one ("": none, the apps draw the title as text).
	Logo     string `json:"logo,omitempty"`
	Overview string `json:"overview"`
	// InLibrary and LibraryItemID: the library's copy of the title (null:
	// none).
	InLibrary     bool   `json:"inLibrary"`
	LibraryItemID *int64 `json:"libraryItemId"`
	// OriginalTitle: when it differs from Title.
	OriginalTitle string   `json:"originalTitle,omitempty"`
	Backdrop      string   `json:"backdrop"`
	Genres        []string `json:"genres"`
	Runtime       int      `json:"runtime,omitempty"` // minutes
	Rating        string   `json:"rating,omitempty"`
	// IMDbID ("tt0816692"): its ratings come from /api/ratings/{imdbId}.
	IMDbID string `json:"imdbId,omitempty"`
	// Cast: the leading actors.
	Cast []CastMember `json:"cast"`
	// Seasons: a series' regular seasons (no specials, none empty).
	Seasons []SeasonCount `json:"seasons"`
	// Adult: TMDB marks it adult content (never shown to kids).
	Adult bool `json:"-"`
	// KidRequest: «Попросить» (kid profiles only): whether the title may be
	// asked for, and the kid's request of it.
	KidRequest *requestState `json:"kidRequest,omitempty"`
}

// SeasonCount is a season of a series on its title page.
type SeasonCount struct {
	Number   int `json:"number"`
	Episodes int `json:"episodes"`
}

func mountTitle(r chi.Router, h *lib) {
	r.Get("/api/title/{kind}/{tmdbId}", h.titlePage)
	r.Get("/api/title/{kind}/{tmdbId}/family", h.titleFamily)
	r.Post("/api/title/{kind}/{tmdbId}/adopt", h.titleAdopt)
	r.Post("/api/title/{kind}/{tmdbId}/offers", h.titleOffers)
}

// titleRoute is the kind (movie | series) and TMDB id of a title route;
// false: the 404 is written.
func titleRoute(w http.ResponseWriter, r *http.Request) (string, int, bool) {
	kind := chi.URLParam(r, "kind")
	id, err := strconv.Atoi(chi.URLParam(r, "tmdbId"))
	if (kind != library.KindMovie && kind != library.KindSeries) || err != nil || id <= 0 {
		writeErr(w, r, http.StatusNotFound, "Неизвестный фильм или сериал")
		return "", 0, false
	}
	return kind, id, true
}

// GET /api/title/{kind}/{tmdbId} (kind movie | series) → TitleInfo. A kid
// gets it only while requests are open. Any rating-limited profile (a kid,
// or an adult with a limit) gets only a title it may see (its rating within
// the profile's limit, not adult); what it is denied carries nothing of
// the title.
func (h *lib) titlePage(w http.ResponseWriter, r *http.Request) {
	kind, id, ok := titleRoute(w, r)
	if !ok {
		return
	}
	if h.Titles == nil {
		writeErr(w, r, http.StatusServiceUnavailable, "TMDB сейчас недоступен. Попробуйте позже")
		return
	}
	ctx := r.Context()
	u := userOf(r)
	if u.IsKid && (h.requests == nil || h.requests.open == nil || !h.requests.open(ctx)) {
		writeErr(w, r, http.StatusForbidden, "Недоступно в детском профиле")
		return
	}
	t, err := h.title(liveTMDB(r), kind, id)
	if errors.Is(err, tmdb.ErrNotFound) {
		writeErr(w, r, http.StatusNotFound, "Неизвестный фильм или сериал")
		return
	}
	if err != nil {
		if ctx.Err() != nil {
			return // the client went away
		}
		log.Printf("api: title %s %d: %v", kind, id, err)
		writeErr(w, r, http.StatusServiceUnavailable, "TMDB сейчас недоступен. Попробуйте позже")
		return
	}
	h.titleRatings.put(kind, id, t.Rating, t.Adult)
	if !titleAllowed(ctx, u, t) {
		// over the limit, unrated or adult: nothing of it (title, poster) goes out
		writeErr(w, r, http.StatusForbidden, "Недоступно для этого профиля")
		return
	}
	if u.IsKid {
		t.KidRequest = h.requests.titleState(ctx, u, h.requests.mineByKey(ctx, u.ID), kind, id, "", t.Title, "", "")
	}
	writeJSON(w, http.StatusOK, t)
}

// titleAllowed: a profile may see the title t (the rule of titlePage): no
// limit, or kidMaySee (within the limit, rated, not adult).
func titleAllowed(ctx context.Context, u auth.User, t TitleInfo) bool {
	return ratingLimit(u) == "" || kidMaySee(ctx, u, t.Rating, t.Adult)
}

// errTMDBDown: TMDB could not be asked for a title's rating.
var errTMDBDown = errors.New("api: TMDB unavailable")

// titleAllowedFor is titleAllowed of the TMDB title kind (movie | series)
// and id: a profile without a limit may see any; for a limited one TMDB
// tells the rating (kept 24 h in the rating cache the kids' search and the
// title page fill), and without TMDB (no key) or a TMDB id nothing can be
// checked, so it may not. TMDB failing is errTMDBDown.
func (h *lib) titleAllowedFor(ctx context.Context, u auth.User, kind string, id int64) (bool, error) {
	if ratingLimit(u) == "" {
		return true, nil
	}
	if h.Titles == nil || id <= 0 || (kind != library.KindMovie && kind != library.KindSeries) {
		return false, nil
	}
	if e, ok := h.titleRatings.get(kind, int(id)); ok {
		return kidMaySee(ctx, u, e.rating, e.adult), nil
	}
	t, err := h.title(ctx, kind, int(id))
	if errors.Is(err, tmdb.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: %v", errTMDBDown, err)
	}
	h.titleRatings.put(kind, int(id), t.Rating, t.Adult)
	return titleAllowed(ctx, u, t), nil
}

// title is TMDB's details of a movie or series with the library's copy.
func (h *lib) title(ctx context.Context, kind string, id int) (TitleInfo, error) {
	var d tmdb.Details
	var err error
	if kind == library.KindMovie {
		d, err = h.Titles.Movie(ctx, id)
	} else {
		d, err = h.Titles.TV(ctx, id)
	}
	if err != nil {
		return TitleInfo{}, err
	}
	if d.Title == "" {
		d.Title = d.OriginalTitle
	}
	t := TitleInfo{TMDBID: id, Kind: kind, Title: d.Title, Year: d.Year, Overview: d.Overview,
		Genres: nonNil(d.Genres), Runtime: d.Runtime, Rating: d.Rating, IMDbID: d.IMDbID, Adult: d.Adult,
		Cast: []CastMember{}, Seasons: []SeasonCount{}}
	if d.OriginalTitle != d.Title {
		t.OriginalTitle = d.OriginalTitle
	}
	for _, p := range d.Cast {
		c := CastMember{ID: p.ID, Name: p.Name, Character: p.Character}
		if p.Profile != "" {
			c.Photo = h.Titles.ImageURL("w185", p.Profile)
		}
		t.Cast = append(t.Cast, c)
	}
	for _, se := range d.Seasons {
		if se.Number > 0 && se.Episodes > 0 {
			t.Seasons = append(t.Seasons, SeasonCount{Number: se.Number, Episodes: se.Episodes})
		}
	}
	if d.Poster != "" {
		t.Poster = h.Titles.ImageURL("w342", d.Poster)
	}
	if d.Backdrop != "" {
		t.Backdrop = h.Titles.ImageURL("w1280", d.Backdrop)
	}
	if d.Logo != "" {
		t.Logo = h.Titles.ImageURL("w500", d.Logo)
	}
	if it, err := h.Library.ItemByTMDB(ctx, kind, int64(id)); err == nil {
		iid := it.ID
		t.InLibrary, t.LibraryItemID = true, &iid
	} else if !errors.Is(err, library.ErrNotFound) {
		logReq(ctx, "api: title %s %d: library: %v", kind, id, err)
	}
	return t, nil
}

// familyAddons are the addons that answer hook for the profile u, in id
// order: enabled, running, declaring it (Manifest.Answers) and open to u
// (Manifest.OpenTo, as for the bundles). Hooks.Call checks none of it.
func (h *lib) familyAddons(ctx context.Context, u auth.User, hook string) []string {
	if h.AddonHooks == nil || h.AddonHooks.T == nil {
		return nil
	}
	list, err := h.AddonHooks.T.List(ctx)
	if err != nil {
		log.Printf("api: %s addons: %v", hook, err)
		return nil
	}
	var ids []string
	for _, a := range list {
		if !a.Enabled || !a.Manifest.Answers(hook) || !a.Manifest.OpenTo(u.IsAdmin) {
			continue
		}
		if st, _ := h.AddonHooks.T.Serving(a.ID); st == addons.StatusRunning {
			ids = append(ids, a.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

// titleGate writes the answer and returns false when the profile u may not
// see the TMDB title kind/id: over its limit, unrated or adult is 404 (the
// title is not named), TMDB down 503.
func (h *lib) titleGate(w http.ResponseWriter, r *http.Request, u auth.User, kind string, id int) bool {
	ok, err := h.titleAllowedFor(r.Context(), u, kind, int64(id))
	if errors.Is(err, errTMDBDown) {
		writeErr(w, r, http.StatusServiceUnavailable, "TMDB сейчас недоступен. Попробуйте позже")
		return false
	}
	if err != nil {
		internalErr(w, r, "title family", err)
		return false
	}
	if !ok {
		writeErr(w, r, http.StatusNotFound, "Неизвестный фильм или сериал")
		return false
	}
	return true
}

// GET /api/title/{kind}/{tmdbId}/family → {"members": [FamilyMember]}: where
// the profiles the caller may read (onlineFamily: the family view's rules,
// for a Family profile its members) stopped in a title the addons play
// outside the library: family.of of each addon that declares it and that
// the caller gets, asked only for those profiles. A member's ItemID is 0 and
// AddonID the addon that has the place (the newest, of several); most
// recent first. Empty for a kid and for a title of the library (its page
// has the library's own family view); 404 for a title over the caller's limit.
func (h *lib) titleFamily(w http.ResponseWriter, r *http.Request) {
	kind, id, ok := titleRoute(w, r)
	if !ok {
		return
	}
	ctx, u := r.Context(), userOf(r)
	w.Header().Set("Cache-Control", "no-store")
	members := []FamilyMember{}
	answer := func() { writeJSON(w, http.StatusOK, map[string]any{"members": members}) }
	if u.IsKid {
		answer()
		return
	}
	if !h.titleGate(w, r, u, kind, id) {
		return
	}
	if _, err := h.Library.ItemByTMDB(ctx, kind, int64(id)); err == nil {
		answer()
		return
	} else if !errors.Is(err, library.ErrNotFound) {
		internalErr(w, r, "title family", err)
		return
	}
	ids := h.familyAddons(ctx, u, "family.of")
	fam, err := h.onlineFamily(ctx, u)
	if err != nil {
		internalErr(w, r, "title family", err)
		return
	}
	if len(ids) == 0 || len(fam) == 0 {
		answer()
		return
	}
	req := addonkit.FamilyOfRequest{Kind: kind, TMDBID: int64(id), UIDs: uidsOf(fam)}
	found := make([][]addonkit.FamilyPlace, len(ids))
	var wg sync.WaitGroup
	for i, aid := range ids {
		wg.Go(func() {
			ps, err := h.AddonHooks.FamilyOf(ctx, aid, req)
			if err != nil {
				log.Printf("api: addon %s family.of: %v", aid, err) // that addon is left out
				return
			}
			found[i] = ps
		})
	}
	wg.Wait()
	type placed struct {
		addon string
		place addonkit.FamilyPlace
	}
	newest := map[string]placed{} // the profile's newest place of all addons
	for i, ps := range found {
		for _, p := range ps {
			if cur, ok := newest[p.UID]; !ok || p.UpdatedAt.After(cur.place.UpdatedAt) {
				newest[p.UID] = placed{ids[i], p}
			}
		}
	}
	for _, o := range fam {
		pl, ok := newest[o.UID]
		if !ok {
			continue
		}
		p := pl.place
		m := FamilyMember{UserID: o.ID, Name: o.Name, Avatar: o.Avatar, Photo: o.Photo, IsKid: o.IsKid, AddonID: pl.addon,
			PositionMs: max(p.PositionMs, 0), DurationMs: max(p.DurationMs, 0), Finished: p.Finished, Next: p.Next,
			Season: max(p.Season, 0), Episode: max(p.Episode, 0), UpdatedAt: p.UpdatedAt.UTC().Format(wireTime)}
		m.Fraction = ratio(progress.Entry{PositionMs: m.PositionMs, DurationMs: m.DurationMs, Finished: m.Finished})
		members = append(members, m)
	}
	sort.SliceStable(members, func(i, j int) bool { return members[i].UpdatedAt > members[j].UpdatedAt })
	answer()
}

// POST /api/title/{kind}/{tmdbId}/adopt {"userId": N, "addonId"} → 204,
// «Продолжить отсюда»: the place of profile N in a title of addon addonId
// becomes the caller's own. Everything the page showed is checked again: the
// caller is no kid and gets the addon (which takes places over and says where
// profiles stopped), the title is within its limit, N is one of the profiles
// the caller may read (onlineFamily) and has a place to continue from (not
// finished, not just the next episode): family.of for that profile alone,
// then family.adopt under the caller's header with fromUid and the episode.
// An addon's refusal is 409 with its text; one that does not answer, 502.
func (h *lib) titleAdopt(w http.ResponseWriter, r *http.Request) {
	kind, id, ok := titleRoute(w, r)
	if !ok {
		return
	}
	var in struct {
		UserID  int64  `json:"userId"`
		AddonID string `json:"addonId"`
	}
	if !decode(w, r, &in) {
		return
	}
	ctx, u := r.Context(), userOf(r)
	if u.IsKid {
		writeErr(w, r, http.StatusForbidden, msgAddonKid)
		return
	}
	if !slices.Contains(h.familyAddons(ctx, u, "family.adopt"), in.AddonID) || !slices.Contains(h.familyAddons(ctx, u, "family.of"), in.AddonID) {
		writeErr(w, r, http.StatusForbidden, "Это расширение вам недоступно")
		return
	}
	if !h.titleGate(w, r, u, kind, id) {
		return
	}
	fam, err := h.onlineFamily(ctx, u)
	if err != nil {
		internalErr(w, r, "title adopt", err)
		return
	}
	i := slices.IndexFunc(fam, func(o auth.User) bool { return o.ID == in.UserID })
	if i < 0 {
		writeErr(w, r, http.StatusNotFound, "Не найдено")
		return
	}
	from := fam[i]
	places, err := h.AddonHooks.FamilyOf(ctx, in.AddonID, addonkit.FamilyOfRequest{Kind: kind, TMDBID: int64(id), UIDs: []string{from.UID}})
	if err != nil {
		log.Printf("api: addon %s family.of: %v", in.AddonID, err)
		writeErr(w, r, http.StatusBadGateway, "Расширение не ответило")
		return
	}
	if len(places) != 1 || places[0].Finished || places[0].Next || places[0].PositionMs <= 0 {
		writeErr(w, r, http.StatusNotFound, "Не найдено")
		return
	}
	p := places[0]
	who := continueViewer(ctx, u, remoteMaxHeight(&h.Deps, r))
	err = h.AddonHooks.FamilyAdopt(ctx, in.AddonID, who, addonkit.FamilyAdoptRequest{Kind: kind, TMDBID: int64(id), FromUID: from.UID,
		Season: max(p.Season, 0), Episode: max(p.Episode, 0)})
	var refusal *addons.HookRefusal
	if errors.As(err, &refusal) {
		writeErr(w, r, http.StatusConflict, refusal.Message)
		return
	}
	if err != nil {
		log.Printf("api: addon %s family.adopt: %v", in.AddonID, err)
		writeErr(w, r, http.StatusBadGateway, "Расширение не ответило")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
