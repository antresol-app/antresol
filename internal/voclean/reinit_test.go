package voclean

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

// reinitFile writes an AC-3 track of secs seconds of 5.1 followed by half a
// second of stereo in the same stream: the decoder's frames change their
// parameters at the end, and ffmpeg builds the filter graph anew there (as
// a DTS track does when its last frame carries an extension and decodes as
// s32p). With aresample's first_pts=0 the new graph padded the whole
// stream's length of silence at that point: in one allocation (some 3 GB
// per 47-minute track) and into the cleaned track's tail.
func reinitFile(t *testing.T, ff string, secs int) string {
	t.Helper()
	dir := t.TempDir()
	a, b, ab := filepath.Join(dir, "a.ac3"), filepath.Join(dir, "b.ac3"), filepath.Join(dir, "ab.ac3")
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(ff, append([]string{"-v", "error", "-y", "-nostdin"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("fixture: %v: %s", err, out)
		}
	}
	run("-f", "lavfi", "-i", "sine=f=440:r=48000:d="+strconv.Itoa(secs), "-af", "pan=5.1|c0=c0|c1=c0|c2=c0|c3=c0|c4=c0|c5=c0", "-c:a", "ac3", a)
	run("-f", "lavfi", "-i", "sine=f=660:r=48000:d=0.5", "-ac", "2", "-c:a", "ac3", b)
	x, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	y, err := os.ReadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ab, append(x, y...), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "in.mkv")
	run("-i", ab, "-c", "copy", out)
	return out
}

// readFramesOf decodes the whole file's first audio stream as 5.1 and
// returns the frames read.
func readFramesOf(t *testing.T, ff string, in Input) (int, error) {
	t.Helper()
	d, err := startDecoder(context.Background(), ff, in, []source{{idx: 0, ch: 6}}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, readFrames*6)
	total := 0
	for {
		n, err := d.read(0, buf)
		total += n
		if err != nil {
			d.abort()
			return total, err
		}
		if n == 0 {
			break
		}
	}
	return total, d.wait()
}

// A stream whose frames change their parameters at the end is read for
// its own length, not twice it.
func TestDecodeFormatChangeAtEndAddsNoSilence(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	path := reinitFile(t, ff, 20)
	n, err := readFramesOf(t, ff, Input{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	got := float64(n) / rate
	t.Logf("read %.2f s", got)
	if got < 20.3 || got > 20.8 {
		t.Fatalf("read %.2f s of a 20.5 s stream", got)
	}
}

// The decoder's memory stays bounded: a long stream (here 6 minutes, whose
// padding would be some 400 MB) is read under a 250 MB limit.
func TestDecodeMemoryStaysUnderLimit(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the decoder's RSS is read from /proc")
	}
	ff := ffmpegPath(t)
	path := reinitFile(t, ff, 360)
	n, err := readFramesOf(t, ff, Input{Path: path, MaxRSS: 250 << 20})
	if err != nil {
		t.Fatalf("after %.1f s: %v", float64(n)/rate, err)
	}
}

// Over its limit the decoder is killed and the read says so.
func TestDecodeOverMemoryLimitIsKilled(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the decoder's RSS is read from /proc")
	}
	ff := ffmpegPath(t)
	path := reinitFile(t, ff, 360)                                    // long enough to be running at the watchdog's first look
	_, err := readFramesOf(t, ff, Input{Path: path, MaxRSS: 1 << 20}) // 1 MB: below any ffmpeg
	if !errors.Is(err, ErrDecoderMemory) {
		t.Fatalf("err %v, want ErrDecoderMemory", err)
	}
}

// The cleaned track of such a file is as long as its voice-over: no tail of
// silence after the film's end (what the decoder's padding put there).
func TestCleanFormatChangeAtEndNoSilentTail(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	one := reinitFile(t, ff, 20)
	path := filepath.Join(t.TempDir(), "two.mkv")
	if out, err := exec.Command(ff, "-v", "error", "-y", "-nostdin", "-i", one, "-i", one, "-map", "0:a", "-map", "1:a",
		"-c", "copy", path).CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v: %s", err, out)
	}
	out := filepath.Join(t.TempDir(), "out.mka")
	cleanPCM(t, ff, Input{Path: path, DurationMs: 20_500}, Job{Pair: pair(6, 6), Out: out})
	got := float64(len(decodeAll(t, ff, out, 0, 6)[0])) / rate
	t.Logf("cleaned %.2f s", got)
	if got < 20.3 || got > 20.8 {
		t.Fatalf("cleaned track %.2f s for a 20.5 s voice-over", got)
	}
}
