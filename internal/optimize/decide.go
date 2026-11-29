package optimize

import (
	"math"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// Input is what Decide knows of a file: what ffprobe found, where it is,
// how big it is, and whether a CUE sheet splits it into tracks.
type Input struct {
	Probe    media.ProbeResult
	Path     string
	Size     int64
	CueSplit bool
}

// Decision says whether and how a file is re-encoded. Skip is the reason it
// is not (a code whose text is the i18n key optimize.skip.<code>); Do is
// false then. OutHeight and VideoBitrate are the picture's size and rate
// (bit/s); EstBytes is the whole file's size to expect; EncodeTime how long
// the encode takes on the GPU, to be fitted into a schedule window.
type Decision struct {
	Do           bool
	Skip         string
	OutHeight    int
	VideoBitrate int64
	EstBytes     int64
	OutExt       string
	EncodeTime   time.Duration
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

func decideVideo(in Input, p Params, minSavingPct int, manual bool) Decision {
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
	audio := int64(0)
	for _, a := range in.Probe.Audio {
		if a.Channels > 2 {
			audio += surroundBitrate
		} else {
			audio += stereoBitrate
		}
	}
	srcVideo := in.Size*8*1000/dur - audio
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
	if !manual && !worth(d.EstBytes, in.Size, minSavingPct) {
		return Decision{Skip: "not_worth"}
	}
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
