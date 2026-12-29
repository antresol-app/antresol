package voclean

// Whether a stereo voice-over over a stereo original can be cleaned with the
// speech model (ml.go), decided on the usual three windows before the model
// runs. Stereo has no centre of its own for the dialogue, so the test is made
// on the mid (L+R)/2 and the side (L−R)/2:
//
//   - same master: the side holds no voice (a voice-over sits in the middle),
//     so the voice-over's side is the original's, scaled. Where either side is
//     too weak (mono in two channels) the mid decides, on the blocks between
//     the voice-over's lines. A faint side that does match is taken too: it
//     has no voice in it;
//   - one constant lag, within ±50 ms, or ±150 ms when the match is strong;
//   - voices laid over it: the mid is not the original's scaled;
//   - a voice-over, not a dub: where the original talks, the voice-over's mid
//     still holds that talk at the level of the rest of the soundtrack (the
//     least-squares gain of the original's mid in the voice-over's, over the
//     gain the side says). A dub has only the music and effects there, so the
//     ratio falls towards zero.

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/antresol-app/antresol/internal/dsp"
)

const (
	// maxLagStrongMs: the lag allowed to a voice-over whose match is strong
	// (strongMatch) and constant.
	maxLagStrongMs = 150
	// sameMatch: the normalised correlation that says the same master;
	// strongMatch: the one that allows the wider lag.
	sameMatch   = 0.9
	strongMatch = 0.95
	// gapQuantile: judged on the mid, the blocks that correlate best are the
	// ones between the voice-over's lines.
	gapQuantile = 0.85
	// sideBlock, midBlock: samples per correlation block of the side (1 s)
	// and of the mid (0.25 s: short enough to fit between lines).
	sideBlock, midBlock = rate, rate / 4
	// quiet: an RMS below this is silence (−60 dBFS); faint: a side below
	// this is not even tried (−75 dBFS).
	quiet, faint = 1e-3, 1.8e-4
	// dialogueDominance: a block is dialogue when the original's mid has this
	// many times the energy of its side in the speech band (a wide
	// soundtrack alone has as much in each, so then the dialogue is at least
	// as loud as the rest, and a dub's ratio at most a half).
	dialogueDominance = 2
	// minDialogueRatio: the median, over the dialogue blocks, of the gain of
	// the original's mid in the voice-over's over the gain of the soundtrack.
	minDialogueRatio = 0.6
)

// stereoPair: a stereo voice-over over a stereo original — cleaned only with
// the speech model (ml.go).
func stereoPair(p Pair) bool { return p.Vo.Channels == 2 && p.Orig.Channels == 2 }

// msWindow is one window of a stereo stream: mid and side.
type msWindow struct{ mid, side []float32 }

// midSides decodes the window of the stereo sources (one read).
func midSides(ctx context.Context, ffmpeg string, in Input, srcs []source, startMs, durMs int64) ([]msWindow, error) {
	d, err := startDecoder(ctx, ffmpeg, in, srcs, startMs, durMs)
	if err != nil {
		return nil, err
	}
	out := make([]msWindow, len(srcs))
	bufs := make([][]float32, len(srcs))
	for k, s := range srcs {
		n := int(durMs)*rate/1000 + rate
		out[k] = msWindow{make([]float32, 0, n), make([]float32, 0, n)}
		bufs[k] = make([]float32, readFrames*s.ch)
	}
	for {
		any := false
		for k := range srcs {
			n, err := d.read(k, bufs[k])
			if err != nil {
				d.abort()
				return nil, err
			}
			any = any || n > 0
			for i := range n {
				l, r := bufs[k][2*i], bufs[k][2*i+1]
				out[k].mid = append(out[k].mid, (l+r)/2)
				out[k].side = append(out[k].side, (l-r)/2)
			}
		}
		if !any {
			break
		}
	}
	return out, d.wait()
}

// hasSide: the side carries enough of the signal to be judged by.
func hasSide(w msWindow) bool {
	s, m := energy(w.side), energy(w.mid)
	return s > monoSide*m && s > quiet*quiet*float64(len(w.side))/4
}

// mlWindow is one measured window of a stereo pair.
type mlWindow struct {
	lag       int // samples
	side      bool
	match     float64 // normalised correlation of the matching blocks
	gain      float64 // the original's level in the voice-over
	residual  float64 // of the mid after gain × the original's mid
	ratios    []float64
	why       string
	dlgFrames int
}

// blockFit correlates x with y shifted by lag, block by block, over the
// blocks where y's RMS is above floor: the correlations and the gains.
func blockFit(x, y []float32, lag, block int, floor float64) (corrs, gains []float64) {
	for a := max(lag, 0); a+block <= len(x) && a-lag+block <= len(y); a += block {
		var xy, xx, yy float64
		for t := a; t < a+block; t++ {
			u, v := float64(x[t]), float64(y[t-lag])
			xy += u * v
			xx += u * u
			yy += v * v
		}
		if yy <= floor*floor*float64(block) || xx == 0 {
			continue
		}
		corrs = append(corrs, xy/math.Sqrt(xx*yy))
		gains = append(gains, xy/yy)
	}
	return corrs, gains
}

func quantileOf(v []float64, q float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	return s[min(int(q*float64(len(s))), len(s)-1)]
}

// measureStereo judges one window of a pair: vo and orig on the same
// timeline.
func measureStereo(vo, orig msWindow) mlWindow {
	var w mlWindow
	if energy(vo.mid) == 0 || energy(orig.mid) == 0 {
		w.why = "silent"
		return w
	}
	var corrs, gains []float64
	bySide := func(floor float64) {
		w.side = true
		w.lag = findLag(vo.side, orig.side, lagSearchMs*rate/1000)
		corrs, gains = blockFit(vo.side, orig.side, w.lag, sideBlock, floor)
		w.match = quantileOf(corrs, 0.5)
	}
	byMid := func() {
		w.side = false
		w.lag = findLag(vo.mid, orig.mid, lagSearchMs*rate/1000)
		corrs, gains = blockFit(vo.mid, orig.mid, w.lag, midBlock, quiet)
		w.match = quantileOf(corrs, gapQuantile)
	}
	audible := func(x []float32) bool { return energy(x) > faint*faint*float64(len(x)) }
	switch {
	case hasSide(vo) && hasSide(orig):
		bySide(quiet)
	case audible(vo.side) && audible(orig.side):
		if bySide(faint); len(corrs) < 3 || w.match < sameMatch {
			byMid()
		}
	default:
		byMid()
	}
	lagMs := float64(w.lag) * 1000 / rate
	switch {
	case len(corrs) < 3:
		w.why = "silent"
		return w
	case w.match < sameMatch:
		// whatever lag was found is noise then
		w.why = fmt.Sprintf("another master: the soundtracks match only %.2f", w.match)
		return w
	case math.Abs(lagMs) > maxLagStrongMs:
		w.why = fmt.Sprintf("lag %.0f ms beyond ±%d ms (another cut)", lagMs, maxLagStrongMs)
		return w
	case math.Abs(lagMs) > maxLagMs && w.match < strongMatch:
		w.why = fmt.Sprintf("lag %.0f ms beyond ±%d ms (another cut)", lagMs, maxLagMs)
		return w
	}
	var good []float64
	for i, c := range corrs {
		if c >= sameMatch {
			good = append(good, gains[i])
		}
	}
	w.gain = quantileOf(good, 0.5)
	if w.gain <= 0 {
		w.why = "another master: the original is not in the voice-over"
		return w
	}
	var rr, xx float64
	for t := max(w.lag, 0); t < len(vo.mid) && t-w.lag < len(orig.mid); t++ {
		r := float64(vo.mid[t]) - w.gain*float64(orig.mid[t-w.lag])
		rr += r * r
		xx += float64(vo.mid[t]) * float64(vo.mid[t])
	}
	if xx > 0 {
		w.residual = math.Sqrt(rr / xx)
	}
	w.ratios, w.dlgFrames = dialogueRatios(vo.mid, orig, w.lag, w.gain)
	return w
}

// dialogueRatios: per dialogue block of the original (its mid well above its
// side in the speech band), the least-squares gain of the original's mid in
// the voice-over's there, over the soundtrack's gain.
func dialogueRatios(vo []float32, orig msWindow, lag int, gain float64) (ratios []float64, frames int) {
	f := dsp.NewFFT(dlgN)
	win := make([]float64, dlgN)
	for i := range win {
		win[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/dlgN)
	}
	lo, hi := int(math.Ceil(dlgLo*dlgN/rate)), int(dlgHi*dlgN/rate)
	z1, z2 := make([]complex128, dlgN), make([]complex128, dlgN)
	floor := math.Pow(dlgFloorShare*dlgN/4, 2)
	var xy, ym, ys float64
	n := 0
	for a := max(lag, 0); a+dlgN <= len(vo) && a-lag+dlgN <= len(orig.mid); a += dlgHop {
		for i := range dlgN {
			z1[i] = complex(win[i]*float64(vo[a+i]), win[i]*float64(orig.mid[a-lag+i]))
			z2[i] = complex(win[i]*float64(orig.side[a-lag+i]), 0)
		}
		f.Transform(z1, false)
		f.Transform(z2, false)
		for k := lo; k <= hi; k++ {
			x, y := unpack(z1, k)
			xy += real(x)*real(y) + imag(x)*imag(y)
			ym += abs2(y)
			ys += abs2(z2[k])
		}
		if n++; n < dlgBlock {
			continue
		}
		if ym > dialogueDominance*ys && ym/float64(n*(hi-lo+1)) > floor {
			ratios = append(ratios, xy/ym/gain)
			frames += n
		}
		xy, ym, ys, n = 0, 0, 0, 0
	}
	return ratios, frames
}

// combineStereo makes the Measure of a stereo pair from its windows.
func combineStereo(ws []mlWindow) Measure {
	var m Measure
	lo, hi := math.Inf(1), math.Inf(-1)
	m.Match, m.CentreResidual = math.Inf(1), math.Inf(1)
	var all []float64
	var gain float64
	var gn int
	for _, w := range ws {
		lagMs := float64(w.lag) * 1000 / rate
		lo, hi = min(lo, lagMs), max(hi, lagMs)
		if w.why != "" {
			if m.Why == "" {
				m.Why, m.LagMs = w.why, lagMs
			}
			continue
		}
		m.Side = m.Side || w.side
		m.Match = min(m.Match, w.match)
		m.CentreResidual = min(m.CentreResidual, w.residual)
		gain += w.gain
		gn++
		all = append(all, w.ratios...)
		m.DialogueFrames += w.dlgFrames
		if len(w.ratios) > 0 && quantileOf(w.ratios, 0.5) >= minDialogueRatio {
			m.DialogueWindows++
		}
	}
	if gn == 0 {
		m.Match, m.CentreResidual = 0, 0
		return m
	}
	m.FrontGain = gain / float64(gn)
	m.DialogueGain = quantileOf(all, 0.5)
	if m.Why != "" {
		return m
	}
	m.LagMs = (lo + hi) / 2
	switch {
	case hi-lo > lagSpreadMs:
		m.Why = fmt.Sprintf("lag varies %.1f…%.1f ms: drifts (another cut or frame rate)", lo, hi)
	case math.Abs(m.LagMs) > maxLagMs && m.Match < strongMatch:
		m.Why = fmt.Sprintf("lag %.0f ms beyond ±%d ms (another cut)", m.LagMs, maxLagMs)
	case m.CentreResidual <= centreMin:
		m.Why = fmt.Sprintf("centre residual %.2f ≤ %.2f: no voices over the original", m.CentreResidual, centreMin)
	case m.DialogueFrames < minDialogueFrames:
		m.Why = "no dialogue of the original found to check the centre against"
	case m.DialogueGain < minDialogueRatio || m.DialogueWindows < min(minDialogueWindows, gn):
		m.Why = fmt.Sprintf("the original's dialogue is at %.2f of the soundtrack's level (%d of %d windows): a dub, not a voice-over",
			m.DialogueGain, m.DialogueWindows, len(ws))
	default:
		m.Eligible = true
	}
	return m
}

// eligibleStereo measures the stereo pairs idx into ms.
func eligibleStereo(ctx context.Context, ffmpeg string, in Input, pairs []Pair, idx []int, ms []Measure) error {
	windows := make([][]mlWindow, len(pairs))
	active := slices.Clone(idx)
	winMs := min(int64(measureWindowMs), in.DurationMs)
	for _, at := range measureAt {
		if len(active) == 0 {
			break
		}
		start := max(min(int64(at*float64(in.DurationMs)), in.DurationMs-winMs), 0)
		srcs, pos := streamsOf(pairs, active)
		data, err := midSides(ctx, ffmpeg, in, srcs, start, winMs)
		if err != nil {
			return err
		}
		var next []int
		for k, i := range active {
			w := measureStereo(data[pos[k][0]], data[pos[k][1]])
			if w.why != "" {
				w.why = fmt.Sprintf("at %d%%: %s", int(at*100), w.why)
			} else {
				next = append(next, i)
			}
			windows[i] = append(windows[i], w)
		}
		active = next
	}
	var ok []int
	for _, i := range idx {
		ms[i] = combineStereo(windows[i])
		if ms[i].Eligible {
			ok = append(ok, i)
		}
	}
	if len(ok) == 0 {
		return nil
	}
	// the lag to the sample on the timeline Clean reads (see refineLags)
	srcs, pos := streamsOf(pairs, ok)
	data, err := midSides(ctx, ffmpeg, in, srcs, 0, min(int64(refineMs), in.DurationMs))
	if err != nil {
		return err
	}
	for k, i := range ok {
		a, b := data[pos[k][0]], data[pos[k][1]]
		x, y := a.mid, b.mid
		if ms[i].Side {
			x, y = a.side, b.side
		}
		if energy(x) == 0 || energy(y) == 0 {
			continue
		}
		lag, corr := refineLag(x, y, int(math.Round(ms[i].LagMs*rate/1000)))
		ms[i].LagMs, ms[i].RefineCorr = float64(lag)*1000/rate, corr
	}
	return nil
}
