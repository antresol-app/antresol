package worker

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/antresol-app/antresol/internal/audioml"
)

// The speech model hears chunks of 8 s every 7 s. A hop of 4 s gave the
// same result in the reference (49 dB apart) at twice the time.
const (
	chunkSamples = 8 * audioml.SpeechRate
	hopSamples   = audioml.SpeechHop
)

// ErrInput: stdin is not whole float32 samples.
var ErrInput = errors.New("input is not raw float32 PCM")

// Model returns the speech of one chunk of chunkSamples samples.
type Model func(chunk []float32) ([]float64, error)

// Speech reads raw float32 LE mono from r and writes as many samples of
// model's speech to w, holding one chunk at a time.
//
// The signal is preceded by chunk−hop of silence and chunks start every hop
// until the last sample is covered; where they overlap they are cross-faded
// by their Hann weights.
func Speech(r io.Reader, w io.Writer, model Model) error {
	return stream(r, w, chunkSamples, hopSamples, model)
}

func stream(r io.Reader, w io.Writer, n, h int, model Model) error {
	lead := n - h
	weight := make([]float64, n) // numpy's symmetric Hann, never zero
	for i := range weight {
		weight[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n-1)) + 1e-4
	}
	var (
		br      = bufio.NewReaderSize(r, 1<<16)
		bw      = bufio.NewWriterSize(w, 1<<16)
		window  = make([]float32, n) // p[a : a+n]
		sum     = make([]float64, n) // Σ speech·weight over window
		wsum    = make([]float64, n) // Σ weight
		raw     = make([]byte, 4*n)
		total   = 0 // samples read
		written = 0
		eof     = false
		filled  = lead // of window: the leading silence
	)
	for a := 0; ; a += h {
		// fill the window up to p[a+n]
		if !eof {
			want := n - filled
			got, err := io.ReadFull(br, raw[:4*want])
			switch {
			case err == io.EOF || err == io.ErrUnexpectedEOF:
				eof = true
				if got%4 != 0 {
					return ErrInput
				}
			case err != nil:
				return err
			}
			for i := range got / 4 {
				v := math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
				if v != v || v > math.MaxFloat32 || v < -math.MaxFloat32 {
					v = 0 // one NaN would poison the whole chunk
				}
				window[filled+i] = v
			}
			total += got / 4
			filled += got / 4
		}
		clear(window[filled:])
		if eof && (total == 0 || a >= lead+total) {
			break
		}
		y, err := model(window)
		if err != nil {
			return err
		}
		if len(y) != n {
			return fmt.Errorf("the model returned %d samples for %d", len(y), n)
		}
		for i := range n {
			sum[i] += y[i] * weight[i]
			wsum[i] += weight[i]
		}
		// p[a : a+h] is final: output sample j is p[lead+j]
		for i := range h {
			if j := a + i - lead; j == written && (!eof || j < total) {
				var b [4]byte
				binary.LittleEndian.PutUint32(b[:], math.Float32bits(float32(sum[i]/wsum[i])))
				if _, err := bw.Write(b[:]); err != nil {
					return err
				}
				written++
			}
		}
		if err := bw.Flush(); err != nil {
			return err
		}
		copy(window, window[h:])
		copy(sum, sum[h:])
		copy(wsum, wsum[h:])
		clear(sum[n-h:])
		clear(wsum[n-h:])
		filled = max(filled-h, 0)
	}
	if written != total {
		return fmt.Errorf("wrote %d samples of %d", written, total)
	}
	return nil
}
