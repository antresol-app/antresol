package offers

import (
	"cmp"
	"slices"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/release"
	"github.com/antresol-app/antresol/internal/voices"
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
	// Habit is the voice the profile goes on with in this series; nil: none.
	Habit *voices.Voice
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
	// Habit: the offer is in the series' habitual voice.
	Habit bool `json:"habit,omitempty"`
}

// Rank orders in for v, best first, without what the device cannot play, at
// most MaxRanked. in is in the addons' order, each addon's offers in its own:
// that order decides between equals. Compared in turn, each only between
// equals of the one before: the language; the series' habitual voice (a
// stream or a live offer in it before one that takes long); the class the
// device can show;
// whether it is sure to play; the studio and the kind of voice-over; HDR; a
// picture no taller than the device shows; a stream before a fetch, and the
// bitrate. Then holdFetches moves what has to
// be fetched behind the Full HD streams of its language.
func Rank(v Viewer, in []Ranked) []Ranked {
	list := make([]Ranked, 0, len(in))
	for _, r := range in {
		r.Class, r.Plays, r.Habit = class(r.Height), v.plays(r.Offer), v.InHabit(r.Offer)
		if r.Plays == PlaysNo {
			continue
		}
		list = append(list, r)
	}
	slices.SortStableFunc(list, func(a, b Ranked) int {
		return cmp.Or(
			cmp.Compare(v.langRank(a.Offer), v.langRank(b.Offer)),
			cmp.Compare(v.habitRank(a.Offer), v.habitRank(b.Offer)),
			cmp.Compare(v.picture(b), v.picture(a)),
			// not before the class: an addon that never knows the codec
			// would lose to any lesser offer of one that does
			cmp.Compare(playsRank(a.Plays), playsRank(b.Plays)),
			cmp.Compare(v.studioRank(a.Offer), v.studioRank(b.Offer)),
			v.compareVoices(a.Offer, b.Offer),
			cmp.Compare(v.hdrRank(a.Offer), v.hdrRank(b.Offer)),
			cmp.Compare(v.fitRank(a), v.fitRank(b)),
			cmp.Compare(startRank(a.Offer), startRank(b.Offer)),
			cmp.Compare(min(b.BitrateKbps, bitrateCap), min(a.BitrateKbps, bitrateCap)),
		)
	})
	for i, j := 0, 0; i < len(list); i = j {
		for j = i + 1; j < len(list) && v.langRank(list[j].Offer) == v.langRank(list[i].Offer); j++ {
		}
		v.holdFetches(list[i:j])
	}
	return list[:min(len(list), MaxRanked)]
}

// holdFetches moves every fetch of one language's offers to right behind its
// last stream in Full HD or better, when it has one: Play must not start a long
// fetch by itself while such a stream is there. With none, a stream that does
// not say its picture is taken for one: most are Full HD, and a fetch may be
// tens of gigabytes. A fetch that leads by the habitual voice is held behind
// any stream. The fetches stay ahead of the lesser streams that follow, and the
// streams keep their own order. A live offer in the habitual voice is no
// fetch here: it starts within seconds.
func (v Viewer) holdFetches(list []Ranked) {
	held := func(r Ranked) bool { return r.Start == addonkit.OfferPrepare && !(r.Live && r.Habit) }
	last, unknown := -1, -1
	for i, r := range list {
		switch {
		case r.Start != addonkit.OfferNow:
		case r.Class >= 1080:
			last = i
		case r.Class == 0 && unknown < 0:
			unknown = i
		}
	}
	if last < 0 {
		last = unknown
	}
	if last < 0 && len(list) > 0 && list[0].Habit && held(list[0]) {
		last = slices.IndexFunc(list, func(r Ranked) bool { return r.Start == addonkit.OfferNow })
	}
	if last < 0 {
		return
	}
	// nor does a fetch come before it
	for i, r := range list {
		if r.Start == addonkit.OfferPrepare && !held(r) {
			last = max(last, i)
		}
	}
	var head, fetches, tail []Ranked
	for i, r := range list {
		switch {
		case held(r):
			fetches = append(fetches, r)
		case i <= last:
			head = append(head, r)
		default:
			tail = append(tail, r)
		}
	}
	copy(list, slices.Concat(head, fetches, tail))
}

// plays: a server-played offer always does (the server converts what it has
// to). Else the device does not play: a codec it does not list, a height over
// its decoder's limit for the codec, Dolby Vision without a base layer unless
// it shows profile 5, HEVC in MPEG-TS segments when it says it cannot. It may
// play where something needed to tell is unknown, or the height is over what
// the device asks for.
func (v Viewer) plays(o addonkit.Offer) string {
	if o.Server {
		return PlaysYes
	}
	unsure := false
	if o.DV && !o.HDR {
		switch {
		case v.Caps.DVProfiles == nil:
			unsure = true
		case !slices.Contains(v.Caps.DVProfiles, 5):
			return PlaysNo
		}
	}
	if o.TS && o.Codec == "hevc" {
		switch {
		case v.Caps.HevcTS == nil:
			unsure = true
		case !*v.Caps.HevcTS:
			return PlaysNo
		}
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
	} else if v.Caps.MaxHeight > 0 && o.Height > v.Caps.MaxHeight {
		unsure = true // a stream may hold a lower picture too
	}
	if unsure {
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
	step480 = iota + 1
	step720
	stepUnknown
	step1080
	step1440
	step2160
)

var steps = map[int]int{0: stepUnknown, 480: step480, 720: step720, 1080: step1080, 1440: step1440, 2160: step2160}

// picture is the step r counts as: its class, no higher than the device
// shows.
func (v Viewer) picture(r Ranked) int {
	step := steps[r.Class]
	limit := v.Caps.MaxHeight
	if h := v.Caps.MaxHeights[r.Codec]; h > 0 && !r.Server && (limit <= 0 || h < limit) {
		limit = h
	}
	if limit <= 0 {
		return step
	}
	top := steps[class(limit)]
	if r.Class == 0 && top < step1080 {
		top-- // unknown stays below a known picture the device shows
	}
	return min(step, top)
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

// InHabit reports whether the offer is in the voice the profile goes on with:
// its sound's name, or who voiced it.
func (v Viewer) InHabit(o addonkit.Offer) bool {
	if v.Habit == nil {
		return false
	}
	kind := o.Dub
	if o.Original {
		kind = voices.Original
	}
	return voices.Same(*v.Habit, voices.Of(o.Voice, o.VoiceLang, kind)) ||
		(o.Studio != "" && voices.Same(*v.Habit, voices.Of(o.Studio, o.VoiceLang, kind)))
}

// habitRank: in the habitual voice and starting soon, then in it, then the
// rest.
func (v Viewer) habitRank(o addonkit.Offer) int {
	switch {
	case !v.InHabit(o):
		return 2
	case o.Start == addonkit.OfferNow || o.Live:
		return 0
	}
	return 1
}

// Plays reports whether the device can play the offer at all.
func (v Viewer) Plays(o addonkit.Offer) bool { return v.plays(o) != PlaysNo }

// hdrRank: HDR first on a device that shows it, last on one that says it does
// not; no order on one that does not say.
func (v Viewer) hdrRank(o addonkit.Offer) int {
	if v.Caps.HDR == nil || *v.Caps.HDR == (o.HDR || o.DV) {
		return 0
	}
	return 1
}

// fitRank: a picture taller than the device shows comes after one that fits
// it: it looks the same there and costs a heavier stream or a conversion.
func (v Viewer) fitRank(r Ranked) int {
	if v.Caps.MaxHeight > 0 && r.Class > class(v.Caps.MaxHeight) {
		return 1
	}
	return 0
}

func startRank(o addonkit.Offer) int {
	if o.Start == addonkit.OfferNow {
		return 0
	}
	return 1
}
