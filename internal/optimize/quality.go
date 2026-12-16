package optimize

import (
	"context"
	"fmt"
	"math"

	"github.com/antresol-app/antresol/internal/media"
)

// Floor is what every probed window has to reach before a quality parameter
// is accepted: SSIM is the mean likeness over the window's frames, SSIMP5 the
// 5th-percentile frame (the bad stretch a mean hides) and Lift the SSIM of
// the shadows raised on both sides. Lift is held against dark windows only,
// the others have no shadows worth weighing.
type Floor struct{ SSIM, SSIMP5, Lift float64 }

// floors are the tiers of Params.Quality. A tier that is not here is judged
// as balanced (floorFor).
var floors = map[string]Floor{
	"high":     {.985, .975, .975},
	"balanced": {.980, .968, .965},
	"compact":  {.970, .955, .950},
}

// tierName is the tier a search judges tier as: itself, or balanced when it
// is none of the three.
func tierName(tier string) string {
	if _, ok := floors[tier]; ok {
		return tier
	}
	return "balanced"
}

func floorFor(tier string) Floor { return floors[tierName(tier)] }

// The result of a probe may not be larger than the same window of the source
// by more than sizeSlack bytes: an encode that grows the picture is no gain
// whatever it looks like.
const sizeSlack = 4096

// ProbeResult is one probe window encoded and measured: W is the window of
// the source, Bytes the size of its encode and Score its likeness to W.
type ProbeResult struct {
	W     media.QWindow
	Bytes int64
	Score media.QScore
}

// meets reports whether the probe reaches the floors of f and stays within
// its source window's size. A score that is not a number fails, never passes.
func (f Floor) meets(p ProbeResult) (quality, size bool) {
	quality = p.Score.SSIM >= f.SSIM && p.Score.SSIMP5 >= f.SSIMP5
	if p.W.Kind == media.QKindDark {
		quality = quality && p.Score.Lift >= f.Lift
	}
	return quality, p.Bytes <= p.W.Bytes+sizeSlack
}

// judge reports whether every probe passes on quality and whether every
// probe passes on size.
func (f Floor) judge(probes []ProbeResult) (quality, size bool) {
	quality, size = true, true
	for _, p := range probes {
		q, s := f.meets(p)
		quality = quality && q
		size = size && s
	}
	return quality, size
}

// Prober encodes every probe window at value (a quality parameter, or kbit/s
// for RateVBR) and measures it.
type Prober func(ctx context.Context, value int) ([]ProbeResult, error)

// Choice is what Search settled on. When OK, Value is the chosen quality
// parameter and Probes are the measurements at it. Otherwise Why says why
// ("quality_unreachable": no value of the range gives the floors within the
// source's size) and Value and Probes are those of the last value probed,
// the one that ended the search.
type Choice struct {
	Value  int
	Probes []ProbeResult
	OK     bool
	Why    string // "", "quality_unreachable"
}

// WhyUnreachable is Choice.Why of a search that found no value to take.
const WhyUnreachable = "quality_unreachable"

// The probe rounds Search spends (each is a full encode and measure of every
// probe window) and the ranges it searches.
const (
	searchRounds    = 5
	searchRoundsVBR = 6

	// cqp and icq 14-36, crf 14-34: the quality parameters from visually
	// lossless to well past what any floor lets through.
	qpLow, qpHigh   = 14, 36
	crfLow, crfHigh = 14, 34
	// vbr is in kbit/s.
	vbrLow, vbrHigh = 300, 20000
)

// searchSpace is the range a rate mode is searched in. lossierUp says which
// way a value spends fewer bits and looks worse: up for the quality
// parameters (a higher one is the smaller, worse file), down for a bit rate.
// mid picks the next value to probe in the values lo..hi that are left.
type searchSpace struct {
	lo, hi, rounds int
	lossierUp      bool
	mid            func(lo, hi int) int
}

func spaceFor(mode string) (searchSpace, error) {
	arith := func(lo, hi int) int { return lo + (hi-lo)/2 }
	switch mode {
	case media.RateCQP, media.RateICQ:
		return searchSpace{qpLow, qpHigh, searchRounds, true, arith}, nil
	case media.RateCRF:
		return searchSpace{crfLow, crfHigh, searchRounds, true, arith}, nil
	case media.RateVBR:
		// A bit rate is felt in ratios (4 against 8 Mbit/s matters as much
		// as 8 against 16), so the middle is the geometric one.
		geo := func(lo, hi int) int {
			m := int(math.Round(math.Sqrt(float64(lo) * float64(hi))))
			return min(max(m, lo), hi)
		}
		return searchSpace{vbrLow, vbrHigh, searchRoundsVBR, false, geo}, nil
	}
	return searchSpace{}, fmt.Errorf("optimize: no quality search for rate mode %q", mode)
}

// Search finds the quality parameter of mode that gives the smallest file
// still meeting the floors of tier (a tier that is not high, balanced or
// compact is judged as balanced): for cqp, icq and crf the largest value
// whose probes all pass, for vbr the smallest bit rate. A probe passes when
// its window meets the floors (lift on dark windows only) and its encode is
// not larger than the source's window by more than 4096 bytes.
//
// It bisects, on the assumption that the quality only falls and the size
// only shrinks as the encode gets lossier. A value that fails on quality
// says to go less lossy, one that fails on size alone (too good, too big) to
// go lossier, and one that fails on both ends the search: the quality wants
// a value less lossy than this one and the size one lossier, so none fits.
// The search spends at most 5 rounds (6 for vbr, whose range is wider); a
// value is never probed twice. If the last round is reached with nothing
// passing and no value has failed on size alone, that round probes the least
// lossy value of the range left (the best quality end), the one the quality
// floors are likeliest to pass; failing on quality there means nothing left
// can pass. With nothing passing at the end the result is not OK.
//
// An error from probe, a cancelled ctx included, ends the search with it.
func Search(ctx context.Context, mode, tier string, probe Prober) (Choice, error) {
	sp, err := spaceFor(mode)
	if err != nil {
		return Choice{}, err
	}
	f := floorFor(tier)

	cache := map[int][]ProbeResult{}
	rounds := 0
	run := func(v int) ([]ProbeResult, error) {
		if r, ok := cache[v]; ok {
			return r, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r, err := probe(ctx, v)
		if err != nil {
			return nil, err
		}
		if len(r) == 0 {
			return nil, fmt.Errorf("optimize: no probe window measured at %s %d", mode, v)
		}
		rounds++
		cache[v] = r
		return r, nil
	}

	lo, hi := sp.lo, sp.hi
	lossier := func(v int) {
		if sp.lossierUp {
			lo = v + 1
		} else {
			hi = v - 1
		}
	}
	lessLossy := func(v int) {
		if sp.lossierUp {
			hi = v - 1
		} else {
			lo = v + 1
		}
	}

	var best, last Choice
	// sizeNarrowed: a value failed on size alone, so the least lossy values
	// left are the ones likeliest to be too big, not the ones to bet on.
	sizeNarrowed := false
	for lo <= hi && rounds < sp.rounds {
		v := sp.mid(lo, hi)
		if !best.OK && !sizeNarrowed && rounds == sp.rounds-1 {
			// The last round, nothing has passed and only quality has
			// narrowed the range: take its best quality end, the range's
			// own. If it fails on quality, no other value left can pass; if
			// it fails on size alone, the rounds are used up, no proof.
			if sp.lossierUp {
				v = lo
			} else {
				v = hi
			}
		}
		probes, err := run(v)
		if err != nil {
			return Choice{}, err
		}
		last = Choice{Value: v, Probes: probes}
		qualityOK, sizeOK := f.judge(probes)
		switch {
		case qualityOK && sizeOK:
			// Every value probed from here on is lossier than v.
			best = Choice{Value: v, Probes: probes, OK: true}
			lossier(v)
		case !qualityOK && !sizeOK:
			last.Why = WhyUnreachable
			return last, nil
		case !qualityOK:
			lessLossy(v)
		default:
			sizeNarrowed = true
			lossier(v)
		}
	}
	if best.OK {
		return best, nil
	}
	last.Why = WhyUnreachable
	return last, nil
}

// EstimateBytes is the size the whole video would have when it is encoded as
// the probes were: the sum over all windows of what each would shrink to,
// plus restBytes for what lies outside the windows. A probe says what share
// of its window's source bytes the encode took. Shares fall as the picture
// gets heavier (heavy scenes compress better), so the shares of the probes
// are fitted by least squares as log share = a + b*log srcBytes, b held to
// [-1, 0.5], and the fit gives the share of every window. With one distinct
// window size among the probes the share is the same everywhere.
// A share is never above 1: an encode is not taken to grow a window. With no
// usable probe nothing is saved.
func EstimateBytes(all []media.QWindow, probes []ProbeResult, restBytes int64) int64 {
	var xs, ys []float64
	for _, p := range probes {
		if p.W.Bytes <= 0 || p.Bytes <= 0 {
			continue
		}
		xs = append(xs, math.Log(float64(p.W.Bytes)))
		ys = append(ys, math.Log(float64(p.Bytes)/float64(p.W.Bytes)))
	}
	a, b, fitted := fitShares(xs, ys)

	var total float64
	for _, w := range all {
		if w.Bytes <= 0 {
			continue
		}
		share := 1.0
		if fitted {
			share = math.Min(math.Exp(a+b*math.Log(float64(w.Bytes))), 1)
		}
		total += share * float64(w.Bytes)
	}
	return restBytes + int64(math.Round(total))
}

// fitShares fits y = a + b*x by least squares with b held to [-1, 0.5]
// (the line then goes through the means). When the xs do not differ there is
// no slope to fit: b is 0 and a the mean y. ok is false with no points.
func fitShares(xs, ys []float64) (a, b float64, ok bool) {
	n := len(xs)
	if n == 0 {
		return 0, 0, false
	}
	var mx, my float64
	for i := range xs {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(n)
	my /= float64(n)
	var sxx, sxy float64
	for i := range xs {
		sxx += (xs[i] - mx) * (xs[i] - mx)
		sxy += (xs[i] - mx) * (ys[i] - my)
	}
	if sxx > 1e-12 {
		b = min(max(sxy/sxx, -1), 0.5)
	}
	return my - b*mx, b, true
}

// QualityReport is what an optimized file was measured at, kept with the job.
// Tier is the tier the search judged by (balanced for one that is none of the
// three). SSIM is the mean over the probe windows weighted by their frames,
// WorstSSIM the lowest mean SSIM of any one window and WorstAtMs where that
// window starts, WorstP5 the lowest 5th-percentile frame SSIM of any window,
// WorstLift the lowest shadow-lift SSIM of a dark window (0 with no dark
// window), XPSNR and VMAF the means of the windows that have them (they gate
// nothing). Windows is how many were measured.
//
// The rest is what the worker keeps to encode at the choice again without
// probing (a job queued again whose file did not change) and to learn the
// prior from: Encoder the encoder the probes ran on (encoderKey), CropRight and CropBottom the encoder's padding cropped, MaxRate
// the ceiling of a vbr choice (bit/s), SrcVideoBytes the source's video
// bytes in its whole windows and RestAfter what the result holds besides its
// video (the audio as the plan leaves it, subtitles, the container).
type QualityReport struct {
	Tier      string  `json:"tier"`
	Mode      string  `json:"mode"`
	Value     int     `json:"value"`
	SSIM      float64 `json:"ssim"`
	WorstSSIM float64 `json:"worstSsim"`
	WorstP5   float64 `json:"worstP5"`
	WorstLift float64 `json:"worstLift"`
	XPSNR     float64 `json:"xpsnr"`
	VMAF      float64 `json:"vmaf"`
	WorstAtMs int64   `json:"worstAtMs"`
	Windows   int     `json:"windows"`

	Encoder       string `json:"encoder,omitempty"`
	CropRight     int    `json:"cropRight,omitempty"`
	CropBottom    int    `json:"cropBottom,omitempty"`
	MaxRate       int64  `json:"maxRate,omitempty"`
	SrcVideoBytes int64  `json:"srcVideoBytes,omitempty"`
	RestAfter     int64  `json:"restAfter,omitempty"`
}

// Report sums up the probes of the value an encode was made at.
func Report(tier, mode string, value int, probes []ProbeResult) QualityReport {
	r := QualityReport{Tier: tierName(tier), Mode: mode, Value: value, Windows: len(probes)}
	var ssimSum, plainSum, xpsnrSum, vmafSum float64
	var frames, xpsnrN, vmafN int
	worstSet, p5Set, liftSet := false, false, false
	for _, p := range probes {
		s := p.Score
		ssimSum += s.SSIM * float64(s.Frames)
		plainSum += s.SSIM
		frames += s.Frames
		if !worstSet || s.SSIM < r.WorstSSIM {
			r.WorstSSIM, r.WorstAtMs, worstSet = s.SSIM, p.W.StartMs, true
		}
		if !p5Set || s.SSIMP5 < r.WorstP5 {
			r.WorstP5, p5Set = s.SSIMP5, true
		}
		if p.W.Kind == media.QKindDark && (!liftSet || s.Lift < r.WorstLift) {
			r.WorstLift, liftSet = s.Lift, true
		}
		if s.XPSNR != 0 {
			xpsnrSum += s.XPSNR
			xpsnrN++
		}
		if s.VMAF != 0 {
			vmafSum += s.VMAF
			vmafN++
		}
	}
	switch {
	case frames > 0:
		r.SSIM = ssimSum / float64(frames)
	case len(probes) > 0:
		r.SSIM = plainSum / float64(len(probes))
	}
	if xpsnrN > 0 {
		r.XPSNR = xpsnrSum / float64(xpsnrN)
	}
	if vmafN > 0 {
		r.VMAF = vmafSum / float64(vmafN)
	}
	return r
}
