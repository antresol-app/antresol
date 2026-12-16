package optimize

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"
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

// A 10 s window of the encode bigger than the source's same window by more
// than 4096 bytes fails the job as scene_over_source; 4096 more is let
// through.
func TestVerifySceneOverSource(t *testing.T) {
	const win = 13_000_000
	for _, c := range []struct {
		name string
		more int64
		ok   bool
	}{{"4096 more", sizeSlack, true}, {"4097 more", sizeSlack + 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			x := newProbeFx(t)
			x.fakeFile("packets-q.txt", everyWindow(win, nil))
			x.fakeFile("packets-q-part.txt", everyWindow(win/4, map[int]int64{3000: win + c.more}))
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
				!strings.Contains(got.Error, "at 3000 s") {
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
			// the dark window, at its own time on both sides, with its lift
			dark := false
			for _, m := range ms {
				if strings.Count(m, "-ss 3000") == 2 && strings.Contains(m, "lift.log") {
					dark = true
				}
			}
			if !dark {
				t.Errorf("the dark window not measured on the encode: %q", ms)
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
