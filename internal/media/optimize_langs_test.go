package media

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
)

// The real ffmpeg on a tiny generated file (silent synthetic audio, never
// played): the stated language is in the Matroska output, on its stream.
func TestOptimizeStatedLanguagesRealFFmpeg(t *testing.T) {
	t.Parallel()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	fp, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("no ffprobe")
	}
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.mkv"), filepath.Join(dir, "out.mkv")
	gen := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "color=size=64x64:duration=1", "-f", "lavfi", "-i", "anullsrc=r=48000",
		"-map", "0:v", "-map", "1:a", "-map", "1:a", "-t", "1", "-c:v", "mpeg4", "-c:a", "ac3", in)
	if b, err := gen.CombinedOutput(); err != nil {
		t.Skipf("generate: %v: %s", err, b)
	}
	args, err := OptimizeRemuxArgs(in, out, OptimizeVideo{Langs: map[int]string{2: "eng"}})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	p, err := Probe(context.Background(), fp, out)
	if err != nil || len(p.Audio) != 2 {
		t.Fatalf("%+v %v", p, err)
	}
	if a, b := p.Audio[0].Lang, p.Audio[1].Lang; (a != "" && a != "und") || b != "eng" {
		t.Errorf("languages %q, %q", a, b)
	}
}
