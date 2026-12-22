package worker_test

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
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
func real(t *testing.T, m audioml.Model) (*audioml.Helper, []string) {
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
	h, files := real(t, audioml.SpeechModel)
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
	h, files := real(t, audioml.LanguageModel)
	noise := make([]float32, 16000*3)
	for i := range noise {
		noise[i] = float32(0.05 * math.Sin(float64(i*i)))
	}
	g, err := h.Languages(context.Background(), files[0], files[1], [][]float32{make([]float32, 16000), noise}, audioml.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !g[0].Silent || g[1].Silent || g[1].Lang == "" || g[1].Prob <= 0 {
		t.Fatalf("%+v", g)
	}
}

func TestRealBadModel(t *testing.T) {
	h, _ := real(t, audioml.SpeechModel)
	if err := h.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
}
