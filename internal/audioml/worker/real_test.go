package worker_test

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/audioml"
)

// The tests here need the built helper, the runtime library and the models:
//
//	AUDIOML_TEST_HELPER=/path/antresol-audioml
//	AUDIOML_TEST_LIB=/path/libonnxruntime.so
//	AUDIOML_TEST_MODELS=/dir with the files of audioml.SpeechModel and LanguageModel
//
// They skip without them and never download anything.
func realModel(t *testing.T, m audioml.Model) (*audioml.Helper, []string) {
	t.Helper()
	path, lib, dir := os.Getenv("AUDIOML_TEST_HELPER"), os.Getenv("AUDIOML_TEST_LIB"), os.Getenv("AUDIOML_TEST_MODELS")
	if path == "" || lib == "" || dir == "" {
		t.Skip("AUDIOML_TEST_HELPER, _LIB and _MODELS not set")
	}
	h, err := audioml.Find(path)
	if err != nil {
		t.Fatal(err)
	}
	h.Library = lib
	files, err := (&audioml.Store{Dir: dir}).Paths(m)
	if err != nil {
		t.Skipf("model %s not in %s", m.ID, filepath.Base(dir))
	}
	return h, files
}

func TestRealSpeech(t *testing.T) {
	h, files := realModel(t, audioml.SpeechModel)
	dir := t.TempDir()
	const n = 48000*10 + 123 // two chunks and an odd end
	in, err := os.Create(filepath.Join(dir, "in"))
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4*n)
	for i := range n {
		v := float32(0.1 * math.Sin(2*math.Pi*440*float64(i)/48000))
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(v))
	}
	in.Write(b)
	in.Seek(0, 0)
	defer in.Close()
	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err := h.Speech(context.Background(), files[0], in, out, audioml.Options{OneThread: true}); err != nil {
		t.Fatal(err)
	}
	st, _ := out.Stat()
	if st.Size() != 4*n {
		t.Fatalf("%d bytes for %d", st.Size(), 4*n)
	}
}

func TestRealLanguageSilence(t *testing.T) {
	h, files := realModel(t, audioml.LanguageModel)
	noise := make([]float32, 16000*3)
	for i := range noise {
		noise[i] = float32(0.05 * math.Sin(float64(i*i)))
	}
	g, err := h.Languages(context.Background(), files[0], files[1], [][]float32{make([]float32, 16000), noise}, audioml.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// digital silence is not put to the model; a chirp is, and is no speech
	if !g[0].Silent || g[0].NoSpeech != 0 || !g[1].Silent || g[1].NoSpeech < 0.75 {
		t.Fatalf("%+v", g)
	}
}

// Needs the helper and the runtime only (CI runs it): the runtime loads and
// refuses what is no model.
func TestRealRuntime(t *testing.T) {
	path, lib := os.Getenv("AUDIOML_TEST_HELPER"), os.Getenv("AUDIOML_TEST_LIB")
	if path == "" || lib == "" {
		t.Skip("AUDIOML_TEST_HELPER and _LIB not set")
	}
	h, err := audioml.Find(path)
	if err != nil {
		t.Fatal(err)
	}
	h.Library = lib
	ctx := context.Background()
	if err := h.Check(ctx); err != nil {
		t.Fatal(err)
	}
	junk := filepath.Join(t.TempDir(), "junk.onnx")
	if err := os.WriteFile(junk, []byte("not a model"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.Speech(ctx, junk, strings.NewReader(""), io.Discard, audioml.Options{}); !errors.Is(err, audioml.ErrBadModel) {
		t.Fatal(err)
	}
	h.Library = junk
	if err := h.Check(ctx); !errors.Is(err, audioml.ErrNoRuntime) {
		t.Fatal(err)
	}
}

// tone, noise and music of chords and drum hits, 30 s each.
func speechlessSignals() map[string][]float32 {
	const rate, n = audioml.LanguageRate, audioml.MaxExcerpt
	r := rand.New(rand.NewPCG(3, 4))
	tone, white, music := make([]float32, n), make([]float32, n), make([]float32, n)
	roots := []float64{0, 5, 7, 2}
	for i := range n {
		s := float64(i) / rate
		tone[i] = float32(0.2 * math.Sin(2*math.Pi*440*s))
		white[i] = float32(0.05 * r.NormFloat64())
		beat := i % (rate / 2)
		t := float64(beat) / rate
		var v float64
		for _, step := range []float64{0, 4, 7} {
			f := 220 * math.Pow(2, (roots[i/(rate/2)%len(roots)]+step)/12)
			for h := 1.0; h < 6; h++ {
				v += 0.05 * math.Sin(2*math.Pi*f*h*s) / h
			}
		}
		v *= math.Min(1, t*50) * math.Exp(-2*t)
		if beat < rate/8 {
			v += 0.15 * r.NormFloat64() * math.Exp(-t/0.02)
		}
		music[i] = float32(v)
	}
	return map[string][]float32{"tone": tone, "noise": white, "music": music}
}

func TestRealLanguageNoSpeech(t *testing.T) {
	h, files := realModel(t, audioml.LanguageModel)
	for name, x := range speechlessSignals() {
		g, err := h.Languages(context.Background(), files[0], files[1], [][]float32{x, x, x}, audioml.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if lang, ok := audioml.Decide(g); ok {
			t.Errorf("%s: decided %s: %+v", name, lang, g[0])
		}
	}
}
