package worker

import (
	"math"

	"github.com/antresol-app/antresol/internal/dsp"
)

// Whisper's input: 30 s at 16 kHz as 80 log-mel bands every 10 ms.
const (
	melN      = 400 // frame: 16 · 25
	melHop    = 160
	melBins   = melN/2 + 1
	melBands  = 80
	melFrames = 3000
	melInput  = melHop * melFrames
)

// melScale is Slaney's: linear below 1 kHz, logarithmic above.
func melScale(hz float64) float64 {
	if hz < 1000 {
		return hz * 3 / 200
	}
	return 15 + math.Log(hz/1000)*27/math.Log(6.4)
}

func melHz(m float64) float64 {
	if m < 15 {
		return m * 200 / 3
	}
	return 1000 * math.Exp((m-15)*math.Log(6.4)/27)
}

// melFilters are the triangular filters librosa makes (area-normalised),
// 0…8 kHz.
func melFilters() *[melBands][melBins]float64 {
	var edge [melBands + 2]float64
	top := melScale(8000)
	for i := range edge {
		edge[i] = melHz(top * float64(i) / (melBands + 1))
	}
	var f [melBands][melBins]float64
	for b := range melBands {
		lo, mid, hi := edge[b], edge[b+1], edge[b+2]
		for k := range melBins {
			hz := float64(k) * 16000 / melN
			v := max(0, min((hz-lo)/(mid-lo), (hi-hz)/(hi-mid)))
			f[b][k] = v * 2 / (hi - lo)
		}
	}
	return &f
}

// dft400 is the 400-point DFT of a real frame as 25 16-point FFTs followed
// by 16 columns of 25 (Cooley–Tukey, 400 = 16·25).
type dft400 struct {
	fft     *dsp.FFT
	twiddle [melN]complex128 // e^{-2πik/400}
	col     [25][16]complex128
}

func newDFT400() *dft400 {
	d := &dft400{fft: dsp.NewFFT(16)}
	for k := range d.twiddle {
		s, c := math.Sincos(-2 * math.Pi * float64(k) / melN)
		d.twiddle[k] = complex(c, s)
	}
	return d
}

// power writes |DFT(x)|² of the first melBins frequencies of x (len 400).
func (d *dft400) power(x []float64, out []float64) {
	for r := range 25 {
		for i := range 16 {
			d.col[r][i] = complex(x[25*i+r], 0)
		}
		d.fft.Transform(d.col[r][:], false)
	}
	for k := range melBins {
		var sum complex128
		for r := range 25 {
			sum += d.col[r][k%16] * d.twiddle[r*k%melN]
		}
		out[k] = real(sum)*real(sum) + imag(sum)*imag(sum)
	}
}

// logMel is Whisper's feature extraction: x (16 kHz, at most 30 s of it)
// padded with silence to 30 s, as [melBands][melFrames].
func logMel(x []float32) []float32 {
	pad := make([]float32, melInput)
	copy(pad, x)
	p := reflectPad(pad, melN/2)
	w, filters, d := hann(melN), melFilters(), newDFT400()
	out := make([]float32, melBands*melFrames)
	frame, power := make([]float64, melN), make([]float64, melBins)
	peak := math.Inf(-1)
	logs := make([]float64, len(out))
	for f := range melFrames {
		for i := range frame {
			frame[i] = float64(p[f*melHop+i]) * w[i]
		}
		d.power(frame, power)
		for b := range melBands {
			var v float64
			for k, c := range filters[b] {
				v += c * power[k]
			}
			l := math.Log10(max(v, 1e-10))
			logs[b*melFrames+f] = l
			peak = max(peak, l)
		}
	}
	for i, l := range logs {
		out[i] = float32((max(l, peak-8) + 4) / 4)
	}
	return out
}
