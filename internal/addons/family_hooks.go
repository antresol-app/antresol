package addons

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/antresol-app/antresol/addonkit"
)

// The family.* hooks: how the household's Family reads and takes over the
// places of titles an addon plays itself. What the Family may read is the
// core's rule, not the addon's: the caller names the profiles (never one that
// hides its progress), and whatever the addon sends back about any other is
// dropped here.

// FamilyOf runs family.of of addon id, within the hook's 3 s: where the
// profiles of req.UIDs stopped in the title. The hook runs for no profile (no
// user header). The places are only of the asked profiles, one each (the
// newest one, when the addon sends more); with nobody asked the addon is not
// called. An addon that does not implement the hook (404) gives none.
func (h *Hooks) FamilyOf(ctx context.Context, id string, req addonkit.FamilyOfRequest) ([]addonkit.FamilyPlace, error) {
	if len(req.UIDs) == 0 {
		return nil, nil
	}
	var ans addonkit.FamilyOfAnswer
	if err := h.Call(ctx, id, "family.of", nil, req, &ans); err != nil {
		return nil, err
	}
	var out []addonkit.FamilyPlace
	for _, p := range ans.Places {
		if !slices.Contains(req.UIDs, p.UID) {
			continue
		}
		if i := slices.IndexFunc(out, func(o addonkit.FamilyPlace) bool { return o.UID == p.UID }); i >= 0 {
			if p.UpdatedAt.After(out[i].UpdatedAt) {
				out[i] = p
			}
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

// FamilyAdopt runs family.adopt of addon id for who (the profile that takes
// the place over, in the user header), within the hook's 3 s. A refusal is
// a *HookRefusal; an addon that does not implement it (404) is nil.
func (h *Hooks) FamilyAdopt(ctx context.Context, id string, who addonkit.User, req addonkit.FamilyAdoptRequest) error {
	return h.Call(ctx, id, "family.adopt", &who, req, nil)
}

// FamilyCard is a card of family.recent and the addon that sent it (the
// card's key is the addon's own: the core namespaces it by AddonID).
type FamilyCard struct {
	AddonID string
	Card    addonkit.ContinueCard
}

// FamilyRecentCards runs family.recent (viewer who in the user header) on
// every addon that declares it, is on and running, and that who has access to
// (Manifest.OpenTo, as for home.continue), in parallel under the hook's hard
// 500 ms; a down or failing addon is left out, a late one gives its last
// answer (EachShelf). Only the cards of the
// profiles req.UIDs stay (a card of another profile, or of none, is dropped);
// they come newest first. With nobody asked no addon is called.
func (h *Hooks) FamilyRecentCards(ctx context.Context, who addonkit.User, req addonkit.FamilyRecentRequest) []FamilyCard {
	if len(req.UIDs) == 0 {
		return nil
	}
	var out []FamilyCard
	h.EachShelf(ctx, "family.recent", who, func(in Installed) bool { return in.Manifest.OpenTo(who.IsAdmin) }, req,
		func(id string, raw json.RawMessage) {
			var ans addonkit.ContinueAnswer
			if err := json.Unmarshal(raw, &ans); err != nil {
				h.log().Warn("addon hook: left out", "addon", id, "hook", "family.recent", "err", err)
				return
			}
			for _, c := range ans.Cards {
				if c.UID != "" && slices.Contains(req.UIDs, c.UID) {
					out = append(out, FamilyCard{AddonID: id, Card: c})
				}
			}
		})
	slices.SortStableFunc(out, func(a, b FamilyCard) int { return b.Card.UpdatedAt.Compare(a.Card.UpdatedAt) })
	return out
}

// FamilyRecent is FamilyRecentCards without the addons' ids.
func (h *Hooks) FamilyRecent(ctx context.Context, who addonkit.User, req addonkit.FamilyRecentRequest) []addonkit.ContinueCard {
	var out []addonkit.ContinueCard
	for _, c := range h.FamilyRecentCards(ctx, who, req) {
		out = append(out, c.Card)
	}
	return out
}
