package media

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRealHWPadding transcodes 4K HEVC to 1080p for a client with HEVC on
// this machine's GPU, as HLS does, and looks at the frames a decoder gets: the
// picture's own size, no rows or columns the encoder added. VAULT_TEST_HW is
// the mode; VAULT_TEST_HW_FILES adds files to the generated ones (by newline).
func TestRealHWPadding(t *testing.T) {
	mode := os.Getenv("VAULT_TEST_HW")
	if mode == "" {
		t.Skip("VAULT_TEST_HW not set")
	}
	ff := needFFmpeg(t)
	fp, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not on PATH")
	}
	dir := t.TempDir()
	var files []string
	for _, size := range []string{"3840x2160", "3840x1920"} {
		out := filepath.Join(dir, size+".mkv")
		if b, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size="+size+":rate=25", "-t", "1",
			"-c:v", "libx265", "-preset", "ultrafast", "-pix_fmt", "yuv420p10le", "-x265-params", "log-level=error", out).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, b)
		}
		files = append(files, out)
	}
	for _, f := range strings.Split(os.Getenv("VAULT_TEST_HW_FILES"), "\n") {
		if f != "" {
			files = append(files, f)
		}
	}
	accel := &Accel{FFmpeg: ff}
	accel.Apply(context.Background(), AccelConfig{Mode: mode, Device: os.Getenv("VAULT_HWACCEL_DEVICE"), Tonemap: true, HEVC: true}, true)
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			pr, err := Probe(ctx, fp, f)
			if err != nil || pr.Video == nil {
				t.Fatalf("probe: %v", err)
			}
			d := Decide(pr, ClientCaps{VideoCodecs: []string{"h264", "hevc"}, AudioCodecs: []string{"aac"}, Containers: []string{"mkv"}, MaxHeight: 1080}, -1)
			d = accel.plan(accel.Mode(), d)
			out := t.TempDir()
			args := BuildArgs(accel.Mode(), f, d, 0, out)
			args = append(args[:len(args)-1:len(args)-1], "-t", "4", args[len(args)-1])
			if b, err := exec.CommandContext(ctx, ff, args...).CombinedOutput(); err != nil {
				t.Fatalf("ffmpeg %s: %v\n%s", strings.Join(args, " "), err, b)
			}
			init, _ := os.ReadFile(filepath.Join(out, "init.mp4"))
			segs, _ := filepath.Glob(filepath.Join(out, "seg00000.*"))
			if len(segs) != 1 {
				t.Fatalf("segments: %v", segs)
			}
			seg, _ := os.ReadFile(segs[0])
			cat := filepath.Join(out, "cat")
			if err := os.WriteFile(cat, append(init, seg...), 0o644); err != nil {
				t.Fatal(err)
			}
			b, err := exec.CommandContext(ctx, fp, "-v", "error", "-select_streams", "v:0", "-read_intervals", "%+#3",
				"-show_entries", "frame=width,height", "-of", "csv=p=0", cat).Output()
			if err != nil {
				t.Fatal(err)
			}
			w := (pr.Video.Width*1080 + pr.Video.Height) / (2 * pr.Video.Height) * 2
			got, want := strings.Fields(strings.TrimSpace(string(b))), fmt.Sprintf("%d,1080", w)
			t.Logf("hevc=%v: decoded %v, want %s", d.OutHEVC, got, want)
			if len(got) == 0 {
				t.Fatal("no frames")
			}
			for _, g := range got {
				if strings.Trim(g, ",") != want {
					t.Fatalf("decoded frames %v, want %s", got, want)
				}
			}
		})
	}
}
