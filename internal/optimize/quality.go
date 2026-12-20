package optimize

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/antresol-app/antresol/internal/media"
)

// Floor is what every probed window has to reach before a quality parameter
// is accepted: SSIM is the mean likeness over the window's frames, SSIMP5 the
// 5th-percentile frame (the bad stretch a mean hides) and Lift the SSIM of
// the shadows raised on both sides. Lift is held against dark windows only,
// the others have no shadows worth weighing.
//
// Lift is not held as it stands: a dark window passes when its lift reaches
// Lift or its own best less LiftDelta, whichever is lower (liftFloor). Its
// best (the lift ref) is the lift of the same window encoded at the best
// quality end of the encoder's range. The calibration on the AMD box
// (2026-12-16) found live video's shadows never reach an absolute floor:
// grain in a dark scene gave .82 even at QP 10 and a clean WEB-DL's .95 at
// QP 14, while anime with flat shadows passes .975. Lift falls with the QP
// on every file, but from where it starts depends on the file, so the drop
// is what is weighed.
//
// Slack is how far one window may fall short of SSIM, SSIMP5 and its lift
// floor and still pass, while the mean SSIM over all the windows (weighted by
// their frames, as Report's) has to reach SSIM itself (judge). The windows
// are the hardest stretches of the film (the heaviest and darkest), and one
// of them short by thousandths decided the whole file: on grainy 1080p
// remuxes (2026-12-18) a single dark or grainy window missing .980 by .002 at
// QP 14, the best end of the range, skipped files whose result would have
// been 30-40 % smaller, and the full encodes verify re-measured were thrown
// away for misses of .0003-.0012. Past the slack a window still fails, and
// the mean keeps "the film as a whole looks as the tier says".
//
// SSIM and SSIMP5 are relative too, by SSIMDelta, where the window's best
// is known (BestRefs: every window encoded at the best quality end): a
// window passes when it reaches the floor or its own best less SSIMDelta,
// whichever is lower, and the mean the floor or the best's mean less
// SSIMDelta; neither under the floor less twice SSIMDelta (relaxed). Film grain keeps SSIM low at any value: grainy 1080p remuxes
// (The Sopranos, 2026-12-20) measured .9775 in their worst window at QP 14,
// under balanced's .980 at the best end, with XPSNR 40.4; 90 files of the
// owner's library (597 GB) were skipped as quality_unreachable so. A clean
// source reaches .99 and more at the best end: its floors stay as they are.
type Floor struct {
	SSIM, SSIMP5, Lift, LiftDelta, Slack, SSIMDelta float64
	// best: the windows' scores at the best quality end, by StartMs (withBest);
	// nil: the floors as they stand
	best BestRefs
}

// BestRef is a window's mean and 5th-percentile SSIM encoded at the best
// quality end of the range.
type BestRef struct {
	SSIM float64 `json:"ssim"`
	P5   float64 `json:"p5"`
}

// BestRefs are BestRef by the window's StartMs.
type BestRefs map[int64]BestRef

// bestRefsOf are the sane scores of probes (encoded at the best end) as BestRefs; nil with none.
func bestRefsOf(probes []ProbeResult) BestRefs {
	var out BestRefs
	for _, p := range probes {
		if p.Score.SSIM > 0 && p.Score.SSIMP5 > 0 && !math.IsInf(p.Score.SSIM, 0) {
			if out == nil {
				out = BestRefs{}
			}
			out[p.W.StartMs] = BestRef{p.Score.SSIM, p.Score.SSIMP5}
		}
	}
	return out
}

// withBest is f holding its windows to refs as well (Floor's SSIMDelta).
func (f Floor) withBest(refs BestRefs) Floor {
	f.best = refs
	return f
}

// ssimFloors are the SSIM and SSIMP5 a window starting at start has to
// reach: the tier's, or the window's best less SSIMDelta when that is lower.
func (f Floor) ssimFloors(start int64) (ssim, p5 float64) {
	ssim, p5 = f.SSIM, f.SSIMP5
	if b, ok := f.best[start]; ok {
		ssim = f.relaxed(f.SSIM, b.SSIM)
		p5 = f.relaxed(f.SSIMP5, b.P5)
	}
	return ssim, p5
}

// relaxed is the floor abs of a window whose best is best: abs, or best
// less SSIMDelta when that is lower, but never under abs less twice
// SSIMDelta (a source that poor at the best end stays unreachable).
func (f Floor) relaxed(abs, best float64) float64 {
	return math.Max(math.Min(abs, best-f.SSIMDelta), abs-2*f.SSIMDelta)
}

// meanFloor is the mean SSIM probes have to reach: the tier's, or, when
// every window has its best, the mean of those (weighted by the probes'
// frames) less SSIMDelta when that is lower.
func (f Floor) meanFloor(probes []ProbeResult) float64 {
	if len(f.best) == 0 || len(probes) == 0 {
		return f.SSIM
	}
	var sum, n float64
	for _, p := range probes {
		b, ok := f.best[p.W.StartMs]
		if !ok {
			return f.SSIM
		}
		w := float64(max(p.Score.Frames, 1))
		sum += b.SSIM * w
		n += w
	}
	return f.relaxed(f.SSIM, sum/n)
}

// windowSlack is every tier's Floor.Slack.
const windowSlack = 0.005

// floors are the tiers of Params.Quality. A tier that is not here is judged
// as balanced (floorFor). The web hint of each tier repeats its SSIM figure
// and that figure less windowSlack (optimize.quality.<tier>.hint in
// web/src/i18n/{ru,en}/optimize.ts): a change here is made there too.
var floors = map[string]Floor{
	"high":     {SSIM: .985, SSIMP5: .975, Lift: .975, LiftDelta: .010, Slack: windowSlack, SSIMDelta: .005},
	"balanced": {SSIM: .980, SSIMP5: .968, Lift: .965, LiftDelta: .020, Slack: windowSlack, SSIMDelta: .010},
	"compact":  {SSIM: .970, SSIMP5: .955, Lift: .950, LiftDelta: .035, Slack: windowSlack, SSIMDelta: .020},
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

// A probe window may come out larger than the same window of the source by
// sizeSlack bytes and sceneTolerancePct percent, the room verify leaves a
// stretch of the result (scenesOver): past that, the full encode would be
// thrown away there. Within it, a window that grows is no reason to go
// lossier when the file shrinks as a whole (the SizeJudge): held to its
// source's size, a window that grew by 3.6 % at QP 14 while every window
// met the floors skipped Moscow Does Not Believe in Tears cd2 as
// quality_unreachable (2026-12-16, QSV).
const sizeSlack = 4096

// windowFits reports whether the probe p is within the room a window of the
// result has over its source window (sizeSlack and sceneTolerancePct).
func windowFits(p ProbeResult) bool {
	return p.Bytes <= p.W.Bytes+sizeSlack+p.W.Bytes*sceneTolerancePct/100
}

// ProbeResult is one probe window encoded and measured: W is the window of
// the source, Bytes the size of its encode and Score its likeness to W.
type ProbeResult struct {
	W     media.QWindow
	Bytes int64
	Score media.QScore
}

// LiftRefs are the lift refs of the dark windows, by the window's StartMs:
// the lift each reached at the best quality end of the range. A dark window
// without one (its lift run failed) fails its lift.
type LiftRefs map[int64]float64

// liftFloor is the lift a dark window with the lift ref ref has to reach:
// the tier's Lift, or ref less LiftDelta when that is lower. ok is false
// with no usable ref: the window then fails.
func (f Floor) liftFloor(ref float64) (floor float64, ok bool) {
	if !(ref > 0) || math.IsInf(ref, 0) {
		return 0, false
	}
	return math.Min(f.Lift, ref-f.LiftDelta), true
}

// meets reports whether the probe reaches the floors of f less its Slack
// and whether its window fits (windowFits); a dark window's lift is held to
// liftFloor of its ref in refs, less the Slack. A score that is not a number
// fails, never passes.
func (f Floor) meets(p ProbeResult, refs LiftRefs) (quality, size bool) {
	ssim, p5 := f.ssimFloors(p.W.StartMs)
	quality = p.Score.SSIM >= ssim-f.Slack && p.Score.SSIMP5 >= p5-f.Slack
	if p.W.Kind == media.QKindDark {
		lf, ok := f.liftFloor(refs[p.W.StartMs])
		quality = quality && ok && p.Score.Lift > 0 && p.Score.Lift >= lf-f.Slack
	}
	return quality, windowFits(p)
}

// meanMeets reports whether the mean SSIM of probes (Report's: weighted by
// frames) reaches SSIM itself, the slack aside. No probe has nothing to hold.
func (f Floor) meanMeets(probes []ProbeResult) bool {
	return len(probes) == 0 || Report("", "", 0, probes).SSIM >= f.meanFloor(probes)
}

// judge reports whether every probe passes on quality (meets, within the
// Slack) with the mean SSIM at the floor (meanMeets), and whether every
// probe's window fits (windowFits).
func (f Floor) judge(probes []ProbeResult, refs LiftRefs) (quality, size bool) {
	quality, size = f.meanMeets(probes), true
	for _, p := range probes {
		q, s := f.meets(p, refs)
		quality = quality && q
		size = size && s
	}
	return quality, size
}

// Prober encodes every probe window at value (a quality parameter, or kbit/s
// for RateVBR) and measures it, every window. ref marks the round at the
// best quality end that gives the windows their refs (LiftRefs, BestRefs). A window measured before at the same value
// may be given again without encoding it again.
type Prober func(ctx context.Context, value int, ref bool) ([]ProbeResult, error)

// Choice is what Search settled on. When OK, Value is the chosen quality
// parameter and Probes are the measurements at it. Otherwise Why says why
// ("quality_unreachable": no value probed reached the floors;
// "not_worth_probed": some did, but none at a size that saves enough) and
// Value and Probes are those of the last value probed,
// the one that ended the search. Est is what the SizeJudge expected the
// whole file to come to at Value. LiftRefs are the lift refs of the dark
// windows (nil with none) and Rounds the probe rounds spent, the lift ref's
// included.
type Choice struct {
	Value    int
	Probes   []ProbeResult
	OK       bool
	Why      string // "", "quality_unreachable", "not_worth_probed"
	Est      int64
	LiftRefs LiftRefs
	BestRefs BestRefs
	Rounds   int
}

// WhyUnreachable is Choice.Why of a search that found no value to take.
const WhyUnreachable = "quality_unreachable"

// The probe rounds Search spends (each is a full encode and measure of every
// probe window) and the ranges it searches. liftRefRounds is the round
// before them that encodes the dark windows alone at the best quality end
// (their lift refs), spent only when there is a dark window.
const (
	searchRounds    = 5
	searchRoundsVBR = 6
	liftRefRounds   = 1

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

// best is the best quality end of the range: cqp, icq and crf 14, vbr 20000
// kbit/s.
func (sp searchSpace) best() int {
	if sp.lossierUp {
		return sp.lo
	}
	return sp.hi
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

// SizeJudge judges the size of the whole file at a value from its probes:
// est is the size the file is expected to have (EstimateBytes), ok whether
// that saves enough (the worker's minimum saving, worthProbed).
type SizeJudge func(probes []ProbeResult) (est int64, ok bool)

// windowsShrink is the SizeJudge of a search given none: the probes' bytes
// together under their source windows' bytes, est being the probes' bytes.
func windowsShrink(probes []ProbeResult) (int64, bool) {
	var got, src int64
	for _, p := range probes {
		got += p.Bytes
		src += p.W.Bytes
	}
	return got, got < src
}

// SearchRound is one round of a search as its trace hears of it: the value
// probed, whether every window passed the floors (Quality) and whether the
// size did (Size: the whole file's and every window's room), Est the whole
// file's size SizeJudge expects, Worst the window that decided (worst) and
// Probes every window measured.
type SearchRound struct {
	Value         int
	Quality, Size bool
	Est           int64
	Worst         ProbeResult
	Probes        []ProbeResult
}

// Search finds the quality parameter of mode that gives the smallest file
// still meeting the floors of tier (a tier that is not high, balanced or
// compact is judged as balanced): for cqp, icq and crf the largest value
// whose probes all pass, for vbr the smallest bit rate. The quality is held
// per window and on the mean (judge): every window has to reach the floors
// less their slack (lift on dark windows only), and the mean SSIM the floor. The size is held on the whole file: size (nil: windowsShrink)
// judges what the whole file would come to; a window is only held to the
// room verify leaves it (windowFits), not to its source's size.
//
// It bisects, on the assumption that the quality only falls and the size
// only shrinks as the encode gets lossier. A value that fails on quality
// says to go less lossy, one that fails on size alone (too good, too big) to
// go lossier, and one that fails on both ends the search: the quality wants
// a value less lossy than this one, which makes the file only larger, and
// the size one lossier, so none fits. The search spends at most 5 rounds (6
// for vbr, whose range is wider); a value is never probed twice. If the last
// round is reached with nothing passing and no value has failed on size
// alone, that round probes the least lossy value of the range left (the best
// quality end), the one the quality floors are likeliest to pass; failing on
// quality there means nothing left can pass. A value that passed is never
// given up for a later one that failed.
//
// A result that is not OK has always measured the best quality end of the
// range: when no round reached it, one more round does (past the 5 or 6),
// and a window there under minSaneSSIM, here or in the lift refs' round,
// ends the search with a broken measurement (reasonMeasure) instead. When
// that round passes on both, it is the choice. Why of a result that is not
// OK is reasonNotWorthProbed when some value probed reached the floors (only
// the size failed), else quality_unreachable.
//
// Before all that, when there is a dark window, one more round encodes the
// dark windows alone at the best quality end of the range: the lift each
// reaches there is its lift ref (liftFloor), kept in the Choice. Its encodes
// are the prober's to give again when the search reaches that value.
//
// trace (nil: none) hears of every round of the search proper.
//
// An error from probe, a cancelled ctx included, ends the search with it.
func Search(ctx context.Context, mode, tier string, probe Prober, size SizeJudge, trace func(SearchRound)) (Choice, error) {
	sp, err := spaceFor(mode)
	if err != nil {
		return Choice{}, err
	}
	f := floorFor(tier)
	if size == nil {
		size = windowsShrink
	}

	if err := ctx.Err(); err != nil {
		return Choice{}, err
	}
	dark, err := probe(ctx, sp.best(), true)
	if err != nil {
		return Choice{}, err
	}
	if err := saneAtBest(mode, sp.best(), dark); err != nil {
		return Choice{}, err
	}
	bestRefs := bestRefsOf(dark)
	f = f.withBest(bestRefs)
	var refs LiftRefs
	refRounds := 0
	for _, p := range dark {
		if p.W.Kind != media.QKindDark {
			continue
		}
		if refs == nil {
			refs = LiftRefs{}
		}
		if l := p.Score.Lift; l > 0 && !math.IsInf(l, 0) {
			refs[p.W.StartMs] = l
		}
	}
	if len(dark) > 0 {
		refRounds = liftRefRounds
	}
	done := func(c Choice) Choice {
		c.LiftRefs, c.BestRefs, c.Rounds = refs, bestRefs, c.Rounds+refRounds
		return c
	}

	// the verdict of every value probed
	type verdict struct {
		probes        []ProbeResult
		quality, size bool
		est           int64
	}
	cache := map[int]verdict{}
	rounds := 0
	qualityMet := false // some value probed reached the floors
	run := func(v int) (verdict, error) {
		if r, ok := cache[v]; ok {
			return r, nil
		}
		if err := ctx.Err(); err != nil {
			return verdict{}, err
		}
		r, err := probe(ctx, v, false)
		if err != nil {
			return verdict{}, err
		}
		if len(r) == 0 {
			return verdict{}, fmt.Errorf("optimize: no probe window measured at %s %d", mode, v)
		}
		if v == sp.best() {
			if err := saneAtBest(mode, v, r); err != nil {
				return verdict{}, err
			}
		}
		rounds++
		q, fits := f.judge(r, refs)
		est, small := size(r)
		vd := verdict{r, q, fits && small, est}
		cache[v] = vd
		qualityMet = qualityMet || q
		if trace != nil {
			trace(SearchRound{Value: v, Quality: vd.quality, Size: vd.size, Est: est, Worst: f.worst(r, refs), Probes: r})
		}
		return vd, nil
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
	// unreachable ends the search with nothing passing so far. A file is
	// remembered as a skip on it, so the measurement must be sane first: the
	// best quality end is probed when no round reached it (one round more)
	// and saneAtBest checks it; a misaligned measurement fails the search
	// there instead of becoming a remembered skip. A best end that passes on
	// both is taken: it was measured, and it is a value of the range.
	unreachable := func() (Choice, error) {
		vd, err := run(sp.best())
		if err != nil {
			return Choice{}, err
		}
		if vd.quality && vd.size {
			return done(Choice{Value: sp.best(), Probes: vd.probes, OK: true, Est: vd.est, Rounds: rounds}), nil
		}
		last.Why = WhyUnreachable
		if qualityMet {
			last.Why = reasonNotWorthProbed
		}
		last.Rounds = rounds
		return done(last), nil
	}
	// sizeNarrowed: a value failed on size alone, so the least lossy values
	// left are the ones likeliest to be too big, not the ones to bet on.
	sizeNarrowed := false
search:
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
		vd, err := run(v)
		if err != nil {
			return Choice{}, err
		}
		last = Choice{Value: v, Probes: vd.probes, Est: vd.est, Rounds: rounds}
		switch {
		case vd.quality && vd.size:
			// Every value probed from here on is lossier than v.
			best = Choice{Value: v, Probes: vd.probes, OK: true, Est: vd.est}
			lossier(v)
		case !vd.quality && !vd.size:
			// Less lossy only makes the file larger: nothing left fits.
			break search
		case !vd.quality:
			lessLossy(v)
		default:
			sizeNarrowed = true
			lossier(v)
		}
	}
	if best.OK {
		best.Rounds = rounds
		return done(best), nil
	}
	return unreachable()
}

// worst is the probe of probes that decided a round (SearchRound.Worst):
// the lowest SSIM among those failing the floors of f, else, when the mean
// SSIM is under the floor, the lowest SSIM of all, else the one grown
// the most against its source among those whose window does not fit, else
// the lowest SSIM of all. Zero with no probe.
func (f Floor) worst(probes []ProbeResult, refs LiftRefs) ProbeResult {
	var w ProbeResult
	found := false
	pick := func(keep func(ProbeResult) bool, worse func(a, b ProbeResult) bool) bool {
		for _, p := range probes {
			if keep(p) && (!found || worse(p, w)) {
				w, found = p, true
			}
		}
		return found
	}
	lowerSSIM := func(a, b ProbeResult) bool { return a.Score.SSIM < b.Score.SSIM }
	grownMore := func(a, b ProbeResult) bool {
		return float64(a.Bytes)*float64(max(b.W.Bytes, 1)) > float64(b.Bytes)*float64(max(a.W.Bytes, 1))
	}
	all := func(ProbeResult) bool { return true }
	if pick(func(p ProbeResult) bool { q, _ := f.meets(p, refs); return !q }, lowerSSIM) ||
		(!f.meanMeets(probes) && pick(all, lowerSSIM)) ||
		pick(func(p ProbeResult) bool { return !windowFits(p) }, grownMore) {
		return w
	}
	pick(all, lowerSSIM)
	return w
}

// EstimateBytes is the size the whole video would have when it is encoded as
// the probes were: the sum over all windows of what each would shrink to,
// plus restBytes for what lies outside the windows. A probe says what share
// of its window's source bytes the encode took. Shares change with how heavy
// the picture is, so the shares of the probes are fitted by least squares as
// log share = a + b*log srcBytes, b held to [-1, 0.5], and the fit gives the
// share of every window. With one distinct window size among the probes the
// share is the same everywhere.
//
// The heavy probes and the others are fitted apart: a window at least as
// heavy as the lightest heavy probe takes the heavy probes' fit, a lighter
// one the fit of the others. On the AMD box (2026-12-16) one fit over all
// the probes overshot two full anime episodes by 15 and 17 %: three of the
// five probes are the heaviest windows, whose share there was well above the
// rest (.47 against .37), and the line through them carried their share over
// the light part of the file. With no heavy probe or none other, the one fit
// over all of them serves.
//
// Among the lighter ones the dark probes are fitted apart too: a dark window
// of all (Kind dark, media.MarkDark) takes the dark probes' fit, any other
// the normal probes' fit; with no dark probe, or no normal one, the fit of
// the lighter probes together serves. The dark probes are the darkest
// windows of the film, picked for their quality, not for being typical: on
// QSV (2026-12-16) they kept 38-62 % of their bytes where the film as a
// whole kept 82 and 99 %, and fitted with the one normal probe they pulled
// the estimate of Moscow Does Not Believe in Tears to 67 and 79 %. A film
// whose windows carry no Kind has its lighter windows all taken as normal.
//
// A share is never above 1: an encode is not taken to grow a window. With no
// usable probe nothing is saved.
func EstimateBytes(all []media.QWindow, probes []ProbeResult, restBytes int64) int64 {
	type points struct{ xs, ys []float64 }
	var heavy, dark, normal, light, every points
	add := func(p *points, x, y float64) { p.xs, p.ys = append(p.xs, x), append(p.ys, y) }
	var cut int64 = -1 // the lightest heavy probe's window bytes
	for _, p := range probes {
		if p.W.Bytes <= 0 || p.Bytes <= 0 {
			continue
		}
		x, y := math.Log(float64(p.W.Bytes)), math.Log(float64(p.Bytes)/float64(p.W.Bytes))
		add(&every, x, y)
		switch p.W.Kind {
		case media.QKindHeavy:
			add(&heavy, x, y)
			if cut < 0 || p.W.Bytes < cut {
				cut = p.W.Bytes
			}
		case media.QKindDark:
			add(&dark, x, y)
			add(&light, x, y)
		default:
			add(&normal, x, y)
			add(&light, x, y)
		}
	}
	type line struct {
		a, b float64
		ok   bool
	}
	fit := func(p points) line {
		a, b, ok := fitShares(p.xs, p.ys)
		return line{a, b, ok}
	}
	all1 := fit(every)
	hl, dl, nl := all1, all1, all1
	split := len(heavy.xs) > 0 && len(light.xs) > 0
	if split {
		hl, dl, nl = fit(heavy), fit(light), fit(light)
		if len(dark.xs) > 0 && len(normal.xs) > 0 {
			dl, nl = fit(dark), fit(normal)
		}
	} else if len(dark.xs) > 0 && len(normal.xs) > 0 {
		dl, nl = fit(dark), fit(normal)
	}

	var total float64
	for _, w := range all {
		if w.Bytes <= 0 {
			continue
		}
		share := 1.0
		if all1.ok {
			l := nl
			switch {
			case split && w.Bytes >= cut:
				l = hl
			case w.Kind == media.QKindDark:
				l = dl
			}
			share = math.Min(math.Exp(l.a+l.b*math.Log(float64(w.Bytes))), 1)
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
// LiftRefs are the lift refs of the dark windows the probes measured
// (Choice.LiftRefs, by StartMs): verify holds the result's dark windows to
// them, so a choice encoded at again needs no encode at the best end.
// ProbeWindows are the windows the probes measured: verify of a choice
// encoded at again measures those, not the ones a later build or ffmpeg
// would pick, so every dark window it holds to a lift ref has one. A report
// without them is not encoded at again (reusedChoice).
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

	LiftRefs     LiftRefs        `json:"liftRefs,omitempty"`
	BestRefs     BestRefs        `json:"bestRefs,omitempty"`
	ProbeWindows []media.QWindow `json:"probeWindows,omitempty"`

	// MaxSceneOver: of the result, how much its 30 s stretch that grew the
	// most is bigger than the source's, a fraction (0.118: +11.8 %); 0 when
	// none grew or it was not looked at. Within sceneTolerancePct, or the
	// result would not be kept.
	MaxSceneOver float64 `json:"maxSceneOver,omitempty"`

	// Measured is every window as it was measured, in the order of the
	// probes: what the floors were held to, window by window (WorstSSIM and
	// the rest are only the lowest of each). Reports stored before it was
	// kept have none.
	Measured []WindowMeasure `json:"measured,omitempty"`
}

// WindowMeasure is one window of a QualityReport: where it starts and its
// kind, its mean SSIM, 5th-percentile SSIM and lift (0 on a window that is
// not dark), and its bytes in the source and in the encode.
type WindowMeasure struct {
	StartMs  int64   `json:"startMs"`
	Kind     string  `json:"kind,omitempty"`
	SSIM     float64 `json:"ssim"`
	P5       float64 `json:"p5"`
	Lift     float64 `json:"lift,omitempty"`
	SrcBytes int64   `json:"srcBytes"`
	Bytes    int64   `json:"bytes"`
}

// windowsLine is every window of probes on one line of the log: start (s),
// kind, ssim, p5, lift, source and encode bytes, "; " between windows.
func windowsLine(probes []ProbeResult) string {
	var b strings.Builder
	for i, p := range probes {
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%ds %s ssim=%s p5=%s lift=%s src=%d got=%d", p.W.StartMs/1000, cmp.Or(p.W.Kind, "-"),
			score4(p.Score.SSIM), score4(p.Score.SSIMP5), score4(p.Score.Lift), p.W.Bytes, p.Bytes)
	}
	return b.String()
}

// score4 is a score to four places without the leading zero (.9781).
func score4(v float64) string {
	return strings.Replace(fmt.Sprintf("%.4f", v), "0.", ".", 1)
}

// Report sums up the probes of the value an encode was made at.
func Report(tier, mode string, value int, probes []ProbeResult) QualityReport {
	r := QualityReport{Tier: tierName(tier), Mode: mode, Value: value, Windows: len(probes)}
	var ssimSum, plainSum, xpsnrSum, vmafSum float64
	var frames, xpsnrN, vmafN int
	worstSet, p5Set, liftSet := false, false, false
	for _, p := range probes {
		s := p.Score
		lift := 0.0
		if p.W.Kind == media.QKindDark {
			lift = s.Lift
		}
		r.Measured = append(r.Measured, WindowMeasure{StartMs: p.W.StartMs, Kind: p.W.Kind, SSIM: s.SSIM, P5: s.SSIMP5,
			Lift: lift, SrcBytes: p.W.Bytes, Bytes: p.Bytes})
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

// minSaneSSIM is the least mean SSIM a window may measure at the best
// quality end of the range (QP or CRF 14, 20 Mbit/s) for the measurement to
// be believed. The evidence (2026-12-16, Alder Lake, BBC Africa E01, an
// H.264 1080p BDRip): aligned, a window measured .981 at QP16 and .968 at
// QP22 on QSV, .989 at QP16 on VA-API, .979 at CRF 18 on libx265; the same
// windows five frames out of step (the QSV decoder after a seek) measured
// .786 on one window and .725 as the mean of job 82's six. .85 sits between
// the two with room for a grainy 4K source scaled to 1080p, whose aligned
// SSIM is lower than a same-size encode's.
const minSaneSSIM = 0.85

// saneAtBest checks the probes at value, the best quality end of mode's
// range: a window under minSaneSSIM makes the whole search a broken
// measurement (reasonMeasure), a failed job to retry once the probes are
// fixed, never a file remembered as quality_unreachable.
func saneAtBest(mode string, value int, probes []ProbeResult) error {
	for _, p := range probes {
		if p.Score.Frames > 0 && p.Score.SSIM < minSaneSSIM {
			return &jobFailure{reasonMeasure, fmt.Sprintf("broken measurement: SSIM %.4f in the window at %d s at %s %d, the best quality end (under %.2f is not an encode, it is misaligned frames)",
				p.Score.SSIM, p.W.StartMs/1000, mode, value, minSaneSSIM)}
		}
	}
	return nil
}
