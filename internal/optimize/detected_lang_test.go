package optimize

import (
	"encoding/json"
	"testing"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/media"
)

// heard lays statements of source over a file whose tracks say nothing (tags:
// the file's own, by position).
func heard(source string, tags []string, said map[int]string) []media.AudioStream {
	p := media.ProbeResult{}
	for i, l := range tags {
		p.Audio = append(p.Audio, media.AudioStream{Index: i + 1, Codec: "ac3", Channels: 2, Lang: l})
	}
	set := audiolang.Set{}
	layout := audiolang.Layout(p.Audio)
	for i, l := range said {
		set[i] = []audiolang.Statement{{Source: source, Lang: l, Layout: layout}}
	}
	set.Apply(&p)
	// as stored in files.probe_json and read back
	b, _ := json.Marshal(p)
	var out media.ProbeResult
	_ = json.Unmarshal(b, &out)
	return out.Audio
}

// A guess by the language model never drops a track, and a language stated by
// hand for one track does not leave the unnamed ones to be dropped.
func TestKeptTracksAndStatedLanguages(t *testing.T) {
	for _, c := range []struct {
		name  string
		audio []media.AudioStream
	}{
		{"original heard, voice-over unsure", heard(audiolang.Detected, []string{"", ""}, map[int]string{2: "eng"})},
		{"original heard, voice-over misheard", heard(audiolang.Detected, []string{"", ""}, map[int]string{1: "ukr", 2: "eng"})},
		{"original stated, voice-over still unnamed", heard(audiolang.Manual, []string{"", ""}, map[int]string{2: "eng"})},
		{"one stated, two unnamed", heard(audiolang.Manual, []string{"", "und", ""}, map[int]string{3: "eng"})},
	} {
		keep := keptTracks(c.audio, TracksRuOrig, "en", nil)
		for _, a := range c.audio {
			if !keep[a.Index] {
				t.Errorf("%s: track %d dropped (%v)", c.name, a.Index, keep)
			}
		}
	}
	// stated in full, the rule works as for tagged tracks
	keep := keptTracks(heard(audiolang.Manual, []string{"", "", ""}, map[int]string{1: "rus", 2: "eng", 3: "ger"}), TracksRuOrig, "en", nil)
	if !keep[1] || !keep[2] || keep[3] {
		t.Errorf("all stated: %v", keep)
	}
}
