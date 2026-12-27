package offers

import (
	"cmp"
	"slices"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/release"
)

// MaxRanked is how many offers a ranking gives.
const MaxRanked = 6

// Whether the device can play an offer.
const (
	PlaysYes   = "yes"
	PlaysMaybe = "maybe" // something needed to tell is unknown
	PlaysNo    = "no"    // never in a ranking
)

// bitrateCap: above it more bits are not a better picture, only a heavier
// stream (kbit/s).
const bitrateCap = 40_000

// Viewer is who the offers are ranked for and on what.
type Viewer struct {
	Caps addonkit.OfferCaps
	// Langs are the profile's audio languages, best first.
	Langs []string
	// Studios are the household's favourite ones, best first.
	Studios []string
	// DubWeight and OriginalWeight are the household's order of a voice-over
	// and the original sound (releaseprefs.Prefs.VoiceWeights).
	DubWeight, OriginalWeight int
}

// Ranked is an offer with the addon it came from and what the ranking made of
// it. The caller fills AddonID and Label (the addon's name), Rank the rest.
type Ranked struct {
	addonkit.Offer
	AddonID string `json:"addonId"`
	Label   string `json:"label"`
	// Class is the offer's resolution class: 2160, 1440, 1080, 720, 480, or 0
	// when its height is unknown.
	Class int    `json:"class"`
	Plays string `json:"plays"`
}

// Rank orders in for v, best first, without what the device cannot play, at
// most MaxRanked. in is in the addons' order, each addon's offers in its own:
// that order decides between equals. Compared in turn, each only between
// equals of the one before: whether it plays; the language; the class the
// device can show; the studio and the kind of voice-over; HDR; a stream
// before a title to be fetched, and the bitrate.
func Rank(v Viewer, in []Ranked) []Ranked {
	list := make([]Ranked, 0, len(in))
	// a stream in Full HD or better is at hand: waiting for another offer is
	// worth a class less
	streamHD := false
	for _, r := range in {
		r.Class, r.Plays = class(r.Height), v.plays(r.Offer)
		if r.Plays == PlaysNo {
			continue
		}
		streamHD = streamHD || r.Start == addonkit.OfferNow && r.Class >= 1080
		list = append(list, r)
	}
	slices.SortStableFunc(list, func(a, b Ranked) int {
		return cmp.Or(
			cmp.Compare(playsRank(a.Plays), playsRank(b.Plays)),
			cmp.Compare(v.langRank(a.Offer), v.langRank(b.Offer)),
			cmp.Compare(v.picture(b, streamHD), v.picture(a, streamHD)),
			cmp.Compare(v.studioRank(a.Offer), v.studioRank(b.Offer)),
			v.compareVoices(a.Offer, b.Offer),
			cmp.Compare(v.hdrRank(a.Offer), v.hdrRank(b.Offer)),
			cmp.Compare(startRank(a.Offer), startRank(b.Offer)),
			cmp.Compare(min(b.BitrateKbps, bitrateCap), min(a.BitrateKbps, bitrateCap)),
		)
	})
	return list[:min(len(list), MaxRanked)]
}

// plays: a server-played offer always does (the server converts what it has
// to). Else a codec the device does not list, or a height over its decoder's
// limit for the codec, does not; an unknown codec, or a height over what the
// device asks for, may.
func (v Viewer) plays(o addonkit.Offer) string {
	if o.Server {
		return PlaysYes
	}
	if o.Codec == "" || len(v.Caps.VideoCodecs) == 0 {
		return PlaysMaybe
	}
	if !slices.Contains(v.Caps.VideoCodecs, o.Codec) {
		return PlaysNo
	}
	if limit := v.Caps.MaxHeights[o.Codec]; limit > 0 {
		if o.Height > limit {
			return PlaysNo
		}
		return PlaysYes
	}
	if v.Caps.MaxHeight > 0 && o.Height > v.Caps.MaxHeight {
		// a stream may hold a lower picture too
		return PlaysMaybe
	}
	return PlaysYes
}

func playsRank(p string) int {
	if p == PlaysYes {
		return 0
	}
	return 1
}

// langRank: the profile's languages in their order, then an unknown one, then
// a foreign one. The original sound in one of them is that language.
func (v Viewer) langRank(o addonkit.Offer) int {
	if o.VoiceLang == "" {
		return len(v.Langs)
	}
	if i := slices.Index(v.Langs, o.VoiceLang); i >= 0 {
		return i
	}
	return len(v.Langs) + 1
}

// class of a nominal height, with room for a picture cropped to its frame.
func class(height int) int {
	switch {
	case height <= 0:
		return 0
	case height >= 1700:
		return 2160
	case height >= 1260:
		return 1440
	case height >= 900:
		return 1080
	case height >= 600:
		return 720
	}
	return 480
}

// The steps of picture quality; an unknown class sits between 1080 and 720.
const (
	stepNone = iota
	step480
	step720
	stepUnknown
	step1080
	step1440
	step2160
)

var steps = map[int]int{0: stepUnknown, 480: step480, 720: step720, 1080: step1080, 1440: step1440, 2160: step2160}

// picture is the step r counts as: its class, no higher than the device
// shows; a title to be fetched one class lower while streamHD.
func (v Viewer) picture(r Ranked, streamHD bool) int {
	step := steps[r.Class]
	limit := v.Caps.MaxHeight
	if h := v.Caps.MaxHeights[r.Codec]; h > 0 && !r.Server && (limit <= 0 || h < limit) {
		limit = h
	}
	if limit > 0 {
		top := steps[class(limit)]
		if r.Class == 0 && top < step1080 {
			top-- // unknown stays below a known picture the device shows
		}
		step = min(step, top)
	}
	if streamHD && r.Start == addonkit.OfferPrepare {
		step--
		if step == stepUnknown {
			step-- // the unknown step is no class
		}
	}
	return max(step, stepNone)
}

// studioRank is the place of the offer's studio among the favourites.
func (v Viewer) studioRank(o addonkit.Offer) int {
	if o.Studio != "" {
		key := release.StudioKey(o.Studio)
		for i, s := range v.Studios {
			if release.StudioKey(s) == key {
				return i
			}
		}
	}
	return len(v.Studios)
}

// compareVoices: the household's choice between a voice-over and the original
// sound, then a full dub before several voices before one; a sound of unknown
// kind comes last.
func (v Viewer) compareVoices(a, b addonkit.Offer) int {
	aw, ak := v.voice(a)
	bw, bk := v.voice(b)
	return cmp.Or(cmp.Compare(bw, aw), cmp.Compare(bk, ak))
}

func (v Viewer) voice(o addonkit.Offer) (weight, kind int) {
	switch {
	case o.Original:
		return v.OriginalWeight, 3
	case o.Dub == addonkit.OfferDub:
		return v.DubWeight, 3
	case o.Dub == addonkit.OfferMultiVoice:
		return v.DubWeight, 2
	case o.Dub == addonkit.OfferSingleVoice:
		return v.DubWeight, 1
	}
	return -1, 0
}

// hdrRank: HDR first on a device that shows it, last on one that says it does
// not; no order on one that does not say.
func (v Viewer) hdrRank(o addonkit.Offer) int {
	if v.Caps.HDR == nil || *v.Caps.HDR == (o.HDR || o.DV) {
		return 0
	}
	return 1
}

func startRank(o addonkit.Offer) int {
	if o.Start == addonkit.OfferNow {
		return 0
	}
	return 1
}
