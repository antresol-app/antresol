package optimize

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A file whose frame rate changes midway (24000/1001, then 30000/1001: a
// cut of two sources, like many web releases) decodes cleanly, yet the
// null muxer of a seek-decode warns of a "non monotonically increasing
// dts": the frames come closer together than the stream's declared rate,
// and their timestamps round to the same tick. The warning is the muxer's,
// not a decode error: the check passes on the source and on its HEVC encode.
func TestDecodeCheckIgnoresNullMuxerDTS(t *testing.T) {
	t.Parallel()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	if exec.Command(ff, "-hide_banner", "-h", "encoder=libx265").Run() != nil {
		t.Skip("no libx265")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(ff, append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %v: %s", args, err, out)
		}
	}
	part := func(name, rate string) string {
		p := filepath.Join(dir, name)
		run("-f", "lavfi", "-i", "testsrc2=size=320x180:rate="+rate+":duration=6", "-c:v", "libx264", "-bf", "3", "-g", "48", p)
		return p
	}
	a, b := part("a.mkv", "24000/1001"), part("b.mkv", "30000/1001")
	list := filepath.Join(dir, "list.txt")
	if err := os.WriteFile(list, []byte("file '"+a+"'\nfile '"+b+"'\nfile '"+a+"'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "src.mkv")
	run("-f", "concat", "-safe", "0", "-i", list, "-c", "copy", src)
	enc := filepath.Join(dir, "enc.mkv")
	run("-i", src, "-map", "0", "-c", "copy", "-c:v:0", "libx265", "-preset", "ultrafast", "-b:v", "300k", "-x265-params", "log-level=error", enc)

	w := &Worker{FFmpeg: ff}
	w.init()
	hold := func() bool { return false }
	for _, p := range []string{src, enc} {
		for _, at := range []float64{1, 8, 14} { // the start, the faster part, the end
			if err := w.decodeCheck(context.Background(), hold, p, at); err != nil {
				t.Errorf("%s at %v s: %v", filepath.Base(p), at, err)
			}
		}
	}
}

// Only the null muxer's dts warning is let through: anything else on
// stderr, beside it or alone, is a broken file.
func TestDecodeCheckStderr(t *testing.T) {
	t.Parallel()
	const dts = "[null @ 0x5cc87e402f00] Application provided invalid, non monotonically increasing dts to muxer in stream 0: 4 >= 4\n"
	for _, c := range []struct {
		name, stderr string
		ok           bool
	}{
		{"nothing", "", true},
		{"dts warnings only", dts + dts + dts, true},
		{"a decode error among them", dts + "[hevc @ 0x1] Invalid NAL unit size\n" + dts, false},
		{"a decode error alone", "[hevc @ 0x1] Invalid NAL unit size\n", false},
		{"another stream's dts", "[matroska @ 0x1] Application provided invalid, non monotonically increasing dts to muxer in stream 0: 4 >= 4\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newWfx(t)
			x.w.init()
			x.fakeFile("decode-err", c.stderr)
			err := x.w.decodeCheck(context.Background(), func() bool { return false }, filepath.Join(x.dir, "x.mkv"), 10)
			if (err == nil) != c.ok {
				t.Fatalf("err %v, want ok %v", err, c.ok)
			}
		})
	}
}
