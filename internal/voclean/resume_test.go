package voclean

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audioml"
	"github.com/antresol-app/antresol/internal/audioml/worker"
)

// hopModel is a speech model run as the helper runs the real one: in pieces of
// 8 s, whose every sample depends on the whole piece. heard counts the pieces;
// the run is cut short (stop) after `after` of them (0: never).
type hopModel struct {
	heard atomic.Int64
	after int64
	stop  func()
}

func (m *hopModel) speech(ctx context.Context, in io.Reader, out io.Writer, _ audioml.Options) error {
	pieces := int64(0)
	return worker.Speech(in, out, func(piece []float32) ([]float64, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m.heard.Add(1)
		if pieces++; pieces == m.after {
			m.stop()
			return nil, context.Canceled
		}
		var mean float64
		for _, v := range piece {
			mean += float64(v) / float64(len(piece))
		}
		y := make([]float64, len(piece))
		for i, v := range piece {
			y[i] = 0.7*float64(v)*(1-float64(i)/float64(2*len(piece))) + mean
		}
		return y, nil
	})
}

// A minute's file cleaned with the model in one go (want, in pieces pieces) is
// what its subtests' runs, cut short and gone on with, must give.
func TestSpeechKept(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	orig := originalStereo(60*sr, 61)
	vo, _ := voiceOverOver(orig, voMix{delay: 47 * sr / 1000})
	path := muxTracks(t, ff, vo, orig)
	m := &hopModel{}
	want := cleanMLPCM(t, ff, Input{Path: path, DurationMs: 60_000, Speech: m.speech}, resumeJob(t))
	pieces := m.heard.Load()
	t.Run("resumed", func(t *testing.T) { testResumed(t, ff, path, want, pieces) })
	t.Run("damaged", func(t *testing.T) { testKeptDamaged(t, ff, path, want, pieces) })
	t.Run("restart", func(t *testing.T) { testKeptOverRestart(t, ff, path, pieces) })
}

func resumeJob(t *testing.T) Job {
	return Job{Pair: pair(2, 2), LagMs: 47, GainCap: GainCap(0.5), Out: filepath.Join(t.TempDir(), "out.mka")}
}

// runKept cleans with the speech kept at kept, cut short after `after` pieces
// (0: to the end): the cleaned samples (nil: cut short) and the pieces heard.
func runKept(t *testing.T, ff, path, kept string, after int64) ([][]float32, int64) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &hopModel{after: after, stop: cancel}
	job := resumeJob(t)
	err := cleanAll(ctx, ff, Input{Path: path, DurationMs: 60_000, Speech: m.speech, SpeechKept: kept}, []Job{job}, pcmCodec)[0]
	if after > 0 {
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cut short: %v", err)
		}
		return nil, m.heard.Load()
	}
	if err != nil {
		t.Fatal(err)
	}
	return decodeAll(t, ff, job.Out, 0, 2), m.heard.Load()
}

// A cleaning cut short twice and then finished gives sample for sample what an
// uninterrupted one does, the model hears only what it had not (and at
// most three pieces again a time), and nothing is left behind.
func testResumed(t *testing.T, ff, path string, want [][]float32, pieces int64) {
	kept := filepath.Join(t.TempDir(), "1-0123456789ab-")
	_, a := runKept(t, ff, path, kept, 4)
	_, b := runKept(t, ff, path, kept, 4)
	got, c := runKept(t, ff, path, kept, 0)
	if !reflect.DeepEqual(got, want) {
		t.Error("not what an uninterrupted run gives")
	}
	// each cut loses the piece under way, the one not yet a whole hop, and
	// the one heard again for its context
	if a != 4 || b != 4 || a+b+c > pieces+2*3 {
		t.Errorf("pieces heard %d, %d and %d; %d in one run", a, b, c, pieces)
	}
	if left, _ := filepath.Glob(kept + "*"); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// Speech kept that is damaged (a crash of the machine before it was all
// written) counts up to the damage; speech that cannot be kept is not.
func testKeptDamaged(t *testing.T, ff, path string, want [][]float32, pieces int64) {
	dir := t.TempDir()
	for name, damage := range map[string]func(string) error{
		"cut":     func(p string) error { return os.Truncate(p, 3*recordBytes+1000) },
		"zeroed":  func(p string) error { return errors.Join(os.Truncate(p, 3*recordBytes), os.Truncate(p, 5*recordBytes)) },
		"foreign": func(p string) error { return os.WriteFile(p, []byte("not speech"), 0o644) },
	} {
		kept := filepath.Join(dir, name+"-")
		runKept(t, ff, path, kept, 7)
		if err := damage((Input{SpeechKept: kept}).keptPath(1)); err != nil {
			t.Fatal(name, err)
		}
		got, heard := runKept(t, ff, path, kept, 0)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: not what an uninterrupted run gives", name)
		}
		if least := pieces - 2; name != "foreign" && heard != least || name == "foreign" && heard != pieces {
			t.Errorf("%s: %d pieces heard of %d", name, heard, pieces)
		}
	}
	if got, heard := runKept(t, ff, path, filepath.Join(dir, "no such folder", "1-"), 0); !reflect.DeepEqual(got, want) || heard != pieces {
		t.Errorf("nowhere to keep it: %d pieces heard of %d", heard, pieces)
	}
}

// hopModels are fakeModels with the speech model of the test.
type hopModels struct {
	*fakeModels
	*hopModel
}

func (m hopModels) Speech(ctx context.Context, in io.Reader, out io.Writer, o audioml.Options) error {
	return m.hopModel.speech(ctx, in, out, o)
}

// A server stopped while the model works goes on from there at the next pass.
func testKeptOverRestart(t *testing.T, ff, path string, pieces int64) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	m := &hopModel{after: 6, stop: stop}
	fx := stereoFix(t, newFakeModels(true))
	logs := &strings.Builder{}
	fx.w.Models, fx.w.FFmpeg, fx.w.Clean, fx.w.Log = hopModels{newFakeModels(true), m}, ff, nil, slog.New(slog.NewTextHandler(logs, nil))
	id := fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf(stereoVo, stereoOrig))
	js := strings.NewReplacer(`"Index":1`, `"Index":0`, `"Index":2`, `"Index":1`).Replace(probeOf(stereoVo, stereoOrig))
	fx.exec(`UPDATE files SET path=?, probe_json=?, duration_ms=60000 WHERE id=?`, path, js, id)
	if err := fx.w.Pass(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	m.after = 0
	m.heard.Store(0)
	fx.pass()
	if s, fails, _ := fx.state("film", 0); s != "done" || fails != 0 {
		t.Fatal(s, fails)
	}
	if n := m.heard.Load(); n > pieces-6+3 {
		t.Errorf("%d pieces heard after the restart, %d in all", n, pieces)
	}
	if !strings.Contains(logs.String(), "goes on where it was") {
		t.Error("the log does not say so:\n", logs)
	}
	if left, _ := filepath.Glob(filepath.Join(fx.w.dir(), "*.speech")); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// Kept speech goes once no track waits for it: cleaned, given up, not
// eligible, of a file that changed or is gone; and all but the latest two.
func TestWorkerCollectsKeptSpeech(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	if err := os.MkdirAll(fx.w.dir(), 0o755); err != nil {
		t.Fatal(err)
	}
	age := 0
	kept := func(name string, size int64) string {
		t.Helper()
		n := Input{SpeechKept: keptPrefix(fx.files[name], size, 1700000000)}.keptPath(2)
		p := filepath.Join(fx.w.dir(), n)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		age++
		at := fx.now.Add(-time.Duration(age) * time.Hour)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
		return n
	}
	row := func(name, state string, retry any) {
		id := fx.file(name, fx.item("movie", 0, name, 1, 0, 0), probeOf(stereoVo, stereoOrig))
		fx.exec(`INSERT INTO cleaned_audio(file_id, vo_index, orig_index, studio, lang, title, state, retry_at, file_size, file_mtime, updated_at)
			VALUES(?,1,2,'','rus','',?,?,1000,1700000000,'')`, id, state, retry)
	}
	later := fx.now.Add(time.Hour).Format(time.RFC3339)
	row("done", "done", nil)
	row("given up", "failed", nil)
	row("not eligible", "not_eligible", nil)
	row("waiting", "queued", nil)
	row("failed", "failed", later)
	row("older", "queued", nil)
	kept("done", 1000)
	kept("given up", 1000)
	kept("not eligible", 1000)
	kept("waiting", 999) // the file as it was before
	want := []string{kept("waiting", 1000), kept("failed", 1000)}
	kept("older", 1000)
	if err := os.WriteFile(filepath.Join(fx.w.dir(), "999-0123456789ab-2.speech"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fx.w.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	var got []string
	entries, _ := os.ReadDir(fx.w.dir())
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("left %v, want %v", got, want)
	}
}
