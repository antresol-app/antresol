package addons

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/antresol-app/antresol/addonkit"
)

// The shelf hooks (home.continue, family.recent) have 500 ms: one late
// answer, and the down period after it, would take an addon's cards off
// Home for a minute. Their last good answers are kept and served instead.
const (
	lastGoodAge  = 24 * time.Hour // an older answer is not served
	lastGoodMax  = 256            // answers kept
	lastGoodSize = 256 << 10      // a longer answer is not kept
)

type lastGoodKey struct {
	addon, hook     string
	user, history   string
	maxRating, lang string
	kid             bool
}

type lastGoodEntry struct {
	raw     json.RawMessage
	version string // of the addon that gave it
	at      time.Time
}

// EachShelf is EachFor for a shelf's hook, asked for the profile user: an
// addon whose call ran out of time, or whose hook is in a down period,
// gives its last answer for the same profile, history, rating limit and
// language, when it is less than lastGoodAge old and from the installed
// version. It is kept in memory and forgotten when the addon stops
// (disabled, removed, being updated). The caller's checks of the answer
// (privacy, rating) apply to a kept one as to a fresh one.
func (h *Hooks) EachShelf(ctx context.Context, name string, user addonkit.User, admit func(Installed) bool, in any, each func(id string, raw json.RawMessage)) {
	versions := map[string]string{}
	res, _, _ := h.fanout(ctx, name, &user, func(a Installed) bool {
		versions[a.ID] = a.Version
		return admit == nil || admit(a)
	}, in)
	for _, r := range res {
		k := lastGoodKey{addon: r.id, hook: name, user: user.UID, maxRating: user.MaxRating, lang: user.Lang, kid: user.IsKid}
		if user.History != nil {
			k.history = user.History.UID
		}
		late := errors.Is(r.err, errCooling) || errors.Is(r.err, ErrHookTimeout)
		if r.err != nil && !errors.Is(r.err, errCooling) {
			h.log().Warn("addon hook: left out", "addon", r.id, "hook", name, "err", r.err)
		}
		switch {
		case late:
			r.raw = h.lastGood(k, versions[r.id])
		case r.err == nil:
			h.keepGood(k, versions[r.id], r.raw)
		}
		if r.raw != nil {
			each(r.id, r.raw)
		}
	}
}

func (h *Hooks) lastGood(k lastGoodKey, version string) json.RawMessage {
	h.goodMu.Lock()
	defer h.goodMu.Unlock()
	e, ok := h.good[k]
	if !ok || e.version != version || h.clock().Sub(e.at) >= lastGoodAge {
		return nil
	}
	return e.raw
}

// keepGood records an answer; nil (nothing to show) drops the earlier one.
func (h *Hooks) keepGood(k lastGoodKey, version string, raw json.RawMessage) {
	h.goodMu.Lock()
	defer h.goodMu.Unlock()
	if raw == nil || len(raw) > lastGoodSize {
		delete(h.good, k)
		return
	}
	if h.good == nil {
		h.good = map[lastGoodKey]lastGoodEntry{}
	}
	if _, ok := h.good[k]; !ok && len(h.good) >= lastGoodMax {
		var oldest lastGoodKey
		var at time.Time
		for x, e := range h.good {
			if at.IsZero() || e.at.Before(at) {
				oldest, at = x, e.at
			}
		}
		delete(h.good, oldest)
	}
	h.good[k] = lastGoodEntry{raw: raw, version: version, at: h.clock()}
}

// dropGood forgets the kept answers of addon id.
func (h *Hooks) dropGood(id string) {
	h.goodMu.Lock()
	defer h.goodMu.Unlock()
	for k := range h.good {
		if k.addon == id {
			delete(h.good, k)
		}
	}
}
