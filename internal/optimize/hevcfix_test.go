package optimize

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// traceOf is trace_headers' output of the encode: its stored sets, then
// its first packet's units.
func traceOf(stored, inband []string) string {
	var b strings.Builder
	line := func(s string) { b.WriteString("[trace_headers @ 0x6000012340] " + s + "\n") }
	unit := func(u string) {
		kind, height, _ := strings.Cut(u, "=")
		line(kind)
		if height != "" {
			line("141         pic_height_in_luma_samples    000010000111001 = " + height)
		}
	}
	line("Extradata")
	for _, u := range stored {
		unit(u)
	}
	line("Packet: 5980 bytes, key frame, pts 0, dts -83, duration 41.")
	for _, u := range inband {
		unit(u)
	}
	line("Slice Segment Header")
	return b.String()
}

var (
	storedSets = []string{"Video Parameter Set", "Sequence Parameter Set=1080", "Picture Parameter Set"}
	mesaSets   = []string{"Video Parameter Set", "Sequence Parameter Set=1088", "Picture Parameter Set"}
)

// partProbe is the fake's ffprobe of the encode: a 1920x1080 HEVC stream
// with the colour and side data given, an audio track and a subtitle.
func partProbe(width int, colour, sideData string) string {
	return `{"format":{"duration":"7200.400"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","width":` + strconv.Itoa(width) + `,"height":1080,` + colour +
		`"disposition":{"default":1,"forced":0}` + sideData + `},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"},"disposition":{"default":1}},
		{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"},"disposition":{"default":0}}]}`
}

const bt709 = `"color_primaries":"bt709","color_transfer":"bt709","color_space":"bt709","color_range":"tv","sample_aspect_ratio":"1:1","field_order":"progressive",`

// mismatched makes the encode the fake writes one whose in-band sets are
// not the stored ones (an AMD VAAPI encode), and says what the repaired
// one looks like.
func (x *wfx) mismatched(repaired []string) {
	x.fakeFile("trace-part.txt", traceOf(storedSets, mesaSets))
	x.fakeFile("trace-repaired.txt", traceOf(storedSets, repaired))
	x.fakeFile("probe-part.json", partProbe(1920, bt709, ""))
}

func (x *wfx) repairRuns() (enc, mux string) {
	for _, r := range x.runs() {
		switch {
		case strings.HasSuffix(r, " pipe:1"):
			enc = r
		case strings.Contains(r, "-i pipe:0"):
			mux = r
		}
	}
	return enc, mux
}

func TestRepairRunsOnMismatch(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.mismatched(storedSets)
	_, src, j := x.film("pass")
	x.cycle()

	got := x.job(j.ID)
	if got.State != StateDone {
		t.Fatalf("job %+v", got)
	}
	out := strings.TrimSuffix(src, ".mp4") + ".mkv"
	tmp := partName(out, j.ID)
	enc, mux := x.repairRuns()
	for _, want := range []string{"-map 0:0", "-f mpegts", "file:" + tmp,
		"-bsf:v hevc_metadata=width=1920:height=1080:colour_primaries=1:transfer_characteristics=1:matrix_coefficients=1:video_full_range_flag=0:sample_aspect_ratio=1/1 "} {
		if !strings.Contains(enc, want) {
			t.Errorf("writer %q lacks %q", enc, want)
		}
	}
	for _, want := range []string{"-map 0:v:0 -map 1:1 -map 1:2", "-bsf:0 filter_units=remove_types=35", "-disposition:0 default ",
		"-f matroska " + headerFixName(tmp)} {
		if !strings.Contains(mux, want) {
			t.Errorf("reader %q lacks %q", mux, want)
		}
	}
	// the repaired encode took the place of the source
	b, err := os.ReadFile(out)
	if err != nil || !strings.HasPrefix(string(b[:min(len(b), 16)]), "repaired") {
		t.Errorf("the swapped-in file is not the repaired one: %q %v", b[:min(len(b), 16)], err)
	}
	x.noTemp()
	// the check looked at the headers again, after the repair
	n := 0
	for _, r := range x.runs() {
		if strings.Contains(r, "trace_headers") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d looks at the headers, want 2 (after the encode, in the check)", n)
	}
}

func TestNoRepairWithoutInband(t *testing.T) {
	t.Parallel()
	for name, trace := range map[string]string{
		"libx265: stored only": "",
		"in-band, the same":    traceOf(storedSets, storedSets),
	} {
		t.Run(name, func(t *testing.T) {
			x := newWfx(t)
			x.settings(nil)
			if trace != "" {
				x.fakeFile("trace-part.txt", trace)
			}
			_, _, j := x.film("pass")
			x.cycle()
			if got := x.job(j.ID); got.State != StateDone {
				t.Fatalf("job %+v", got)
			}
			if enc, mux := x.repairRuns(); enc != "" || mux != "" {
				t.Errorf("repaired: %q %q", enc, mux)
			}
			x.noTemp()
		})
	}
}

func TestVerifyRefusesMismatch(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	// the repair runs and leaves the headers as they were
	x.mismatched(mesaSets)
	fileID, src, j := x.film("pass")
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateFailed || got.Reason != reasonVerify || got.Error != "stored HEVC headers differ from the stream's" {
		t.Fatalf("job %+v", got)
	}
	x.untouched(fileID, src, j.ID)
}

func TestRepairFailureCleansUp(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.mismatched(storedSets)
	x.fakeFile("repair-fail", "")
	fileID, src, j := x.film("pass")
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateFailed || got.Reason != reasonFFmpeg || !strings.Contains(got.Error, "writer failed") {
		t.Fatalf("job %+v", got)
	}
	x.untouched(fileID, src, j.ID)
}

// A crash during the repair leaves its temp file; Recover takes it with
// the encode's.
func TestRecoverRemovesHeaderRepair(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	fileID, src, j := x.film("pass")
	out := strings.TrimSuffix(src, ".mp4") + ".mkv"
	tmp := partName(out, j.ID)
	os.WriteFile(tmp, []byte("half"), 0o644)
	os.WriteFile(headerFixName(tmp), []byte("half"), 0o644)
	now := t0
	j.State, j.TmpPath, j.OutPath, j.StartedAt = StateRunning, tmp, out, &now
	if err := x.svc.Store.Set(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if err := x.w.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	x.untouched(fileID, src, j.ID)
}

// An encode that is not the size it was asked for is not repaired: the
// rebuilt headers would declare a size nobody checked.
func TestRepairRefusesUnexpectedSize(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.mismatched(storedSets)
	x.fakeFile("probe-part.json", partProbe(1904, bt709, ""))
	fileID, src, j := x.film("pass")
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateFailed || got.Reason != reasonVerify || got.Error != "the encode is 1904x1080, want 1920x1080" {
		t.Fatalf("job %+v", got)
	}
	if enc, mux := x.repairRuns(); enc != "" || mux != "" {
		t.Errorf("repaired: %q %q", enc, mux)
	}
	x.untouched(fileID, src, j.ID)
}

// A field the repair changes fails the job; the repaired file goes.
func TestRepairChangedField(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ field, after string }{
		{"color_primaries", strings.Replace(bt709, `"color_primaries":"bt709"`, `"color_primaries":"bt470bg"`, 1)},
		{"color_range", strings.Replace(bt709, `"color_range":"tv",`, ``, 1)},
		{"sample_aspect_ratio", strings.Replace(bt709, `"1:1"`, `"4:3"`, 1)},
	} {
		t.Run(c.field, func(t *testing.T) {
			x := newWfx(t)
			x.settings(nil)
			x.mismatched(storedSets)
			x.fakeFile("probe-repaired.json", partProbe(1920, c.after, ""))
			fileID, src, j := x.film("pass")
			x.cycle()
			got := x.job(j.ID)
			if got.State != StateFailed || got.Reason != reasonVerify || got.Error != "header repair changed "+c.field {
				t.Fatalf("job %+v", got)
			}
			x.untouched(fileID, src, j.ID)
		})
	}
}

const hdr10 = `"color_primaries":"bt2020","color_transfer":"smpte2084","color_space":"bt2020nc","color_range":"tv",`

// HDR metadata that lived in the container may be in the first frame's
// SEI after the repair (the check looks there too); lost from both, the job
// fails as hdr_lost.
func TestRepairHDRSideData(t *testing.T) {
	t.Parallel()
	stream := `,"side_data_list":[{"side_data_type":"Mastering display metadata"},{"side_data_type":"Content light level metadata"}]`
	frame := `{"frames":[{"side_data_list":[{"side_data_type":"Mastering display metadata"},{"side_data_type":"Content light level metadata"}]}]}`
	for name, c := range map[string]struct {
		afterFrames string
		state       string
		reason      string
	}{
		"kept in the SEI": {frame, StateFailed, ""},
		"light level lost": {`{"frames":[{"side_data_list":[{"side_data_type":"Mastering display metadata"}]}]}`,
			StateFailed, reasonHDRLost},
	} {
		t.Run(name, func(t *testing.T) {
			x := newWfx(t)
			x.settings(nil)
			x.mismatched(storedSets)
			x.fakeFile("probe-part.json", partProbe(1920, hdr10, stream))
			x.fakeFile("frames-part.json", frame)
			x.fakeFile("probe-repaired.json", partProbe(1920, hdr10, ""))
			x.fakeFile("frames-repaired.json", c.afterFrames)
			_, _, j := x.film("pass")
			x.cycle()
			got := x.job(j.ID)
			if c.reason == "" {
				// the repair passed; the check goes on (an SDR source's
				// encode that turned HDR fails there, not here)
				if got.Reason == reasonHDRLost || strings.HasPrefix(got.Error, "header repair") {
					t.Fatalf("job %+v", got)
				}
				if _, mux := x.repairRuns(); mux == "" {
					t.Fatal("not repaired")
				}
				return
			}
			if got.State != c.state || got.Reason != c.reason || got.Error != "header repair lost the content light level metadata" {
				t.Fatalf("job %+v", got)
			}
			x.noTemp()
		})
	}
}

// A job cancelled while its headers are repaired ends cancelled, with no
// temp file left.
func TestRepairCancelled(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	x.mismatched(storedSets)
	x.fakeFile("repair-sleep", "5000")
	fileID, src, j := x.film("pass")
	x.w.init()
	go func() {
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if _, mux := x.repairRuns(); mux != "" {
				x.w.Abort(j.ID)
				return
			}
		}
	}()
	start := time.Now()
	x.w.cycle(context.Background())
	if got := x.job(j.ID); got.State != StateCancelled {
		t.Fatalf("job %+v", got)
	}
	if time.Since(start) > 4*time.Second {
		t.Errorf("the repair was not stopped: %v", time.Since(start))
	}
	x.untouched(fileID, src, j.ID)
}

func TestIntendedSize(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ w, h, out, wantW, wantH int }{
		{1920, 1080, 1080, 1920, 1080}, {1920, 1080, 2160, 1920, 1080},
		{3840, 2160, 1080, 1920, 1080}, {1920, 800, 720, 1728, 720}, {1918, 1080, 720, 1278, 720}, {1920, 1080, 721, 1280, 720},
	} {
		pr := media.ProbeResult{Video: &media.VideoStream{Width: c.w, Height: c.h}}
		if w, h := intendedSize(pr, Decision{OutHeight: c.out}); w != c.wantW || h != c.wantH {
			t.Errorf("%dx%d to %d: %dx%d, want %dx%d", c.w, c.h, c.out, w, h, c.wantW, c.wantH)
		}
	}
}

// A cropped AMD encode: the stored sets, cropped as well as the in-band ones,
// say 1072 rows, the first frame 1080. The repair goes by the frame and
// rebuilds the stored sets at 1080.
func TestRepairGoesByTheDecodedSize(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.mismatched(storedSets)
	x.fakeFile("probe-part.json", strings.Replace(partProbe(1920, bt709, ""), `"height":1080`, `"height":1072`, 1))
	x.fakeFile("frames-part.json", `{"frames":[{"width":1920,"height":1080}]}`)
	x.fakeFile("probe-repaired.json", partProbe(1920, bt709, ""))
	_, _, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	if enc, _ := x.repairRuns(); !strings.Contains(enc, "hevc_metadata=width=1920:height=1080") {
		t.Errorf("writer %q", enc)
	}
}
