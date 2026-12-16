package optimize

import (
	"context"
	"os"
	"strings"
	"testing"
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

// mismatched makes the encode the fake writes one whose in-band sets are
// not the stored ones (an AMD VAAPI encode), and says what the repaired
// one looks like.
func (x *wfx) mismatched(repaired []string) {
	x.fakeFile("trace-part.txt", traceOf(storedSets, mesaSets))
	x.fakeFile("trace-repaired.txt", traceOf(storedSets, repaired))
	x.fakeFile("probe-part.json", `{"format":{"duration":"7200.400"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","width":1920,"height":1080,"disposition":{"default":1,"forced":0}},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"},"disposition":{"default":1}},
		{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"},"disposition":{"default":0}}]}`)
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
	for _, want := range []string{"-map 0:0", "-bsf:v hevc_metadata=width=1920:height=1080", "-f mpegts", "file:" + tmp} {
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
