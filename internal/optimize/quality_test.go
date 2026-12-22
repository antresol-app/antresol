package optimize

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/media"
)

// qwin builds a probe window of the given kind and source size.
func qwin(start, bytes int64, kind string) media.QWindow {
	return media.QWindow{StartMs: start, DurMs: 10_000, Bytes: bytes, Kind: kind}
}

// qwindows is a typical probe set: two heavy windows, a dark one and a
// normal one.
func qwindows() []media.QWindow {
	return []media.QWindow{
		qwin(100_000, 9_000_000, media.QKindHeavy),
		qwin(300_000, 8_000_000, media.QKindHeavy),
		qwin(500_000, 2_000_000, media.QKindDark),
		qwin(700_000, 4_000_000, media.QKindNormal),
	}
}

// goodProbes is every window of ws passing tier's floors with a little room,
// at half its source size.
func goodProbes(ws []media.QWindow, f Floor) []ProbeResult {
	out := make([]ProbeResult, len(ws))
	for i, w := range ws {
		out[i] = ProbeResult{W: w, Bytes: w.Bytes / 2, Score: media.QScore{
			SSIM: f.SSIM + 0.004, SSIMP5: f.SSIMP5 + 0.004, Lift: f.Lift + 0.004, Frames: 240,
		}}
	}
	return out
}

// fakeProber is a prober for a source whose results meet the floors or not
// as passes says of each value (quality, size). It records the values it was
// asked for and fails the test on a repeat. Its dark windows reach a lift of
// 1 at the best end (refCalls records that round), so the tier's own Lift is
// their floor.
type fakeProber struct {
	t        *testing.T
	ws       []media.QWindow
	floor    Floor
	passes   func(v int) (quality, size bool)
	calls    []int
	refCalls []int
}

func (p *fakeProber) probe(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
	if dark {
		p.refCalls = append(p.refCalls, v)
		// the ref round: every window at its best (refs that leave the
		// tier's floors as they are)
		out := goodProbes(p.ws, p.floor)
		for i := range out {
			out[i].Score.SSIM, out[i].Score.SSIMP5, out[i].Score.Lift = 1, 1, 1
		}
		return out, nil
	}
	if slices.Contains(p.calls, v) {
		p.t.Errorf("value %d probed twice (calls %v)", v, p.calls)
	}
	p.calls = append(p.calls, v)
	quality, size := p.passes(v)
	out := goodProbes(p.ws, p.floor)
	for i := range out {
		if !quality {
			// A different metric fails on each window, so each one is
			// reached by the search.
			switch i % 3 {
			case 0:
				out[i].Score.SSIM = p.floor.SSIM - p.floor.Slack - 0.003
			case 1:
				out[i].Score.SSIMP5 = p.floor.SSIMP5 - p.floor.Slack - 0.003
			case 2:
				out[i].Score.Lift = p.floor.Lift - p.floor.Slack - 0.003
			}
		}
		if !size {
			out[i].Bytes = out[i].W.Bytes + sizeSlack + 1
		}
	}
	return out, nil
}

// qpPasses is a monotone source for the quality parameters: quality holds up
// to qMax, the size cap from sMin.
func qpPasses(qMax, sMin int) func(int) (bool, bool) {
	return func(v int) (bool, bool) { return v <= qMax, v >= sMin }
}

func TestFloorTable(t *testing.T) {
	t.Parallel()
	want := map[string]Floor{
		"high":     {SSIM: .985, SSIMP5: .975, Lift: .975, LiftDelta: .010, Slack: .005, SSIMDelta: .005},
		"balanced": {SSIM: .980, SSIMP5: .968, Lift: .965, LiftDelta: .020, Slack: .005, SSIMDelta: .010},
		"compact":  {SSIM: .970, SSIMP5: .955, Lift: .950, LiftDelta: .035, Slack: .005, SSIMDelta: .020},
	}
	for tier, f := range want {
		if !reflect.DeepEqual(floors[tier], f) {
			t.Errorf("floors[%q] = %+v, want %+v", tier, floors[tier], f)
		}
		if !reflect.DeepEqual(floorFor(tier), f) {
			t.Errorf("floorFor(%q) = %+v", tier, floorFor(tier))
		}
	}
	if !reflect.DeepEqual(floorFor(""), want["balanced"]) || !reflect.DeepEqual(floorFor("lossless"), want["balanced"]) {
		t.Errorf("an unknown tier is not balanced: %+v %+v", floorFor(""), floorFor("lossless"))
	}
}

func TestFloorMeets(t *testing.T) {
	t.Parallel()
	// the floors as they stand: the slack is TestFloorSlack's
	f := floors["balanced"]
	f.Slack = 0
	src := int64(1_000_000)
	at := func(kind string, mut func(*ProbeResult)) ProbeResult {
		p := ProbeResult{W: qwin(0, src, kind), Bytes: src / 2, Score: media.QScore{
			SSIM: f.SSIM, SSIMP5: f.SSIMP5, Lift: f.Lift, Frames: 10}}
		if mut != nil {
			mut(&p)
		}
		return p
	}
	cases := []struct {
		name         string
		p            ProbeResult
		wantQ, wantS bool
	}{
		{"exactly the floors, dark", at("dark", nil), true, true},
		{"exactly the floors, normal", at("normal", nil), true, true},
		{"ssim below", at("heavy", func(p *ProbeResult) { p.Score.SSIM = f.SSIM - 1e-6 }), false, true},
		{"p5 below", at("heavy", func(p *ProbeResult) { p.Score.SSIMP5 = f.SSIMP5 - 1e-6 }), false, true},
		{"lift below on a dark window", at("dark", func(p *ProbeResult) { p.Score.Lift = f.Lift - 1e-6 }), false, true},
		{"lift below on a heavy window is no matter", at("heavy", func(p *ProbeResult) { p.Score.Lift = 0 }), true, true},
		{"lift below on a normal window is no matter", at("normal", func(p *ProbeResult) { p.Score.Lift = 0 }), true, true},
		{"nan ssim fails", at("normal", func(p *ProbeResult) { p.Score.SSIM = math.NaN() }), false, true},
		{"source plus the slack", at("normal", func(p *ProbeResult) { p.Bytes = src + 4096 }), true, true},
		{"grown within the room", at("normal", func(p *ProbeResult) { p.Bytes = src + 4096 + src*15/100 }), true, true},
		{"one byte over the room", at("normal", func(p *ProbeResult) { p.Bytes = src + 4097 + src*15/100 }), true, false},
		{"both", at("dark", func(p *ProbeResult) { p.Score.SSIM = 0.5; p.Bytes = 2 * src }), false, false},
	}
	// a lift ref of 1: the tier's own Lift is the floor
	refs := LiftRefs{0: 1}
	for _, c := range cases {
		q, s := f.meets(c.p, refs)
		if q != c.wantQ || s != c.wantS {
			t.Errorf("%s: meets = %v, %v; want %v, %v", c.name, q, s, c.wantQ, c.wantS)
		}
	}
	// One window failing fails the value.
	ws := qwindows()
	wsRefs := LiftRefs{ws[2].StartMs: 1}
	ok := goodProbes(ws, f)
	bad := slices.Clone(ok)
	bad[3].Score.SSIMP5 = 0.5
	if q, s := f.judge(ok, wsRefs); !q || !s {
		t.Errorf("judge(good) = %v, %v", q, s)
	}
	if q, s := f.judge(bad, wsRefs); q || !s {
		t.Errorf("judge(one window bad) = %v, %v", q, s)
	}
	// A dark window without a lift ref (its lift run failed) fails.
	if q, _ := f.judge(ok, nil); q {
		t.Error("a dark window without a lift ref passed")
	}
	if q, _ := f.judge(ok, LiftRefs{ws[2].StartMs: 0}); q {
		t.Error("a dark window with an unmeasured lift ref passed")
	}
}

// A dark window's lift passes at the tier's Lift or at its lift ref less
// the tier's LiftDelta, whichever is lower.
func TestFloorRelativeLift(t *testing.T) {
	t.Parallel()
	dark := func(lift float64) ProbeResult {
		return ProbeResult{W: qwin(980_000, 1_000_000, media.QKindDark), Bytes: 400_000,
			Score: media.QScore{SSIM: .99, SSIMP5: .985, Lift: lift, Frames: 240}}
	}
	// Boba 980 s on the AMD box: .949 at QP 14; .937 at QP 16, .933 at 19,
	// .926 at 22, .918 at 25.
	refs := LiftRefs{980_000: .949}
	noSlack := func(tier string) Floor { f := floors[tier]; f.Slack = 0; return f }
	for _, c := range []struct {
		tier string
		lift float64
		want bool
	}{
		// high: .949 - .010 = .939; balanced .929; compact .914
		{"high", .937, false},
		{"high", .939, true},
		{"balanced", .933, true}, // passes relative, fails the absolute .965
		{"balanced", .926, false},
		{"compact", .918, true},
		{"compact", .913, false},
	} {
		f := noSlack(c.tier)
		if c.want && dark(c.lift).Score.Lift >= f.Lift {
			t.Fatalf("test data: %v passes the absolute %v", c.lift, f.Lift)
		}
		if q, _ := f.meets(dark(c.lift), refs); q != c.want {
			lf, _ := f.liftFloor(refs[980_000])
			t.Errorf("%s lift %.3f (floor %.4f): %v, want %v", c.tier, c.lift, lf, q, c.want)
		}
	}
	// Failing both: under the absolute floor and under the ref less delta.
	f := noSlack("balanced")
	if q, _ := f.meets(dark(.90), refs); q {
		t.Error("a lift under both floors passed")
	}
	// A ref above the floor plus delta: the absolute floor is the lower
	// one and holds (anime with flat shadows, ref .985).
	anime := LiftRefs{980_000: .995}
	if lf, ok := f.liftFloor(.995); !ok || lf != f.Lift {
		t.Errorf("liftFloor(.995) = %v, %v; want the absolute %v", lf, ok, f.Lift)
	}
	if q, _ := f.meets(dark(f.Lift), anime); !q {
		t.Error("the absolute floor failed with a high ref")
	}
	if q, _ := f.meets(dark(f.Lift-1e-6), anime); q {
		t.Error("under the absolute floor passed with a high ref")
	}
	// An unmeasured lift fails whatever the ref.
	if q, _ := f.meets(dark(0), LiftRefs{980_000: .02}); q {
		t.Error("an unmeasured lift passed")
	}
}

// bruteLargest is the largest value of lo..hi that passes on both, -1 if none.
func bruteLargest(lo, hi int, passes func(int) (bool, bool)) int {
	for v := hi; v >= lo; v-- {
		if q, s := passes(v); q && s {
			return v
		}
	}
	return -1
}

func TestSearchFindsLargestPassing(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	for _, tc := range []struct {
		mode   string
		lo, hi int
	}{
		{media.RateCQP, 14, 36},
		{media.RateICQ, 14, 36},
		{media.RateCRF, 14, 34},
	} {
		for _, tier := range []string{"high", "balanced", "compact"} {
			passes := qpPasses(27, 16)
			p := &fakeProber{t: t, ws: ws, floor: floors[tier], passes: passes}
			got, err := Search(context.Background(), tc.mode, tier, p.probe, nil, nil)
			if err != nil {
				t.Fatalf("%s/%s: %v", tc.mode, tier, err)
			}
			want := min(27, tc.hi)
			if !got.OK || got.Why != "" || got.Value != want {
				t.Errorf("%s/%s: got %+v, want value %d", tc.mode, tier, got, want)
			}
			if len(p.calls) > 5 {
				t.Errorf("%s/%s: %d probe rounds %v, want at most 5", tc.mode, tier, len(p.calls), p.calls)
			}
			if p.calls[0] != (tc.lo+tc.hi)/2 {
				t.Errorf("%s/%s: first probe %d, want the middle %d", tc.mode, tier, p.calls[0], (tc.lo+tc.hi)/2)
			}
			// The Choice carries the probes of the chosen value: the
			// fake gives every probe of a value the same Bytes mark.
			if len(got.Probes) != len(ws) {
				t.Errorf("%s/%s: %d probes in the choice", tc.mode, tier, len(got.Probes))
			}
		}
	}
}

// The probes of the choice are those of its value, not of the last value
// probed.
func TestSearchChoiceCarriesItsOwnProbes(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	f := floors["balanced"]
	passes := qpPasses(20, 14)
	prober := func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
		out := goodProbes(ws, f)
		q, _ := passes(v)
		for i := range out {
			out[i].Score.Frames = 1000 + v // tag the value into the probes
			if !q {
				out[i].Score.SSIM = 0.5
			}
		}
		return out, nil
	}
	got, err := Search(context.Background(), media.RateCQP, "balanced", prober, nil, nil)
	if err != nil || !got.OK || got.Value != 20 {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, p := range got.Probes {
		if p.Score.Frames != 1020 {
			t.Fatalf("probes of the choice are those of value %d, want 20", p.Score.Frames-1000)
		}
	}
}

// Every pair of thresholds: the search finds the largest value that passes
// on both, or says unreachable when none does, in at most 5 rounds, and
// never asks for a value twice.
func TestSearchEveryThreshold(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	for _, tc := range []struct {
		mode   string
		lo, hi int
	}{
		{media.RateCQP, 14, 36},
		{media.RateCRF, 14, 34},
	} {
		// qMax below lo: nothing passes on quality; sMin above hi: nothing
		// on size.
		for qMax := tc.lo - 2; qMax <= tc.hi+1; qMax++ {
			for sMin := tc.lo - 1; sMin <= tc.hi+2; sMin++ {
				passes := qpPasses(qMax, sMin)
				p := &fakeProber{t: t, ws: ws, floor: floors["balanced"], passes: passes}
				got, err := Search(context.Background(), tc.mode, "balanced", p.probe, nil, nil)
				if err != nil {
					t.Fatalf("%s q<=%d s>=%d: %v", tc.mode, qMax, sMin, err)
				}
				// an unreachable verdict may take one round more, at the
				// best end, if no round reached it
				if rounds := len(p.calls); rounds > 5 && (got.OK || rounds > 6 || p.calls[5] != tc.lo) {
					t.Errorf("%s q<=%d s>=%d: %d rounds %v", tc.mode, qMax, sMin, len(p.calls), p.calls)
				}
				if !got.OK && !slices.Contains(p.calls, tc.lo) {
					t.Errorf("%s q<=%d s>=%d: unreachable without the best end %v", tc.mode, qMax, sMin, p.calls)
				}
				want := bruteLargest(tc.lo, tc.hi, passes)
				// not worth it when a value probed reached the floors
				why := WhyUnreachable
				if slices.ContainsFunc(p.calls, func(v int) bool { return v <= qMax }) {
					why = reasonNotWorthProbed
				}
				if want < 0 {
					if got.OK || got.Why != why {
						t.Errorf("%s q<=%d s>=%d: got %+v, want unreachable (calls %v)", tc.mode, qMax, sMin, got, p.calls)
					}
				} else if !got.OK || got.Value != want || got.Why != "" {
					t.Errorf("%s q<=%d s>=%d: got %+v, want %d (calls %v)", tc.mode, qMax, sMin, got, want, p.calls)
				}
			}
		}
	}
}

func TestSearchUnreachable(t *testing.T) {
	t.Parallel()
	// Even the best quality of the range does not reach the floors.
	for _, mode := range []string{media.RateCQP, media.RateICQ, media.RateCRF} {
		p := &fakeProber{t: t, ws: qwindows(), floor: floors["high"], passes: qpPasses(5, 0)}
		got, err := Search(context.Background(), mode, "high", p.probe, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if got.OK || got.Why != "quality_unreachable" {
			t.Errorf("%s: got %+v, want not OK, quality_unreachable", mode, got)
		}
		if len(p.calls) > 5 {
			t.Errorf("%s: %d rounds", mode, len(p.calls))
		}
		// It was the best quality that ended the search.
		if !slices.Contains(p.calls, 14) || got.Value != 14 {
			t.Errorf("%s: calls %v, ended at %d, want the low end 14", mode, p.calls, got.Value)
		}
		if len(got.Probes) != 4 {
			t.Errorf("%s: unreachable carries %d probes, want those of the last value", mode, len(got.Probes))
		}
	}
}

func TestSearchSizeCap(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	f := floors["balanced"]

	// Quality passes everywhere and one window is always bigger than its
	// source, within the room verify leaves it, while the file shrinks:
	// the lossiest value is the one.
	grown := func(over int64) Prober {
		return func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
			out := goodProbes(ws, f)
			out[1].Bytes = out[1].W.Bytes + sizeSlack + out[1].W.Bytes*sceneTolerancePct/100 + over
			return out, nil
		}
	}
	got, err := Search(context.Background(), media.RateCQP, "balanced", grown(0), nil, nil)
	if err != nil || !got.OK || got.Value != 36 {
		t.Errorf("a window grown within the room: got %+v, %v, want 36", got, err)
	}
	// One byte past the room: no value fits, and the floors were met.
	got, err = Search(context.Background(), media.RateCQP, "balanced", grown(1), nil, nil)
	if err != nil || got.OK || got.Why != reasonNotWorthProbed {
		t.Errorf("a window past the room: got %+v, %v, want not_worth_probed", got, err)
	}

	// The cap holds from 30 on, the quality all the way: the largest value
	// of the range is the one.
	p := &fakeProber{t: t, ws: ws, floor: f, passes: qpPasses(99, 30)}
	got, err = Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil || !got.OK || got.Value != 36 {
		t.Errorf("size cap from 30: got %+v, %v, want 36", got, err)
	}

	// The cap holds from 30 on and the quality up to 33: 33.
	p = &fakeProber{t: t, ws: ws, floor: f, passes: qpPasses(33, 30)}
	got, err = Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil || !got.OK || got.Value != 33 {
		t.Errorf("size cap from 30, quality to 33: got %+v, %v, want 33", got, err)
	}
}

// The quality wants a value up to 20, the size one from 28: no value
// fits. The search gets there from a value that fails both ways, and
// does not go on probing.
func TestSearchQualityAndSizeDisagree(t *testing.T) {
	t.Parallel()
	p := &fakeProber{t: t, ws: qwindows(), floor: floors["balanced"], passes: qpPasses(20, 28)}
	got, err := Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// the best end reached the floors: not worth it, rather than unreachable
	if got.OK || got.Why != reasonNotWorthProbed {
		t.Fatalf("got %+v, want not_worth_probed", got)
	}
	// 25 fails the quality (> 20) and the size (< 28): that is all it
	// takes, but for the best end probed for a sane measurement.
	if !slices.Equal(p.calls, []int{25, qpLow}) {
		t.Errorf("calls %v, want [25 %d]", p.calls, qpLow)
	}
	if got.Value != 25 {
		t.Errorf("ended at %d, want 25", got.Value)
	}

	// The same, met from the other side: the size is the first to speak.
	p = &fakeProber{t: t, ws: qwindows(), floor: floors["balanced"], passes: qpPasses(30, 32)}
	got, err = Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil || got.OK {
		t.Fatalf("got %+v, %v, want unreachable", got, err)
	}
	if len(p.calls) > 6 || !slices.Contains(p.calls, qpLow) {
		t.Errorf("calls %v", p.calls)
	}
}

func TestSearchVBR(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	f := floors["balanced"]
	// vbr: quality holds from qMin kbit/s up, the size cap up to sMax.
	vbr := func(qMin, sMax int) func(int) (bool, bool) {
		return func(v int) (bool, bool) { return v >= qMin, v <= sMax }
	}
	for _, qMin := range []int{300, 450, 1500, 2449, 2450, 4000, 9000, 15000, 17000} {
		p := &fakeProber{t: t, ws: ws, floor: f, passes: vbr(qMin, 20000)}
		got, err := Search(context.Background(), media.RateVBR, "balanced", p.probe, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.calls) > 6 {
			t.Errorf("qMin %d: %d rounds %v, want at most 6", qMin, len(p.calls), p.calls)
		}
		// 2449 is the geometric middle of 300 and 20000 (the arithmetic
		// one is 10150).
		if p.calls[0] != 2449 {
			t.Errorf("qMin %d: first probe %d, want 2449", qMin, p.calls[0])
		}
		if !got.OK || got.Value < qMin {
			t.Errorf("qMin %d: got %+v, want a passing value", qMin, got)
			continue
		}
		// It is the smallest passing value probed and within a step of the
		// smallest one there is.
		if float64(got.Value) > 1.08*float64(qMin) {
			t.Errorf("qMin %d: chose %d, more than 8%% over (calls %v)", qMin, got.Value, p.calls)
		}
	}

	// The quality needs 19500, only the end of the range gets there: the
	// last round tries it.
	p := &fakeProber{t: t, ws: ws, floor: f, passes: vbr(19500, 20000)}
	got, err := Search(context.Background(), media.RateVBR, "balanced", p.probe, nil, nil)
	if err != nil || !got.OK || got.Value != 20000 || len(p.calls) != 6 {
		t.Errorf("19500 needed: got %+v, %v, calls %v, want 20000 in 6", got, err, p.calls)
	}

	// Not even 20000 does.
	p = &fakeProber{t: t, ws: ws, floor: f, passes: vbr(30000, 40000)}
	got, err = Search(context.Background(), media.RateVBR, "balanced", p.probe, nil, nil)
	if err != nil || got.OK || got.Why != "quality_unreachable" || len(p.calls) > 6 {
		t.Errorf("30000 needed: got %+v, %v, calls %v, want unreachable", got, err, p.calls)
	}
	if !slices.Contains(p.calls, 20000) {
		t.Errorf("calls %v: the best end of the range was not tried", p.calls)
	}

	// The quality needs 5000 and the size allows up to 3000: none fits, and
	// the first probe (2449 is too small for the quality and fine for the
	// size, then 7000 is too big) says so in two.
	p = &fakeProber{t: t, ws: ws, floor: f, passes: vbr(5000, 3000)}
	got, err = Search(context.Background(), media.RateVBR, "balanced", p.probe, nil, nil)
	if err != nil || got.OK || got.Why != reasonNotWorthProbed {
		t.Errorf("disagreeing: got %+v, %v", got, err)
	}
	if len(p.calls) > 6 {
		t.Errorf("calls %v", p.calls)
	}

	// The size cap alone: quality everywhere, the size only up to 1000: the
	// smallest value that passes is the low end.
	p = &fakeProber{t: t, ws: ws, floor: f, passes: vbr(0, 1000)}
	got, err = Search(context.Background(), media.RateVBR, "balanced", p.probe, nil, nil)
	if err != nil || !got.OK || got.Value > 330 {
		t.Errorf("size cap to 1000: got %+v, %v (calls %v), want a value near 300", got, err, p.calls)
	}
}

// A size failure narrows the range from its good-quality end, so the last
// round must not bet on that end: with a narrow window of passing bit rates
// the middle is the better try. The window 309..324 kbit/s is found; a last
// round that probed the top of the range left would have missed it.
func TestSearchVBRNarrowWindow(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	f := floors["balanced"]
	vbr := func(qMin, sMax int) func(int) (bool, bool) {
		return func(v int) (bool, bool) { return v >= qMin, v <= sMax }
	}
	p := &fakeProber{t: t, ws: ws, floor: f, passes: vbr(309, 324)}
	got, err := Search(context.Background(), media.RateVBR, "balanced", p.probe, nil, nil)
	if err != nil || !got.OK || got.Value < 309 || got.Value > 324 || len(p.calls) != 6 {
		t.Errorf("window 309..324: got %+v, %v, calls %v", got, err, p.calls)
	}
	if last := p.calls[len(p.calls)-1]; last == 20000 || last == 300 {
		t.Errorf("window 309..324: the last round went to the end %d", last)
	}

	// Sweeping a window of a given width over the range: a window one tenth
	// wide is missed at most twice, from a fifth wide up never.
	missed := func(ratio float64) (n int) {
		for q := 300.0; q*ratio <= 20000; q *= 1.03 {
			qMin, sMax := int(math.Ceil(q)), int(q*ratio)
			p := &fakeProber{t: t, ws: ws, floor: f, passes: vbr(qMin, sMax)}
			got, err := Search(context.Background(), media.RateVBR, "balanced", p.probe, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !got.OK {
				n++
			} else if got.Value < qMin || got.Value > sMax {
				t.Errorf("window %d..%d: chose %d, outside it", qMin, sMax, got.Value)
			}
		}
		return n
	}
	if n := missed(1.10); n > 2 {
		t.Errorf("a window 10%% wide was missed %d times", n)
	}
	for _, ratio := range []float64{1.2, 1.5, 2} {
		if n := missed(ratio); n != 0 {
			t.Errorf("a window %.0f%% wide was missed %d times", (ratio-1)*100, n)
		}
	}
}

func TestSearchErrors(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	boom := errors.New("encoder gone")

	p := &fakeProber{t: t, ws: ws, floor: floors["balanced"], passes: qpPasses(27, 14)}
	n := 0
	failing := func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
		n++
		if n == 3 { // the lift refs' round, a round of the search, then this
			return nil, boom
		}
		return p.probe(ctx, v, dark)
	}
	got, err := Search(context.Background(), media.RateCQP, "balanced", failing, nil, nil)
	if !errors.Is(err, boom) || got.OK {
		t.Errorf("prober error: got %+v, %v", got, err)
	}
	if n != 3 {
		t.Errorf("search went on after the error: %d calls", n)
	}

	// A cancelled context ends it with the context's error, probing nothing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p = &fakeProber{t: t, ws: ws, floor: floors["balanced"], passes: qpPasses(27, 14)}
	got, err = Search(ctx, media.RateCQP, "balanced", p.probe, nil, nil)
	if !errors.Is(err, context.Canceled) || got.OK || len(p.calls) != 0 {
		t.Errorf("cancelled: got %+v, %v, calls %v", got, err, p.calls)
	}

	// Cancelled in the middle, as the real prober does it.
	ctx, cancel = context.WithCancel(context.Background())
	calls := 0
	cancelling := func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
		calls++
		cancel()
		return nil, ctx.Err()
	}
	_, err = Search(ctx, media.RateCQP, "balanced", cancelling, nil, nil)
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Errorf("cancelled mid-search: %v after %d calls", err, calls)
	}

	// A prober that measured nothing is an error, not a pass.
	_, err = Search(context.Background(), media.RateCQP, "balanced",
		func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) { return nil, nil }, nil, nil)
	if err == nil {
		t.Error("an empty probe set passed")
	}

	// A mode without a search.
	_, err = Search(context.Background(), "abr", "balanced", p.probe, nil, nil)
	if err == nil {
		t.Error("unknown rate mode accepted")
	}
}

func TestSearchUnknownTierIsBalanced(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	// Between the balanced floors and the high ones.
	// the ref round's best is perfect: the tiers' floors as they stand
	perfect := func(out []ProbeResult) []ProbeResult {
		for i := range out {
			out[i].Score.SSIM, out[i].Score.SSIMP5, out[i].Score.Lift = 1, 1, 1
		}
		return out
	}
	between := func(ctx context.Context, v int, ref bool) ([]ProbeResult, error) {
		out := goodProbes(ws, floors["balanced"])
		if ref {
			return perfect(out), nil
		}
		return out, nil
	}
	for _, tier := range []string{"balanced", "", "ultra"} {
		got, err := Search(context.Background(), media.RateCQP, tier, between, nil, nil)
		if err != nil || !got.OK || got.Value != 36 {
			t.Errorf("tier %q: got %+v, %v, want 36", tier, got, err)
		}
	}
	got, err := Search(context.Background(), media.RateCQP, "high", between, nil, nil)
	if err != nil || got.OK {
		t.Errorf("tier high: got %+v, %v, want unreachable", got, err)
	}
	// Compact is the loosest.
	loose := func(ctx context.Context, v int, ref bool) ([]ProbeResult, error) {
		if ref {
			return perfect(goodProbes(ws, floors["compact"])), nil
		}
		return goodProbes(ws, floors["compact"]), nil
	}
	if got, err := Search(context.Background(), media.RateCQP, "compact", loose, nil, nil); err != nil || !got.OK {
		t.Errorf("compact: got %+v, %v", got, err)
	}
	if got, err := Search(context.Background(), media.RateCQP, "balanced", loose, nil, nil); err != nil || got.OK {
		t.Errorf("balanced on compact scores: got %+v, %v, want unreachable", got, err)
	}
}

// A dark window needs the lift; a window of any other kind does not.
func TestSearchLiftOnDarkOnly(t *testing.T) {
	t.Parallel()
	f := floors["balanced"]
	probe := func(kind string) Prober {
		return func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
			out := goodProbes([]media.QWindow{qwin(0, 1_000_000, kind)}, f)
			out[0].Score.Lift = 0.5
			if dark { // the best end keeps the shadows
				out[0].Score.Lift = 1
			}
			return out, nil
		}
	}
	if got, err := Search(context.Background(), media.RateCQP, "balanced", probe(media.QKindDark), nil, nil); err != nil || got.OK {
		t.Errorf("dark with a poor lift: got %+v, %v, want unreachable", got, err)
	}
	for _, kind := range []string{media.QKindHeavy, media.QKindNormal} {
		if got, err := Search(context.Background(), media.RateCQP, "balanced", probe(kind), nil, nil); err != nil || !got.OK || got.Value != 36 {
			t.Errorf("%s with a poor lift: got %+v, %v, want 36", kind, got, err)
		}
	}
}

// The lift refs: one round before the search encodes the dark windows alone
// at the best quality end; their lifts there hold the dark windows of every
// value after it, and the choice keeps them. It is spent on top of the
// search's own rounds, and not at all with no dark window.
func TestSearchLiftRefRound(t *testing.T) {
	t.Parallel()
	ws := qwindows() // the dark window is at 500 s
	f := floors["balanced"]
	for _, tc := range []struct {
		mode   string
		best   int
		rounds int
	}{
		{media.RateCQP, 14, 5},
		{media.RateICQ, 14, 5},
		{media.RateCRF, 14, 5},
		{media.RateVBR, 20000, 6},
	} {
		var order []string
		// the dark window's lift falls by .004 per QP step from .949 at 14
		// (by bit rate for vbr: the same at 20000, worse below); live video:
		// never at the absolute .965
		lift := func(v int) float64 {
			if tc.mode == media.RateVBR {
				return .949 - .02*math.Log2(20000/float64(v))
			}
			return .949 - .004*float64(v-14)
		}
		prober := func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
			order = append(order, fmt.Sprintf("%d/%v", v, dark))
			var out []ProbeResult
			for _, r := range goodProbes(ws, f) {
				if dark && r.W.Kind != media.QKindDark {
					continue
				}
				if r.W.Kind == media.QKindDark {
					r.Score.Lift = lift(v)
				}
				out = append(out, r)
			}
			return out, nil
		}
		got, err := Search(context.Background(), tc.mode, "balanced", prober, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(order) == 0 || order[0] != fmt.Sprintf("%d/true", tc.best) {
			t.Fatalf("%s: rounds %v, want the dark windows at %d first", tc.mode, order, tc.best)
		}
		if math.Abs(got.LiftRefs[500_000]-.949) > 1e-9 || len(got.LiftRefs) != 1 {
			t.Errorf("%s: lift refs %v", tc.mode, got.LiftRefs)
		}
		if got.Rounds != len(order) || got.Rounds > tc.rounds+1 {
			t.Errorf("%s: %d rounds counted, %d run %v, at most %d", tc.mode, got.Rounds, len(order), order, tc.rounds+1)
		}
		// passing the relative floor less the slack (.924): QP 20 at most
		// (.925), vbr by its rate
		if !got.OK || lift(got.Value) < .949-f.LiftDelta-f.Slack-1e-9 {
			t.Errorf("%s: got %+v", tc.mode, got)
		}
		if tc.mode == media.RateCQP && got.Value != 20 {
			t.Errorf("cqp: chose %d, want 20 (rounds %v)", got.Value, order)
		}
	}

	// No dark window: the ref round still gives every window its best
	// (BestRefs) and is counted; no lift ref.
	plain := ws[:2]
	p := &fakeProber{t: t, ws: plain, floor: f, passes: qpPasses(27, 14)}
	got, err := Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil || !got.OK || got.LiftRefs != nil || len(got.BestRefs) != 2 || got.Rounds != len(p.calls)+1 {
		t.Errorf("no dark window: %+v, %v, calls %v", got, err, p.calls)
	}

	// A dark window whose lift at the best end was not measured: it has no
	// ref and fails everywhere.
	p = &fakeProber{t: t, ws: ws, floor: f, passes: qpPasses(36, 14)}
	unmeasured := func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
		out, err := p.probe(ctx, v, dark)
		if dark {
			for i := range out {
				out[i].Score.Lift = 0
			}
		}
		return out, err
	}
	got, err = Search(context.Background(), media.RateCQP, "balanced", unmeasured, nil, nil)
	if err != nil || got.OK || got.Why != WhyUnreachable {
		t.Errorf("no lift ref: %+v, %v", got, err)
	}
	if len(got.LiftRefs) != 0 {
		t.Errorf("an unmeasured lift kept as a ref: %v", got.LiftRefs)
	}

	// An error in the round ends the search.
	boom := errors.New("boom")
	_, err = Search(context.Background(), media.RateCQP, "balanced", func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
		return nil, boom
	}, nil, nil)
	if !errors.Is(err, boom) {
		t.Errorf("round error: %v", err)
	}
}

func sumWindows(ws []media.QWindow) (n int64) {
	for _, w := range ws {
		n += w.Bytes
	}
	return n
}

func TestEstimateConstantShare(t *testing.T) {
	t.Parallel()
	// Every probe took half its window: the whole file takes half of every
	// window, plus the rest.
	all := []media.QWindow{
		qwin(0, 1_000_000, "normal"), qwin(10_000, 2_000_000, "normal"), qwin(20_000, 4_000_000, "normal"),
		qwin(30_000, 8_000_000, "normal"), qwin(40_000, 0, "normal"),
	}
	probes := []ProbeResult{
		{W: all[1], Bytes: 1_000_000}, {W: all[2], Bytes: 2_000_000}, {W: all[3], Bytes: 4_000_000},
	}
	const rest = 123_456
	want := sumWindows(all)/2 + rest
	if got := EstimateBytes(all, probes, rest); got != want {
		t.Errorf("EstimateBytes = %d, want %d", got, want)
	}

	// One distinct window (its probe twice, and an equal-size one).
	one := []ProbeResult{{W: all[2], Bytes: 1_000_000}, {W: all[2], Bytes: 3_000_000}}
	// shares 0.25 and 0.75: the mean of the logs, sqrt(.25*.75), applies.
	share := math.Sqrt(0.25 * 0.75)
	want = int64(math.Round(share*float64(sumWindows(all)))) + rest
	if got := EstimateBytes(all, one, rest); got != want {
		t.Errorf("one window size: EstimateBytes = %d, want %d", got, want)
	}
	// All windows of one size, a normal and a dark one: each takes the
	// share of its kind's probe.
	eq := []media.QWindow{qwin(0, 5_000_000, "normal"), qwin(1, 5_000_000, "dark")}
	eqp := []ProbeResult{{W: eq[0], Bytes: 1_000_000}, {W: eq[1], Bytes: 4_000_000}}
	if got := EstimateBytes(eq, eqp, 7); got != 5_000_007 {
		t.Errorf("equal sizes: EstimateBytes = %d, want 5000007", got)
	}
	// One of them heavy: a window as heavy as it takes the heavy probes'
	// share.
	eq[0].Kind = "heavy"
	eqp[0].W.Kind = "heavy"
	if got := EstimateBytes(eq, eqp, 7); got != 2_000_007 {
		t.Errorf("equal sizes, one heavy: EstimateBytes = %d, want 2000007", got)
	}
}

func TestEstimateFit(t *testing.T) {
	t.Parallel()
	// Shares that follow a power law of the source size: share = c * bytes^b.
	// The fit recovers it, whatever the windows asked about.
	c, b := 40.0, -0.3
	share := func(bytes int64) float64 { return c * math.Pow(float64(bytes), b) }
	sizes := []int64{1_500_000, 3_000_000, 6_000_000, 12_000_000}
	var probes []ProbeResult
	for _, s := range sizes[:3] {
		probes = append(probes, ProbeResult{W: qwin(0, s, "normal"), Bytes: int64(math.Round(share(s) * float64(s)))})
	}
	var all []media.QWindow
	var exact float64
	for i, s := range []int64{1_000_000, 1_500_000, 2_200_000, 3_000_000, 5_000_000, 6_000_000, 9_000_000, 12_000_000} {
		all = append(all, qwin(int64(i)*10_000, s, "normal"))
		exact += share(s) * float64(s)
	}
	const rest = 50_000_000
	got := EstimateBytes(all, probes, rest)
	want := int64(exact) + rest
	if d := math.Abs(float64(got-want)) / float64(want); d > 0.01 {
		t.Errorf("EstimateBytes = %d, want %d within 1%% (off by %.2f%%)", got, want, d*100)
	}
	if got < rest {
		t.Errorf("the rest went missing: %d", got)
	}
	// Heavier windows take a smaller share: the fit kept the slope, which
	// no constant share would.
	flat := []ProbeResult{}
	mean := 0.0
	for _, p := range probes {
		mean += float64(p.Bytes) / float64(p.W.Bytes) / 3
	}
	for _, p := range probes {
		flat = append(flat, ProbeResult{W: p.W, Bytes: int64(mean * float64(p.W.Bytes))})
	}
	if dflat := math.Abs(float64(EstimateBytes(all, flat, rest) - want)); dflat < math.Abs(float64(got-want)) {
		t.Errorf("a flat share does as well as the fit: %v vs %v", dflat, got-want)
	}
}

// The heavy probes and the others are fitted apart. The shares here are
// like those of the anime episodes calibrated on the AMD box: the heaviest
// windows keep far more of their bytes (.46) than the bulk of the file (.33,
// a little curved), and one fit over all five probes overshoots the whole by
// about 17 %, as it did there. The two fits come within 5 %.
func TestEstimateHeavyFitApart(t *testing.T) {
	t.Parallel()
	light := func(b float64) float64 { return .33 * math.Pow(b/1e6, -.08) * (1 + .04*math.Pow(math.Log(b/1.8e6), 2)) }
	heavy := func(b float64) float64 { return .46 * math.Pow(b/8e6, -.1) }
	var all []media.QWindow
	add := func(b float64) {
		all = append(all, qwin(int64(len(all))*10_000, int64(b), media.QKindNormal))
	}
	for i := range 130 { // the bulk, 0.6 to 3 MB
		add(.6e6 + 2.4e6*float64(i)/129)
	}
	for i := range 10 { // a few heavier, 3.5 to 5.5 MB
		add(3.5e6 + 2e6*float64(i)/9)
	}
	for _, b := range []float64{6e6, 6.5e6, 7e6, 7.5e6, 8e6} { // the heaviest
		add(b)
	}
	share := func(w media.QWindow) float64 {
		if w.Bytes >= 6e6 {
			return heavy(float64(w.Bytes))
		}
		return light(float64(w.Bytes))
	}
	var exact float64
	for _, w := range all {
		exact += share(w) * float64(w.Bytes)
	}
	probe := func(w media.QWindow, kind string) ProbeResult {
		w.Kind = kind
		return ProbeResult{W: w, Bytes: int64(math.Round(share(w) * float64(w.Bytes)))}
	}
	n := len(all)
	probes := []ProbeResult{
		probe(all[n-1], media.QKindHeavy), probe(all[n-3], media.QKindHeavy), probe(all[n-5], media.QKindHeavy),
		probe(all[11], media.QKindDark), probe(all[65], media.QKindNormal),
	}
	const rest = 0
	off := func(got int64) float64 { return float64(got)/exact - 1 }

	// one fit over all of them: the probes taken as of one kind
	var one []ProbeResult
	for _, p := range probes {
		p.W.Kind = media.QKindNormal
		one = append(one, p)
	}
	if d := off(EstimateBytes(all, one, rest)); d < .15 || d > .20 {
		t.Fatalf("test data: one fit is off by %+.1f %%, want about +17 %%", d*100)
	}
	if d := off(EstimateBytes(all, probes, rest)); math.Abs(d) > .05 {
		t.Errorf("the two fits are off by %+.1f %%, want within 5 %%", d*100)
	}
	t.Logf("one fit %+.1f %%, two fits %+.1f %%", off(EstimateBytes(all, one, rest))*100, off(EstimateBytes(all, probes, rest))*100)

	// With only heavy probes, or none, the one fit serves.
	var heavies []ProbeResult
	for _, p := range probes[:3] {
		w := p.W
		w.Kind = media.QKindNormal
		heavies = append(heavies, ProbeResult{W: w, Bytes: p.Bytes})
	}
	if EstimateBytes(all, probes[:3], rest) != EstimateBytes(all, heavies, rest) {
		t.Error("heavy probes alone are not fitted as one")
	}
	// Dark and normal probes alone: the windows not known to be dark take
	// the normal probe's share.
	if EstimateBytes(all, probes[3:], rest) != EstimateBytes(all, probes[4:], rest) {
		t.Error("the dark probe shaped the share of windows not known to be dark")
	}
}

// The dark probes speak for the dark windows of the film only (Moscow Does
// Not Believe in Tears cd2 at QP 14 on QSV, 2026-12-16: the dark probes kept
// 59 and 62 %, the normal one 104 %, the film 98.6 %). Fitted with the
// normal probe they pulled the estimate to 79 %; now a film whose windows
// are not known to be dark takes the normal probe's share, and the dark
// windows it knows of take the dark probes' share.
func TestEstimateDarkProbesApart(t *testing.T) {
	t.Parallel()
	var all []media.QWindow
	for i := range 100 {
		all = append(all, qwin(int64(i)*10_000, 9_000_000, ""))
	}
	n := qwin(0, 9_408_400, media.QKindNormal)
	d1, d2 := qwin(0, 7_304_639, media.QKindDark), qwin(0, 8_713_320, media.QKindDark)
	probes := []ProbeResult{
		{W: n, Bytes: 9_749_365},  // 104 %
		{W: d1, Bytes: 4_307_609}, // 59 %
		{W: d2, Bytes: 5_434_698}, // 62 %
	}
	// no window known to be dark: the normal share, capped at 1
	if got := EstimateBytes(all, probes, 0); got != 900_000_000 {
		t.Errorf("no dark window known: %d, want the source's 900000000", got)
	}
	// a tenth of the film dark: those take the dark probes' share
	for i := range 10 {
		all[i].Kind = media.QKindDark
	}
	got := EstimateBytes(all, probes, 0)
	a, b, _ := fitShares([]float64{math.Log(7_304_639), math.Log(8_713_320)},
		[]float64{math.Log(4_307_609. / 7_304_639), math.Log(5_434_698. / 8_713_320)})
	want := int64(math.Round(810_000_000 + 10*9_000_000*math.Exp(a+b*math.Log(9_000_000))))
	if got != want {
		t.Errorf("a tenth dark: %d, want %d", got, want)
	}
}

func TestEstimateSlopeClampedAndShareCapped(t *testing.T) {
	t.Parallel()
	// Two probes whose shares fall far faster than 1 per log unit: the
	// slope is held to -1, the line through the centroid.
	w1, w2 := qwin(0, 1_000_000, "normal"), qwin(1, 2_000_000, "normal")
	p1 := ProbeResult{W: w1, Bytes: 800_000} // share .8
	p2 := ProbeResult{W: w2, Bytes: 200_000} // share .1
	x1, x2 := math.Log(1e6), math.Log(2e6)
	y1, y2 := math.Log(.8), math.Log(.1)
	mx, my := (x1+x2)/2, (y1+y2)/2
	at := func(bytes int64) float64 { // the line with b = -1 through the means
		return math.Min(math.Exp(my-(math.Log(float64(bytes))-mx)), 1)
	}
	target := qwin(2, 4_000_000, "normal")
	got := EstimateBytes([]media.QWindow{target}, []ProbeResult{p1, p2}, 0)
	want := int64(math.Round(at(4_000_000) * 4_000_000))
	if got != want {
		t.Errorf("clamped slope: %d, want %d", got, want)
	}
	// An unclamped fit through these two points has slope about -4.2: it
	// would give far less.
	if slope := (y2 - y1) / (x2 - x1); slope > -2 {
		t.Fatalf("test data: slope %v", slope)
	}

	// Far below the probed sizes the line passes 1: the share stops there.
	small := qwin(3, 1_000, "normal")
	got = EstimateBytes([]media.QWindow{small}, []ProbeResult{p1, p2}, 0)
	if got != 1_000 {
		t.Errorf("share not capped at 1: %d bytes of a 1000-byte window", got)
	}

	// An upward slope is held to 0.5: shares .1 then .2 over a doubling
	// have slope 1.
	q1 := ProbeResult{W: w1, Bytes: 100_000}
	q2 := ProbeResult{W: w2, Bytes: 400_000}
	mx, my = (x1+x2)/2, (math.Log(.1)+math.Log(.2))/2
	got = EstimateBytes([]media.QWindow{target}, []ProbeResult{q1, q2}, 0)
	want = int64(math.Round(math.Exp(my+0.5*(math.Log(4e6)-mx)) * 4e6))
	if got != want {
		t.Errorf("upward slope: %d, want %d", got, want)
	}
}

func TestEstimateNoProbes(t *testing.T) {
	t.Parallel()
	all := []media.QWindow{qwin(0, 3_000_000, "normal"), qwin(1, 0, "normal"), qwin(2, 2_000_000, "heavy")}
	// Nothing measured: nothing is saved.
	if got := EstimateBytes(all, nil, 10); got != 5_000_010 {
		t.Errorf("no probes: %d", got)
	}
	// A probe with no source size or no result says nothing.
	junk := []ProbeResult{{W: qwin(0, 0, "normal"), Bytes: 5}, {W: all[0], Bytes: 0}}
	if got := EstimateBytes(all, junk, 0); got != 5_000_000 {
		t.Errorf("junk probes: %d", got)
	}
	if got := EstimateBytes(nil, nil, 99); got != 99 {
		t.Errorf("nothing at all: %d", got)
	}
}

func TestReport(t *testing.T) {
	t.Parallel()
	probes := []ProbeResult{
		{W: qwin(100_000, 9_000_000, "heavy"), Bytes: 4_000_000,
			Score: media.QScore{SSIM: 0.990, SSIMP5: 0.980, Lift: 0.97, XPSNR: 42, VMAF: 96, Frames: 300}},
		{W: qwin(300_000, 2_000_000, "dark"), Bytes: 900_000,
			Score: media.QScore{SSIM: 0.984, SSIMP5: 0.962, Lift: 0.968, XPSNR: 38, VMAF: 0, Frames: 100}},
		{W: qwin(500_000, 4_000_000, "normal"), Bytes: 1_800_000,
			Score: media.QScore{SSIM: 0.980, SSIMP5: 0.971, Lift: 0.80, XPSNR: 0, VMAF: 94, Frames: 100}},
		{W: qwin(700_000, 2_500_000, "dark"), Bytes: 1_000_000,
			Score: media.QScore{SSIM: 0.988, SSIMP5: 0.975, Lift: 0.971, XPSNR: 40, VMAF: 95, Frames: 100}},
	}
	got := Report("balanced", media.RateCQP, 27, probes)
	near := func(name string, got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-9 {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	if got.Tier != "balanced" || got.Mode != "cqp" || got.Value != 27 || got.Windows != 4 {
		t.Errorf("identity: %+v", got)
	}
	near("SSIM (weighted by frames)", got.SSIM, (0.990*300+0.984*100+0.980*100+0.988*100)/600)
	// The worst window by mean SSIM is the normal one at 500 s; the worst
	// 5th-percentile frame is in the dark one at 300 s.
	near("WorstSSIM (lowest mean of a window)", got.WorstSSIM, 0.980)
	if got.WorstAtMs != 500_000 {
		t.Errorf("WorstAtMs = %d, want 500000", got.WorstAtMs)
	}
	near("WorstP5 (lowest 5th percentile)", got.WorstP5, 0.962)
	near("WorstLift (dark windows only)", got.WorstLift, 0.968)
	near("XPSNR (non-zero mean)", got.XPSNR, (42+38+40)/3.0)
	near("VMAF (non-zero mean)", got.VMAF, (96+94+95)/3.0)

	// No dark window: no lift.
	got = Report("high", media.RateICQ, 20, probes[:1:1])
	if got.WorstLift != 0 || got.Windows != 1 || got.WorstAtMs != 100_000 || got.WorstSSIM != 0.990 || got.WorstP5 != 0.980 {
		t.Errorf("no dark window: %+v", got)
	}
	// Nothing measured of XPSNR or VMAF.
	bare := []ProbeResult{{W: qwin(5, 1, "normal"), Score: media.QScore{SSIM: .99, SSIMP5: .98, Frames: 10}}}
	got = Report("compact", media.RateCRF, 30, bare)
	if got.XPSNR != 0 || got.VMAF != 0 {
		t.Errorf("unmeasured: %+v", got)
	}
	// No frames counted: a plain mean.
	nof := []ProbeResult{
		{W: qwin(0, 1, "normal"), Score: media.QScore{SSIM: .98, SSIMP5: .9}},
		{W: qwin(1, 1, "normal"), Score: media.QScore{SSIM: .96, SSIMP5: .8}},
	}
	got = Report("compact", media.RateCRF, 30, nof)
	near("SSIM without frames", got.SSIM, .97)
	near("WorstSSIM without frames", got.WorstSSIM, .96)
	near("WorstP5 without frames", got.WorstP5, .8)
	if got.WorstAtMs != 1 {
		t.Errorf("WorstAtMs = %d", got.WorstAtMs)
	}
	// A tier that is none of the three was judged as balanced and says so.
	for _, tier := range []string{"ultra", ""} {
		if got := Report(tier, media.RateCRF, 30, nof); got.Tier != "balanced" {
			t.Errorf("Report(%q).Tier = %q, want balanced", tier, got.Tier)
		}
	}
	for _, tier := range []string{"high", "balanced", "compact"} {
		if got := Report(tier, media.RateCRF, 30, nof); got.Tier != tier {
			t.Errorf("Report(%q).Tier = %q", tier, got.Tier)
		}
	}
	// An empty set reports nothing but the identity.
	if got := Report("high", media.RateCQP, 20, nil); got.Windows != 0 || got.SSIM != 0 || got.WorstSSIM != 0 || got.WorstP5 != 0 || got.WorstAtMs != 0 {
		t.Errorf("empty: %+v", got)
	}
}

func TestReportJSON(t *testing.T) {
	t.Parallel()
	r := Report("balanced", media.RateCQP, 27, []ProbeResult{{W: qwin(7, 1, "dark"),
		Score: media.QScore{SSIM: .5, SSIMP5: .25, Lift: .125, XPSNR: 40, VMAF: 90, Frames: 1}}})
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"tier":"balanced","mode":"cqp","value":27,"ssim":0.5,"worstSsim":0.5,"worstP5":0.25,"worstLift":0.125,` +
		`"xpsnr":40,"vmaf":90,"worstAtMs":7,"windows":1,` +
		`"measured":[{"startMs":7,"kind":"dark","ssim":0.5,"p5":0.25,"lift":0.125,"srcBytes":1,"bytes":0}]}`
	if string(b) != want {
		t.Errorf("json:\n got %s\nwant %s", b, want)
	}
}

// A window under minSaneSSIM at the best quality end is a broken
// measurement (frames paired wrong, job 82: .72 at QP16), never a
// quality_unreachable verdict: Search fails with reasonMeasure, both when the
// lift ref round finds it and when the last round reaches the best end.
func TestSearchBrokenMeasurementAtBestEnd(t *testing.T) {
	t.Parallel()
	f := floors["balanced"]
	misaligned := func(out []ProbeResult) []ProbeResult {
		for i := range out {
			out[i].Score.SSIM, out[i].Score.SSIMP5, out[i].Score.Lift = .725, .45, .6
		}
		return out
	}
	isMeasure := func(t *testing.T, c Choice, err error) {
		t.Helper()
		var jf *jobFailure
		if !errors.As(err, &jf) || jf.reason != reasonMeasure {
			t.Fatalf("got %+v, %v; want a %s failure", c, err, reasonMeasure)
		}
		if !strings.Contains(err.Error(), "broken measurement") {
			t.Errorf("error %q does not say what is wrong", err)
		}
	}

	t.Run("lift ref round", func(t *testing.T) {
		ws := qwindows()
		c, err := Search(context.Background(), media.RateCQP, "balanced", func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
			var out []ProbeResult
			for _, r := range goodProbes(ws, f) {
				if !dark || r.W.Kind == media.QKindDark {
					out = append(out, r)
				}
			}
			return misaligned(out), nil
		}, nil, nil)
		isMeasure(t, c, err)
	})
	t.Run("last round at the best end", func(t *testing.T) {
		ws := []media.QWindow{qwin(100_000, 9_000_000, media.QKindHeavy), qwin(700_000, 4_000_000, media.QKindNormal)}
		var calls []int
		c, err := Search(context.Background(), media.RateCQP, "balanced", func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
			calls = append(calls, v)
			return misaligned(goodProbes(ws, f)), nil
		}, nil, nil)
		isMeasure(t, c, err)
		if calls[len(calls)-1] != qpLow {
			t.Errorf("the search ended at %v, not at the best end", calls)
		}
	})
	t.Run("a sane measurement still ends unreachable", func(t *testing.T) {
		p := &fakeProber{t: t, ws: qwindows(), floor: floors["high"], passes: qpPasses(5, 0)}
		c, err := Search(context.Background(), media.RateCQP, "high", p.probe, nil, nil)
		if err != nil || c.OK || c.Why != WhyUnreachable {
			t.Errorf("got %+v, %v", c, err)
		}
	})
}

// A search that ends unreachable early (a value fails on quality and size at
// once) without reaching the best quality end probes it before giving the
// verdict: a misaligned measurement there fails the search (reasonMeasure),
// a sane one leaves the verdict as it was.
func TestSearchUnreachableProbesTheBestEnd(t *testing.T) {
	t.Parallel()
	ws := []media.QWindow{qwin(100_000, 9_000_000, media.QKindHeavy), qwin(700_000, 4_000_000, media.QKindNormal)}
	f := floors["balanced"]
	for _, c := range []struct {
		name   string
		atBest float64
		broken bool
	}{{"misaligned", .725, true}, {"sane", .95, false}} {
		t.Run(c.name, func(t *testing.T) {
			var calls []int
			ch, err := Search(context.Background(), media.RateCQP, "balanced", func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
				if dark {
					return nil, nil // no dark window
				}
				calls = append(calls, v)
				out := goodProbes(ws, f)
				for i := range out {
					// under the floor and over the source's size: unreachable at once
					out[i].Score.SSIM = c.atBest
					out[i].Bytes = out[i].W.Bytes + sizeSlack + 1
				}
				return out, nil
			}, nil, nil)
			if len(calls) != 2 || calls[1] != qpLow {
				t.Errorf("probed %v, want the middle and then the best end %d", calls, qpLow)
			}
			var jf *jobFailure
			if got := errors.As(err, &jf) && jf.reason == reasonMeasure; got != c.broken {
				t.Fatalf("got %+v, %v; broken=%v", ch, err, c.broken)
			}
			if !c.broken && (ch.OK || ch.Why != WhyUnreachable || ch.Value != calls[0] || ch.Rounds != 2) {
				t.Errorf("got %+v", ch)
			}
		})
	}
}

// measured is one probe window as the QSV probes measured it on the server
// (2026-12-16, the code's own encode and measure arguments): the source
// window, then by QP the encode's bytes and its SSIM, 5th percentile and
// lift.
type measured struct {
	w    media.QWindow
	byQP map[int]media.QScore // Frames holds the encode's bytes / 1000
}

func mq(kb int, ssim, p5, lift float64) media.QScore {
	return media.QScore{SSIM: ssim, SSIMP5: p5, Lift: lift, Frames: kb}
}

// The two Moscow Does Not Believe in Tears files, measured window by window
// at QP 14, 15 and 16 on QSV (job 85 cd1, job 86 cd2, 2026-12-16), searched
// with the whole file's estimate (estPct: EstimateBytes over all their 428
// and 461 windows, dark ones marked, in percent of the source file). Both
// were skipped as quality_unreachable by the rule that held every window to
// its source's size, then as not worth it by the rule that held every window
// to the floors with no slack. With the slack (windowSlack) and the mean held
// to the floor, both are taken.
//
// cd2: QP 14 meets every floor, but the file is expected at 97 %. QP 15
// misses the floors at 4300 s by .0041 (SSIM) and .0017 (p5), within the
// slack, with the mean at .984: taken at 15, expected at 76 %. QP 16 misses
// SSIM there by .0073, past it.
//
// cd1: QP 16 misses SSIM at 220 s by .0007 (within the slack), the mean is
// .987 and every window fits at 16: taken at 16, expected at 61 %. A value
// above 16 is lossier still and misses (.97).
func TestSearchMoscowMeasured(t *testing.T) {
	t.Parallel()
	type file struct {
		name   string
		ws     []measured
		estPct map[int]int64
		ok     bool
		value  int
		why    string
		calls  []int
	}
	cd1 := file{name: "cd1", ok: true, value: 16, calls: []int{25, 19, 16, 17},
		estPct: map[int]int64{14: 98, 15: 74, 16: 61},
		ws: []measured{
			{qwin(130_000, 4_849_097, media.QKindDark), map[int]media.QScore{14: mq(2565, .99542, .99449, .99025), 15: mq(1831, .99511, .99424, .98965), 16: mq(1475, .99494, .9941, .98937)}},
			{qwin(220_000, 18_467_136, media.QKindHeavy), map[int]media.QScore{14: mq(20405, .9849, .97912, 0), 15: mq(15315, .98138, .97388, 0), 16: mq(12842, .9793, .971, 0)}},
			{qwin(700_000, 10_132_202, media.QKindNormal), map[int]media.QScore{14: mq(10150, .98755, .9834, 0), 15: mq(7460, .98574, .9808, 0), 16: mq(6016, .9846, .97944, 0)}},
			{qwin(970_000, 17_061_453, media.QKindHeavy), map[int]media.QScore{14: mq(25504, .99002, .98695, 0), 15: mq(20396, .98806, .98414, 0), 16: mq(17766, .98682, .98247, 0)}},
			{qwin(1_040_000, 18_888_817, media.QKindHeavy), map[int]media.QScore{14: mq(27788, .98836, .98459, 0), 15: mq(21936, .9856, .98098, 0), 16: mq(18837, .98382, .97881, 0)}},
			{qwin(3_910_000, 4_833_271, media.QKindDark), map[int]media.QScore{14: mq(2998, .99374, .99254, .98317), 15: mq(2224, .9933, .99215, .98221), 16: mq(1809, .993, .99181, .98159)}},
		}}
	cd2 := file{name: "cd2", ok: true, value: 15, calls: []int{25, 19, 16, 14, 15},
		estPct: map[int]int64{14: 97, 15: 76, 16: 62},
		ws: []measured{
			{qwin(950_000, 15_222_725, media.QKindHeavy), map[int]media.QScore{14: mq(13269, .98319, .97724, 0), 15: mq(9556, .98004, .97249, 0), 16: mq(7721, .97823, .96992, 0)}},
			{qwin(3_080_000, 9_408_400, media.QKindNormal), map[int]media.QScore{14: mq(9749, .98731, .98259, 0), 15: mq(7247, .98542, .98027, 0), 16: mq(5841, .98425, .97904, 0)}},
			{qwin(3_340_000, 7_304_639, media.QKindDark), map[int]media.QScore{14: mq(4308, .99266, .99009, .98554), 15: mq(3153, .99205, .98913, .9845), 16: mq(2578, .99171, .98877, .98399)}},
			{qwin(3_430_000, 8_713_320, media.QKindDark), map[int]media.QScore{14: mq(5435, .99035, .98723, .97868), 15: mq(3947, .9895, .98601, .97701), 16: mq(3213, .98903, .98549, .97614)}},
			{qwin(3_730_000, 15_336_802, media.QKindHeavy), map[int]media.QScore{14: mq(15581, .98523, .97971, 0), 15: mq(11622, .98193, .97416, 0), 16: mq(9588, .97991, .97066, 0)}},
			{qwin(4_300_000, 20_329_081, media.QKindHeavy), map[int]media.QScore{14: mq(20362, .98119, .9739, 0), 15: mq(14835, .97595, .96631, 0), 16: mq(12080, .9727, .96225, 0)}},
		}}
	for _, fl := range []file{cd1, cd2} {
		var src int64
		for _, m := range fl.ws {
			src += m.w.Bytes
		}
		// a value above 16 was not measured: lossier still, it misses the
		// floors (the jobs' own rounds at 25 and 19 did)
		at := func(v int) int { return min(v, 16) }
		var calls []int
		prober := func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
			var out []ProbeResult
			for _, m := range fl.ws {
				if dark && m.w.Kind != media.QKindDark {
					continue
				}
				sc := m.byQP[at(v)]
				r := ProbeResult{W: m.w, Bytes: int64(sc.Frames) * 1000, Score: sc}
				r.Score.Frames = 240
				if v > 16 {
					r.Score.SSIM, r.Bytes = .97, r.Bytes/2
				}
				out = append(out, r)
			}
			if !dark {
				calls = append(calls, v)
			}
			return out, nil
		}
		var trace []SearchRound
		est := func(v int) int64 {
			if v > 16 {
				return 40
			}
			return fl.estPct[v]
		}
		cur := 0 // the value being judged: the judge sees probes, not values
		probe := func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
			if !dark {
				cur = v
			}
			return prober(ctx, v, dark)
		}
		judge := func([]ProbeResult) (int64, bool) { return est(cur), worth(est(cur), 100, 15) }
		got, err := Search(context.Background(), media.RateCQP, "balanced", probe, judge, func(r SearchRound) { trace = append(trace, r) })
		if err != nil {
			t.Fatal(err)
		}
		if got.OK != fl.ok || got.Value != fl.value || got.Why != fl.why {
			t.Errorf("%s: got ok %v value %d why %q, want %v %d %q (calls %v)", fl.name, got.OK, got.Value, got.Why, fl.ok, fl.value, fl.why, calls)
		}
		if !slices.Equal(calls, fl.calls) {
			t.Errorf("%s: calls %v, want %v", fl.name, calls, fl.calls)
		}
		if got.Rounds != len(fl.calls)+liftRefRounds || len(trace) != len(calls) {
			t.Errorf("%s: %d rounds, trace %d", fl.name, got.Rounds, len(trace))
		}
	}
}

// wholeFile is the SizeJudge the worker gives Search (probeQuality) for a
// file of the windows ws alone with rest bytes besides: EstimateBytes held
// to worthProbed at the default minimum saving.
func wholeFile(ws []media.QWindow, rest int64) SizeJudge {
	var src int64
	for _, w := range ws {
		src += w.Bytes
	}
	return func(probes []ProbeResult) (int64, bool) {
		est := EstimateBytes(ws, probes, rest)
		return est, worthProbed(est, rest, src, src+rest, 15, false)
	}
}

// Africa (job 84): the quality misses the floors even at the best end, and
// the whole file is not worth it at the less lossy values: unreachable,
// ended by a value that fails both ways, with the best end measured.
func TestSearchAfricaUnreachable(t *testing.T) {
	t.Parallel()
	p := &fakeProber{t: t, ws: qwindows(), floor: floors["balanced"], passes: qpPasses(10, 21)}
	got, err := Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.OK || got.Why != WhyUnreachable {
		t.Fatalf("got %+v, want quality_unreachable", got)
	}
	// 25 fails on quality: less lossy; 19 fails both: nothing less lossy
	// can shrink enough; the best end is probed for a sane measurement
	if !slices.Equal(p.calls, []int{25, 19, qpLow}) {
		t.Errorf("calls %v, want [25 19 %d]", p.calls, qpLow)
	}
}

// The size alone narrows the range: a dark window that grows past the room
// verify leaves it (windowFits) fails the value however much the file
// shrinks; one that grows within it does not. The quality holds to 30.
func TestSearchSizeOnlyNarrowing(t *testing.T) {
	t.Parallel()
	ws := qwindows() // the dark window is at 500 s
	f := floors["balanced"]
	for _, tc := range []struct {
		name  string
		grow  float64 // the dark window's share below QP 22
		want  int
		small bool // a value under 22 passed the size
	}{
		{"within the room", 1.14, 30, true},
		{"past the room", 1.20, 30, false},
	} {
		var trace []SearchRound
		prober := func(ctx context.Context, v int, dark bool) ([]ProbeResult, error) {
			out := goodProbes(ws, f)
			var kept []ProbeResult
			for i := range out {
				out[i].Bytes = out[i].W.Bytes / 3
				if out[i].W.Kind == media.QKindDark {
					out[i].Score.Lift = 1
					if v < 22 {
						out[i].Bytes = int64(tc.grow * float64(out[i].W.Bytes))
					}
				}
				if v > 30 {
					out[i].Score.SSIM = f.SSIM - .001
				}
				if !dark || out[i].W.Kind == media.QKindDark {
					kept = append(kept, out[i])
				}
			}
			return kept, nil
		}
		got, err := Search(context.Background(), media.RateCQP, "balanced", prober, wholeFile(ws, 1_000_000), func(r SearchRound) { trace = append(trace, r) })
		if err != nil {
			t.Fatal(err)
		}
		if !got.OK || got.Value != tc.want {
			t.Errorf("%s: got %+v, want %d", tc.name, got, tc.want)
		}
		for _, r := range trace {
			if r.Value < 22 && r.Size != tc.small {
				t.Errorf("%s: %d size %v, want %v", tc.name, r.Value, r.Size, tc.small)
			}
		}
	}
	// The whole file alone: the quality holds everywhere, the file saves
	// 15 % only from 24 on (a source already lean); every window shrinks.
	p := &fakeProber{t: t, ws: ws, floor: f, passes: qpPasses(99, 24)}
	got, err := Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil || !got.OK || got.Value != 36 {
		t.Errorf("size from 24: got %+v, %v, want 36", got, err)
	}
}

// A value that passed is kept when a later one fails both ways (job 86:
// 14 passed, 15 failed, and the file was skipped), and a best end probed for
// the sanity of an unreachable verdict is taken when it passes.
func TestSearchKeepsWhatPassed(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	f := floors["balanced"]
	// 14 passes; everything else fails on quality and on size
	p := &fakeProber{t: t, ws: ws, floor: f, passes: func(v int) (bool, bool) { return v == 14, v == 14 }}
	got, err := Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil || !got.OK || got.Value != 14 {
		t.Fatalf("got %+v, %v (calls %v), want 14", got, err, p.calls)
	}
	// 25 fails both ways, which ends the bisection; the best end, probed
	// for the sanity check, passes: it is the choice
	if !slices.Equal(p.calls, []int{25, 14}) {
		t.Errorf("calls %v, want [25 14]", p.calls)
	}

	// Job 86: from 16 up the quality fails (the size is fine), 14 passes,
	// 15 fails both ways: 14 is kept, not given up for an unreachable.
	p = &fakeProber{t: t, ws: ws, floor: f, passes: func(v int) (bool, bool) { return v == 14, v != 15 }}
	got, err = Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil || !got.OK || got.Value != 14 {
		t.Fatalf("got %+v, %v (calls %v), want 14", got, err, p.calls)
	}
	if !slices.Equal(p.calls, []int{25, 19, 16, 14, 15}) {
		t.Errorf("calls %v, want [25 19 16 14 15]", p.calls)
	}
}

// A search where the quality was reached but never at a size worth it says
// not_worth_probed, not quality_unreachable.
func TestSearchNotWorth(t *testing.T) {
	t.Parallel()
	p := &fakeProber{t: t, ws: qwindows(), floor: floors["balanced"], passes: qpPasses(99, 99)}
	got, err := Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, nil)
	if err != nil || got.OK || got.Why != reasonNotWorthProbed {
		t.Fatalf("got %+v, %v, want not_worth_probed", got, err)
	}
}

// worthProbed: the picture must shrink, and the whole file by the minimum
// saving but for a manual job.
func TestWorthProbed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		est, rest, srcVideo, size int64
		manual                    bool
		want                      bool
	}{
		{80, 10, 90, 100, false, true},  // 20 % saved
		{86, 10, 90, 100, false, false}, // 14 % saved
		{86, 10, 90, 100, true, true},   // manual: the picture shrank
		{100, 10, 90, 100, true, false}, // the picture did not shrink
		{85, 10, 90, 100, false, true},  // exactly 15 %
		{70, 30, 40, 100, false, false}, // the audio saved, the picture grew
	} {
		if got := worthProbed(c.est, c.rest, c.srcVideo, c.size, 15, c.manual); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// Every tier lets a window miss its SSIM, p5 and lift floors by windowSlack,
// as long as the mean SSIM over the windows still reaches the floor: on
// grainy remuxes a single window short by thousandths threw away 30-40 %
// savings (2026-12-18).
func TestFloorSlack(t *testing.T) {
	t.Parallel()
	if windowSlack != .005 {
		t.Fatalf("windowSlack = %v, want .005", windowSlack)
	}
	for tier, f := range floors {
		if f.Slack != windowSlack {
			t.Errorf("%s: Slack %v, want %v", tier, f.Slack, windowSlack)
		}
	}
	f := floors["balanced"]
	src := int64(1_000_000)
	win := func(kind string, ssim, p5, lift float64) ProbeResult {
		return ProbeResult{W: qwin(0, src, kind), Bytes: src / 2, Score: media.QScore{SSIM: ssim, SSIMP5: p5, Lift: lift, Frames: 240}}
	}
	refs := LiftRefs{0: 1} // the tier's own Lift is the floor
	for _, c := range []struct {
		name string
		p    ProbeResult
		want bool
	}{
		{"ssim short within the slack", win("heavy", f.SSIM-.004, f.SSIMP5, 0), true},
		{"ssim short past the slack", win("heavy", f.SSIM-.006, f.SSIMP5, 0), false},
		{"p5 short within the slack", win("heavy", f.SSIM, f.SSIMP5-.004, 0), true},
		{"p5 short past the slack", win("heavy", f.SSIM, f.SSIMP5-.006, 0), false},
		{"lift short within the slack", win("dark", f.SSIM, f.SSIMP5, f.Lift-.004), true},
		{"lift short past the slack", win("dark", f.SSIM, f.SSIMP5, f.Lift-.006), false},
	} {
		if q, _ := f.meets(c.p, refs); q != c.want {
			t.Errorf("%s: meets %v, want %v", c.name, q, c.want)
		}
	}

	// The relative lift floor takes the slack too: ref .949 less .020.
	dark := win("dark", .99, .985, .949-f.LiftDelta-.004)
	dark.W.StartMs = 980_000
	if q, _ := f.meets(dark, LiftRefs{980_000: .949}); !q {
		t.Error("a lift within the slack of its relative floor failed")
	}

	// The windows within the slack, the mean under the floor: fails.
	ws := qwindows()
	wsRefs := LiftRefs{ws[2].StartMs: 1}
	short := goodProbes(ws, f)
	for i := range short {
		short[i].Score.SSIM = f.SSIM - .001
	}
	if q, s := f.judge(short, wsRefs); q || !s {
		t.Errorf("judge(every window a little short) = %v, %v; want false, true", q, s)
	}
	// One window within the slack, the mean over the floor: passes.
	one := goodProbes(ws, f)
	one[0].Score.SSIM = f.SSIM - .004
	if q, s := f.judge(one, wsRefs); !q || !s {
		t.Errorf("judge(one window within the slack) = %v, %v; want true, true", q, s)
	}
	// The mean is weighted by frames, as Report's.
	heavy := goodProbes(ws, f)
	heavy[0].Score.SSIM, heavy[0].Score.Frames = f.SSIM-.004, 10_000
	if q, _ := f.judge(heavy, wsRefs); q {
		t.Error("a short window that holds most frames passed on the mean")
	}
	// A failing mean is shown by the lowest window, ahead of one that does
	// not fit.
	short[3].Bytes = 3 * short[3].W.Bytes
	short[1].Score.SSIM = f.SSIM - .003
	if w := f.worst(short, wsRefs); w.W.StartMs != ws[1].StartMs {
		t.Errorf("worst = window at %d, want %d (lowest SSIM)", w.W.StartMs, ws[1].StartMs)
	}
	// No probes: nothing to hold.
	if q, s := f.judge(nil, nil); !q || !s {
		t.Errorf("judge(nil) = %v, %v", q, s)
	}
}

// The report keeps every window's measurement, so a later look at a skip
// sees each window, not only the worst.
func TestReportKeepsEveryWindow(t *testing.T) {
	t.Parallel()
	probes := []ProbeResult{
		{W: qwin(100_000, 9_000_000, media.QKindHeavy), Bytes: 4_000_000, Score: media.QScore{SSIM: .981, SSIMP5: .97, Frames: 240}},
		{W: qwin(500_000, 2_000_000, media.QKindDark), Bytes: 900_000, Score: media.QScore{SSIM: .978, SSIMP5: .966, Lift: .96, Frames: 240}},
	}
	got := Report("balanced", media.RateCQP, 14, probes).Measured
	want := []WindowMeasure{
		{StartMs: 100_000, Kind: media.QKindHeavy, SSIM: .981, P5: .97, SrcBytes: 9_000_000, Bytes: 4_000_000},
		{StartMs: 500_000, Kind: media.QKindDark, SSIM: .978, P5: .966, Lift: .96, SrcBytes: 2_000_000, Bytes: 900_000},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Measured = %+v\nwant %+v", got, want)
	}
	b, err := json.Marshal(Report("balanced", media.RateCQP, 14, probes[1:]))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"measured":[{"startMs":500000,"kind":"dark","ssim":0.978,"p5":0.966,"lift":0.96,"srcBytes":2000000,"bytes":900000}]`) {
		t.Errorf("json: %s", b)
	}
	// A report stored before the windows were kept still reads.
	var old QualityReport
	if err := json.Unmarshal([]byte(`{"tier":"balanced","mode":"cqp","value":14,"ssim":0.98,"worstSsim":0.97,"windows":6}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Value != 14 || old.Windows != 6 || old.Measured != nil {
		t.Errorf("old report: %+v", old)
	}
	// The log line names every window.
	line := windowsLine(probes)
	for _, part := range []string{"100s heavy ssim=.9810 p5=.9700 lift=.0000 src=9000000 got=4000000", "500s dark ssim=.9780 p5=.9660 lift=.9600 src=2000000 got=900000"} {
		if !strings.Contains(line, part) {
			t.Errorf("windowsLine = %q, lacks %q", line, part)
		}
	}
}

// A search round hands its trace every window it measured.
func TestSearchTraceCarriesEveryWindow(t *testing.T) {
	t.Parallel()
	ws := qwindows()
	f := floors["balanced"]
	p := &fakeProber{t: t, ws: ws, floor: f, passes: qpPasses(20, 0)}
	var trace []SearchRound
	if _, err := Search(context.Background(), media.RateCQP, "balanced", p.probe, nil, func(r SearchRound) { trace = append(trace, r) }); err != nil {
		t.Fatal(err)
	}
	if len(trace) == 0 {
		t.Fatal("no rounds traced")
	}
	for _, r := range trace {
		if len(r.Probes) != len(ws) {
			t.Errorf("round %d: %d probes, want %d", r.Value, len(r.Probes), len(ws))
		}
	}
}

// A grainy remux's windows (The Sopranos, 2026-12-20: .9775 worst, .9816
// mean at QP 14) are held to their best less SSIMDelta; a window or a mean
// short of that fails, and no best brings a floor under the tier's less
// twice SSIMDelta. A clean source's best leaves the floors as they are.
func TestRelativeSSIMFloors(t *testing.T) {
	t.Parallel()
	f := floorFor("balanced")
	win := func(start int64, ssim, p5 float64) ProbeResult {
		return ProbeResult{W: media.QWindow{StartMs: start, Bytes: 1 << 20, Kind: media.QKindHeavy}, Bytes: 1 << 19,
			Score: media.QScore{SSIM: ssim, SSIMP5: p5, Frames: 240}}
	}
	grainy := f.withBest(BestRefs{0: {.9775, .9713}, 10: {.9855, .978}})
	// at a lossier value: .9775-.010 = .9675 the window's floor, less the slack
	if q, _ := grainy.judge([]ProbeResult{win(0, .9630, .9610), win(10, .9810, .9700)}, nil); !q {
		t.Error("a grainy window within its best less the delta fails")
	}
	if q, _ := grainy.judge([]ProbeResult{win(0, .9620, .9610), win(10, .9810, .9700)}, nil); q {
		t.Error("a grainy window past the slack passes")
	}
	// the mean: best's mean .9815 less .010
	if q, _ := grainy.judge([]ProbeResult{win(0, .9680, .9650), win(10, .9680, .9650)}, nil); q {
		t.Error("a mean under the best's mean less the delta passes")
	}
	// no best: the tier's floors
	if q, _ := f.judge([]ProbeResult{win(0, .9680, .9650), win(10, .9760, .9700)}, nil); q {
		t.Error("absolute floors relaxed without a best")
	}
	// a poor source: the floor stops at .980 - .020
	poor := f.withBest(BestRefs{0: {.940, .930}})
	if s, p5 := poor.ssimFloors(0); math.Abs(s-.960) > 1e-9 || math.Abs(p5-.948) > 1e-9 {
		t.Errorf("poor floors %v %v", s, p5)
	}
	// a clean source: unchanged
	clean := f.withBest(BestRefs{0: {.996, .990}})
	if s, p5 := clean.ssimFloors(0); s != f.SSIM || p5 != f.SSIMP5 {
		t.Errorf("clean floors %v %v", s, p5)
	}
}
