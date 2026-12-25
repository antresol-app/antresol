package media

import (
	"fmt"
	"strings"

	"github.com/antresol-app/antresol/internal/i18n"
)

// Dialogue is «Усиление диалогов» of a session's audio track: the speech
// louder and the rest quieter, mixed while it plays. The speech is in the
// centre channel: of a 5.1 or 7.1 track itself, of a stereo one in the
// 3.0 track made from it beforehand (voclean's dialogue tracks: the speech
// the model isolated, and what is left of the left and the right).
type Dialogue struct {
	// Channels of the track played: 6, 8, or 3 for a dialogue track.
	Channels int
	// SpeechDB and OtherDB are the gains of the speech and of the rest.
	SpeechDB, OtherDB float64
}

// HasCentre: a track of ch channels has a centre channel to raise.
func HasCentre(ch int) bool { return ch == 6 || ch == 8 }

// WithDialogue is the decision d for a track with its dialogue enhanced:
// the audio is always re-encoded, so direct play becomes a remux. again
// decides for the probe it is given, as d was decided.
func WithDialogue(d Decision, p ProbeResult, c ClientCaps, b Dialogue, again func(ProbeResult) Decision) Decision {
	if d.AudioIndex < 0 || d.Unplayable != "" {
		return d
	}
	if d.Mode == "direct" {
		// no track is the browser's default: the file cannot be served as it is
		q := p
		q.Audio = make([]AudioStream, 0, len(p.Audio)+1)
		for _, a := range p.Audio {
			if a.Index == d.AudioIndex {
				a.Default = false
				q.Audio = append(q.Audio, a)
			}
		}
		q.Audio = append(q.Audio, AudioStream{Index: -1, Default: true})
		d = again(q)
	}
	d.AudioCopy = false
	d.Dialogue = &b
	d.Reason = strings.TrimPrefix(d.Reason+"; "+i18n.TL(c.Lang, "усиление диалогов"), "; ")
	return d
}

// graph is the filter graph from the track in to the stereo [dlg]. tempo:
// Decision.AudioInputTempo.
func (b Dialogue) graph(in string, tempo float64) string {
	head := "[" + in + "]"
	if t := atempoArgs(tempo); t != nil {
		head += t[1] + ","
	}
	// the usual stereo downmix with the centre apart (0.4: its headroom); a
	// dialogue track is the plain sum. Both then raised by what the compressor
	// takes from the speech of most films (5 and 3 dB): else the switch would
	// make a film quieter. The peaks it took leave the room.
	l, r, centre, level, ratio := "c0=c0+0.707*c4", "c1=c1+0.707*c5", 0.707, 0.4*1.75, 2.5
	switch b.Channels {
	case 8:
		l, r = l+"+0.707*c6", r+"+0.707*c7"
	case 3:
		l, r, centre, level, ratio = "c0=c0", "c1=c1", 1, 1.4, 2
	}
	return head + "aresample=48000,aformat=sample_fmts=fltp,asplit=2[dlgA][dlgB];" +
		fmt.Sprintf("[dlgA]pan=stereo|%s|%s,volume=%gdB[dlgBed];", l, r, b.OtherDB) +
		fmt.Sprintf("[dlgB]pan=mono|c0=c2,acompressor=threshold=-32dB:ratio=%g:attack=8:release=180,volume=%gdB,pan=stereo|c0=%g*c0|c1=%g*c0[dlgC];",
			ratio, b.SpeechDB, centre, centre) +
		fmt.Sprintf("[dlgBed][dlgC]amix=inputs=2:normalize=0,volume=%g,alimiter=limit=0.89:level=false[dlg]", level)
}
