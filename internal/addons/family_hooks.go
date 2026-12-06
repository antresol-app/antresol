package addons

import (
	"context"

	"github.com/antresol-app/antresol/addonkit"
)

// FamilyAdopt runs family.adopt of addon id for who (the profile that takes
// the place over, in the user header), within the hook's 3 s. A refusal is
// a *HookRefusal; an addon that does not implement it (404) is nil.
func (h *Hooks) FamilyAdopt(ctx context.Context, id string, who addonkit.User, req addonkit.FamilyAdoptRequest) error {
	return h.Call(ctx, id, "family.adopt", &who, req, nil)
}
