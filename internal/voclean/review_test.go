package voclean

import (
	"context"
	"errors"
	"github.com/antresol-app/antresol/internal/testexec"
	"io"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audioml"
)

// An encoder that does not start fails every track of the run: none is left
// without an error and without a file.
func TestCleanStereoEncoderDoesNotStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	jobs := []Job{{Pair: pair(2, 2), Out: filepath.Join(dir, "a.mka")}, {Pair: pair(2, 2), Out: filepath.Join(dir, "b.mka")}}
	// a command of an ended context does not start
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	errs := cleanAll(ctx, "ffmpeg", Input{Path: "x", Speech: fakeSpeech(0)}, jobs, pcmCodec)
	if errs[0] == nil || errs[1] == nil {
		t.Fatalf("%v", errs)
	}
}

// A cleaning that reports success and wrote nothing is a failure.
func TestWorkerNoFileIsNotDone(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf(lfEng, "eng:"))
	fx.w.Clean = func(_ context.Context, _ Input, jobs []Job) []error { return make([]error, len(jobs)) }
	fx.pass()
	if s, fails, _ := fx.state("film", 1); s != "failed" || fails != 1 {
		t.Fatal(s, fails)
	}
}

// The model's death is the run's error, not that of the encoder the run's end
// killed under it.
func TestCleanStereoHelperDeathWins(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	real, err := exec.LookPath(ff)
	if err != nil {
		t.Fatal(err)
	}
	orig := originalStereo(10*sr, 46)
	vo, _ := voiceOverOver(orig, voMix{})
	path := muxTracks(t, ff, vo, orig)
	// the encoder takes nothing, so a write to it is under way when the
	// model dies
	slow := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\ncase \"$*\" in *pipe:0*) exec sleep 60 ;; esac\nexec " + real + " \"$@\"\n"
	if err := testexec.Write(slow, []byte(script)); err != nil {
		t.Fatal(err)
	}
	speech := func(_ context.Context, in io.Reader, out io.Writer, _ audioml.Options) error {
		buf := make([]byte, 4*5*sr)
		if _, err := io.ReadFull(in, buf); err != nil {
			return err
		}
		go out.Write(buf)
		time.Sleep(500 * time.Millisecond)
		return audioml.ErrKilled
	}
	out := filepath.Join(t.TempDir(), "out.mka")
	errs := cleanAll(context.Background(), slow, Input{Path: path, DurationMs: 10_000, Speech: speech}, []Job{{Pair: pair(2, 2), Out: out}}, pcmCodec)
	if !errors.Is(errs[0], audioml.ErrKilled) {
		t.Fatalf("%v", errs[0])
	}
}
