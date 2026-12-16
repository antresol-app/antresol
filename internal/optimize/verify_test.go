package optimize

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"os/exec"
	"path/filepath"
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
// bigger than the source's by more than 4096 bytes and 1 % of the source's:
// a keyframe the encoder put across a window's edge passes, a stretch that
// really grew fails as scene_over_source (before any measurement), and black
// windows (under 64 KiB in the source) that grew pass.
func TestVerifySceneOverSource(t *testing.T) {
	const win, res = 13_000_000, 12_000_000
	for _, c := range []struct {
		name      string
		src, part map[int]int64
		ok        bool
		why       string
	}{
		// window 3000 alone is 1 MB over the source's: its keyframe moved
		// there from 3010
		{"keyframe across an edge", nil, map[int]int64{3000: win + 1_000_000, 3010: res - 2_000_000}, true, ""},
		{"a fatter stretch", nil, map[int]int64{2990: 13_200_000, 3000: 13_200_000, 3010: 13_200_000}, false, "the first from 2990 s"},
		{"black windows", map[int]int64{3000: 14_000, 3010: 14_000, 3020: 14_000}, map[int]int64{3000: 61_000, 3010: 61_000, 3020: 61_000}, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newProbeFx(t)
			x.fakeFile("packets-q.txt", everyWindow(win, c.src))
			x.fakeFile("packets-q-part.txt", everyWindow(res, c.part))
			fileID, src, j := x.film("pass")
			x.cycle()
			got := x.job(j.ID)
			if c.ok {
				if got.State != StateDone {
					t.Fatalf("job %+v; log %s", got, x.log)
				}
				return
			}
			if got.State != StateFailed || got.Reason != reasonSceneOverSource || x.skipReason(fileID) != reasonSceneOverSource ||
				!strings.Contains(got.Error, c.why) {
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

// The slack of a stretch: 4096 bytes and 1 % of the source's sum, the quiet
// windows left out; a file shorter than three windows is one stretch.
func TestScenesOver(t *testing.T) {
	ws := func(b ...int64) []media.QWindow {
		var out []media.QWindow
		for i, n := range b {
			out = append(out, media.QWindow{StartMs: int64(i) * 10_000, DurMs: 10_000, Bytes: n})
		}
		return out
	}
	const m = 1_000_000
	for _, c := range []struct {
		name     string
		src, got []media.QWindow
		over     int
	}{
		{"at the slack", ws(m, m, m), ws(m, m, m+sizeSlack+3*m/100), 0},
		{"a byte over", ws(m, m, m), ws(m, m, m+sizeSlack+3*m/100+1), 1},
		{"quiet windows left out", ws(m, 1000, m, m), ws(m, 500_000, m, m), 0},
		{"two windows, one stretch", ws(m, m), ws(m+m/2, m/2), 0},
		{"grew in the middle", ws(m, m, m, m, m), ws(m, m, 2*m, m, m), 3},
	} {
		if over, _, _, _ := scenesOver(c.src, c.got); over != c.over {
			t.Errorf("%s: %d over, want %d", c.name, over, c.over)
		}
	}
}

// The probe windows are measured on the encode at their own times: below
// the tier's floor (SSIM, or the lift of a dark window) the job fails as
// quality, the source stays; the job's report is the encode's, the probes'
// encoder kept in it.
func TestVerifyQualityFloor(t *testing.T) {
	const win = 13_000_000
	for _, c := range []struct {
		name   string
		result map[string]float64 // the encode's measurement, nil the default
		ok     bool
	}{
		{"meets", nil, true},
		{"ssim under", map[string]float64{"ssim": .975, "lift": .99}, false},
		{"dark lift under", map[string]float64{"ssim": .99, "lift": .96}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newProbeFx(t)
			x.vaapi()
			// 23.976 fps: every window is read from 21 ms (half a frame)
			// past its start, by the probes and by the check alike
			x.probe.Video.FrameRate = 24000.0 / 1001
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
			// the dark window, half a frame past its start on both sides,
			// with its lift
			dark := false
			for _, m := range ms {
				if strings.Count(m, "-ss 3000.021 ") == 2 && strings.Contains(m, "lift.log") {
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
				case strings.Contains(r, "-filter_complex") && strings.Count(r, "-ss 3000.021 ") == 1 && strings.Contains(r, "-ss 0.000 "):
					ref = true
				case strings.Contains(r, "-f matroska") && strings.Contains(r, "-ss 3000.021 "):
					cut = true
				}
			}
			if !cut || !ref {
				t.Errorf("the dark window's probes not from 3000.021 s: cut %v, measured %v", cut, ref)
			}
			if c.ok {
				if got.State != StateDone || q.SSIM < .989 {
					t.Fatalf("job %+v quality %+v; log %s", got, q, x.log)
				}
				x.noProbeFiles()
				return
			}
			if got.State != StateFailed || got.Reason != reasonQuality || x.skipReason(fileID) != reasonQuality {
				t.Fatalf("job %+v; log %s", got, x.log)
			}
			switch c.name {
			case "ssim under":
				if math.Abs(q.WorstSSIM-.975) > 1e-9 {
					t.Errorf("report %+v", q)
				}
			case "dark lift under":
				if math.Abs(q.WorstLift-.96) > 1e-9 || math.Abs(q.WorstSSIM-.99) > 1e-9 {
					t.Errorf("report %+v", q)
				}
			}
			x.untouched(fileID, src, j.ID)
			x.noProbeFiles()
		})
	}
}

// A job encoded at the choice of its probes before (queued again after them)
// has no windows in memory: verify finds them again from the source and
// measures the encode on them.
func TestVerifyReusedChoiceFindsWindows(t *testing.T) {
	x := newProbeFx(t)
	_, _, j := x.film("pass")
	enc := x.w.optimizeEncoder()
	j.Quality = &QualityReport{Tier: "balanced", Mode: enc.QualityMode(), Value: 24, Windows: 1, SSIM: .5, Encoder: encoderKey(enc)}
	j.EstAfter = gib
	if err := x.svc.Store.Set(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateDone || got.Quality == nil || got.Quality.Value != 24 || got.Quality.SSIM < .989 || got.Quality.Encoder != encoderKey(enc) {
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
	if luma != 1 || len(x.resultMeasures()) == 0 {
		t.Errorf("%d luma runs, %d measurements of the encode", luma, len(x.resultMeasures()))
	}
	x.noProbeFiles()
}

// Half a frame by the average rate, r_frame_rate when that is unknown, none
// when neither is a film's.
func TestSeekOffset(t *testing.T) {
	for _, c := range []struct {
		avg, r float64
		want   int64
	}{{24000.0 / 1001, 0, 21}, {25, 50, 20}, {0, 30, 17}, {0, 0, 0}, {0, 1000, 0}, {60, 0, 8}} {
		if got := seekOffsetMs(media.VideoStream{FrameRate: c.avg, RFrameRate: c.r}); got != c.want {
			t.Errorf("%v/%v: %d, want %d", c.avg, c.r, got, c.want)
		}
	}
}

// On a real ffmpeg: an MP4 source (1/24000 time base) and a Matroska copy of
// its very frames (1 ms), measured at a window start a frame lies just
// before. The MP4's frame at 5046.708 ms is before 5047 and the Matroska's,
// rounded to 5047, is not: seeked to the start itself the two would pair
// neighbour frames. From half a frame past it they pair the same ones and
// the likeness is that of identical pictures.
func TestMeasureRemuxIdentical(t *testing.T) {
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
		{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24000/1001", "-t", "8", "-c:v", "libx264", "-g", "48",
			"-pix_fmt", "yuv420p", "-video_track_timescale", "24000", src},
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
	off := seekOffsetMs(*pr.Video)
	if off != 21 {
		t.Fatalf("offset %d ms, frame rate %v", off, pr.Video.FrameRate)
	}
	measure := func(at int64) media.QScore {
		s, err := w.measure(context.Background(), func() bool { return false }, media.MeasureSpec{
			Ref: src, RefStartMs: at, DurMs: 2000, RefStream: pr.Video.Index, Dist: res, DistStartMs: at, DistStream: 0,
			OutW: 320, OutH: 240, StatsDir: filepath.Join(w.TmpDir, strconv.FormatInt(at, 10))})
		if err != nil {
			t.Fatalf("measure at %d ms: %v", at, err)
		}
		return s
	}
	const start = 5047
	s := measure(start + off)
	if s.SSIM <= .999 || s.Frames < 40 {
		t.Errorf("from half a frame past %d ms: %+v, want the same frames", start, s)
	}
	t.Logf("seeked to the start itself: SSIM %.4f; half a frame past it: %.4f", measure(start).SSIM, s.SSIM)
}
