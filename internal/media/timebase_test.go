package media

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The software transcode (and a device copy) of a source with segments of
// two frame rates keeps the frame count about the source's: the encoder's
// time base is not the 90 kHz one the passthrough encodes use. Under the hls
// muxer's constant-rate sync that time base is the output's frame rate, and
// ffmpeg wrote 1.08 million frames for a source of 312. A guard against
// putting -enc_time_base on an encoder without -fps_mode passthrough.
func TestSoftwareHLSDoesNotMultiplyFrames(t *testing.T) {
	t.Parallel()
	ff := needFFmpeg(t)
	fp, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not on PATH")
	}
	if exec.Command(ff, "-hide_banner", "-h", "encoder=libx264").Run() != nil {
		t.Skip("no libx264")
	}
	dir := t.TempDir()
	run := func(args []string) {
		t.Helper()
		if out, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %v: %s", args, err, out)
		}
	}
	base := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
	part := func(name, rate string) string {
		p := filepath.Join(dir, name)
		run(append(slices.Clone(base), "-f", "lavfi", "-i", "testsrc2=size=320x180:rate="+rate+":duration=4", "-c:v", "libx264", "-bf", "3", "-g", "48", p))
		return p
	}
	a, b := part("a.mkv", "24000/1001"), part("b.mkv", "30000/1001")
	list := filepath.Join(dir, "list.txt")
	if err := os.WriteFile(list, []byte("file '"+a+"'\nfile '"+b+"'\nfile '"+a+"'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "src.mkv")
	run(append(slices.Clone(base), "-f", "concat", "-safe", "0", "-i", list, "-c", "copy", src))
	frames := func(files ...string) int {
		t.Helper()
		n := 0
		for _, f := range files {
			out, err := exec.Command(fp, "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pts_time", "-of", "csv=p=0", f).Output()
			if err != nil {
				t.Fatal(err)
			}
			n += len(strings.Fields(string(out)))
		}
		return n
	}
	want := frames(src)
	if want == 0 {
		t.Fatal("no frames in the source")
	}
	d := Decision{Mode: "transcode", VideoCodec: "h264", SourcePixFmt: "yuv420p", SourceHeight: 180, AudioIndex: -1}
	pl := DeviceCopyPlan{VideoCodec: "h264", SourcePixFmt: "yuv420p", SourceHeight: 180, AudioIndex: -1}
	for _, c := range []struct {
		name  string
		build func(out string) []string // the command writing into the directory out
		files func(out string) []string // what it wrote
	}{
		{"hls", func(out string) []string { return BuildArgs(HWNone, src, d, 0, out) },
			func(out string) []string { m, _ := filepath.Glob(filepath.Join(out, "seg*.ts")); return m }},
		{"device copy", func(out string) []string { return DeviceCopyArgs(HWNone, src, pl, filepath.Join(out, "x.mp4")) },
			func(out string) []string { return []string{filepath.Join(out, "x.mp4")} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := t.TempDir()
			run(c.build(out))
			// a constant-rate sync may drop frames of the faster part, never add
			if n := frames(c.files(out)...); n > want || n < want*8/10 {
				t.Errorf("%d frames out of a source of %d", n, want)
			}
		})
	}
}
