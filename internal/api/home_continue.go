package api

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/notify"
)

// maxAddonContinue is how many of one addon's cards, its newest, the core
// looks at: a shelf's worth with room for the ones the gate drops.
const maxAddonContinue = 2 * shelfSize

// addonContinueAsync starts addonContinue on a goroutine of its own, so
// that Home reads its own shelves meanwhile; the channel gives its cards
// once (none at once when Home did not ask).
func (h *lib) addonContinueAsync(r *http.Request, u auth.User) <-chan []datedCard {
	out := make(chan []datedCard, 1)
	if !h.wantsAddonContinue(r, u) {
		out <- nil
		return out
	}
	go func() { out <- h.addonContinue(r.Context(), u, remoteMaxHeight(&h.Deps, r)) }()
	return out
}

// wantsAddonContinue: only a client that shows addon cards asks for them
// (/api/home?addons=1), and never for a kid.
func (h *lib) wantsAddonContinue(r *http.Request, u auth.User) bool {
	return r.URL.Query().Get("addons") == "1" && h.AddonHooks != nil && !u.IsKid
}

// continueViewer is u as the hooks of «Продолжить» (the user header) see
// the viewer.
func continueViewer(ctx context.Context, u auth.User, maxHeight int) addonkit.User {
	return addonkit.User{ID: u.ID, UID: u.UID, Name: u.Name, IsAdmin: u.IsAdmin, IsKid: u.IsKid, Lang: i18n.FromContext(ctx),
		MaxRating: ratingLimit(u), MaxHeight: maxHeight, History: addonHistory(ctx)}
}

// addonSent is a card of «Продолжить» and the addon that sent it.
type addonSent struct {
	id string
	c  addonkit.ContinueCard
}

// takesAddonCard: the core looks at a card only when it has a key and names
// a movie or series.
func takesAddonCard(c addonkit.ContinueCard) bool {
	return c.Key != "" && (c.Kind == library.KindMovie || c.Kind == library.KindSeries)
}

// addonContinue is the addons' part of «Продолжить»: home.continue (body
// {}, the profile in the user header) on every addon the profile has
// access to (Manifest.OpenTo, as for the bundles), in parallel under the
// hook's hard 500 ms; a down or failing addon is left out, a late one gives
// its last answer (addons.Hooks.EachShelf). The core
// does not trust an addon's card: see gateAddonCards.
func (h *lib) addonContinue(ctx context.Context, u auth.User, maxHeight int) []datedCard {
	who := continueViewer(ctx, u, maxHeight)
	var cards []addonSent
	h.AddonHooks.EachShelf(ctx, "home.continue", who, func(in addons.Installed) bool { return in.Manifest.OpenTo(u.IsAdmin) }, nil,
		func(id string, raw json.RawMessage) {
			var ans addonkit.ContinueAnswer
			if err := json.Unmarshal(raw, &ans); err != nil {
				log.Printf("api: addon %s home.continue: %v", id, err) // that addon is left out
				return
			}
			var own []addonkit.ContinueCard
			for _, c := range ans.Cards {
				if takesAddonCard(c) {
					own = append(own, c)
				}
			}
			slices.SortStableFunc(own, func(a, b addonkit.ContinueCard) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
			for _, c := range own[:min(len(own), maxAddonContinue)] {
				cards = append(cards, addonSent{id, c}) // EachFor calls one addon at a time
			}
		})
	var out []datedCard
	for _, g := range h.gateAddonCards(ctx, u, cards) {
		out = append(out, g.dated)
	}
	return out
}

// gatedCard is a card the gate let through, as the shelf shows it.
type gatedCard struct {
	sent  addonSent
	dated datedCard
}

// gateAddonCards is the core's check of the cards addons sent for the
// profile u (home.continue, family.recent): the rating is re-checked
// against u's limit with the library's own item's when the library has the
// title, the key is namespaced as addon:<id>:<key>, a poster is kept only
// when it is an image of the image cache, an href only when it is a path of
// the app. What the gate drops is not in the answer; the order is kept.
func (h *lib) gateAddonCards(ctx context.Context, u auth.User, cards []addonSent) []gatedCard {
	if len(cards) == 0 {
		return nil
	}
	limit := ratingLimit(u)
	var rated map[string]map[int64]library.Item // kind → TMDB id → the library's item
	if limit != "" {
		byKind := map[string][]int64{}
		for _, s := range cards {
			if s.c.TMDBID > 0 {
				byKind[s.c.Kind] = append(byKind[s.c.Kind], s.c.TMDBID)
			}
		}
		var err error
		if rated, err = h.Library.ItemsByTMDB(ctx, byKind); err != nil {
			log.Printf("api: addon cards ratings: %v", err) // the gate cannot be applied: no addon cards
			return nil
		}
	}
	var out []gatedCard
	for _, s := range cards {
		c := s.c
		if limit != "" {
			it, ok := rated[c.Kind][c.TMDBID]
			if !ok || c.TMDBID <= 0 {
				it = library.Item{Kind: c.Kind, Rating: c.Rating}
			}
			if !library.RatingAllowed(limit, it) {
				continue
			}
		}
		card := Card{Kind: c.Kind, Title: c.Title, Subtitle: c.Subtitle, Year: c.Year, Progress: min(max(c.Progress, 0), 1),
			TmdbKind: c.Kind, Season: max(c.Season, 0), Episode: max(c.Episode, 0), ResumeSec: max(c.ResumeSec, 0),
			AddonID: s.id, Key: "addon:" + s.id + ":" + c.Key, Href: notify.AppPath(c.Href)}
		if c.TMDBID > 0 {
			card.TmdbID = int(c.TMDBID)
		}
		if library.ImageCacheName.MatchString(c.Poster) {
			card.Poster = imageURL(0, "poster", c.Poster)
		}
		h.offLibraryText(ctx, &card)
		out = append(out, gatedCard{s, datedCard{c.UpdatedAt, card}})
	}
	return out
}

// familyRecentDays: how far back family.recent looks (as «Семья смотрит»).
const familyRecentDays = familyShelfDays

// familyCard is a card of family.recent that passed the gate, and the
// profile it is for.
type familyCard struct {
	by auth.User
	datedCard
}

// familyRecentAsync starts familyRecent on a goroutine of its own, like
// addonContinueAsync (none at once when Home did not ask).
func (h *lib) familyRecentAsync(r *http.Request, u auth.User) <-chan []familyCard {
	out := make(chan []familyCard, 1)
	// the cards go to the Family's «Продолжить» and to the web's «Семья смотрит»
	if !h.wantsAddonContinue(r, u) || !(u.IsFamily || r.URL.Query().Get("family") == "1") {
		out <- nil
		return out
	}
	go func() { out <- h.familyRecent(r.Context(), u, remoteMaxHeight(&h.Deps, r)) }()
	return out
}

// familyRecent is the online places of the profiles u may read (onlineFamily:
// for a Family, its members that do not hide their progress; never a kid):
// family.recent, the profile u in the user header, on every addon u gets,
// each card for one of the named profiles, newest first. The cards go through
// gateAddonCards with u's limit; an addon's 40 newest are looked at.
func (h *lib) familyRecent(ctx context.Context, u auth.User, maxHeight int) []familyCard {
	fam, err := h.onlineFamily(ctx, u)
	if err != nil {
		log.Printf("api: family.recent profiles: %v", err)
		return nil
	}
	if len(fam) == 0 {
		return nil
	}
	byUID := make(map[string]auth.User, len(fam))
	for _, o := range fam {
		byUID[o.UID] = o
	}
	got := h.AddonHooks.FamilyRecentCards(ctx, continueViewer(ctx, u, maxHeight),
		addonkit.FamilyRecentRequest{UIDs: uidsOf(fam), Since: time.Now().AddDate(0, 0, -familyRecentDays)})
	kept := map[string]int{}
	var cards []addonSent
	for _, f := range got { // newest first
		if takesAddonCard(f.Card) && kept[f.AddonID] < maxAddonContinue {
			kept[f.AddonID]++
			cards = append(cards, addonSent{f.AddonID, f.Card})
		}
	}
	var out []familyCard
	for _, g := range h.gateAddonCards(ctx, u, cards) {
		out = append(out, familyCard{byUID[g.sent.c.UID], g.dated})
	}
	return out
}
