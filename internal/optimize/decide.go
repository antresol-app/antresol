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
	// Shares are the learned prior shares by tier (Store.PriorShares); a
	// tier not in it, or nil, takes the default.
	Shares map[string]float64
	// RateMode is the rate mode the encoder's probes search in
	// (OptimizeEncoder.QualityMode), when the caller knows it: vbr spends
	// one round more (probeTime). Empty is taken as a quality parameter.
	RateMode string
}

// Decision says whether and how a file is re-encoded. Skip is the reason it
// is not (a code whose text is the i18n key optimize.skip.<code>); Do is
// false then. OutHeight is the picture's height; EstBytes is the whole
// file's size to expect (before the probes, the prior: priorShare);
// EncodeTime how long the probes and the encode take on the GPU, to be fitted
// into a schedule window.
//
// Rate, CropRight and CropBottom are what the picture is encoded at: Decide
// leaves them zero, the worker sets them from the probes (the quality
// parameter Search chose, the padding the probe encode showed).
//
// Audio is what the audio rule does with each audio track of a video (nil:
// the rule is off, every track is copied), AudioSaving what that saves.
// AudioOnly: the picture is copied as it is and only the audio changes
// (OutHeight is the source's).
type Decision struct {
	Do          bool
	Skip        string
	OutHeight   int
	EstBytes    int64
	OutExt      string
	EncodeTime  time.Duration
	Audio       []AudioPlan
	AudioSaving int64
	AudioOnly   bool

	Rate                  media.RateControl
	CropRight, CropBottom int
}

// priorShares are the share of its bytes a picture is expected to keep at
// each tier before any probe has been made (the suggestions, the queue's
// estimate) when no finished job of the tier says otherwise: the probes'
// estimate replaces it once the job runs. A tier that is none of the three
// is balanced.
var priorShares = map[string]float64{"high": .55, "balanced": .45, "compact": .35}

// priorShare is the tier's share learned from the finished jobs (learned,
// Store.PriorShares), else its default.
func priorShare(tier string, learned map[string]float64) float64 {
	t := tierName(tier)
	if v, ok := learned[t]; ok && v > 0 && v <= 1 {
		return v
	}
	return priorShares[t]
}

// How long the probes before an encode take, at encodeSpeed 8: the scans of
// the whole file (packet sizes, keyframe luma), the lift refs' round and the
// search's rounds.
//
// The scans grow with the file: scanShare of its duration. On the AMD box
// (Mesa VA-API, ffmpeg 7.1) a 24-minute episode read from a cold ZFS took
// about 3 min of them (0.125); read from the page cache only 0.01-0.02, so
// the cold figure is the one kept.
//
// A round encodes and measures (SSIM, XPSNR, lift on the CPU) every probe
// window: 10 s each, up to probeWindows of them (3 heavy, 2 dark, 1 normal),
// about one a minute of a short file, so at most 60 s of picture. Measured
// per window and round in the calibration (2026-12-16): 12 s at 1080p on
// the AMD box, 9.5 s on a heavier 1080p, 6.2 s at 720p, 3.7 s at 576p, about
// 6 s on Intel Alder Lake (QSV and VA-API) at 1080p, 15 s on the Mac's CPU
// (libx265) at 1080p. So a round runs at probePace of its picture's duration
// at 1080p, scaled by the pixels against 1080p's but by no less than
// minPixelShare (decoding, the filters and the process starts do not shrink
// with the picture). The old model (every file 5 rounds of 60 s at 0.9)
// overshot a 24-minute 1080p episode by 38-61 % (5:24 and 4:38 against
// 7:28) and a 3-minute clip by about 3 times (1:27-2:58 against 4:53).
// The lift refs' round encodes the dark windows alone, at most two. A vbr
// search spends searchRoundsVBR rounds, the quality parameters probeRounds.
const (
	scanShare     = 0.125
	probePace     = 1.2
	minPixelShare = 0.35
	probeRounds   = searchRounds
	probeWindows  = 6
	probeDarks    = 2
	probeWindow   = 10 * time.Second
	probeRoundMax = 60 * time.Second
)

// probeTime is how long the probes of a picture of durMs encoded at pixels
// (its width times height) in rate mode mode take: the scans, the lift
// refs' round and the search's rounds, scaled by the encode's speed against
// the 8 they were measured at. A search that ends early (nothing can pass)
// takes less.
func probeTime(durMs int64, pixels float64, mode string) time.Duration {
	rounds := probeRounds
	if mode == media.RateVBR {
		rounds = searchRoundsVBR
	}
	dur := time.Duration(max(durMs, 0)) * time.Millisecond
	n := time.Duration(min(max(int64(dur/time.Minute), 1), probeWindows))
	round := min(probeRoundMax, probeWindow*n, dur)
	ref := min(probeWindow*min(n, probeDarks), dur)
	pace := probePace * math.Max(minPixelShare, pixels/(1920*1080))
	t := float64(dur)*scanShare + (float64(rounds)*float64(round)+float64(liftRefRounds)*float64(ref))*pace
	return time.Duration(t * 8 / encodeSpeed)
}

const (
	// floorBitrate1080 is the least a 1080p picture is expected to keep
	// (the prior's floor, scaled to the picture size): below it the source
	// is already so small that HEVC cannot hold its quality with less.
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

// worthProbed is the size a quality search holds a value to (SizeJudge): the
// picture the probes expect (est, the whole file's estimate, less rest, what
// it holds besides the picture) is smaller than the source's (srcVideo),
// and, but for a manual job, the whole file saves enough of size (worth).
// The file is judged whole: a window of it may grow (windowFits).
func worthProbed(est, rest, srcVideo, size int64, minSavingPct int, manual bool) bool {
	return est-rest < srcVideo && (manual || worth(est, size, minSavingPct))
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
	if d.Do {
		if changes {
			d.Audio, d.AudioSaving = plan, saved
			d.EstBytes = max(d.EstBytes-saved, 0)
		}
		if manual || worth(d.EstBytes, in.Size, minSavingPct) {
			return d
		}
		if a, ok := audioOnlyPlan(in, plan, minSavingPct, false); ok {
			return a
		}
		return Decision{Skip: "not_worth"}
	}
	if !changes {
		return d
	}
	if a, ok := audioOnlyPlan(in, plan, minSavingPct, manual); ok {
		return a
	}
	return Decision{Skip: "not_worth"}
}

// audioOnlyInstead is the audio-only job a video becomes when its picture is
// left alone after all (the probes found it unreachable or not worth it): ok
// when the audio rule changes a track and that is worth it (slimWorth; a
// manual job whenever it changes one).
func audioOnlyInstead(in Input, p Params, minSavingPct int, manual bool) (Decision, bool) {
	if p.Kind == "audio" || in.Probe.Video == nil {
		return Decision{}, false
	}
	return audioOnlyPlan(in, planAudio(in, p), minSavingPct, manual)
}

// audioOnlyPlan is the audio-only job of plan, ok when plan changes a track
// and manual or the saving is worth it.
func audioOnlyPlan(in Input, plan []AudioPlan, minSavingPct int, manual bool) (Decision, bool) {
	saved, changes := audioSaving(plan)
	if !changes || !manual && !slimWorth(saved, in.Size, minSavingPct) {
		return Decision{}, false
	}
	v := in.Probe.Video
	return Decision{Do: true, AudioOnly: true, OutHeight: v.Height, OutExt: ".mkv", Audio: plan, AudioSaving: saved,
		EstBytes: max(in.Size-saved, 0), EncodeTime: slimTime(plan, in.Probe.DurationMs, in.Size)}, true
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

	d := Decision{Do: true, OutHeight: outH, OutExt: ".mkv"}
	// the audio, subtitles and the rest keep their size; only the video
	// part of the file changes, to the tier's prior share until the probes
	// say, but not below the floor's rate for its picture size (a source
	// already that lean has nothing to give: the probes would only find it
	// so), nor above what it is
	srcVideoBytes := srcVideo * dur / 8000
	rest := max(in.Size-srcVideoBytes, 0)
	srcW := v.Width
	if srcW <= 0 {
		srcW = v.Height * 16 / 9
	}
	outPixels := float64(outH) * float64(srcW) / float64(v.Height) * float64(outH)
	floor := floorBitrate1080 * math.Pow(outPixels/(1920*1080), .75) * float64(dur) / 8000
	video := math.Min(math.Max(float64(srcVideoBytes)*priorShare(p.Quality, in.Shares), floor), float64(srcVideoBytes))
	d.EstBytes = rest + int64(math.Round(video))
	d.EncodeTime = time.Duration(dur)*time.Millisecond/encodeSpeed + probeTime(dur, outPixels, in.RateMode)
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
