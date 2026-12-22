package worker

import (
	"fmt"

	"github.com/antresol-app/antresol/internal/audioml/ort"
)

// Bandit is the speech model over a session of Bandit v2's speech head:
// "spec" [1, frames, bins, 2] in, "speech" [1, bins, frames, 2] out.
func Bandit(s *ort.Session) Model {
	t := newSTFT(chunkSamples)
	spec := make([]float32, t.frames*bins*2)
	return func(chunk []float32) ([]float64, error) {
		t.forward(chunk, spec)
		out, err := s.Run([]ort.Tensor{{Name: "spec", Shape: []int64{1, int64(t.frames), bins, 2}, Float: spec}}, "speech")
		if err != nil {
			return nil, err
		}
		if len(out.Float) != len(spec) {
			return nil, fmt.Errorf("speech model: output of shape %v", out.Shape)
		}
		return t.inverse(out.Float), nil
	}
}

// Whisper is the language listener over a Whisper encoder and a decoder
// without past: one step from the start token.
func Whisper(encoder, decoder *ort.Session) Listener {
	return func(mel []float32) ([]float32, error) {
		h, err := encoder.Run([]ort.Tensor{{Name: "input_features", Shape: []int64{1, melBands, melFrames}, Float: mel}}, "last_hidden_state")
		if err != nil {
			return nil, err
		}
		h.Name = "encoder_hidden_states"
		out, err := decoder.Run([]ort.Tensor{{Name: "input_ids", Shape: []int64{1, 1}, Int64: []int64{startToken}}, h}, "logits")
		if err != nil {
			return nil, err
		}
		if len(out.Float) < firstLang+len(languages) {
			return nil, fmt.Errorf("decoder: output of shape %v", out.Shape)
		}
		return out.Float, nil
	}
}
