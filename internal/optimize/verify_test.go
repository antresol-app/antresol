package optimize

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// everyWindow is a packet list of one packet of size bytes at the start of
// every 10 s window of a two-hour film, except those of at (seconds) that
// are given their own size, and the start time 0.
func everyWindow(size int64, at map[int]int64) string {
	var b strings.Builder
	for s := 0; s < 7200; s += 10 {
		n := size
		if v, ok := at[s]; ok {
			n = v
		}
		b.WriteString(itoa(s) + ".000000," + itoa(s) + ".000000," + strconv.FormatInt(n, 10) + ",\n")
	}
	b.WriteString("0.000000\n")
	return b.String()
}

// resultMeasures are the measurements whose second input is the encode.
func (x *wfx) resultMeasures() []string {
	var out []string
	for _, r := range x.runs() {
		if strings.HasPrefix(r, "ffmpeg") && strings.Contains(r, "-filter_complex") && strings.Contains(r, ".optimize-") {
			out = append(out, r)
		}
	}
	return out
}

// The encode's first frame must decode at the size it declares and the size
// asked for: a padded picture that is not cropped fails verify, the source
// stays as it was.
func TestVerifyDecodedSize(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, size, part string
		ok               bool
		why              string
	}{
		{"as asked", "1920,1080", "", true, ""},
		{"padding not cropped", "1920,1088", "", false, "decodes at 1920x1088, want 1920x1080"},
		{"declared otherwise", "1920,1080", `{"index":0,"codec_type":"video","codec_name":"hevc","width":1440,"height":1080}`, false, "the stream declares 1440x1080"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newProbeFx(t)
			x.fakeFile("part-size.txt", c.size+"\n")
			if c.part != "" {
				x.fakeFile("probe-part.json", `{"format":{"duration":"7200.400"},"streams":[`+c.part+`,
					{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
					{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`)
			}
			fileID, src, j := x.film("pass")
			x.cycle()
			got := x.job(j.ID)
			if c.ok {
				if got.State != StateDone {
					t.Fatalf("job %+v; log %s", got, x.log)
				}
				n := 0
				for _, r := range x.runs() {
					if strings.Contains(r, "frame=width,height") && strings.Contains(r, ".optimize-") && strings.Contains(r, "-select_streams 0") {
						n++
					}
				}
				if n != 1 {
					t.Errorf("%d decoded size reads of the encode", n)
				}
				return
			}
			if got.State != StateFailed || got.Reason != reasonVerify || !strings.Contains(got.Error, c.why) {
				t.Fatalf("job %+v", got)
			}
			x.untouched(fileID, src, j.ID)
			x.noProbeFiles()
		})
	}
}

// No 30 s stretch of the encode (three windows, sliding by one) may be
// bigger than the source's by more than 4096 bytes and 15 % of the
// source's: a keyframe the encoder put across a window's edge passes, a
// stretch that grew within the tolerance passes with its growth in the
// report (maxSceneOver) and the log, no error text on the done job, a stretch that grew past it fails as
// scene_over_source (before any measurement), and black windows (under
// 64 KiB in the source) that grew pass.
func TestVerifySceneOverSource(t *testing.T) {
	t.Parallel()
	const win, res = 13_000_000, 12_000_000
	for _, c := range []struct {
		name      string
		src, part map[int]int64
		ok        bool
		why       string  // in the job's error, or in the log of a kept result
		over      float64 // the report's maxSceneOver, of a kept result
	}{
		// window 3000 alone is 1 MB over the source's: its keyframe moved
		// there from 3010
		{"keyframe across an edge", nil, map[int]int64{3000: win + 1_000_000, 3010: res - 2_000_000}, true, "", 0},
		// the stretch the probes did not see in the film the tolerance is
		// for: +11.8 %, the result smaller as a whole
		{"within the tolerance", nil, map[int]int64{2990: 14_534_000, 3000: 14_534_000, 3010: 14_534_000}, true,
			"3 stretches of 30 s are bigger than the source's within the 15 % allowed, the largest from 2990 s: 43602000 bytes, the source's 39000000 (+11.8 %)", .118},
		{"past the tolerance", nil, map[int]int64{2990: 15_080_000, 3000: 15_080_000, 3010: 15_080_000}, false,
			"by more than 15 %, the largest from 2990 s: 45240000 bytes, the source's 39000000 (+16.0 %)", 0},
		{"black windows", map[int]int64{3000: 14_000, 3010: 14_000, 3020: 14_000}, map[int]int64{3000: 61_000, 3010: 61_000, 3020: 61_000}, true, "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newProbeFx(t)
			x.fakeFile("packets-q.txt", everyWindow(win, c.src))
			x.fakeFile("packets-q-part.txt", everyWindow(res, c.part))
			fileID, src, j := x.film("pass")
			x.cycle()
			got := x.job(j.ID)
			if c.ok {
				if got.State != StateDone || got.Error != "" {
					t.Fatalf("job %+v; log %s", got, x.log)
				}
				if c.why != "" && !strings.Contains(x.log.String(), c.why) {
					t.Errorf("log has no %q: %s", c.why, x.log)
				}
				if got.Quality == nil || math.Abs(got.Quality.MaxSceneOver-c.over) > .0005 {
					t.Errorf("report %+v, want maxSceneOver %.3f", got.Quality, c.over)
				}
				return
			}
			// a verdict on the file: a remembered skip, its sizes in the error
			if got.State != StateSkipped || got.Reason != reasonSceneOverSource || x.skipReason(fileID) != reasonSceneOverSource ||
				!strings.Contains(got.Error, c.why) || !strings.Contains(got.Error, "the result is ") {
				t.Fatalf("job %+v; log %s", got, x.log)
			}
			if n := len(x.resultMeasures()); n != 0 {
				t.Errorf("%d measurements of an encode already refused", n)
			}
			x.untouched(fileID, src, j.ID)
			x.noProbeFiles()
		})
	}
}

// The slack of a stretch: 4096 bytes and 15 % of the source's sum, the
// quiet windows left out; a file shorter than three windows is one stretch.
// A stretch that grew past 4096 bytes is counted and measured within the
// tolerance too; the one that grew the most is named, of the ones over the
// tolerance when there are any. A growth under sceneFree is never over.
func TestScenesOver(t *testing.T) {
	t.Parallel()
	ws := func(b ...int64) []media.QWindow {
		var out []media.QWindow
		for i, n := range b {
			out = append(out, media.QWindow{StartMs: int64(i) * 10_000, DurMs: 10_000, Bytes: n})
		}
		return out
	}
	const m = 10_000_000
	for _, c := range []struct {
		name       string
		src, got   []media.QWindow
		over, grew int
		worst      int
		maxOver    float64
	}{
		{"at the tolerance", ws(m, m, m), ws(m, m, m+sizeSlack+3*m*15/100), 0, 1, 0, (sizeSlack + 3*m*.15) / (3 * m)},
		{"a byte over", ws(m, m, m), ws(m, m, m+sizeSlack+3*m*15/100+1), 1, 1, 0, (sizeSlack + 3*m*.15 + 1) / (3 * m)},
		{"within the slack", ws(m, m, m), ws(m, m, m+sizeSlack), 0, 0, -1, 0},
		{"quiet windows left out", ws(m, 1000, m, m), ws(m, 500_000, m, m), 0, 0, -1, 0},
		{"two windows, one stretch", ws(m, m), ws(m+m/2, m/2), 0, 0, -1, 0},
		{"grew in the middle", ws(m, m, m, m, m), ws(m, m, 2*m, m, m), 3, 3, 0, 1.0 / 3},
		{"the largest named", ws(m, m, m, m), ws(m, m, m+m*12/100, m+m*30/100), 0, 2, 1, .42 / 3},
		// a small stretch grew 16.5 % and is within (the slack is 2 % of
		// it), a big one grew 15.5 % and is over: the one over is named
		{"the largest over named", ws(70_000, 70_000, 70_000, 1000, 1000, m, m, m),
			ws(81_550, 81_550, 81_550, 500, 500, 11_550_000, 11_550_000, 11_550_000), 3, 6, 3, .155},
		// end titles: a third more of next to nothing is within
		{"grew by next to nothing", ws(178_000, 178_000, 178_000), ws(242_000, 242_000, 242_000), 0, 1, 0, 64.0 / 178},
		{"at the free growth", ws(m/10, m/10, m/10), ws(m/10, m/10, m/10+sceneFree), 0, 1, 0, float64(sceneFree) / (3 * m / 10)},
		{"a byte past the free growth", ws(m/10, m/10, m/10), ws(m/10, m/10, m/10+sceneFree+1), 1, 1, 0, float64(sceneFree+1) / (3 * m / 10)},
	} {
		got := scenesOver(c.src, c.got)
		if got.over != c.over || got.grew != c.grew || got.worst != c.worst || math.Abs(got.maxOver-c.maxOver) > 1e-9 {
			t.Errorf("%s: %+v, want over %d, grew %d, worst %d, maxOver %.6f", c.name, got, c.over, c.grew, c.worst, c.maxOver)
		}
	}
}

// The probe windows are measured on the encode at their own times: below
// the tier's floor (SSIM, or the lift of a dark window) the job fails as
// quality, the source stays; the job's report is the encode's, the probes'
// encoder kept in it.
func TestVerifyQualityFloor(t *testing.T) {
	t.Parallel()
	const win = 13_000_000
	for _, c := range []struct {
		name   string
		result map[string]float64 // the encode's measurement, nil the default
		ok     bool
	}{
		{"meets", nil, true},
		{"ssim under", map[string]float64{"ssim": .975, "lift": .99}, false},
		{"dark lift under", map[string]float64{"ssim": .99, "lift": .955}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newProbeFx(t)
			x.vaapi()
			// 23.976 fps: every window is read from between the two frames
			// around its start (3000.018 s for the dark one), by the probes
			// and by the check alike
			x.probe.Video.FrameRate = 24000.0 / 1001
			x.probe.Video.Rate = media.Rational{Num: 24000, Den: 1001}
			// the probes pass up to 26; the encode's own scores beside theirs
			m := map[string]map[string]float64{}
			for v := 14; v <= 36; v++ {
				s := .99
				if v > 26 {
					s = .95
				}
				m[itoa(v)] = map[string]float64{"ssim": s, "lift": s}
			}
			if c.result != nil {
				m["result"] = c.result
			}
			b, _ := json.Marshal(m)
			x.fakeFile("scores.json", string(b))
			x.fakeFile("packets-q.txt", everyWindow(win, nil))
			x.fakeFile("packets-q-part.txt", everyWindow(win/4, nil))
			// the window at 3000 s is dark
			x.fakeFile("luma.txt", "[Parsed_metadata_3 @ 0x1] frame:0 pts:0 pts_time:3001\n[Parsed_metadata_3 @ 0x1] lavfi.signalstats.YAVG=30\n")
			fileID, src, j := x.film("pass")
			x.cycle()
			got := x.job(j.ID)
			q := got.Quality
			if q == nil || q.Value != 26 || q.Encoder != encoderKey(x.w.optimizeEncoder()) || q.Windows < 2 || q.SrcVideoBytes != 720*win {
				t.Fatalf("job %+v quality %+v; log %s", got, q, x.log)
			}
			ms := x.resultMeasures()
			if len(ms) == 0 {
				t.Fatalf("the encode was not measured; runs %q", x.runs())
			}
			// the dark window, from between two frames on both sides,
			// with its lift
			dark := false
			for _, m := range ms {
				if strings.Count(m, "-ss 3000.018 ") == 2 && strings.Contains(m, "lift.log") {
					dark = true
				}
			}
			if !dark {
				t.Errorf("the dark window not measured on the encode: %q", ms)
			}
			// its probes: the encode cut and the source measured from there
			cut, ref := false, false
			for _, r := range x.runs() {
				switch {
				case !strings.Contains(r, probeMarker):
				case strings.Contains(r, "-filter_complex") && strings.Count(r, "-ss 3000.018 ") == 1 && strings.Contains(r, "-ss 0.000 "):
					ref = true
				case strings.Contains(r, "-f matroska") && strings.Contains(r, "-ss 3000.018 "):
					cut = true
				}
			}
			if !cut || !ref {
				t.Errorf("the dark window's probes not from 3000.018 s: cut %v, measured %v", cut, ref)
			}
			if c.ok {
				if got.State != StateDone || q.SSIM < .989 {
					t.Fatalf("job %+v quality %+v; log %s", got, q, x.log)
				}
				x.noProbeFiles()
				return
			}
			if got.State != StateSkipped || got.Reason != reasonQuality || x.skipReason(fileID) != reasonQuality || !strings.Contains(got.Error, "floor") {
				t.Fatalf("job %+v; log %s", got, x.log)
			}
			switch c.name {
			case "ssim under":
				if math.Abs(q.WorstSSIM-.975) > 1e-9 {
					t.Errorf("report %+v", q)
				}
			case "dark lift under":
				if math.Abs(q.WorstLift-.955) > 1e-9 || math.Abs(q.WorstSSIM-.99) > 1e-9 {
					t.Errorf("report %+v", q)
				}
			}
			x.untouched(fileID, src, j.ID)
			x.noProbeFiles()
		})
	}
}

// A job encoded at the choice of its probes before (queued again after them)
// has no windows in memory: verify measures the encode on the windows the
// probes measured, kept in the report, and counts the source's packets
// again; no keyframe luma scan.
func TestVerifyReusedChoiceUsesStoredWindows(t *testing.T) {
	t.Parallel()
	x := newProbeFx(t)
	_, _, j := x.film("pass")
	enc := x.w.optimizeEncoder()
	j.Quality = &QualityReport{Tier: "balanced", Mode: enc.QualityMode(), Value: 24, Windows: 1, SSIM: .5, Encoder: encoderKey(enc),
		ProbeWindows: []media.QWindow{{StartMs: 1_230_000, DurMs: 10_000, Bytes: 1000, Kind: media.QKindNormal}}}
	j.EstAfter = gib
	if err := x.svc.Store.Set(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateDone || got.Quality == nil || got.Quality.Value != 24 || got.Quality.SSIM < .989 || got.Quality.Encoder != encoderKey(enc) ||
		got.Quality.Windows != 1 || !reflect.DeepEqual(got.Quality.ProbeWindows, j.Quality.ProbeWindows) {
		t.Fatalf("job %+v quality %+v; log %s", got, got.Quality, x.log)
	}
	if probes, _ := x.probeRuns(); len(probes) != 0 {
		t.Errorf("probed again: %d", len(probes))
	}
	luma := 0
	for _, r := range x.runs() {
		if strings.Contains(r, "-skip_frame nokey") {
			luma++
		}
	}
	ms := x.resultMeasures()
	if luma != 0 || len(ms) != 1 || !strings.Contains(ms[0], "-ss 1230.") {
		t.Errorf("%d luma runs, measurements of the encode %q", luma, ms)
	}
	x.noProbeFiles()
}

// A choice kept without the windows its probes measured (an earlier build's
// report) is not encoded at: the job probes again.
func TestReusedChoiceWithoutWindowsProbesAgain(t *testing.T) {
	t.Parallel()
	x := newProbeFx(t)
	x.vaapi()
	x.scores(26, valueRange(14, 36)...)
	_, _, j := x.film("pass")
	enc := x.w.optimizeEncoder()
	j.Quality = &QualityReport{Tier: "balanced", Mode: enc.QualityMode(), Value: 20, Windows: 1, SSIM: .99, Encoder: encoderKey(enc),
		LiftRefs: LiftRefs{3_000_000: .99}}
	j.EstAfter = gib
	if err := x.svc.Store.Set(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateDone || got.Quality == nil || got.Quality.Value != 26 || len(got.Quality.ProbeWindows) == 0 {
		t.Fatalf("job %+v quality %+v; log %s", got, got.Quality, x.log)
	}
	if probes, _ := x.probeRuns(); len(probes) == 0 {
		t.Error("not probed again")
	}
}

// A choice encoded at again holds the result's dark windows to the lift refs
// its probes kept, on the windows its probes measured: no encode at the best
// end, and a lift under the absolute floor passes when it is within the
// tier's delta of the ref. The luma of this build would pick another dark
// window (at 5000 s); the stored one at 3000 s is measured all the same.
func TestVerifyReusedChoiceKeepsLiftRefs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		refs LiftRefs
		ok   bool
	}{
		// balanced: .95 - .020 = .93 <= the result's .935, under .965
		{"within the ref", LiftRefs{3_000_000: .95}, true},
		// .97 - .020 = .95, less the slack .945 > .935
		{"too far under the ref", LiftRefs{3_000_000: .97}, false},
		{"no ref kept", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newProbeFx(t)
			x.fakeFile("scores.json", `{"result":{"SSIM":0.99,"Lift":0.935}}`)
			x.fakeFile("packets-q.txt", everyWindow(1_000_000, nil))
			x.fakeFile("packets-q-part.txt", everyWindow(250_000, nil))
			// what this build's luma would call dark: 5000 s
			x.fakeFile("luma.txt", "[Parsed_metadata_3 @ 0x1] frame:0 pts:0 pts_time:5001\n[Parsed_metadata_3 @ 0x1] lavfi.signalstats.YAVG=30\n")
			fileID, src, j := x.film("pass")
			enc := x.w.optimizeEncoder()
			wins := []media.QWindow{
				{StartMs: 1_000_000, DurMs: 10_000, Bytes: 1_000_000, Kind: media.QKindHeavy},
				{StartMs: 3_000_000, DurMs: 10_000, Bytes: 1_000_000, Kind: media.QKindDark, Luma: 30},
			}
			j.Quality = &QualityReport{Tier: "balanced", Mode: enc.QualityMode(), Value: 24, Windows: 2, SSIM: .99,
				Encoder: encoderKey(enc), LiftRefs: c.refs, ProbeWindows: wins}
			j.EstAfter = gib
			if err := x.svc.Store.Set(context.Background(), j); err != nil {
				t.Fatal(err)
			}
			x.cycle()
			got := x.job(j.ID)
			if probes, _ := x.probeRuns(); len(probes) != 0 {
				t.Errorf("probed again: %d", len(probes))
			}
			lift := false
			for _, m := range x.resultMeasures() {
				if strings.Contains(m, "-ss 5000.") {
					t.Errorf("this build's dark window measured: %q", m)
				}
				if strings.Contains(m, "-ss 3000.") && strings.Contains(m, "lift.log") {
					lift = true
				}
			}
			if !lift {
				t.Errorf("the stored dark window's lift not measured on the encode: %q", x.resultMeasures())
			}
			q := got.Quality
			if q == nil || math.Abs(q.WorstLift-.935) > 1e-9 || !reflect.DeepEqual(q.LiftRefs, c.refs) || q.Windows != 2 {
				t.Fatalf("quality %+v", q)
			}
			if c.ok {
				if got.State != StateDone {
					t.Fatalf("job %+v; log %s", got, x.log)
				}
				return
			}
			if got.State != StateSkipped || got.Reason != reasonQuality {
				t.Fatalf("job %+v; log %s", got, x.log)
			}
			x.untouched(fileID, src, j.ID)
		})
	}
}

// The seek point of every 10 s start of a three-hour film at the NTSC
// rates lies strictly between two frames, at least 0.4 of a frame from
// each; with no rate, or one that is not a film's, it is the start.
func TestSeekMs(t *testing.T) {
	t.Parallel()
	for _, r := range []media.Rational{{Num: 24000, Den: 1001}, {Num: 30000, Den: 1001}, {Num: 60000, Den: 1001}, {Num: 24, Den: 1}, {Num: 25, Den: 1}} {
		v := media.VideoStream{Rate: r}
		for start := int64(0); start <= 3*3600_000; start += 10_000 {
			at := seekMs(v, start)
			// in units of 1/(1000 num) s a frame is 1000 den long and the
			// seek point at*num; rem is how far past a frame it lies
			frame, pos := 1000*r.Den, at*r.Num
			rem := pos % frame
			if 10*rem < 4*frame || 10*rem > 6*frame {
				t.Fatalf("%d/%d at %d ms: seek %d ms is %.3f of a frame past one", r.Num, r.Den, start, at, float64(rem)/float64(frame))
			}
			// the frame before it is the one at or before the start
			if k, k0 := pos/frame, start*r.Num/frame; k != k0 {
				t.Fatalf("%d/%d at %d ms: seek %d ms after frame %d, the start's is %d", r.Num, r.Den, start, at, k, k0)
			}
		}
	}
	for _, r := range []media.Rational{{}, {Num: 1000, Den: 1}, {Num: 1, Den: 2}} {
		if got := seekMs(media.VideoStream{Rate: r}, 250_000); got != 250_000 {
			t.Errorf("%+v: %d", r, got)
		}
	}
}

// On a real ffmpeg: a 23.976 fps MP4 source (1/24000 time base) and a
// Matroska copy of its very frames (1 ms), measured at window starts on the
// 10 s grid and off it. At 250 s and 730 s a frame lies within half a
// millisecond before the start or the start plus half a frame: kept in one
// file, dropped in the other, so read from either point the two pair
// neighbour frames. From between the two frames around the start they pair
// the same ones, and the likeness is that of identical pictures.
func TestMeasureRemuxIdentical(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("no ffprobe")
	}
	dir := t.TempDir()
	src, res := filepath.Join(dir, "src.mp4"), filepath.Join(dir, "res.mkv")
	for _, args := range [][]string{
		{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x120:rate=24000/1001", "-t", "745", "-c:v", "libx264", "-preset", "ultrafast",
			"-g", "48", "-pix_fmt", "yuv420p", "-video_track_timescale", "24000", src},
		{"-v", "error", "-i", src, "-c", "copy", res},
	} {
		if out, err := exec.Command(ffmpeg, append([]string{"-y", "-nostdin"}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("ffmpeg cannot make the files: %v: %s", err, out)
		}
	}
	w := &Worker{FFmpeg: ffmpeg, FFprobe: ffprobe, TmpDir: t.TempDir(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	w.init()
	w.stall = time.Minute
	pr, err := w.Probe(context.Background(), src)
	if err != nil || pr.Video == nil {
		t.Fatalf("probe %+v %v", pr, err)
	}
	if pr.Video.Rate != (media.Rational{Num: 24000, Den: 1001}) {
		t.Fatalf("rate %+v", pr.Video.Rate)
	}
	measure := func(at int64) media.QScore {
		s, err := w.measure(context.Background(), func() bool { return false }, media.MeasureSpec{
			Ref: src, RefStartMs: at, DurMs: 2000, RefStream: pr.Video.Index, Dist: res, DistStartMs: at, DistStream: 0,
			OutW: 160, OutH: 120, StatsDir: filepath.Join(w.TmpDir, strconv.FormatInt(at, 10))})
		if err != nil {
			t.Fatalf("measure at %d ms: %v", at, err)
		}
		return s
	}
	for _, start := range []int64{250_000, 300_000, 500_000, 730_000, 5047} {
		at := seekMs(*pr.Video, start)
		s := measure(at)
		if s.SSIM <= .999 || s.Frames < 40 {
			t.Errorf("window at %d ms, read from %d ms: %+v, want the same frames", start, at, s)
		}
		t.Logf("window at %d ms: read from the start SSIM %.4f, from start + 21 ms %.4f, from %d ms %.4f",
			start, measure(start).SSIM, measure(start+21).SSIM, at, s.SSIM)
	}
}
