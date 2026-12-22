package channels

import (
	"context"
	"testing"

	"github.com/antresol-app/antresol/internal/media"
)

// The second look at a file is for the profiles only: what the stored probe
// says beside them, a stated language among it, stays.
func TestEncoderProbeKeepsStoredLanguages(t *testing.T) {
	t.Parallel()
	stored := media.ProbeResult{Audio: []media.AudioStream{{Index: 1, Codec: "aac", Lang: "rus", Stated: true}}}
	s := &Service{Probe: func(context.Context, string) (media.ProbeResult, error) {
		return media.ProbeResult{Audio: []media.AudioStream{{Index: 1, Codec: "aac", Profile: "LC"}}}, nil
	}}
	for range 2 { // probed, then from the cache
		p := s.encoderProbe(context.Background(), 1, "/x/a.mkv", stored)
		if a := p.Audio[0]; a.Profile != "LC" || a.Lang != "rus" || !a.Stated {
			t.Fatalf("%+v", a)
		}
	}
	if stored.Audio[0].Profile != "" {
		t.Fatal("the stored probe was written into")
	}
}
