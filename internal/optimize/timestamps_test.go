package optimize

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/media"
)

func TestCountCollisions(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, out          string
		collisions, frames int
	}{
		{"nothing", "", 0, 0},
		{"in order", "0\n42\n83\n125\n", 0, 4},
		// packets come in decode order: a B-frame's pts is out of order and
		// still its own
		{"reordered", "0\n125\n42\n83\n250\n167\n208\n", 0, 7},
		{"one pair", "0\n42\n42\n83\n", 1, 4},
		{"a pair out of order", "0\n125\n83\n83\n42\n", 1, 5},
		{"three on one tick", "0\n42\n42\n42\n83\n", 2, 5},
		{"two pairs", "0\n0\n42\n83\n83\n", 2, 5},
		{"no pts is no frame", "0\nN/A\nN/A\n42\n", 0, 2},
		{"windows line ends, blanks", "0\r\n\r\n42\r\n42\r\n", 1, 3},
		{"negative pts of a start offset", "-84\n-42\n-42\n0\n", 1, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			if n, frames := countCollisions([]byte(c.out)); n != c.collisions || frames != c.frames {
				t.Errorf("%d collisions of %d frames, want %d of %d", n, frames, c.collisions, c.frames)
			}
		})
	}
}

// The check's ffprobe of the encode (and, when the encode has collisions, of
// the source) is asked for the packet timestamps of the main video stream.
func TestWorkerTimestampCollisions(t *testing.T) {
	t.Parallel()
	const (
		clean = "0\n42\n83\n125\n"
		stuck = "0\n42\n42\n83\n125\n125\n" // 2 collisions
	)
	for _, c := range []struct {
		name, src, part string
		fails           bool
		detail          []string
		scansSource     bool
	}{
		{"clean encode", clean, clean, false, nil, false},
		{"encode collapses the frames", clean, stuck, true, []string{"2 of 6", "share a timestamp", "source has none"}, true},
		{"source had them too, encode keeps them", stuck, stuck, false, nil, true},
		{"source had more", stuck, "0\n42\n42\n83\n", false, nil, true},
		{"encode adds some to a source's", "0\n42\n42\n83\n", stuck, true, []string{"2 of 6", "source has 1"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newWfx(t)
			x.settings(nil)
			x.fakeFile("packets-src.txt", c.src)
			x.fakeFile("packets-part.txt", c.part)
			fileID, src, j := x.film("pass")
			x.cycle()
			got := x.job(j.ID)
			if c.fails {
				if got.State != StateFailed || x.skipReason(fileID) != "verify" {
					t.Fatalf("job %+v", got)
				}
				for _, w := range c.detail {
					if !strings.Contains(got.Error, w) {
						t.Errorf("error %q lacks %q", got.Error, w)
					}
				}
				x.untouched(fileID, src, j.ID)
			} else if got.State != StateDone {
				t.Fatalf("job %+v: %s", got, x.log)
			}
			// the main video stream (output index 0; the source's data
			// stream 3 is left out of the encode), the encode first
			var scans []string
			for _, r := range x.runs() {
				if strings.Contains(r, "packet=pts") && !strings.Contains(r, "packet=pts_time") {
					scans = append(scans, r)
				}
			}
			want := 1
			if c.scansSource {
				want = 2
			}
			if len(scans) != want || !strings.Contains(scans[0], "-select_streams 0") || !strings.Contains(scans[0], ".optimize-") ||
				want == 2 && (!strings.Contains(scans[1], "-select_streams 0") || strings.Contains(scans[1], ".optimize-")) {
				t.Errorf("packet scans %q", scans)
			}
		})
	}
}

// The stream asked for is the main video's in the file looked at: a cover
// picture before it moves it, and so does a data stream of the source, which
// the encode leaves out.
func TestWorkerTimestampCollisionsStreamIndex(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	// a cover (0), the film (1), audio (2), a data stream (3): the encode
	// has the cover, the film and the audio
	x.probe.Video.Index = 1
	x.fakeFile("probe-src.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"mjpeg","height":600},
		{"index":1,"codec_type":"video","codec_name":"h264","height":1080},
		{"index":2,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":3,"codec_type":"data","codec_name":"bin_data"}]}`)
	x.fakeFile("probe-part.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"mjpeg","height":600},
		{"index":1,"codec_type":"video","codec_name":"hevc","height":1080},
		{"index":2,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}}]}`)
	x.fakeFile("packets-part.txt", "0\n0\n")
	x.fakeFile("packets-src.txt", "0\n42\n")
	_, _, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateFailed {
		t.Fatalf("job %+v", got)
	}
	var scans []string
	for _, r := range x.runs() {
		if strings.Contains(r, "packet=pts") && !strings.Contains(r, "packet=pts_time") {
			scans = append(scans, r)
		}
	}
	if len(scans) != 2 || !strings.Contains(scans[0], "-select_streams 1 ") || !strings.Contains(scans[1], "-select_streams 1 ") {
		t.Errorf("packet scans %q", scans)
	}
}

// A source whose segments run faster than its nominal rate (a 29.97 cut among
// 23.976 ones, as many web releases are) must come out of the optimizer's own
// command with every frame on a tick of its own, for the encoder that runs
// here: with ffmpeg's default time base (1/frame_rate) the frames of the
// faster part share ticks, which the check counts.
func TestOptimizedMixedRateSourceKeepsItsTimestamps(t *testing.T) {
	t.Parallel()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	fp, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	if exec.Command(ff, "-hide_banner", "-h", "encoder=libx265").Run() != nil {
		t.Skip("no libx265")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %v: %s", args, err, out)
		}
	}
	base := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
	part := func(name, rate string) string {
		p := filepath.Join(dir, name)
		run(append(slices.Clone(base), "-f", "lavfi", "-i", "testsrc2=size=320x180:rate="+rate+":duration=4", "-c:v", "libx264", "-bf", "3", "-g", "48", p)...)
		return p
	}
	a, b := part("a.mkv", "24000/1001"), part("b.mkv", "30000/1001")
	list := filepath.Join(dir, "list.txt")
	if err := os.WriteFile(list, []byte("file '"+a+"'\nfile '"+b+"'\nfile '"+a+"'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "src.mkv")
	run(append(slices.Clone(base), "-f", "concat", "-safe", "0", "-i", list, "-c", "copy", src)...)

	w := &Worker{FFmpeg: ff, FFprobe: fp}
	w.init()
	hold := func() bool { return false }
	ctx := context.Background()
	if n, _, err := w.ptsCollisions(ctx, hold, src, 0); err != nil || n != 0 {
		t.Fatalf("the source has %d collisions (%v)", n, err)
	}
	args, err := media.OptimizeVideoArgs(src, filepath.Join(dir, "out.mkv"),
		media.OptimizeVideo{Index: 0, Rate: media.RateControl{Mode: media.RateVBR, Bitrate: 300_000}, Src: media.VideoStream{Codec: "h264", Width: 320, Height: 180, PixFmt: "yuv420p", BitDepth: 8}},
		media.OptimizeEncoder{})
	if err != nil {
		t.Fatal(err)
	}
	// without the time base: what ffmpeg does by itself
	i := slices.Index(args, "-enc_time_base:0")
	if i < 0 {
		t.Fatalf("no -enc_time_base in %v", args)
	}
	out := filepath.Join(dir, "default.mkv")
	run(append(slices.Replace(slices.Clone(args[:len(args)-1]), i, i+2), out)...)
	n, _, err := w.ptsCollisions(ctx, hold, out, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Skip("this ffmpeg keeps the timestamps by itself")
	}
	t.Logf("ffmpeg's own time base: %d frames share a timestamp", n)

	fixed := filepath.Join(dir, "fixed.mkv")
	run(append(slices.Clone(args[:len(args)-1]), fixed)...)
	if n, _, err := w.ptsCollisions(ctx, hold, fixed, 0); err != nil || n != 0 {
		t.Errorf("the optimizer's command leaves %d frames on a shared timestamp (%v)", n, err)
	}
}
