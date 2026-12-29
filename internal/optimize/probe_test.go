package optimize

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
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
	x.settings(nil)
	x.w.init()
	return x
}

// XPSNR is measured by an ffmpeg that has the filter; one that has not (6.1,
// the oldest supported) compresses all the same.
func TestXPSNROnlyWhereTheFFmpegHasIt(t *testing.T) {
	t.Parallel()
	for _, filters := range []string{"", " T.. xpsnr            VV->V      XPSNR\n"} {
		x := newProbeFx(t)
		x.fakeFile("filters.txt", filters)
		_, _, j := x.film("pass")
		x.cycle()
		if got := x.job(j.ID); got.State != StateDone {
			t.Fatalf("filters %q: job %+v; log %s", filters, got, x.log)
		}
		n := 0
		for _, r := range x.runs() {
			if strings.Contains(r, "xpsnr") {
				n++
			}
		}
		if (n > 0) != (filters != "") {
			t.Errorf("filters %q: %d runs with xpsnr", filters, n)
		}
	}
}

// The probes bisect the CQP range, the encode runs once at the value chosen,
// and the job keeps the report and the probes' estimate.
func TestProbeChoosesAndEncodes(t *testing.T) {
	t.Parallel()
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
	// the ref round at 14 (every window's best), then 25 passes, 31 fails,
	// 28 fails, 26 passes, 27 fails: 26
	var tried []string
	for _, p := range probes {
		f := strings.Fields(p)
		for i := range f {
			if f[i] == "-qp:0" {
				tried = append(tried, f[i+1])
			}
		}
	}
	if strings.Join(tried, ",") != "14,25,31,28,26,27" {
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
			if got.State != StateSkipped || got.Reason != reasonNotWorthProbed || x.skipReason(fileID) != reasonNotWorthProbed || x.encodes() != 0 {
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
	t.Parallel()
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
	t.Parallel()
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
	// the size of a probe encode is read once
	n := 0
	for _, r := range x.runs() {
		if strings.Contains(r, "frame=width,height") && strings.Contains(r, probeMarker) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d size reads", n)
	}
}

// A probe encode larger than any padding is a wrong encode: the job fails.
func TestCropTooLargeFails(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	if got.Quality == nil || got.Quality.WorstLift != 0 || got.Quality.Windows < 2 || len(got.Quality.LiftRefs) != 0 {
		t.Errorf("quality %+v", got.Quality)
	}
	// the refs' round came first: every window at the best end; the
	// search's own round there (its last, nothing passing) did not encode
	// the dark window again
	probes, _ := x.probeRuns()
	darkAtBest := 0
	for _, r := range probes {
		if strings.Contains(r, "-ss 3000.") && probeValue(strings.Fields(r)) == "14" {
			darkAtBest++
		}
	}
	if len(probes) == 0 || probeValue(strings.Fields(probes[0])) != "14" || darkAtBest != 1 {
		t.Errorf("%d encodes of the dark window at 14; probes %q", darkAtBest, probes)
	}
	x.noProbeFiles()
}

// Recover removes the probe encodes and measurement folders of a running
// job, and only that job's.
func TestRecoverRemovesProbes(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	x := newProbeFx(t)
	_, _, j := x.film("pass")
	j.Quality = &QualityReport{Tier: "high", Mode: "cqp", Value: 22, SSIM: .99, WorstSSIM: .986, WorstAtMs: 1000, Windows: 5}
	if err := x.svc.Store.Set(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if got := x.job(j.ID); got.Quality == nil || !reflect.DeepEqual(*got.Quality, *j.Quality) {
		t.Fatalf("%+v", got.Quality)
	}
	j.Quality = nil
	x.svc.Store.Set(context.Background(), j)
	if got := x.job(j.ID); got.Quality != nil {
		t.Fatalf("%+v", got.Quality)
	}
}

// A picture the probes find unreachable stays as it is, but heavy audio
// worth slimming still makes an audio-only job, a hand pick too (ruling: the
// picture is never encoded under the floor; the audio rule is no picture).
func TestUnreachablePictureSlimsTheAudio(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"manual", "pass"} {
		t.Run(source, func(t *testing.T) {
			x := newProbeFx(t)
			x.settings(func(s *Settings) { s.Video.HEVC = true; s.Audio = AudioRule{Slim: true, Tracks: TracksAll} })
			x.scores(0, valueRange(14, 36)...)
			x.probe = media.ProbeResult{Container: "mkv", DurationMs: 7200_000,
				Video: &media.VideoStream{Index: 0, Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8, PixFmt: "yuv420p"},
				Audio: []media.AudioStream{
					{Index: 1, Codec: "ac3", Channels: 6, Lang: "rus", BitRate: 640_000},
					{Index: 2, Codec: "truehd", Profile: "Dolby TrueHD + Dolby Atmos", Channels: 8, Lang: "eng", StatBytes: 3 << 30}}}
			fileID, _ := x.video("Film.mkv", filmSize, 2*time.Hour)
			raw, _ := json.Marshal(x.probe)
			x.exec(`UPDATE files SET probe_json=? WHERE id=?`, string(raw), fileID)
			x.fakeFile("probe-src.json", `{"format":{"duration":"7200.000"},"streams":[
				{"index":0,"codec_type":"video","codec_name":"h264","height":1080},
				{"index":1,"codec_type":"audio","codec_name":"ac3","channels":6,"tags":{"language":"rus"}},
				{"index":2,"codec_type":"audio","codec_name":"truehd","channels":8,"tags":{"language":"eng"}}]}`)
			x.fakeFile("probe-part.json", `{"format":{"duration":"7200.100"},"streams":[
				{"index":0,"codec_type":"video","codec_name":"h264","height":1080},
				{"index":1,"codec_type":"audio","codec_name":"ac3","channels":6,"tags":{"language":"rus"}},
				{"index":2,"codec_type":"audio","codec_name":"eac3","channels":6,"tags":{"language":"eng"}}]}`)
			x.fakeFile("packets-part.txt", "0\n0\n")
			x.encode(7*gib, 0, false)
			if n, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{fileID}}, nil, source, false); err != nil || n != 1 {
				t.Fatalf("enqueue %d %v", n, err)
			}
			jobs, _ := x.svc.Store.InState(context.Background(), StateQueued)
			x.cycle()
			got := x.job(jobs[0].ID)
			if got.State != StateDone || got.Quality != nil {
				t.Fatalf("job %+v; log %s", got, x.log)
			}
			probes, encode := x.probeRuns()
			if len(probes) == 0 || strings.Contains(encode, "hevc") || strings.Contains(encode, "libx265") || !strings.Contains(encode, "eac3") {
				t.Errorf("%d probes, encode %q", len(probes), encode)
			}
		})
	}
}

// nightProbe starts a pass over one old 8 s film (its encode estimated at
// 1 s) in a night window, the probes slow; it returns once they run.
//
// encodeMs is what the job is known to need (0: the estimate, 1 s of encode
// and 37 s of probes); the probes' share of it is what they may run before
// the window's end on them is a kill.
func nightProbe(t *testing.T, encodeMs int64) (*wfx, *heavy.Scheduler, Job, context.CancelFunc, <-chan struct{}) {
	x := newProbeFx(t)
	s, _ := x.scheduler(at(1, 0), nightly("01:00", "04:00"))
	x.probe.DurationMs = 8000
	x.fakeFile("probe-sleep", "300")
	_, _, j := x.film("pass")
	if encodeMs > 0 {
		x.exec(`UPDATE optimize_jobs SET encode_ms=? WHERE id=?`, encodeMs, j.ID)
	}
	stop, done := x.start()
	waitFor(t, "the probes", func() bool { return exists(x.fakePath("probing")) })
	return x, s, j, stop, done
}

// The window closes during the probes after they ran longer than their
// estimate, nothing held: the kill is counted and the job needs at least what
// they ran and the encode. (Held probes the window closes on are only queued
// again, as a held encode is.)
func TestProbesKilledByTheWindow(t *testing.T) {
	t.Parallel()
	// 1.5 s known: 0.5 s of it for the probes, which run longer
	x, s, j, stop, done := nightProbe(t, 1500)
	x.fakeFile("probe-sleep", "10000")
	time.Sleep(time.Second)
	x.setNow(at(4, 0).Add(time.Second))
	x.waitState(s, "window")
	got := x.requeued(j.ID)
	if got.Kills != 1 || got.EncodeMs < 1000+900 || got.Quality != nil {
		t.Errorf("kills %d, encode %d ms, quality %+v; log %s", got.Kills, got.EncodeMs, got.Quality, x.log)
	}
	if x.encodes() != 0 {
		t.Errorf("%d encodes", x.encodes())
	}
	x.noProbeFiles()
	stop()
	ended(t, done)
}

// The probes leave less of the window than the encode needs: the job waits
// for the next window with its choice, and then encodes at it without
// probing again.
func TestProbesLeaveTooLittleOfTheWindow(t *testing.T) {
	t.Parallel()
	x, s, j, stop, done := nightProbe(t, 0)
	// half a second left when the probes end: the encode needs one
	x.setNow(at(4, 0).Add(-500 * time.Millisecond))
	x.waitState(s, "window")
	got := x.requeued(j.ID)
	if got.Kills != 0 || got.EncodeMs != 1000 || got.Quality == nil || got.Quality.Mode != media.RateCRF {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	probes, _ := x.probeRuns()
	if x.encodes() != 0 || len(probes) == 0 {
		t.Fatalf("%d encodes, %d probes", x.encodes(), len(probes))
	}
	value := got.Quality.Value
	x.setNow(at(1, 0).AddDate(0, 0, 1))
	x.waitJob(j.ID, StateDone)
	again, encode := x.probeRuns()
	if len(again) != len(probes) {
		t.Errorf("probed again: %d probe encodes, %d before", len(again), len(probes))
	}
	if !strings.Contains(encode, "-crf:0 "+itoa(value)) {
		t.Errorf("encode %q, want crf %d", encode, value)
	}
	stop()
	ended(t, done)
}

// A choice is reused only for the encoder's own rate mode and the job's tier.
func TestReusedChoice(t *testing.T) {
	t.Parallel()
	cqp := media.OptimizeEncoder{Mode: media.HWVAAPI, Device: "/dev/dri/renderD128", Quality: media.RateCQP}
	wins := []media.QWindow{{StartMs: 300_000, DurMs: 10_000, Bytes: 9, Kind: media.QKindHeavy}}
	j := Job{Params: Params{Kind: "video", Quality: "compact"}, EstAfter: 123,
		Quality: &QualityReport{Tier: "compact", Mode: media.RateCQP, Value: 27, CropBottom: 8, Encoder: encoderKey(cqp), ProbeWindows: wins}}
	q, ok := reusedChoice(j, cqp)
	if !ok || q.Rate != (media.RateControl{Mode: media.RateCQP, Value: 27}) || q.CropBottom != 8 || q.Est != 123 || !q.Choice.OK ||
		!reflect.DeepEqual(q.Report.ProbeWindows, wins) {
		t.Fatalf("%+v %v", q, ok)
	}
	// a report without the windows its probes measured (an earlier build's)
	nowin := *j.Quality
	nowin.ProbeWindows = nil
	if _, ok := reusedChoice(Job{Params: j.Params, Quality: &nowin}, cqp); ok {
		t.Errorf("a report without its probe windows reused")
	}
	if _, ok := reusedChoice(j, media.OptimizeEncoder{}); ok {
		t.Errorf("a CQP choice reused on the CPU")
	}
	// QSV opens in CQP as well: its QP is not the AMD one, its padding not
	// the AMD crop
	if _, ok := reusedChoice(j, media.OptimizeEncoder{Mode: media.HWQSV, Quality: media.RateCQP}); ok {
		t.Errorf("a VA-API choice reused on QSV")
	}
	if _, ok := reusedChoice(j, media.OptimizeEncoder{Mode: media.HWVAAPI, Device: "/dev/dri/renderD129", Quality: media.RateCQP}); ok {
		t.Errorf("a choice reused on another GPU")
	}
	old := *j.Quality
	old.Encoder = "" // a report from before the encoder was kept
	if _, ok := reusedChoice(Job{Params: j.Params, Quality: &old}, cqp); ok {
		t.Errorf("a report without its encoder reused")
	}
	j.Params.Quality = "high"
	if _, ok := reusedChoice(j, cqp); ok {
		t.Errorf("a compact choice reused for high")
	}
	vbr := media.OptimizeEncoder{Mode: media.HWVAAPI}
	j = Job{Params: Params{Kind: "video", Quality: "balanced"},
		Quality: &QualityReport{Tier: "balanced", Mode: media.RateVBR, Value: 4000, MaxRate: 9_000_000, Encoder: encoderKey(vbr), ProbeWindows: wins}}
	if q, ok := reusedChoice(j, vbr); !ok || q.Rate != (media.RateControl{Mode: media.RateVBR, Bitrate: 4_000_000, MaxRate: 9_000_000}) {
		t.Errorf("vbr %+v %v", q.Rate, ok)
	}
	if _, ok := reusedChoice(Job{Params: j.Params}, vbr); ok {
		t.Errorf("reused without a report")
	}
}

// The prior is learned from the newest finished jobs of each tier.
func TestPriorSharesLearned(t *testing.T) {
	t.Parallel()
	x := newProbeFx(t)
	ctx := context.Background()
	add := func(tier string, after, rest, video int64) {
		_, _, j := x.film("pass")
		j.State, j.SizeAfter = StateDone, after
		j.Quality = &QualityReport{Tier: tier, Mode: "cqp", Value: 25, RestAfter: rest, SrcVideoBytes: video}
		if err := x.svc.Store.Set(ctx, j); err != nil {
			t.Fatal(err)
		}
		x.exec(`DELETE FROM files`) // the next film is a new file
	}
	add("compact", 1100, 100, 4000) // .25
	add("compact", 2100, 100, 4000) // .5
	add("high", 900, 100, 1000)     // .8
	add("balanced", 900, 100, 0)    // no source size: left out
	got, err := x.svc.Store.PriorShares(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["compact"] != .375 || got["high"] != .8 {
		t.Fatalf("%v", got)
	}
	in := vid("h264", 1080, 8, 3600)
	in.Shares = got
	if d := Decide(in, hevcRule(0, "compact"), 15, false); d.EstBytes != est(8, 3600, .375) {
		t.Errorf("learned: %+v", d)
	}
	if d := Decide(in, hevcRule(0, "balanced"), 15, false); d.EstBytes != est(8, 3600, .45) {
		t.Errorf("default: %+v", d)
	}
}

// Probes the window closes on before they ran their estimate were held for
// part of it: queued again, no kill, nothing learned.
func TestProbesHeldWhenTheWindowCloses(t *testing.T) {
	t.Parallel()
	x, s, j, stop, done := nightProbe(t, 0)
	x.fakeFile("probe-sleep", "10000")
	x.setNow(at(4, 0).Add(time.Second))
	x.waitState(s, "window")
	if got := x.requeued(j.ID); got.Kills != 0 || got.EncodeMs != 0 {
		t.Errorf("kills %d, encode %d ms", got.Kills, got.EncodeMs)
	}
	x.noProbeFiles()
	stop()
	ended(t, done)
}

// A job whose choice was probed on VA-API, queued again while the server
// moved to QSV: it probes again on QSV and encodes at that choice.
func TestChoiceOfAnotherEncoderProbesAgain(t *testing.T) {
	t.Parallel()
	x := newProbeFx(t)
	x.vaapi()
	x.scores(26, valueRange(14, 36)...)
	_, _, j := x.film("pass")
	j.Quality = &QualityReport{Tier: "balanced", Mode: media.RateCQP, Value: 20, CropBottom: 8, Windows: 1,
		Encoder: encoderKey(x.w.Accel.OptimizeEncoder())}
	if err := x.svc.Store.Set(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	a := &media.Accel{Resolve: func(context.Context, media.HWOptions) media.HWStatus {
		return media.HWStatus{Mode: media.HWQSV, HEVC: true, HEVCQuality: media.RateCQP}
	}}
	a.Apply(context.Background(), media.AccelConfig{Mode: media.HWQSV}, false)
	x.w.Accel = a
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateDone || got.Quality == nil || got.Quality.Value != 26 || got.Quality.Encoder != encoderKey(a.OptimizeEncoder()) {
		t.Fatalf("job %+v %+v; log %s", got, got.Quality, x.log)
	}
	probes, encode := x.probeRuns()
	if len(probes) == 0 || !strings.Contains(encode, "hevc_qsv") || !strings.Contains(encode, "-q:0 26") || strings.Contains(encode, "crop_bottom=8") {
		t.Errorf("%d probes, encode %q", len(probes), encode)
	}
}

// Probes that overran their share of the window, then an encode the window's
// end kills after it ran its estimate: a kill, the encode's own time learned,
// the choice kept for the next window.
func TestEncodeKilledAfterOverrunProbes(t *testing.T) {
	t.Parallel()
	// 1.5 s known: 0.5 s of it for the probes, which take longer
	x, s, j, stop, done := nightProbe(t, 1500)
	x.hang()
	x.encoding(1, 12) // 1.2 s of encoding: more than its 1 s estimate
	x.setNow(at(4, 0).Add(time.Second))
	x.waitState(s, "window")
	got := x.requeued(j.ID)
	if got.Kills != 1 || got.Quality == nil || got.EncodeMs < 1500 {
		t.Fatalf("kills %d, encode %d ms, quality %+v; log %s", got.Kills, got.EncodeMs, got.Quality, x.log)
	}
	stop()
	ended(t, done)
}

// The scan's progress is the media time its lines reached, once a second at
// most; a line may come in pieces, and what is written goes on whole.
func TestTimeWriter(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	var got []float64
	tw := &timeWriter{out: &out, at: func(sec float64) { got = append(got, sec) }, parse: packetTime}
	in := "0.000000,-0.083000,5210,\n0.041,0.000,300,\n1.2,1.1,400,\nN/A,2.5,10,\n3.0"
	for _, part := range []string{in[:10], in[10:30], in[30:]} {
		if _, err := tw.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Write([]byte(",N/A,1,\n12.5\n"))
	if out.String() != in+",N/A,1,\n12.5\n" {
		t.Errorf("passed on %q", out.String())
	}
	if want := []float64{0, 1.2, 2.5}; !slices.Equal(got, want) {
		t.Errorf("times %v, want %v", got, want) // 3.0 is within a second of 2.5; 12.5 is the start time
	}

	got = nil
	lw := &timeWriter{out: io.Discard, at: func(sec float64) { got = append(got, sec) }, parse: lumaTime}
	lw.Write([]byte("[Parsed_metadata_3 @ 0x1] frame:0    pts:0       pts_time:0\n[Parsed_metadata_3 @ 0x1] lavfi.signalstats.YAVG=16.2\r" +
		"frame=  10 fps=0.0 q=-0.0 size=N/A time=00:00:40.00\r[Parsed_metadata_3 @ 0x1] frame:1    pts:41000   pts_time:41.5\n" +
		"[Parsed_metadata_3 @ 0x1] frame:2 pts:1 pts_time:nan\n"))
	if want := []float64{0, 41.5}; !slices.Equal(got, want) {
		t.Errorf("luma times %v, want %v", got, want)
	}
}

// The probe stage's plan: every window in each round of the rate mode's
// search, the dark ones once more for their lift refs.
func TestPlannedProbes(t *testing.T) {
	t.Parallel()
	wins := []media.QWindow{{Kind: media.QKindDark}, {Kind: media.QKindDark}, {}, {}, {}, {}}
	if n := plannedProbes(media.RateCQP, wins); n != searchRounds*6+2 {
		t.Errorf("cqp: %d", n)
	}
	if n := plannedProbes(media.RateVBR, wins); n != searchRoundsVBR*6+2 {
		t.Errorf("vbr: %d", n)
	}
	if n := plannedProbes(media.RateCRF, wins[2:]); n != searchRounds*4 {
		t.Errorf("no dark window: %d", n)
	}
}

// checkFrames: a probe whose encode does not hold the source window's
// frames, or whose measurement compared another number of frames, is a
// broken measurement (reasonMeasure); one frame either way is a window's
// edge; a window counted before Frames was kept (0) is not checked.
func TestCheckFrames(t *testing.T) {
	t.Parallel()
	win := media.QWindow{StartMs: 600_000, DurMs: 10_000, Frames: 250}
	for _, c := range []struct {
		name            string
		frames          int
		encoded, scored int
		broken          bool
	}{
		{"aligned", 250, 250, 250, false},
		{"an edge frame", 250, 249, 250, false},
		{"23.976 fps window", 240, 239, 240, false},
		{"encode short", 250, 245, 250, true},
		{"encode long", 250, 256, 256, true},
		{"measurement longer", 250, 250, 260, true},
		{"measurement shorter", 250, 250, 200, true},
		{"no count kept", 0, 245, 245, false},
	} {
		w := win
		w.Frames = c.frames
		err := checkFrames(w, c.encoded, media.QScore{SSIM: .99, Frames: c.scored})
		var jf *jobFailure
		if got := errors.As(err, &jf) && jf.reason == reasonMeasure; got != c.broken {
			t.Errorf("%s: got %v, want broken=%v", c.name, err, c.broken)
		}
		if c.broken && !strings.Contains(err.Error(), "broken measurement") {
			t.Errorf("%s: %q does not say it", c.name, err)
		}
	}
}

// Probes that measure misaligned frames (SSIM .72 even at the best quality
// end, job 82) fail the job as a broken measurement: no encode, no skip row,
// so the file is taken again once the probes are fixed («Повторить все»).
func TestBrokenMeasurementFailsWithoutSkip(t *testing.T) {
	t.Parallel()
	x := newProbeFx(t)
	m := map[string]map[string]float64{}
	for _, v := range valueRange(14, 36) {
		m[itoa(v)] = map[string]float64{"ssim": .725, "lift": .725}
	}
	b, _ := json.Marshal(m)
	x.fakeFile("scores.json", string(b))
	fileID, src, j := x.film("pass")
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateFailed || got.Reason != reasonMeasure || !strings.Contains(got.Error, "broken measurement") {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	if r := x.skipReason(fileID); r != "" {
		t.Errorf("skip row %q: a broken measurement must not keep the file out", r)
	}
	if x.encodes() != 0 {
		t.Errorf("%d encodes", x.encodes())
	}
	x.untouched(fileID, src, j.ID)
	x.noProbeFiles()
}

// A stored choice of the QSV probes before their fix ("qsv|..." in the
// report) is not reused: those probes measured misaligned frames.
func TestOldQSVChoiceNotReused(t *testing.T) {
	t.Parallel()
	enc := media.OptimizeEncoder{Mode: media.HWQSV, Quality: media.RateCQP}
	wins := []media.QWindow{{StartMs: 100_000, DurMs: 10_000, Bytes: 1}}
	j := Job{Params: Params{Kind: "video", Quality: "balanced"},
		Quality: &QualityReport{Tier: "balanced", Mode: media.RateCQP, Value: 16, Encoder: "qsv||cqp", ProbeWindows: wins}}
	if _, ok := reusedChoice(j, enc); ok {
		t.Error("an old QSV choice was reused")
	}
	j.Quality.Encoder = encoderKey(enc)
	if _, ok := reusedChoice(j, enc); !ok {
		t.Error("a choice of the fixed QSV probes was not reused")
	}
	if k := encoderKey(enc); k == "qsv||cqp" || !strings.HasPrefix(k, "qsv2|") {
		t.Errorf("encoderKey(qsv) = %q", k)
	}
}

// The packet scan's times are ffprobe's, which do not count from the file's
// start time: a transport stream that starts at 600 s is at 0 % there, not
// at a third of an 1800 s file.
func TestScanHalfStartTime(t *testing.T) {
	t.Parallel()
	var got []int
	at := scanHalf(func(pct int) { got = append(got, pct) }, 1_800_000, 0, 600)
	for _, sec := range []float64{600, 1500, 2400, 3000} {
		at(sec)
	}
	if want := []int{0, 25, 50, 50}; !slices.Equal(got, want) {
		t.Errorf("packets %v, want %v", got, want)
	}
	got = nil
	at = scanHalf(func(pct int) { got = append(got, pct) }, 1_800_000, 50, 0)
	at(900)
	if want := []int{75}; !slices.Equal(got, want) {
		t.Errorf("keyframes %v, want %v", got, want)
	}
	if scanHalf(nil, 1_800_000, 0, 0) != nil || scanHalf(func(int) {}, 0, 0, 0) != nil {
		t.Error("a scan with nobody told or no duration")
	}
}
