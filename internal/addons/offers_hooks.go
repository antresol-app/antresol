package addons

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/antresol-app/antresol/addonkit"
)

// OffersReply is one addon's answer to ways.offers, as it sent it (the
// caller checks it) with the addon's name.
type OffersReply struct {
	AddonID string
	Name    addonkit.Text
	Raw     json.RawMessage
}

// WayOffers runs ways.offers (profile who in the user header) on every addon
// that declares it, is on and running, and that who has access to
// (Manifest.OpenTo), in parallel under the hook's 1.5 s (Play waits no more
// than 2.5 s for the answer, so a hung addon must not use that up); the
// replies are in addon-id order. A failing addon is left out. late: one ran
// out of time, so
// asking again may bring more (it keeps looking, and is not counted as down).
// A kid's profile is never asked for.
func (h *Hooks) WayOffers(ctx context.Context, who addonkit.User, req addonkit.OffersRequest) (got []OffersReply, late bool) {
	if who.IsKid {
		return nil, false
	}
	names := map[string]addonkit.Text{}
	res, _, _ := h.fanout(ctx, "ways.offers", &who, func(in Installed) bool {
		names[in.ID] = in.Manifest.Name
		return in.Manifest.OpenTo(who.IsAdmin)
	}, req)
	if ctx.Err() != nil {
		return nil, false // the client went away: nothing failed
	}
	for _, r := range res {
		switch {
		case r.err != nil:
			late = late || errors.Is(r.err, ErrHookTimeout)
			h.log().Warn("addon hook: left out", "addon", r.id, "hook", "ways.offers", "err", r.err)
		case r.raw != nil:
			got = append(got, OffersReply{AddonID: r.id, Name: names[r.id], Raw: r.raw})
		}
	}
	return got, late
}
