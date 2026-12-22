package optimize

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/release"
	"github.com/antresol-app/antresol/internal/subtitles"
	"github.com/antresol-app/antresol/internal/voclean"
)

// The bit rates a heavy audio track of a video is re-encoded to (E-AC-3):
// surround at the most Blu-ray's own lossy tracks use, stereo and mono at
// what keeps them transparent.
const (
	slimSurround = 640_000
	slimStereo   = 256_000
	slimMono     = 192_000
)

// slimMaxChannels: ffmpeg's E-AC-3 encoder takes at most 5.1. A 7.1 track
// (a TrueHD Atmos one's bed: the objects are not decoded at all) is mixed
// down to it.
const slimMaxChannels = 6

// heavyDTS is the bit rate above which a lossy DTS track counts as heavy: a
// DTS core at full rate (1509 kbit/s) is, one at half rate (768) is not.
const heavyDTS = 1_000_000

// The speeds of the audio-only job, which copies the picture and re-encodes
// some audio tracks on the CPU: decoding TrueHD or DTS-HD MA and encoding
// E-AC-3 runs at about 60x realtime on one core of the Alder Lake CPU the
// video speed was measured on; 40 leaves room. The copy itself reads and
// writes the whole file: copyBytesPerSec is a hard disk's pace.
const (
	slimEncodeSpeed = 40
	copyBytesPerSec = 100 << 20
)

// losslessNominal is the bit rate per channel taken for a lossless track
// whose size nothing says (a probe-cache row made before the statistics
// tags were recorded, or a file muxed without them): a 24-bit 48 kHz
// Blu-ray track averages 500-700 kbit/s a channel; the lower figure keeps
// the estimate from promising what the encode will not give.
const losslessNominal = 400_000

// commentary matches the title of a commentary track (English or Russian).
var commentary = regexp.MustCompile(`(?i)comment|коммент`)

// heavyAudio reports whether the track is one the audio rule re-encodes:
// lossless (TrueHD, DTS-HD MA, FLAC, PCM, ...), DTS-HD High Resolution, or a
// DTS core at full rate. AC-3, E-AC-3, AAC and the rest are left as they are.
func heavyAudio(a media.AudioStream) bool {
	switch c := strings.ToLower(a.Codec); {
	case c == "truehd" || c == "mlp" || losslessAudio(c):
		return true
	case c == "dts":
		p := strings.ToUpper(a.Profile)
		if strings.Contains(p, "MA") || strings.Contains(p, "HRA") {
			return true
		}
		return max(a.BitRate, a.StatBitRate) > heavyDTS
	}
	return false
}

// trackBytes is the size of the track in a file of durMs: the statistics
// tag's, else the bit rate times the duration, else for a lossless track the
// nominal rate, else the rates the video arithmetic takes. exact says the
// file's own numbers told.
func trackBytes(a media.AudioStream, durMs int64) (n int64, exact bool) {
	switch {
	case a.StatBytes > 0:
		return a.StatBytes, true
	case a.BitRate > 0:
		return a.BitRate * durMs / 8000, true
	case a.StatBitRate > 0:
		return a.StatBitRate * durMs / 8000, true
	}
	ch := int64(max(a.Channels, 1))
	if heavyAudio(a) {
		return losslessNominal * ch * durMs / 8000, false
	}
	if a.Channels > 2 {
		return surroundBitrate * durMs / 8000, false
	}
	return stereoBitrate * durMs / 8000, false
}

// slimTarget is what a heavy track becomes: its bit rate, channels (0: as
// they are) and sample rate (0: as it is; E-AC-3 takes 48, 44.1 and 32 kHz).
func slimTarget(a media.AudioStream) (rate int64, channels, sampleRate int) {
	switch {
	case a.Channels > 2 || a.Channels == 0:
		rate = slimSurround
	case a.Channels == 2:
		rate = slimStereo
	default:
		rate = slimMono
	}
	if a.Channels > slimMaxChannels {
		channels = slimMaxChannels
	}
	switch a.SampleRate {
	case 0, 48000, 44100, 32000:
	default:
		sampleRate = 48000
	}
	return rate, channels, sampleRate
}

// AudioPlan is what the audio rule does with one audio track of a video:
// copy, encode (to E-AC-3 at Bitrate, Channels and SampleRate as
// media.OptimizeAudio has them) or drop. Bytes is the track's size now,
// OutBytes after.
type AudioPlan struct {
	media.OptimizeAudio
	Bytes, OutBytes int64
}

// planAudio works out what the audio rule of p does with each audio track
// of the file, in stream order; nil when the rule is off or the file has
// no audio.
func planAudio(in Input, p Params) []AudioPlan {
	audio := in.Probe.Audio
	if !p.SlimAudio || len(audio) == 0 {
		return nil
	}
	keep := keptTracks(audio, p.AudioTracks, in.OrigLang, in.Studios)
	dur := in.Probe.DurationMs
	out := make([]AudioPlan, len(audio))
	for i, a := range audio {
		pl := AudioPlan{OptimizeAudio: media.OptimizeAudio{Index: a.Index, Action: media.AudioCopy}}
		pl.Bytes, _ = trackBytes(a, dur)
		pl.OutBytes = pl.Bytes
		switch {
		case !keep[a.Index]:
			pl.Action, pl.OutBytes = media.AudioDrop, 0
		case heavyAudio(a):
			rate, ch, sr := slimTarget(a)
			// a track already smaller than its encode would be is left alone
			if enc := rate * dur / 8000; enc < pl.Bytes {
				pl.Action, pl.Bitrate, pl.Channels, pl.SampleRate, pl.OutBytes = media.AudioEncode, rate, ch, sr, enc
			}
		}
		out[i] = pl
	}
	return out
}

// audioSaving is what a plan saves, in bytes, and whether it changes
// anything at all.
func audioSaving(plan []AudioPlan) (saved int64, changes bool) {
	for _, pl := range plan {
		saved += pl.Bytes - pl.OutBytes
		if pl.Action != media.AudioCopy {
			changes = true
		}
	}
	return saved, changes
}

// slimTime is how long an audio-only job takes: each encoded track at
// slimEncodeSpeed, and the copy of the file.
func slimTime(plan []AudioPlan, durMs, size int64) time.Duration {
	var d time.Duration
	for _, pl := range plan {
		if pl.Action == media.AudioEncode {
			d += time.Duration(durMs) * time.Millisecond / slimEncodeSpeed
		}
	}
	return d + time.Duration(size)*time.Second/copyBytesPerSec
}

// langCode is a track's or a title's language as ISO 639-1 when known
// ("rus" → "ru"), else the tag lower-cased; "" for none and "und".
func langCode(l string) string {
	if c := subtitles.NormLang(l); c != "" {
		return c
	}
	l = strings.ToLower(strings.TrimSpace(l))
	if l == "und" {
		return ""
	}
	return l
}

// keptTracks says which audio tracks (by ffprobe index) the file keeps.
// With «all» every one. With «ru_orig»: the first Russian track (a
// voice-over of a favourite studio first, then the default one, then by
// stream; an untagged one titled after a known studio counts as Russian),
// the first track in the title's original language origLang (ISO 639-1;
// "" or none in it: the first that is not Russian, a tagged one first), and
// the original the cleaned voice-over (voclean) would pair the Russian one
// with in the result, when the original-language track cannot be it.
// Commentaries are never picked. A file none of whose tracks says its
// language keeps them all. Only the file's own tags and what an admin stated
// count: a language told by the language model never drops a track (the
// original is deleted later). And where an admin stated a language, every
// track still without one is kept: what it is, is not known.
func keptTracks(audio []media.AudioStream, tracks, origLang string, studios []string) map[int]bool {
	keep := map[int]bool{}
	all := func() map[int]bool {
		for _, a := range audio {
			keep[a.Index] = true
		}
		return keep
	}
	if tracks != TracksRuOrig {
		return all()
	}
	stated := false
	audio = slices.Clone(audio)
	for i := range audio {
		if audio[i].Detected {
			audio[i] = audio[i].OwnLang()
		}
		stated = stated || audio[i].Stated
	}
	// rest: the other tracks, those that say their language first
	var ru, rest, untagged []media.AudioStream
	for _, a := range audio {
		if commentary.MatchString(a.Title) {
			continue
		}
		switch c := langCode(a.Lang); {
		case c == "ru" || c == "" && len(release.Studios(a.Title)) > 0:
			ru = append(ru, a)
		case c == "":
			untagged = append(untagged, a)
		default:
			rest = append(rest, a)
		}
	}
	if len(ru) == 0 && len(rest) == 0 {
		return all() // nothing says what any track is
	}
	if stated {
		for _, a := range untagged {
			keep[a.Index] = true
		}
	}
	rest = append(rest, untagged...)
	slices.SortStableFunc(ru, func(a, b media.AudioStream) int {
		if ra, rb := voclean.StudioRank(a.Title, studios), voclean.StudioRank(b.Title, studios); ra != rb {
			return ra - rb
		}
		switch {
		case a.Default && !b.Default:
			return -1
		case b.Default && !a.Default:
			return 1
		}
		return 0
	})
	var orig *media.AudioStream
	want := langCode(origLang)
	if want == "ru" && len(ru) > 0 {
		orig = &ru[0]
	} else {
		for i, a := range rest {
			if want != "" && langCode(a.Lang) == want {
				orig = &rest[i]
				break
			}
		}
		if orig == nil && len(rest) > 0 {
			orig = &rest[0]
		}
	}
	if orig != nil {
		keep[orig.Index] = true
	}
	if len(ru) == 0 {
		return keep
	}
	vo := ru[0]
	keep[vo.Index] = true
	if want == "ru" {
		return keep // a Russian film: its Russian track is no voice-over to clean
	}
	// the cleaned voice-over pairs vo with a foreign track of the result:
	// when the one kept is not of a layout it can use, its own pick stays
	var kept []media.AudioStream
	for _, a := range audio {
		if keep[a.Index] {
			k := a
			if heavyAudio(a) && a.Channels > slimMaxChannels {
				k.Channels = slimMaxChannels
			}
			kept = append(kept, k)
		}
	}
	if got, ok := voclean.OriginalOf(kept, vo); ok && fits(vo, got) {
		return keep
	}
	if want, ok := voclean.OriginalOf(audio, vo); ok {
		keep[want.Index] = true
	}
	return keep
}

// fits reports whether the cleaned voice-over can use orig as vo's
// original: the same layout, or a stereo voice-over over 5.1 or 7.1.
func fits(vo, orig media.AudioStream) bool {
	return vo.Channels == orig.Channels || vo.Channels == 2 && (orig.Channels == 6 || orig.Channels == 8)
}
