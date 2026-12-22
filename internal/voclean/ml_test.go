package voclean

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audioml"
)

// originalStereo is a synthetic stereo original: a wide M&E bed with the
// English dialogue in the middle.
func originalStereo(n int, seed uint64) [][]float32 {
	o := musicEffects(n, 2, seed)
	for i := range n {
		e := float32(english(i))
		o[0][i] += e
		o[1][i] += e
	}
	return o
}

type voMix struct {
	delay     int  // samples the voice-over runs late
	dub, mono bool // without the English; the same in both channels
	noVoice   bool
}

// voiceOverOver lays a voice-over on a stereo original: the original ducked
// (gain 0.45…0.55) with the Russian voice in the middle. It returns the
// voice-over and what cleaning it should give (the same without the English).
func voiceOverOver(orig [][]float32, m voMix) (vo, want [][]float32) {
	n := len(orig[0])
	vo = [][]float32{make([]float32, n), make([]float32, n)}
	want = [][]float32{make([]float32, n), make([]float32, n)}
	for i := range n {
		j := i - m.delay
		var l, r, e float32
		if j >= 0 && j < n {
			l, r, e = orig[0][j], orig[1][j], float32(english(j))
		}
		g := float32(0.45 + 0.1*float64(i)/float64(n))
		var v float32
		if voiceOn(i) && !m.noVoice {
			v = float32(russian(i))
		}
		clean := [2]float32{g*(l-e) + v, g*(r-e) + v}
		full := [2]float32{g*l + v, g*r + v}
		if m.dub {
			full = clean
		}
		for c := range 2 {
			vo[c][i], want[c][i] = full[c], clean[c]
		}
		if m.mono {
			vo[0][i], want[0][i] = (full[0]+full[1])/2, (clean[0]+clean[1])/2
			vo[1][i], want[1][i] = vo[0][i], want[0][i]
		}
	}
	return vo, want
}

// fakeSpeech is the model of the synthetic original: it gives the English of
// every sample it is fed, keeping back delay samples as the helper does.
func fakeSpeech(delay int) SpeechFunc {
	return func(_ context.Context, in io.Reader, out io.Writer, _ audioml.Options) error {
		var held []byte
		buf := make([]byte, 64<<10)
		i, left := 0, 0
		var partial []byte
		for {
			n, err := in.Read(buf[left:])
			partial = append(partial, buf[left:left+n]...)
			for len(partial) >= 4 {
				held = binary.LittleEndian.AppendUint32(held, math.Float32bits(float32(english(i))))
				i++
				partial = partial[4:]
			}
			if over := len(held) - 4*delay; over > 0 {
				if _, err := out.Write(held[:over]); err != nil {
					return err
				}
				held = held[over:]
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
		}
		_, err := out.Write(held)
		return err
	}
}

func eligibleML(t *testing.T, ff string, vo, orig [][]float32) Measure {
	t.Helper()
	path := muxTracks(t, ff, vo, orig)
	ms, err := Eligible(context.Background(), ff, Input{Path: path, DurationMs: int64(len(vo[0])) * 1000 / sr, Speech: fakeSpeech(0)}, []Pair{pair(2, 2)})
	if err != nil {
		t.Fatal(err)
	}
	return ms[0]
}

func TestEligibleStereo(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	orig := originalStereo(testSeconds*sr, 41)
	for _, c := range []struct {
		name   string
		mix    voMix
		reason string // "": eligible
		lagMs  float64
		side   bool
	}{
		{"in time", voMix{}, "", 0, true},
		{"47 ms late", voMix{delay: 47 * sr / 1000}, "", 47, true},
		{"120 ms early", voMix{delay: -120 * sr / 1000}, "", -120, true},
		{"200 ms late", voMix{delay: 200 * sr / 1000}, ReasonAnotherCut, 0, false},
		{"mono voice-over", voMix{mono: true, delay: 30 * sr / 1000}, "", 30, false},
		{"dub", voMix{dub: true}, ReasonDub, 0, false},
		// mono has no side: only the places without dialogue match
		{"mono dub", voMix{dub: true, mono: true}, ReasonOtherMaster, 0, false},
		{"nothing laid over", voMix{noVoice: true}, ReasonNoVoices, 0, false},
	} {
		vo, _ := voiceOverOver(orig, c.mix)
		m := eligibleML(t, ff, vo, orig)
		t.Logf("%s: %+v", c.name, m)
		if c.reason == "" {
			if !m.Eligible || math.Abs(m.LagMs-c.lagMs) > 0.5 || m.Side != c.side {
				t.Errorf("%s: %+v", c.name, m)
			}
		} else if m.Eligible || Reason(m.Why) != c.reason {
			t.Errorf("%s: want %s, got %+v", c.name, c.reason, m)
		}
	}
	// another master: the same dialogue over another soundtrack
	vo, _ := voiceOverOver(originalStereo(testSeconds*sr, 42), voMix{})
	if m := eligibleML(t, ff, vo, orig); m.Eligible || Reason(m.Why) != ReasonOtherMaster {
		t.Errorf("another master: %+v", m)
	}
}

// Without the model a stereo pair stays «stereo», and nothing is read.
func TestEligibleStereoWithoutModel(t *testing.T) {
	t.Parallel()
	ms, err := Eligible(context.Background(), "/nonexistent/ffmpeg", Input{Path: "x", DurationMs: 60_000}, []Pair{pair(2, 2)})
	if err != nil || ms[0].Eligible || Reason(ms[0].Why) != ReasonStereo {
		t.Fatalf("%+v %v", ms, err)
	}
}

func cleanMLPCM(t *testing.T, ff string, in Input, job Job) [][]float32 {
	t.Helper()
	for _, err := range cleanAll(context.Background(), ff, in, []Job{job}, pcmCodec) {
		if err != nil {
			t.Fatal(err)
		}
	}
	return decodeAll(t, ff, job.Out, 0, 2)
}

// The speech is taken out of the mid at the level the original is mixed at;
// the side and the voice stay. The model keeps seconds back, and the file is
// longer than the pipeline's queue.
func TestCleanStereo(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	const n = 60 * sr
	for _, lagMs := range []int{47, 0, -30} {
		orig := originalStereo(n, 43)
		vo, want := voiceOverOver(orig, voMix{delay: lagMs * sr / 1000})
		path := muxTracks(t, ff, vo, orig)
		out := filepath.Join(t.TempDir(), "out.mka")
		got := cleanMLPCM(t, ff, Input{Path: path, DurationMs: 60_000, Speech: fakeSpeech(8 * sr)},
			Job{Pair: pair(2, 2), LagMs: float64(lagMs), GainCap: GainCap(0.5), Out: out})
		if len(got[0]) != n {
			t.Fatalf("lag %d: length %d, want %d", lagMs, len(got[0]), n)
		}
		for c, name := range []string{"left", "right"} {
			a, b := sr, n-sr
			var ee, ww float64
			for i := a; i < b; i++ {
				d := float64(got[c][i] - want[c][i])
				ee += d * d
				ww += float64(want[c][i]) * float64(want[c][i])
			}
			snr := 10 * math.Log10(ww/ee)
			t.Logf("lag %d ms, %s: SNR %.1f dB", lagMs, name, snr)
			if snr < 25 {
				t.Errorf("lag %d ms, %s: SNR %.1f dB", lagMs, name, snr)
			}
		}
		// the side is the voice-over's own samples
		for i := 0; i < n; i += 997 {
			if d := (got[0][i] - got[1][i]) - (vo[0][i] - vo[1][i]); math.Abs(float64(d)) > 1e-5 {
				t.Fatalf("lag %d: the side changed at %d by %g", lagMs, i, d)
			}
		}
	}
}

// The model is run as the job is: one thread beside a viewer, held while busy.
func TestCleanStereoOptions(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	orig := originalStereo(5*sr, 44)
	vo, _ := voiceOverOver(orig, voMix{})
	path := muxTracks(t, ff, vo, orig)
	busy := func() bool { return false }
	var got audioml.Options
	inner := fakeSpeech(0)
	in := Input{Path: path, DurationMs: 5000, OneThread: true, Busy: busy, Limit: time.Hour,
		Speech: func(ctx context.Context, r io.Reader, w io.Writer, o audioml.Options) error {
			got = o
			return inner(ctx, r, w, o)
		}}
	cleanMLPCM(t, ff, in, Job{Pair: pair(2, 2), Out: filepath.Join(t.TempDir(), "out.mka")})
	if !got.OneThread || got.Busy == nil || got.Limit != time.Hour {
		t.Fatalf("options %+v", got)
	}
}

// A model that dies, or a cancel while the feed waits for room, ends the job
// with its error and leaves no file.
func TestCleanStereoFailure(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	orig := originalStereo(60*sr, 45)
	vo, _ := voiceOverOver(orig, voMix{})
	path := muxTracks(t, ff, vo, orig)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for name, speech := range map[string]SpeechFunc{
		"killed": func(_ context.Context, r io.Reader, _ io.Writer, _ audioml.Options) error {
			_, _ = io.CopyN(io.Discard, r, 1<<20)
			return audioml.ErrKilled
		},
		// takes all it can and gives nothing: the queue fills, then the cancel
		"cancelled": func(ctx context.Context, r io.Reader, _ io.Writer, _ audioml.Options) error {
			time.AfterFunc(500*time.Millisecond, cancel)
			_, err := io.Copy(io.Discard, r)
			return err
		},
	} {
		out := filepath.Join(t.TempDir(), "out.mka")
		use := ctx
		if name == "killed" {
			use = context.Background()
		}
		errs := cleanAll(use, ff, Input{Path: path, DurationMs: 60_000, Speech: speech}, []Job{{Pair: pair(2, 2), Out: out}}, pcmCodec)
		switch {
		case name == "killed" && !errors.Is(errs[0], audioml.ErrKilled), name == "cancelled" && !errors.Is(errs[0], context.Canceled):
			t.Errorf("%s: %v", name, errs[0])
		}
		for _, p := range []string{out, out + ".tmp"} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("%s: left %s", name, p)
			}
		}
	}
}
