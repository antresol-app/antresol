package optimize

import (
	"math"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// Input is what Decide knows of a file: what ffprobe found, where it is,
// how big it is, and whether a CUE sheet splits it into tracks. OrigLang
// (the title's original language, ISO 639-1; "" unknown) and Studios (the
// favourite voice-over studios, best first) choose the audio tracks a video
// keeps under the «ru_orig» track choice.
type Input struct {
	Probe    media.ProbeResult
	Path     string
	Size     int64
	CueSplit bool
	OrigLang string
	Studios  []string
}

// Decision says whether and how a file is re-encoded. Skip is the reason it
// is not (a code whose text is the i18n key optimize.skip.<code>); Do is
// false then. OutHeight and VideoBitrate are the picture's size and rate
// (bit/s); EstBytes is the whole file's size to expect; EncodeTime how long
// the encode takes on the GPU, to be fitted into a schedule window.
//
// Audio is what the audio rule does with each audio track of a video (nil:
// the rule is off, every track is copied), AudioSaving what that saves.
// AudioOnly: the picture is copied as it is and only the audio changes
// (VideoBitrate is 0, OutHeight the source's).
type Decision struct {
	Do           bool
	Skip         string
	OutHeight    int
	VideoBitrate int64
	EstBytes     int64
	OutExt       string
	EncodeTime   time.Duration
	Audio        []AudioPlan
	AudioSaving  int64
	AudioOnly    bool
}

// The bitrate a video gets is the source's, scaled down by the quality's
// ratio and by the pixels that remain, but never above the quality's cap
// for 1080p (scaled to the picture size). A library of Blu-ray
// remuxes is 25-45 Mbit/s: for those the cap decides. Both tables are
// tuned for 1080p remuxes and WEB-DLs.
var (
	qualityRatio   = map[string]float64{"high": .65, "balanced": .5, "compact": .38}
	qualityCap1080 = map[string]float64{"high": 10e6, "balanced": 7e6, "compact": 5e6}
)

const (
	// floorBitrate1080 is the least a 1080p picture is given: below it the
	// source is already so small that HEVC cannot hold its quality.
	floorBitrate1080 = 1e6
	// encodeSpeed: hevc_qsv in low-power mode encodes a 1080p remux at
	// 8.5x realtime (measured on an Intel Alder Lake iGPU); 8 leaves some
	// room.
	encodeSpeed = 8
	// audioEncodeSpeed: libmp3lame runs far faster than any video encode;
	// this only has to keep the estimate off zero.
	audioEncodeSpeed = 50
)

// The bit rates of the audio a video carries, when its own are unknown
// (they come out of the size arithmetic): surround is DTS/AC-3 core or
// lossless, stereo is AAC/AC-3.
const (
	surroundBitrate = 640_000
	stereoBitrate   = 192_000
)

// mp3Bitrate is the average bit rate of each MP3 choice: 320 and 256 are
// constant; V0 averages about 245 kbit/s on music.
var mp3Bitrate = map[string]int64{"320": 320_000, "v0": 245_000, "256": 256_000}

// losslessAudio: the codecs of the music the optimizer touches.
func losslessAudio(codec string) bool {
	switch codec {
	case "flac", "alac", "wavpack", "ape":
		return true
	}
	return strings.HasPrefix(codec, "pcm_")
}

// Decide works out what to do with the file in under p. A manual job (one
// somebody asked for) skips the checks that judge worth (not_worth), but
// never those that find nothing to do (conforms) or something that must not
// be touched (dolby_vision, interlaced, cue_split, not_lossless). minSavingPct is the
// share of the size the encode must save for an automatic job.
func Decide(in Input, p Params, minSavingPct int, manual bool) Decision {
	if p.Kind == "audio" {
		return decideAudio(in, p, minSavingPct, manual)
	}
	return decideVideo(in, p, minSavingPct, manual)
}

// worth reports whether an estimate of est bytes saves enough of size.
func worth(est, size int64, minSavingPct int) bool {
	return float64(est) <= float64(size)*float64(100-minSavingPct)/100
}

// slimWorthBytes: an audio-only job is worth it when it saves at least this
// much, whatever share of the file that is (or when it meets the minimum
// saving's share, if that is less). The audio's re-encode is cheap (no
// GPU, minutes) and transparent, where a picture's costs hours and some
// quality: the share that gates a picture is the wrong gate for it.
const slimWorthBytes = 300_000_000

// slimWorth reports whether an audio-only job saving saved bytes of a file
// of size is worth it.
func slimWorth(saved, size int64, minSavingPct int) bool {
	return saved >= slimWorthBytes || worth(size-saved, size, minSavingPct)
}

// decideVideo is the picture's decision (decidePicture) with the audio
// rule's on top: the heavy audio is slimmed in the same pass as the
// picture, and a file whose picture is left alone (it conforms, or it is
// Dolby Vision or interlaced, which a copy keeps as they are) but whose
// audio would change becomes an audio-only job. A picture's job is judged
// by the minimum saving's share as before, on both savings; when it is not
// worth it, the audio alone still makes an audio-only job if it is
// (slimWorth).
func decideVideo(in Input, p Params, minSavingPct int, manual bool) Decision {
	d := decidePicture(in, p)
	if d.Skip == "no_probe" {
		return d
	}
	plan := planAudio(in, p)
	saved, changes := audioSaving(plan)
	audioOnly := func() Decision {
		v := in.Probe.Video
		return Decision{Do: true, AudioOnly: true, OutHeight: v.Height, OutExt: ".mkv", Audio: plan, AudioSaving: saved,
			EstBytes: max(in.Size-saved, 0), EncodeTime: slimTime(plan, in.Probe.DurationMs, in.Size)}
	}
	if d.Do {
		if changes {
			d.Audio, d.AudioSaving = plan, saved
			d.EstBytes = max(d.EstBytes-saved, 0)
		}
		if manual || worth(d.EstBytes, in.Size, minSavingPct) {
			return d
		}
		if changes && slimWorth(saved, in.Size, minSavingPct) {
			return audioOnly()
		}
		return Decision{Skip: "not_worth"}
	}
	if !changes {
		return d
	}
	if manual || slimWorth(saved, in.Size, minSavingPct) {
		return audioOnly()
	}
	return Decision{Skip: "not_worth"}
}

// decidePicture judges the picture of a video: whether it is re-encoded, at
// what height and bit rate, and what the file comes to then. The worth of
// it is decideVideo's to judge.
func decidePicture(in Input, p Params) Decision {
	v := in.Probe.Video
	dur := in.Probe.DurationMs
	if v == nil || v.Height <= 0 || dur <= 0 || in.Size <= 0 {
		return Decision{Skip: "no_probe"}
	}
	if v.DolbyVision {
		return Decision{Skip: "dolby_vision"}
	}
	// efficient codecs are left as they are: only a taller picture than the
	// cap makes them worth a re-encode
	efficient := false
	switch media.NormCodec(v.Codec) {
	case "hevc", "av1", "vp9":
		efficient = true
	}
	fits := p.MaxHeight == 0 || v.Height <= p.MaxHeight
	if fits && (efficient || !p.HEVC) {
		return Decision{Skip: "conforms"}
	}

	// the encode and the scaler treat the picture as progressive: woven
	// fields would pass every check and only show as combing in a player
	if v.Interlaced() {
		return Decision{Skip: "interlaced"}
	}

	outH := v.Height
	if !fits {
		outH = p.MaxHeight
	}
	srcW := v.Width
	if srcW <= 0 {
		srcW = v.Height * 16 / 9
	}
	outW := int(math.Trunc(float64(outH)*float64(srcW)/float64(v.Height)/2)) * 2
	outPixels := float64(outW) * float64(outH)
	pix := outPixels / (float64(srcW) * float64(v.Height))
	k := math.Pow(outPixels/(1920*1080), .75)

	// The stream's own rate may be the container's (probe.go falls back to
	// it), which includes the audio: the size arithmetic bounds it.
	// The audio's size is its tracks' own when the file says (trackBytes),
	// else what their layout usually takes.
	audio := int64(0)
	for _, a := range in.Probe.Audio {
		n, _ := trackBytes(a, dur)
		audio += n
	}
	srcVideo := (in.Size - audio) * 8 * 1000 / dur
	if (v.BitRate > 0 && v.BitRate < srcVideo) || srcVideo <= 0 {
		srcVideo = v.BitRate
	}
	if srcVideo <= 0 {
		return Decision{Skip: "no_probe"}
	}

	ratio := 1.0
	if !efficient {
		ratio = qualityRatio[p.Quality]
		if ratio == 0 {
			ratio = qualityRatio["balanced"]
		}
	}
	capRate := qualityCap1080[p.Quality]
	if capRate == 0 {
		capRate = qualityCap1080["balanced"]
	}
	target := math.Min(float64(srcVideo)*ratio*math.Pow(pix, .75), capRate*k)
	target = math.Max(target, floorBitrate1080*k)

	d := Decision{Do: true, OutHeight: outH, VideoBitrate: int64(math.Round(target)), OutExt: ".mkv"}
	// the audio, subtitles and the rest keep their size; only the video
	// part of the file changes
	rest := max(in.Size-srcVideo*dur/8000, 0)
	d.EstBytes = d.VideoBitrate*dur/8000 + rest
	d.EncodeTime = time.Duration(dur) * time.Millisecond / encodeSpeed
	return d
}

func decideAudio(in Input, p Params, minSavingPct int, manual bool) Decision {
	dur := in.Probe.DurationMs
	if len(in.Probe.Audio) == 0 || dur <= 0 || in.Size <= 0 {
		return Decision{Skip: "no_probe"}
	}
	if in.CueSplit {
		return Decision{Skip: "cue_split"}
	}
	if !losslessAudio(in.Probe.Audio[0].Codec) {
		return Decision{Skip: "not_lossless"}
	}
	rate := mp3Bitrate[p.MP3]
	if rate == 0 {
		rate = mp3Bitrate["320"]
	}
	d := Decision{Do: true, OutExt: ".mp3", EstBytes: rate * dur / 8000,
		EncodeTime: time.Duration(dur) * time.Millisecond / audioEncodeSpeed}
	if !manual && !worth(d.EstBytes, in.Size, minSavingPct) {
		return Decision{Skip: "not_worth"}
	}
	return d
}

// audioArgs is the audio plan as the ffmpeg command takes it; nil when every
// track is copied.
func (d Decision) audioArgs() []media.OptimizeAudio {
	if d.Audio == nil {
		return nil
	}
	out := make([]media.OptimizeAudio, len(d.Audio))
	for i, pl := range d.Audio {
		out[i] = pl.OptimizeAudio
	}
	return out
}

// dropped are the audio tracks (by index) the plan leaves out.
func (d Decision) dropped() map[int]bool {
	out := map[int]bool{}
	for _, pl := range d.Audio {
		if pl.Action == media.AudioDrop {
			out[pl.Index] = true
		}
	}
	return out
}
