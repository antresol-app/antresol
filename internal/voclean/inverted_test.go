package voclean

import (
	"math"
	"path/filepath"
	"strings"
	"testing"
)

// invertedVO is a track as a real one was found: the music and effects are
// the original's, the original's voice stays in the centre with its polarity
// inverted at gain g, and the Russian voice speaks over it.
func invertedVO(n int, seed uint64, g float64) (vo, orig [][]float32) {
	me := musicEffects(n, 6, seed)
	orig, vo = make([][]float32, 6), make([][]float32, 6)
	for c := range me {
		orig[c] = append([]float32(nil), me[c]...)
		vo[c] = append([]float32(nil), me[c]...)
	}
	for i := range n {
		// the centre's own effects are far below the voices
		orig[2][i] = 0.05*me[2][i] + float32(english(i))
		vo[2][i] = 0.05*me[2][i] - float32(g*english(i))
		if voiceOn(i) {
			vo[2][i] += float32(russian(i))
		}
	}
	return vo, orig
}

// The original's voice left in the centre upside down is found in the pauses
// of the Russian one, and cleaned: only it goes.
func TestInvertedOriginalCleaned(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	n := testSeconds * sr
	vo, orig := invertedVO(n, 41, 0.25)
	path := muxTracks(t, ff, vo, orig)
	m := eligible1(t, ff, path, pair(6, 6), testSeconds*1000)
	if !m.Eligible || !m.Inverted || math.Abs(m.PauseGain+0.25) > 0.05 {
		t.Fatalf("inverted original: %+v", m)
	}
	project := func(inverted bool) float64 {
		out := filepath.Join(t.TempDir(), "out.mka")
		cleanPCM(t, ff, Input{Path: path, DurationMs: testSeconds * 1000},
			Job{Pair: pair(6, 6), LagMs: m.LagMs, GainCap: GainCap(m.FrontGain), Inverted: inverted, Out: out})
		got := decodeAll(t, ff, out, 0, 6)
		var xy, yy float64
		for i := range min(n, len(got[2])) {
			if tm := math.Mod(float64(i)/sr, 20); tm > 8 && tm < 11 { // the Russian voice is silent
				e := english(i)
				xy += float64(got[2][i]) * e
				yy += e * e
			}
		}
		return xy / yy
	}
	if g := project(true); math.Abs(g) > 0.03 {
		t.Errorf("the original's voice left at %.3f", g)
	}
	if g := project(false); g > -0.2 { // the test shows the polarity matters
		t.Errorf("without Inverted the voice is at %.3f", g)
	}
}

// The lag comes from the fronts: centres holding other, louder voices over
// quiet fronts used to pull it away.
func TestLagIgnoresTheCentres(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	n := testSeconds * sr
	vo, orig := invertedVO(n, 42, 0.25)
	for i := range n {
		for c := range 2 {
			vo[c][i] *= 0.05
			orig[c][i] *= 0.05
		}
	}
	path := muxTracks(t, ff, vo, orig)
	m := eligible1(t, ff, path, pair(6, 6), testSeconds*1000)
	if !m.Eligible || math.Abs(m.LagMs) > 0.1 || m.FrontResidual[0] > 0.05 {
		t.Fatalf("quiet fronts: %+v", m)
	}
}

// Fronts matching a little too loosely pass only when the original is heard in
// the pauses.
func TestCombineLooseFronts(t *testing.T) {
	t.Parallel()
	w := func(xy float64) window {
		d := voDialogue(0.9)
		d.pauses, d.pauseXY, d.pauseXX, d.pauseYY = 40, xy, 0.09, 1
		return window{measured: true, residual: [3]float64{0.4, 0.4, 0.8}, dlg: d, loose: "at 15%: front residual"}
	}
	if m := combine(6, []window{w(0.25), w(0.25), w(0.25)}); !m.Eligible || m.Inverted {
		t.Errorf("heard in the pauses: %+v", m)
	}
	if m := combine(6, []window{w(-0.25), w(-0.25), w(-0.25)}); !m.Eligible || !m.Inverted {
		t.Errorf("heard inverted: %+v", m)
	}
	for name, ws := range map[string][]window{
		"not heard":       {w(0.02), w(0.02), w(0.02)},
		"ways up differ":  {w(-0.25), w(0.25), w(0.02)},
		"a stereo layout": nil,
	} {
		ch := 6
		if ws == nil {
			ws, ch = []window{w(0.25), w(0.25), w(0.25)}, 2
		}
		if m := combine(ch, ws); m.Eligible || !strings.Contains(m.Why, "front residual") {
			t.Errorf("%s: %+v", name, m)
		}
	}
}
