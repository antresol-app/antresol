package api

import (
	"errors"
	"log"
	"net/http"
	"slices"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/offers"
	"github.com/antresol-app/antresol/internal/releaseprefs"
	"github.com/antresol-app/antresol/internal/voices"
)

// POST /api/title/{kind}/{tmdbId}/offers {"caps": OfferCaps, "season"?,
// "episode"?} → {"offers": [offers.Ranked], "more"}: the ways the addons
// can play the title on this device, best first. Every addon that declares
// ways.offers and that the profile gets is asked at once, so the answer is
// there within the hook's 1.5 s with what has come; more: an addon is still
// looking, ask again. Asking changes nothing. Empty for a kid; 404 for a
// title over the profile's limit. A series the profile has a habitual voice in
// says it: "habit": {"voice", "here"}, here false when the addons are done and
// none has it in a stream or a live offer.
func (h *lib) titleOffers(w http.ResponseWriter, r *http.Request) {
	kind, id, ok := titleRoute(w, r)
	if !ok {
		return
	}
	var in struct {
		Caps    addonkit.OfferCaps `json:"caps"`
		Season  int                `json:"season"`
		Episode int                `json:"episode"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Season < 0 || in.Episode < 0 {
		writeErr(w, r, http.StatusBadRequest, "Не удалось разобрать запрос")
		return
	}
	if kind == library.KindMovie {
		in.Season, in.Episode = 0, 0
	}
	ctx, u := r.Context(), userOf(r)
	w.Header().Set("Cache-Control", "no-store")
	found, more := []offers.Ranked{}, false
	var habit *offerHabit
	answer := func() {
		writeJSON(w, http.StatusOK, struct {
			Offers []offers.Ranked `json:"offers"`
			More   bool            `json:"more"`
			Habit  *offerHabit     `json:"habit,omitempty"`
		}{found, more, habit})
	}
	if u.IsKid || h.AddonHooks == nil || h.AddonHooks.T == nil {
		answer()
		return
	}
	if !h.offersGate(w, r, u, kind, id) {
		return
	}
	prefs, err := h.prefsFor(ctx, u.ID)
	if err != nil {
		internalErr(w, r, "title offers", err)
		return
	}
	replies, late := h.AddonHooks.WayOffers(ctx, continueViewer(ctx, u, remoteMaxHeight(&h.Deps, r)), addonkit.OffersRequest{
		Kind: kind, TMDBID: int64(id), Season: in.Season, Episode: in.Episode, Caps: in.Caps, Langs: prefs.AudioLangs})
	more = late
	var all []offers.Ranked
	for _, rep := range replies {
		ans, err := offers.Parse(rep.Raw)
		if err != nil {
			log.Printf("api: addon %s ways.offers: %v", rep.AddonID, err) // that addon is left out
			continue
		}
		more = more || ans.More
		name := localText(i18n.FromContext(ctx), rep.Name)
		for _, o := range ans.Offers {
			all = append(all, offers.Ranked{AddonID: rep.AddonID, Label: name, Offer: o})
		}
	}
	household := releaseprefs.Default()
	if h.DB != nil {
		// an unreadable row ranks by the defaults (what Load returns then)
		if household, err = (releaseprefs.Store{DB: h.DB}).Load(ctx); err != nil {
			log.Printf("api: title offers: %v", err)
		}
	}
	viewer := offers.Viewer{Caps: in.Caps, Langs: prefs.AudioLangs, Studios: household.Studios}
	viewer.DubWeight, viewer.OriginalWeight = household.VoiceWeights()
	if kind == library.KindSeries && h.Library != nil {
		v, ok, err := h.Library.SeriesHabit(ctx, auth.HistoryID(ctx), int64(id))
		if err != nil {
			internalErr(w, r, "title offers", err)
			return
		}
		if ok {
			viewer.Habit = &v
			habit = &offerHabit{Voice: voices.Label(v.Name), Here: more || slices.ContainsFunc(all, func(o offers.Ranked) bool {
				return viewer.InHabit(o.Offer) && viewer.Plays(o.Offer) && (o.Start == addonkit.OfferNow || o.Live)
			})}
		}
	}
	found = offers.Rank(viewer, all)
	answer()
}

// offerHabit is the voice the profile goes on with in the series.
type offerHabit struct {
	Voice string `json:"voice"`
	// Here: a stream or a live offer is in it, or an addon still looks.
	Here bool `json:"here"`
}

// offersGate is titleGate for offers: a title the library has is judged by
// the library's own rating (which the household may have changed), else by
// TMDB's. False: the answer is written.
func (h *lib) offersGate(w http.ResponseWriter, r *http.Request, u auth.User, kind string, id int) bool {
	if limit := ratingLimit(u); limit != "" {
		it, err := h.Library.ItemByTMDB(r.Context(), kind, int64(id))
		switch {
		case err == nil && library.RatingAllowed(limit, it):
			return true
		case err == nil:
			writeErr(w, r, http.StatusNotFound, "Неизвестный фильм или сериал")
			return false
		case !errors.Is(err, library.ErrNotFound):
			internalErr(w, r, "title offers", err)
			return false
		}
	}
	return h.titleGate(w, r, u, kind, id)
}
