// Package worker is what the helper (cmd/antresol-audioml) does with the
// models: the transforms around them and the streaming. Pure Go; the models
// are functions here, so it is tested without the runtime.
package worker

import (
	"math"

	"github.com/antresol-app/antresol/internal/dsp"
)

const (
	// Bandit v2's spectrogram: 2048-point frames every 512 samples.
	nfft = 2048
	hop  = 512
	bins = nfft/2 + 1
)

// hann is the periodic Hann window of n points.
func hann(n int) []float64 {
	w := make([]float64, n)
	for i := range w {
		w[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n))
	}
	return w
}

// reflectPad pads x by n on both sides, mirrored without repeating the edge
// (numpy's "reflect"); len(x) > n.
func reflectPad(x []float32, n int) []float32 {
	out := make([]float32, len(x)+2*n)
	copy(out[n:], x)
	for i := range n {
		out[n-1-i] = x[i+1]
		out[n+len(x)+i] = x[len(x)-2-i]
	}
	return out
}

// stft is the centred spectrogram of chunks of one length, as the model
// reads and writes it: scaled by 1/sqrt(Σw²).
type stft struct {
	fft    *dsp.FFT
	w      []float64
	scale  float64
	buf    []complex128
	n      int // samples of a chunk
	frames int
}

func newSTFT(n int) *stft {
	s := &stft{fft: dsp.NewFFT(nfft), w: hann(nfft), buf: make([]complex128, nfft), n: n, frames: 1 + n/hop}
	for _, v := range s.w {
		s.scale += v * v
	}
	s.scale = math.Sqrt(s.scale)
	return s
}

// forward fills spec [frames][bins][re, im] from x (len n).
func (s *stft) forward(x, spec []float32) {
	p := reflectPad(x, nfft/2)
	for f := range s.frames {
		for i := range s.buf {
			s.buf[i] = complex(float64(p[f*hop+i])*s.w[i], 0)
		}
		s.fft.Transform(s.buf, false)
		out := spec[f*bins*2:]
		for k := range bins {
			out[2*k] = float32(real(s.buf[k]) / s.scale)
			out[2*k+1] = float32(imag(s.buf[k]) / s.scale)
		}
	}
}

// inverse returns the n samples of spec [bins][frames][re, im] (the model's
// output order): windowed overlap-add divided by the summed window squares.
func (s *stft) inverse(spec []float32) []float64 {
	y := make([]float64, nfft+hop*(s.frames-1))
	d := make([]float64, len(y))
	for f := range s.frames {
		for k := range bins {
			at := 2 * (k*s.frames + f)
			v := complex(float64(spec[at])*s.scale, float64(spec[at+1])*s.scale)
			s.buf[k] = v
			if k > 0 && k < nfft/2 {
				s.buf[nfft-k] = complex(real(v), -imag(v))
			}
		}
		// a real signal's DC and Nyquist have no imaginary part
		s.buf[0] = complex(real(s.buf[0]), 0)
		s.buf[nfft/2] = complex(real(s.buf[nfft/2]), 0)
		s.fft.Transform(s.buf, true)
		for i := range nfft {
			y[f*hop+i] += real(s.buf[i]) / nfft * s.w[i]
			d[f*hop+i] += s.w[i] * s.w[i]
		}
	}
	for i := range y {
		y[i] /= max(d[i], 1e-6)
	}
	return y[nfft/2 : nfft/2+s.n]
}
