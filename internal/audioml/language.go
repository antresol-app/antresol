package audioml

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
)

// Guess is what the language model heard in one excerpt.
type Guess struct {
	// Lang is the likeliest language, an ISO 639-2/B code ("rus", "eng",
	// "ukr", "ger", …); "" when Silent.
	Lang string `json:"lang"`
	// Prob is its probability among the model's languages.
	Prob float64 `json:"prob"`
	// Probs holds the likeliest few, and always "rus" and "ukr".
	Probs map[string]float64 `json:"probs,omitempty"`
	// NoSpeech is Whisper's probability that there is no speech at all.
	NoSpeech float64 `json:"no_speech,omitempty"`
	// Silent: nothing to hear (too quiet, and the model was not asked) or,
	// by NoSpeech, clearly no speech. No Lang then.
	Silent bool `json:"silent,omitempty"`
}

// Languages tells each excerpt's language: excerpts are mono float32
// samples at LanguageRate, at most MaxExcerpt of each is heard. The guesses
// are in the excerpts' order; Decide turns them into one answer.
//
// The model names a language for any sound, so the excerpts should hold
// speech. Tones, noise and music are mostly told by Whisper's no-speech
// probability, but that is no speech detector: where the excerpts can be
// chosen or the speech isolated first (Speech), do.
func (h *Helper) Languages(ctx context.Context, encoder, decoder string, excerpts [][]float32, o Options) ([]Guess, error) {
	if len(excerpts) == 0 {
		return nil, nil
	}
	var in []io.Reader
	for _, x := range excerpts {
		x = x[:min(len(x), MaxExcerpt)]
		b := make([]byte, 4+4*len(x))
		binary.LittleEndian.PutUint32(b, uint32(len(x)))
		for i, v := range x {
			binary.LittleEndian.PutUint32(b[4+4*i:], math.Float32bits(v))
		}
		in = append(in, bytes.NewReader(b))
	}
	var out bytes.Buffer
	if _, err := h.run(ctx, o, io.MultiReader(in...), &out, "language", "--encoder", encoder, "--decoder", decoder); err != nil {
		return nil, err
	}
	var guesses []Guess
	for dec := json.NewDecoder(&out); ; {
		var g Guess
		if err := dec.Decode(&g); err == io.EOF {
			break
		} else if err != nil {
			return nil, &HelperError{Err: err}
		}
		guesses = append(guesses, g)
	}
	if len(guesses) != len(excerpts) {
		return nil, &HelperError{Err: fmt.Errorf("%d answers for %d excerpts", len(guesses), len(excerpts))}
	}
	return guesses, nil
}

// The thresholds of Decide. A wrong tag is worse than none: an untagged
// track stays as it was, a mistagged one is offered to the wrong viewer.
const (
	voteProb    = 0.5  // an excerpt votes for its language from this
	meanProb    = 0.6  // the winner's mean probability over all heard
	dissentProb = 0.8  // one excerpt this sure of another language vetoes
	slavicMean  = 0.85 // rus and ukr: the winner's mean probability
	slavicOther = 0.25 // rus and ukr: the most any excerpt gives the other
	// one vote for the winner must be clearly speech: synthetic music gave
	// NoSpeech 0.50 and a confident language, speech alone under 0.05
	clearSpeech = 0.4
)

// Decide gives one language for a track from the guesses of several
// excerpts of it, or ok false ("unsure"). Silent excerpts do not count. At
// least two heard ones and two thirds of all heard must vote for the winner,
// one of them clearly speech.
// Russian and Ukrainian, which the model confuses, need every excerpt to
// agree and none to lean towards the other.
func Decide(guesses []Guess) (lang string, ok bool) {
	var heard []Guess
	votes := map[string]int{}
	for _, g := range guesses {
		if g.Silent {
			continue
		}
		heard = append(heard, g)
		if g.Prob >= voteProb {
			votes[g.Lang]++
		}
	}
	for l, n := range votes {
		if n > votes[lang] || (n == votes[lang] && l < lang) {
			lang = l
		}
	}
	if votes[lang] < 2 || 3*votes[lang] < 2*len(heard) {
		return "", false
	}
	other := map[string]string{"rus": "ukr", "ukr": "rus"}[lang]
	sum, clear := 0.0, false
	for _, g := range heard {
		clear = clear || g.Lang == lang && g.Prob >= voteProb && g.NoSpeech < clearSpeech
		p := g.Probs[lang]
		if g.Lang == lang {
			p = g.Prob
		}
		sum += p
		if g.Lang != lang && g.Prob >= dissentProb {
			return "", false
		}
		if other != "" && (g.Lang != lang || g.Probs[other] > slavicOther) {
			return "", false
		}
	}
	want := meanProb
	if other != "" {
		want = slavicMean
	}
	if !clear || sum/float64(len(heard)) < want {
		return "", false
	}
	return lang, true
}
