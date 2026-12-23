package worker

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/cmplx"
	"math/rand/v2"
	"runtime"
	"testing"

	"github.com/antresol-app/antresol/internal/audioml"
)

func noise(n int) []float32 {
	r := rand.New(rand.NewPCG(1, 2))
	x := make([]float32, n)
	for i := range x {
		x[i] = float32(r.Float64() - 0.5)
	}
	return x
}

func pcm(x []float32) []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, x)
	return b.Bytes()
}

func floats(b []byte) []float32 {
	x := make([]float32, len(b)/4)
	binary.Read(bytes.NewReader(b), binary.LittleEndian, x)
	return x
}

func TestSTFTRoundTrip(t *testing.T) {
	const n = 48000
	s := newSTFT(n)
	x := noise(n)
	spec := make([]float32, s.frames*bins*2)
	s.forward(x, spec)
	out := make([]float32, len(spec)) // the model's output order: bins first
	for f := range s.frames {
		for k := range bins {
			copy(out[2*(k*s.frames+f):][:2], spec[2*(f*bins+k):][:2])
		}
	}
	for i, v := range s.inverse(out) {
		if math.Abs(v-float64(x[i])) > 1e-5 {
			t.Fatalf("sample %d: %v for %v", i, v, x[i])
		}
	}
}

func identity(chunk []float32) ([]float64, error) {
	out := make([]float64, len(chunk))
	for i, v := range chunk {
		out[i] = float64(v)
	}
	return out, nil
}

// reference is the formula stream follows, over the whole signal at once.
func reference(x []float32, n, h int, model Model) []float32 {
	p := make([]float32, n-h+len(x)+n)
	copy(p[n-h:], x)
	sum, wsum := make([]float64, len(p)), make([]float64, len(p))
	for a := 0; a+n <= len(p); a += h {
		y, _ := model(p[a : a+n])
		for i, v := range y {
			w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n-1)) + 1e-4
			sum[a+i] += v * w
			wsum[a+i] += w
		}
	}
	out := make([]float32, len(x))
	for i := range out {
		out[i] = float32(sum[n-h+i] / wsum[n-h+i])
	}
	return out
}

func TestStreamAlignedAndCrossFaded(t *testing.T) {
	const n, h = 80, 70
	// a model whose answer depends on the place in its chunk, as a real one's
	model := func(c []float32) ([]float64, error) {
		out := make([]float64, len(c))
		for i, v := range c {
			out[i] = float64(v) * (1 + float64(i)/float64(len(c)))
		}
		return out, nil
	}
	for _, l := range []int{0, 1, 9, 10, 59, 60, 61, 69, 70, 71, 79, 80, 81, 130, 139, 140, 141, 1000} {
		x := noise(l)
		for name, m := range map[string]Model{"identity": identity, "model": model} {
			var out bytes.Buffer
			if err := stream(bytes.NewReader(pcm(x)), &out, n, h, m); err != nil {
				t.Fatal(l, name, err)
			}
			want := x
			if name == "model" {
				want = reference(x, n, h, m)
			}
			got := floats(out.Bytes())
			if len(got) != l {
				t.Fatalf("%s: %d samples for %d", name, len(got), l)
			}
			for i := range got {
				if math.Abs(float64(got[i]-want[i])) > 1e-6 {
					t.Fatalf("%s, length %d, sample %d: %v for %v", name, l, i, got[i], want[i])
				}
			}
		}
	}
}

// What audioml.SpeechHop promises: a run from a multiple of the hop on gives,
// from its second hop on, the bytes a run from the start gives there.
func TestStreamFromAHop(t *testing.T) {
	const n, h = 80, 70
	model := func(c []float32) ([]float64, error) {
		var mean float64
		for _, v := range c {
			mean += float64(v) / float64(len(c))
		}
		out := make([]float64, len(c))
		for i, v := range c {
			out[i] = float64(v)*(1+float64(i)/float64(len(c))) + mean
		}
		return out, nil
	}
	for _, l := range []int{3 * h, 3*h + 1, 4*h - 11, 1000} {
		x := noise(l)
		var whole bytes.Buffer
		if err := stream(bytes.NewReader(pcm(x)), &whole, n, h, model); err != nil {
			t.Fatal(err)
		}
		for from := 0; from+h <= l; from += h {
			var part bytes.Buffer
			if err := stream(bytes.NewReader(pcm(x[from:])), &part, n, h, model); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(part.Bytes()[4*h:], whole.Bytes()[4*(from+h):]) {
				t.Errorf("length %d: a run from %d differs after its first hop", l, from)
			}
			if from > 0 && bytes.Equal(part.Bytes()[:4*h], whole.Bytes()[4*from:4*(from+h)]) {
				t.Errorf("length %d: the first hop of a run from %d is the same: the model hears no context here", l, from)
			}
		}
	}
}

func TestStreamBadInput(t *testing.T) {
	if err := stream(bytes.NewReader([]byte{1, 2, 3}), io.Discard, 80, 70, identity); !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
	var out bytes.Buffer
	nan := pcm([]float32{float32(math.NaN()), float32(math.Inf(1)), 0.5})
	if err := stream(bytes.NewReader(nan), &out, 80, 70, identity); err != nil {
		t.Fatal(err)
	}
	if got := floats(out.Bytes()); got[0] != 0 || got[1] != 0 || got[2] != 0.5 {
		t.Fatal(got)
	}
}

// zeros is n zero bytes, made as they are read.
type zeros struct{ n int }

func (z *zeros) Read(p []byte) (int, error) {
	if z.n == 0 {
		return 0, io.EOF
	}
	p = p[:min(len(p), z.n)]
	clear(p)
	z.n -= len(p)
	return len(p), nil
}

type count struct{ n int }

func (c *count) Write(p []byte) (int, error) { c.n += len(p); return len(p), nil }

func TestStreamBoundedMemory(t *testing.T) {
	const samples = 48000 * 60 * 20 // 20 minutes: 230 MB
	var peak uint64
	var chunks int
	out := make([]float64, chunkSamples)
	model := func([]float32) ([]float64, error) {
		if chunks++; chunks%20 == 0 {
			var m runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapAlloc)
		}
		return out, nil
	}
	var c count
	if err := Speech(&zeros{4 * samples}, &c, model); err != nil {
		t.Fatal(err)
	}
	if c.n != 4*samples {
		t.Fatal(c.n)
	}
	if peak == 0 || peak > 40<<20 {
		t.Fatalf("heap %d MB", peak>>20)
	}
}

func TestDFT400(t *testing.T) {
	x := make([]float64, melN)
	for i, v := range noise(melN) {
		x[i] = float64(v)
	}
	got := make([]float64, melBins)
	newDFT400().power(x, got)
	for k := range melBins {
		var want complex128
		for i, v := range x {
			want += complex(v, 0) * cmplx.Exp(complex(0, -2*math.Pi*float64(k*i)/melN))
		}
		if p := cmplx.Abs(want) * cmplx.Abs(want); math.Abs(got[k]-p) > 1e-8*(1+p) {
			t.Fatalf("bin %d: %v for %v", k, got[k], p)
		}
	}
}

func TestLogMel(t *testing.T) {
	x := make([]float32, 16000)
	for i := range x {
		x[i] = float32(0.5 * math.Sin(2*math.Pi*1000*float64(i)/16000))
	}
	m := logMel(x)
	if len(m) != melBands*melFrames {
		t.Fatal(len(m))
	}
	best := 0
	for b := range melBands {
		if m[b*melFrames+50] > m[best*melFrames+50] {
			best = b
		}
	}
	// 1 kHz is 15 mel of 45.2 in 81 steps: the 27th of the filters
	if best != 26 {
		t.Fatalf("1 kHz loudest in band %d", best)
	}
	// the padding after the second of tone sits at the floor, 8 decades down
	top, floor := m[best*melFrames+50], m[best*melFrames+2000]
	if math.Abs(float64(top-floor)-2) > 1e-3 {
		t.Fatalf("range %v", top-floor)
	}
}

func TestNoSpeechIsSilent(t *testing.T) {
	var in, out bytes.Buffer
	binary.Write(&in, binary.LittleEndian, uint32(16000))
	in.Write(pcm(noise(16000)))
	err := Languages(&in, &out, func([]float32) ([]float32, error) {
		l := make([]float32, 51865)
		l[50263], l[noSpeechToken] = 10, 20
		return l, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var g audioml.Guess
	if err := json.Unmarshal(out.Bytes(), &g); err != nil {
		t.Fatal(err)
	}
	if !g.Silent || g.Lang != "" || g.NoSpeech < 0.9 {
		t.Fatalf("%+v", g)
	}
}

func TestLanguagesProtocol(t *testing.T) {
	if len(languages) != 99 {
		t.Fatal(len(languages))
	}
	seen := map[string]bool{}
	for _, l := range languages {
		if len(l) != 3 || seen[l] {
			t.Fatal("code", l)
		}
		seen[l] = true
	}
	// en, ru, uk as generation_config.json numbers them
	for token, code := range map[int]string{50259: "eng", 50263: "rus", 50280: "ukr"} {
		if languages[token-firstLang] != code {
			t.Fatal(token, languages[token-firstLang])
		}
	}
	var in bytes.Buffer
	for _, x := range [][]float32{noise(16000), make([]float32, 16000), nil} {
		binary.Write(&in, binary.LittleEndian, uint32(len(x)))
		in.Write(pcm(x))
	}
	var out bytes.Buffer
	calls := 0
	err := Languages(&in, &out, func([]float32) ([]float32, error) {
		calls++
		l := make([]float32, 51865)
		l[50263], l[10] = 10, 50 // not a language: does not count
		return l, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(&out)
	var g [3]audioml.Guess
	for i := range g {
		if err := dec.Decode(&g[i]); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 || g[0].Lang != "rus" || g[0].Prob < 0.9 || !g[1].Silent || !g[2].Silent {
		t.Fatal(calls, g)
	}
	if _, ok := g[0].Probs["ukr"]; !ok {
		t.Fatal("no ukr probability")
	}
	if err := Languages(bytes.NewReader([]byte{255, 255, 255, 255}), io.Discard, nil); !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
}
