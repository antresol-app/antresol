package worker

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"slices"
	"strings"

	"github.com/antresol-app/antresol/internal/audioml"
)

// Whisper's multilingual tokens: the start of a transcript, then one token
// per language in this order (openai/whisper, tokenizer.py), here by their
// ISO 639-2/B codes. "haw" has no other code; "jw" is Javanese.
const (
	startToken = 50258
	firstLang  = 50259
)

var languages = strings.Fields(`
	eng chi ger spa rus kor fre jpn por tur pol cat dut ara swe ita ind hin fin vie
	heb ukr gre may cze rum dan hun tam nor tha urd hrv bul lit lat mao mal wel slo
	tel per lav ben srp aze slv kan est mac bre baq ice arm nep mon bos kaz alb swa
	glg mar pan sin khm sna yor som afr oci geo bel tgk snd guj amh yid lao uzb fao
	hat pus tuk nno mlt san ltz bur tib tgl mlg asm tat haw lin hau bak jav sun`)

// silentDB: an excerpt quieter than this (RMS, dBFS) is not put to the
// model, which would name a language for silence too.
const silentDB = -60

// Listener returns the decoder's logits after the start token for one
// excerpt's log-mel features.
type Listener func(mel []float32) ([]float32, error)

// Languages answers each excerpt of r (uint32 LE count, then that many
// float32 LE samples at 16 kHz) with a JSON line of audioml.Guess on w.
func Languages(r io.Reader, w io.Writer, listen Listener) error {
	br := bufio.NewReader(r)
	enc := json.NewEncoder(w)
	for {
		var head [4]byte
		if _, err := io.ReadFull(br, head[:]); err == io.EOF {
			return nil
		} else if err == io.ErrUnexpectedEOF {
			return ErrInput
		} else if err != nil {
			return err
		}
		n := binary.LittleEndian.Uint32(head[:])
		if n > audioml.MaxExcerpt {
			return ErrInput
		}
		raw := make([]byte, 4*n)
		if _, err := io.ReadFull(br, raw); err != nil {
			return ErrInput
		}
		x := make([]float32, n)
		var square float64
		for i := range x {
			v := math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
			if v != v || v > math.MaxFloat32 || v < -math.MaxFloat32 {
				v = 0
			}
			x[i] = v
			square += float64(v) * float64(v)
		}
		g := audioml.Guess{Silent: true}
		if n > 0 && 10*math.Log10(square/float64(n)) > silentDB {
			logits, err := listen(logMel(x))
			if err != nil {
				return err
			}
			g = guess(logits)
		}
		if err := enc.Encode(g); err != nil {
			return err
		}
	}
}

// guess is the softmax of the language tokens' logits.
func guess(logits []float32) audioml.Guess {
	l := logits[firstLang : firstLang+len(languages)]
	top := float64(slices.Max(l))
	p := make([]float64, len(l))
	var sum float64
	for i, v := range l {
		p[i] = math.Exp(float64(v) - top)
		sum += p[i]
	}
	order := make([]int, len(p))
	for i := range order {
		order[i] = i
		p[i] /= sum
	}
	slices.SortStableFunc(order, func(a, b int) int {
		switch {
		case p[a] > p[b]:
			return -1
		case p[a] < p[b]:
			return 1
		}
		return 0
	})
	g := audioml.Guess{Lang: languages[order[0]], Prob: p[order[0]], Probs: map[string]float64{}}
	for rank, i := range order {
		if rank < 5 || languages[i] == "rus" || languages[i] == "ukr" {
			g.Probs[languages[i]] = p[i]
		}
	}
	return g
}
