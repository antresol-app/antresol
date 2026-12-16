package optimize

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// vaapi gives the worker an AMD-like VA-API encoder that opened in CQP.
func (x *wfx) vaapi() {
	a := &media.Accel{Resolve: func(context.Context, media.HWOptions) media.HWStatus {
		return media.HWStatus{Mode: media.HWVAAPI, Device: "/dev/dri/renderD128", HEVC: true, HEVCQuality: media.RateCQP}
	}}
	a.Apply(context.Background(), media.AccelConfig{Mode: media.HWVAAPI}, false)
	x.w.Accel = a
}

// scores sets the fake measurement: values at or under pass get SSIM .99,
// the others .95 (under every floor).
func (x *wfx) scores(pass int, values ...int) {
	m := map[string]map[string]float64{}
	for _, v := range values {
		s := .99
		if v > pass {
			s = .95
		}
		m[itoa(v)] = map[string]float64{"ssim": s, "lift": s}
	}
	b, _ := json.Marshal(m)
	x.fakeFile("scores.json", string(b))
}

func itoa(v int) string { return strconv.Itoa(v) }

func jsonNum(v int) string { return strconv.Itoa(v) }

func valueRange(lo, hi int) []int {
	var out []int
	for v := lo; v <= hi; v++ {
		out = append(out, v)
	}
	return out
}

// probeRuns are the probe encodes the fake ran, and the encode's command.
func (x *wfx) probeRuns() (probes []string, encode string) {
	for _, r := range x.runs() {
		switch {
		case strings.HasPrefix(r, "ffmpeg") && strings.Contains(r, probeMarker) && !strings.Contains(r, "-filter_complex"):
			probes = append(probes, r)
		case strings.HasPrefix(r, "ffmpeg") && strings.Contains(r, ".optimize-") && strings.Contains(r, "-f matroska"):
			encode = r
		}
	}
	return probes, encode
}

// noProbeFiles fails when a probe encode is left in the film's folder or a
// measurement folder in the temp folder.
func (x *wfx) noProbeFiles() {
	x.t.Helper()
	ents, _ := os.ReadDir(x.dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), probeMarker) {
			x.t.Errorf("probe file left: %s", e.Name())
		}
	}
	ents, _ = os.ReadDir(x.w.TmpDir)
	for _, e := range ents {
		x.t.Errorf("measurement folder left: %s", e.Name())
	}
}

func newProbeFx(t *testing.T) *wfx {
	x := newWfx(t)
	x.w.TmpDir = t.TempDir()
	x.settings(nil)
	x.w.init()
	return x
}

// The probes bisect the CQP range, the encode runs once at the value chosen,
// and the job keeps the report and the probes' estimate.
func TestProbeChoosesAndEncodes(t *testing.T) {
	x := newProbeFx(t)
	x.vaapi()
	x.scores(26, valueRange(14, 36)...)
	_, _, j := x.film("pass")
	x.cycle()

	got := x.job(j.ID)
	if got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	probes, encode := x.probeRuns()
	// 25 passes, 31 fails, 28 fails, 26 passes, 27 fails: 26
	var tried []string
	for _, p := range probes {
		f := strings.Fields(p)
		for i := range f {
			if f[i] == "-qp:0" {
				tried = append(tried, f[i+1])
			}
		}
	}
	if strings.Join(tried, ",") != "25,31,28,26,27" {
		t.Errorf("probed %v", tried)
	}
	if !strings.Contains(encode, "-rc_mode CQP -qp:0 26") || x.encodes() != 1 {
		t.Errorf("%d encodes, the last %q", x.encodes(), encode)
	}
	if strings.Contains(encode, "-b:0") || strings.Contains(encode, "-maxrate") {
		t.Errorf("a quality encode with a bit rate: %q", encode)
	}
	q := got.Quality
	if q == nil || q.Mode != media.RateCQP || q.Value != 26 || q.Tier != "balanced" || q.Windows != 1 || q.SSIM < .989 {
		t.Fatalf("quality %+v", q)
	}
	// nine tenths of the film in the window, which shrank to 400000 bytes
	in := filmSize * 9 / 10
	if want := filmSize - in + 400000; got.EstAfter != want {
		t.Errorf("est %d, want %d", got.EstAfter, want)
	}
	x.noProbeFiles()
}

// A bit-rate search where the encoder opens no quality mode: the encode is a
// VBR at the chosen rate, its ceiling three times that, no more than the
// heaviest window.
func TestProbeVBRWhenNoQualityMode(t *testing.T) {
	x := newProbeFx(t)
	a := &media.Accel{Resolve: func(context.Context, media.HWOptions) media.HWStatus {
		return media.HWStatus{Mode: media.HWVAAPI, Device: "/dev/dri/renderD128", HEVC: true}
	}}
	a.Apply(context.Background(), media.AccelConfig{Mode: media.HWVAAPI}, false)
	x.w.Accel = a
	_, _, j := x.film("pass")
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateDone || got.Quality == nil || got.Quality.Mode != media.RateVBR {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	_, encode := x.probeRuns()
	kbps := got.Quality.Value
	b := int64(kbps) * 1000
	if !strings.Contains(encode, "-b:0 "+jsonNum(int(b))+" -maxrate:0 "+jsonNum(int(3*b))) {
		t.Errorf("value %d, encode %q", kbps, encode)
	}
	if r := probeRate(media.RateVBR, 4000, 6_000_000); r.Bitrate != 4_000_000 || r.MaxRate != 6_000_000 {
		t.Errorf("capped %+v", r)
	}
	if r := probeRate(media.RateVBR, 4000, 3_000_000); r.MaxRate != 4_000_000 {
		t.Errorf("ceiling under the rate %+v", r)
	}
}

// No value meets the floor within the source's size: the job is skipped as
// quality_unreachable, remembered, nothing encoded; a manual job too.
func TestUnreachableSkips(t *testing.T) {
	for _, source := range []string{"pass", "manual"} {
		t.Run(source, func(t *testing.T) {
			x := newProbeFx(t)
			x.scores(0, valueRange(14, 36)...)
			fileID, src, j := x.film(source)
			x.cycle()
			got := x.job(j.ID)
			if got.State != StateSkipped || got.Reason != WhyUnreachable {
				t.Fatalf("job %+v; log %s", got, x.log)
			}
			if r := x.skipReason(fileID); r != WhyUnreachable {
				t.Errorf("skip %q", r)
			}
			if x.encodes() != 0 {
				t.Errorf("%d encodes", x.encodes())
			}
			x.untouched(fileID, src, j.ID)
			x.noProbeFiles()
		})
	}
}

// The probes' estimate saves too little: skipped not_worth before any
// encode; a manual job is encoded all the same.
func TestNotWorthAfterProbe(t *testing.T) {
	big := map[string]int64{}
	for v := 14; v <= 36; v++ {
		big[jsonNum(v)] = filmSize * 9 / 10 * 95 / 100
	}
	b, _ := json.Marshal(big)
	for _, source := range []string{"pass", "manual"} {
		t.Run(source, func(t *testing.T) {
			x := newProbeFx(t)
			x.fakeFile("probe-bytes.json", string(b))
			fileID, _, j := x.film(source)
			x.cycle()
			got := x.job(j.ID)
			if source == "manual" {
				if got.State != StateDone || x.encodes() != 1 {
					t.Fatalf("job %+v, %d encodes", got, x.encodes())
				}
				return
			}
			if got.State != StateSkipped || got.Reason != "not_worth" || x.skipReason(fileID) != "not_worth" || x.encodes() != 0 {
				t.Fatalf("job %+v, %d encodes; log %s", got, x.encodes(), x.log)
			}
			if got.EstAfter < filmSize*9/10 {
				t.Errorf("est %d", got.EstAfter)
			}
			x.noProbeFiles()
		})
	}
}

// A server stop during the probes queues the job again, a cancel cancels
// it; neither leaves a probe file or a measurement folder.
func TestProbeCancelledRequeues(t *testing.T) {
	for _, how := range []string{"stop", "abort"} {
		t.Run(how, func(t *testing.T) {
			x := newProbeFx(t)
			x.fakeFile("probe-sleep", "10000")
			_, _, j := x.film("manual")
			stop, done := x.start()
			deadline := time.Now().Add(patience)
			for !exists(x.fakePath("probing")) && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if !exists(x.fakePath("probing")) {
				t.Fatalf("no probe started; runs %q; log %s", x.runs(), x.log)
			}
			if how == "stop" {
				stop()
			} else {
				x.w.Abort(j.ID)
			}
			ended(t, done)
			if how == "stop" {
				if got := x.requeued(j.ID); got.Quality != nil {
					t.Errorf("quality kept %+v", got.Quality)
				}
			} else if got := x.job(j.ID); got.State != StateCancelled {
				t.Fatalf("job %+v", got)
			}
			if x.encodes() != 0 {
				t.Errorf("%d encodes", x.encodes())
			}
			x.noProbeFiles()
		})
	}
}

// The first probe encode comes out 1088 rows high: the probes after it and
// the encode crop the 8 rows.
func TestCropFromProbe(t *testing.T) {
	x := newProbeFx(t)
	x.vaapi()
	x.fakeFile("probe-size.txt", "1920,1088\n")
	_, _, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	probes, encode := x.probeRuns()
	const crop = "hevc_metadata=crop_right=0:crop_bottom=8"
	if len(probes) < 2 || strings.Contains(probes[0], crop) {
		t.Fatalf("probes %v", probes)
	}
	for _, p := range probes[1:] {
		if !strings.Contains(p, crop) {
			t.Errorf("probe without the crop: %q", p)
		}
	}
	if !strings.Contains(encode, crop) {
		t.Errorf("encode without the crop: %q", encode)
	}
	// the size is read once
	n := 0
	for _, r := range x.runs() {
		if strings.Contains(r, "frame=width,height") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d size reads", n)
	}
}

// A probe encode larger than any padding is a wrong encode: the job fails.
func TestCropTooLargeFails(t *testing.T) {
	x := newProbeFx(t)
	x.fakeFile("probe-size.txt", "1920,1200\n")
	_, _, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateFailed || got.Reason != reasonVerify {
		t.Fatalf("job %+v", got)
	}
	x.noProbeFiles()
}

// A dark window whose lift run fails is not measured on the lift, and so
// fails its floor: nothing passes.
func TestDarkWindowLiftUnmeasuredFails(t *testing.T) {
	x := newProbeFx(t)
	// one window of every 10 s, all alike, the one at 3000 s dark
	var b strings.Builder
	for s := 0; s < 7200; s += 10 {
		b.WriteString(itoa(s) + ".000000," + itoa(s) + ".000000,1000000,\n")
	}
	b.WriteString("0.000000\n")
	x.fakeFile("packets-q.txt", b.String())
	x.fakeFile("luma.txt", "[Parsed_metadata_3 @ 0x1] frame:0 pts:0 pts_time:3001\n[Parsed_metadata_3 @ 0x1] lavfi.signalstats.YAVG=30\n")
	x.fakeFile("lift-fail", "")
	_, _, j := x.film("pass")
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateSkipped || got.Reason != WhyUnreachable {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	lifts := 0
	for _, r := range x.runs() {
		if strings.Contains(r, "lift.log") {
			lifts++
		}
	}
	if lifts == 0 {
		t.Errorf("no lift run")
	}
	if got.Quality == nil || got.Quality.WorstLift != 0 || got.Quality.Windows < 2 {
		t.Errorf("quality %+v", got.Quality)
	}
	x.noProbeFiles()
}

// Recover removes the probe encodes and measurement folders of a running
// job, and only that job's.
func TestRecoverRemovesProbes(t *testing.T) {
	x := newProbeFx(t)
	_, src, j := x.film("pass")
	mine := probeName(src, j.ID, 3)
	other := probeName(src, j.ID+1, 0)
	for _, p := range []string{mine, other} {
		os.WriteFile(p, []byte("x"), 0o644)
	}
	stats := filepath.Join(x.w.TmpDir, statsPrefix+jsonNum(int(j.ID))+"-abc")
	os.MkdirAll(stats, 0o755)
	now := t0
	j.State, j.StartedAt = StateRunning, &now
	if err := x.svc.Store.Set(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if err := x.w.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if exists(mine) || exists(stats) {
		t.Errorf("left: %v %v", exists(mine), exists(stats))
	}
	if !exists(other) {
		t.Errorf("another job's probe removed")
	}
}

func TestIsProbeOf(t *testing.T) {
	for name, want := range map[string]bool{
		".Film.mkv.vault-probe-7-0.mkv":  true,
		".Film.mkv.vault-probe-7-12.mkv": true,
		".Film.mkv.vault-probe-17-0.mkv": false,
		".Film.mkv.vault-probe-7-.mkv":   false,
		"Film.mkv.vault-probe-7-0.mkv":   false,
		".Film.mkv.vault-probe-7-0.part": false,
	} {
		if got := isProbeOf(name, 7); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// The job's quality report goes in and out of the store.
func TestStoreKeepsQuality(t *testing.T) {
	x := newProbeFx(t)
	_, _, j := x.film("pass")
	j.Quality = &QualityReport{Tier: "high", Mode: "cqp", Value: 22, SSIM: .99, WorstSSIM: .986, WorstAtMs: 1000, Windows: 5}
	if err := x.svc.Store.Set(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if got := x.job(j.ID); got.Quality == nil || *got.Quality != *j.Quality {
		t.Fatalf("%+v", got.Quality)
	}
	j.Quality = nil
	x.svc.Store.Set(context.Background(), j)
	if got := x.job(j.ID); got.Quality != nil {
		t.Fatalf("%+v", got.Quality)
	}
}
