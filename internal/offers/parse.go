// Package offers checks what the addons answer to ways.offers and ranks it
// for one viewer on one device. It is pure: no calls, no storage.
package offers

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/antresol-app/antresol/addonkit"
)

// The limits of one addon's answer.
const (
	MaxPerAddon = 5
	// room for MaxPerAddon offers with refs at their limit, and more
	maxAnswer  = 256 << 10
	maxRef     = 16 << 10
	maxWay     = 64
	maxVoice   = 80 // runes, as are the two below
	maxStudio  = 40
	maxNote    = 120
	maxHeight  = 4320
	maxBitrate = 1_000_000 // kbit/s
	maxSize    = 1 << 50
)

var codecs = []string{"h264", "hevc", "av1", "vp9", "vp8", "mpeg2", "mpeg4", "vc1"}

var errTooBig = errors.New("offers: the answer is too long")

// Parse reads an addon's ways.offers answer. The server trusts none of it:
// an offer that could not be run (no way, no ref, an unknown start) is
// dropped, a value out of range or unknown counts as not said, long texts are
// cut, and only the first MaxPerAddon good offers stay. One broken offer does
// not cost the others.
func Parse(raw []byte) (addonkit.OffersAnswer, error) {
	if len(raw) > maxAnswer {
		return addonkit.OffersAnswer{}, errTooBig
	}
	var in struct {
		Offers []json.RawMessage `json:"offers"`
		More   bool              `json:"more"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return addonkit.OffersAnswer{}, err
	}
	out := addonkit.OffersAnswer{More: in.More}
	for _, r := range in.Offers {
		var o addonkit.Offer
		if json.Unmarshal(r, &o) != nil || !clean(&o) {
			continue
		}
		if out.Offers = append(out.Offers, o); len(out.Offers) == MaxPerAddon {
			break
		}
	}
	return out, nil
}

// clean puts o within the limits; false: it cannot be offered.
func clean(o *addonkit.Offer) bool {
	if o.Way == "" || len(o.Way) > maxWay || strings.ContainsFunc(o.Way, func(r rune) bool { return !unicode.IsGraphic(r) || unicode.IsSpace(r) }) {
		return false
	}
	if o.Ref == "" || len(o.Ref) > maxRef {
		return false
	}
	if o.Start != addonkit.OfferNow && o.Start != addonkit.OfferPrepare {
		return false
	}
	o.Live = o.Live && o.Start == addonkit.OfferPrepare
	if o.Codec = strings.ToLower(o.Codec); !slices.Contains(codecs, o.Codec) {
		o.Codec = ""
	}
	if o.Height < 0 || o.Height > maxHeight {
		o.Height = 0
	}
	if o.BitrateKbps < 0 || o.BitrateKbps > maxBitrate {
		o.BitrateKbps = 0
	}
	if o.SizeBytes < 0 || o.SizeBytes > maxSize {
		o.SizeBytes = 0
	}
	o.VoiceLang = langCode(o.VoiceLang)
	if o.Dub != addonkit.OfferDub && o.Dub != addonkit.OfferMultiVoice && o.Dub != addonkit.OfferSingleVoice {
		o.Dub = ""
	}
	o.Voice, o.Studio, o.Note = text(o.Voice, maxVoice), text(o.Studio, maxStudio), text(o.Note, maxNote)
	return true
}

// langCode is the two-letter code of a tag ("ru", "pt-BR"), "" when it is not
// one.
func langCode(tag string) string {
	p, _, _ := strings.Cut(strings.ToLower(tag), "-")
	if len(p) != 2 || p[0] < 'a' || p[0] > 'z' || p[1] < 'a' || p[1] > 'z' {
		return ""
	}
	return p
}

// text is s as one line of at most n runes.
func text(s string, n int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
	if utf8.RuneCountInString(s) > n {
		s = strings.TrimSpace(string([]rune(s)[:n]))
	}
	return s
}
