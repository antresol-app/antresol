package media

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SubDemuxer is the ffmpeg demuxer of each external text subtitle codec.
var SubDemuxer = map[string]string{"subrip": "srt", "ass": "ass", "ssa": "ass", "webvtt": "webvtt"}

// TextSubCodecs are the subtitle codecs that are text (an MP4 carries them
// as mov_text); the others (PGS, VobSub) are pictures.
var TextSubCodecs = map[string]bool{"subrip": true, "srt": true, "ass": true, "ssa": true, "mov_text": true, "webvtt": true, "text": true}

// deviceVideoCopy and deviceAudioCopy are what AVPlayer plays from an MP4
// as they are.
var (
	deviceVideoCopy = map[string]bool{"h264": true, "hevc": true}
	deviceAudioCopy = map[string]bool{"aac": true, "ac3": true, "eac3": true, "alac": true, "mp3": true}
)

// ExternalSub is a subtitle file next to the video, as a device copy input.
// Lang is the two-letter code of subtitles.External ("ru"); CP1251 marks a
// file that is not UTF-8 (old Russian .srt files).
type ExternalSub struct {
	Path, Lang, Codec string
	CP1251            bool
}

// DeviceCopyPlan says how a device copy (an MP4 that AVPlayer plays
// offline) is made from a file.
type DeviceCopyPlan struct {
	VideoCopy    bool
	VideoCodec   string // source video codec
	SourcePixFmt string
	SourceHeight int
	SourceWidth  int
	TargetHeight int   // transcode: output height (0 = the source's)
	MaxBitrate   int64 // transcode: video bitrate cap (0 = none)
	AudioIndex   int   // ffprobe stream index; -1 = no audio
	AudioCopy    bool
	// AudioInput is an external audio file (extaudio) taken instead of the
	// file's tracks: the copy's second input, AudioIndex 0 of it ("" =
	// the file's own). AudioLang (ISO 639-1 or 639-2) and AudioTitle tag
	// its track; for the file's own track they are its probed tags, written
	// only when the copy carries more tracks (MoreAudio).
	AudioInput, AudioLang, AudioTitle string
	// AudioInputOffsetMs: Decision.AudioInputOffsetMs.
	AudioInputOffsetMs float64
	// AudioInputTempo: Decision.AudioInputTempo.
	AudioInputTempo float64
	// MoreAudio are the copy's further audio tracks, after the one above
	// (the first, the default and enabled one; these are in the same
	// alternate group, disabled): the voice-overs offline playback may
	// switch to. None: the copy is what a single-track copy always was.
	MoreAudio    []DeviceCopyAudio
	SubIndexes   []int    // embedded text subtitles (ffprobe stream indexes)
	SubLangs     []string // their probed language tags, parallel to SubIndexes
	ExternalSubs []ExternalSub
	DurationMs   int64
	Reason       string
	// HDRTransfer: Decision.HDRTransfer; Tonemap: Decision.Tonemap (set
	// when the copy runs, by the hardware settings); HDRNoMastering:
	// Decision.HDRNoMastering.
	HDRTransfer, Tonemap string
	HDRNoMastering       bool
	// HEVC: a re-encode may be HEVC (the client plays it and asked with
	// DeviceCopyKey.HEVC); OutHEVC: it is (set when the copy runs: the
	// hardware's HEVC encoder works and «HEVC на выходе» is on).
	HEVC, OutHEVC bool
	// KeepDV: the copied video keeps its Dolby Vision sample entry and
	// configuration (Decision.KeepDV).
	KeepDV bool
	// Unplayable: Decision.Unplayable (a profile 5 source the client is not
	// known to show); the caller refuses the copy with it.
	Unplayable string
}

// WithDolbyVision is pl for a client that shows the Dolby Vision profiles
// profiles (ClientCaps.DVProfiles): a profile 5 HEVC source it shows is
// copied as it is, dvh1 with its record, even over the quality caps (a
// re-encode would tint it). Anything else is left as it was.
func (pl DeviceCopyPlan) WithDolbyVision(p ProbeResult, profiles []int) DeviceCopyPlan {
	v := p.Video
	if !v.DVNoCompatibleBase() || normCodec(v.Codec) != "hevc" || !slices.Contains(profiles, dvProfileOf(v)) {
		return pl
	}
	pl.Unplayable, pl.KeepDV = "", true
	if !pl.VideoCopy {
		pl.VideoCopy, pl.TargetHeight, pl.MaxBitrate = true, 0, 0
		pl.Reason = strings.TrimPrefix(pl.Reason+"; Dolby Vision kept as it is", "; ")
	}
	return pl
}

// PlanDeviceCopy decides a device copy of p: the video is copied when it
// is H.264 (8-bit 4:2:0) or HEVC within maxHeight and maxBitrate (0 = any),
// otherwise re-encoded to H.264 at min(source, maxHeight); the selected
// audio (audioIndex < 0: the default track) is copied when AVPlayer plays
// it, otherwise AAC stereo; every text subtitle, embedded or external, is
// kept (pictures are dropped).
func PlanDeviceCopy(p ProbeResult, ext []ExternalSub, maxHeight int, maxBitrate int64, audioIndex int) DeviceCopyPlan {
	pl := DeviceCopyPlan{VideoCopy: true, AudioIndex: -1, DurationMs: p.DurationMs}
	var reasons []string
	if v := p.Video; v != nil {
		pl.VideoCodec, pl.SourcePixFmt, pl.SourceHeight = v.Codec, v.PixFmt, v.Height
		pl.SourceWidth = v.Width
		pl.HDRTransfer, pl.HDRNoMastering = v.HDRTransfer(), v.NoHDRMastering()
		c := normCodec(v.Codec)
		switch {
		case !deviceVideoCopy[c]:
			pl.VideoCopy = false
			reasons = append(reasons, "video codec "+v.Codec)
		case c == "h264" && (v.BitDepth > 8 || strings.Contains(v.Profile, "High 10") || strings.Contains(v.Profile, "High 4:")):
			pl.VideoCopy = false
			reasons = append(reasons, "h264 not 8-bit 4:2:0")
		}
		if maxHeight > 0 && v.Height > maxHeight {
			pl.VideoCopy = false
			reasons = append(reasons, fmt.Sprintf("height %d > %d", v.Height, maxHeight))
		}
		if maxBitrate > 0 && v.BitRate > maxBitrate {
			pl.VideoCopy = false
			reasons = append(reasons, "bitrate over the cap")
		}
		if v.DVNoCompatibleBase() {
			// neither a re-encode (the transcoder does not apply the RPU)
			// nor an hvc1 copy shows it right: only a client that shows it
			// gets it, as it is (WithDolbyVision)
			pl.Unplayable = MsgDolbyVisionUnplayable
		}
		if !pl.VideoCopy {
			pl.MaxBitrate = maxBitrate
			pl.TargetHeight = v.Height
			if maxHeight > 0 && (v.Height <= 0 || v.Height > maxHeight) {
				pl.TargetHeight = maxHeight
			}
		}
	}
	if sel, _ := pickAudio(p.Audio, audioIndex); sel != nil {
		pl.AudioIndex = sel.Index
		pl.AudioLang, pl.AudioTitle = sel.Lang, sel.Title
		pl.AudioCopy = deviceAudioCopy[normCodec(sel.Codec)]
		if !pl.AudioCopy {
			reasons = append(reasons, "audio codec "+sel.Codec)
		}
	}
	for _, s := range p.Subs {
		if TextSubCodecs[s.Codec] {
			pl.SubIndexes = append(pl.SubIndexes, s.Index)
			pl.SubLangs = append(pl.SubLangs, s.Lang)
		}
	}
	for _, e := range ext {
		if SubDemuxer[e.Codec] != "" {
			pl.ExternalSubs = append(pl.ExternalSubs, e)
		}
	}
	pl.Reason = strings.Join(reasons, "; ")
	return pl
}

// PlanDeviceCopyExternal is PlanDeviceCopy with the external audio file
// path (its stream a, extaudio.Describe) as the copy's audio.
func PlanDeviceCopyExternal(p ProbeResult, ext []ExternalSub, maxHeight int, maxBitrate int64, a AudioStream, path string) DeviceCopyPlan {
	a.Index, a.Default = 0, true
	p.Audio = []AudioStream{a}
	pl := PlanDeviceCopy(p, ext, maxHeight, maxBitrate, 0)
	pl.AudioInput, pl.AudioLang, pl.AudioTitle = path, a.Lang, a.Title
	return pl
}

// PlanDeviceCopyExternalAudio is PlanDeviceCopyExternal of e: shifted by
// its offset, titled in lang for a player without badges (ExternalAudio.Title).
func PlanDeviceCopyExternalAudio(p ProbeResult, ext []ExternalSub, maxHeight int, maxBitrate int64, e ExternalAudio, lang string) DeviceCopyPlan {
	a := e.Stream
	a.Title = e.Title(lang)
	pl := PlanDeviceCopyExternal(p, ext, maxHeight, maxBitrate, a, e.Path)
	pl.AudioInputOffsetMs = e.OffsetMs
	if tempoOn(e.Tempo) {
		pl.AudioInputTempo, pl.AudioCopy = e.Tempo, false
	}
	return pl
}

// DeviceCopyAudio is a further audio track of a device copy
// (DeviceCopyPlan.MoreAudio): the file's stream Index, or the external
// audio file Input (its first audio stream, shifted by OffsetMs and played
// at Tempo, as DeviceCopyPlan's AudioInput*). Copy: AVPlayer plays its
// codec as it is (else AAC stereo). Lang (ISO 639-1 or 639-2) and Title
// tag the copy's track. BitRate: its probed rate (0: unknown), what a
// copied track takes in the disk check.
type DeviceCopyAudio struct {
	Index           int
	Input           string
	Copy            bool
	Codec           string
	BitRate         int64
	Lang, Title     string
	OffsetMs, Tempo float64
}

// DeviceCopyFileAudio is the file's audio stream index of p as a further
// track of a copy; false when p has no such stream.
func DeviceCopyFileAudio(p ProbeResult, index int) (DeviceCopyAudio, bool) {
	for _, a := range p.Audio {
		if a.Index == index {
			return DeviceCopyAudio{Index: a.Index, Copy: deviceAudioCopy[normCodec(a.Codec)], Codec: a.Codec, BitRate: streamBitRate(a),
				Lang: a.Lang, Title: a.Title}, true
		}
	}
	return DeviceCopyAudio{}, false
}

// DeviceCopyExternalAudio is the external track e as a further track of a
// copy, titled in lang as PlanDeviceCopyExternalAudio titles it.
func DeviceCopyExternalAudio(e ExternalAudio, lang string) DeviceCopyAudio {
	t := DeviceCopyAudio{Input: e.Path, Copy: deviceAudioCopy[normCodec(e.Stream.Codec)], Codec: e.Stream.Codec,
		BitRate: streamBitRate(e.Stream), Lang: e.Stream.Lang, Title: e.Title(lang), OffsetMs: e.OffsetMs}
	if tempoOn(e.Tempo) {
		t.Tempo, t.Copy = e.Tempo, false
	}
	return t
}

// audioTracks are the copy's audio tracks in order: the first (AudioIndex,
// AudioInput) and MoreAudio; none without audio.
func (pl DeviceCopyPlan) audioTracks() []DeviceCopyAudio {
	if pl.AudioIndex < 0 {
		return nil
	}
	first := DeviceCopyAudio{Index: pl.AudioIndex, Input: pl.AudioInput, Copy: pl.AudioCopy, Lang: pl.AudioLang, Title: pl.AudioTitle,
		OffsetMs: pl.AudioInputOffsetMs, Tempo: pl.AudioInputTempo}
	return append([]DeviceCopyAudio{first}, pl.MoreAudio...)
}

// lang639_2 are the ISO 639-2 (bibliographic, as an MP4 track carries
// it) codes of ISO 639-1 codes and of the terminological 639-2 ones.
var lang639_2 = map[string]string{
	"ru": "rus", "en": "eng", "uk": "ukr", "be": "bel", "kk": "kaz", "de": "ger", "deu": "ger", "fr": "fre", "fra": "fre",
	"es": "spa", "it": "ita", "pt": "por", "pl": "pol", "cs": "cze", "ces": "cze", "nl": "dut", "nld": "dut", "sv": "swe",
	"no": "nor", "nb": "nob", "da": "dan", "fi": "fin", "et": "est", "lv": "lav", "lt": "lit", "hu": "hun", "ro": "rum",
	"ron": "rum", "bg": "bul", "sr": "srp", "hr": "hrv", "sk": "slo", "slk": "slo", "sl": "slv", "el": "gre", "ell": "gre",
	"tr": "tur", "he": "heb", "ar": "ara", "fa": "per", "fas": "per", "hi": "hin", "th": "tha", "vi": "vie", "id": "ind",
	"ja": "jpn", "zh": "chi", "zho": "chi", "ko": "kor", "ka": "geo", "kat": "geo", "hy": "arm", "hye": "arm", "az": "aze",
	"uz": "uzb", "ky": "kir", "tg": "tgk", "tt": "tat", "mn": "mon",
}

// Lang639_2 is the ISO 639-2 code an MP4 audio track is tagged with for
// a probed or named language tag: a two-letter code is looked up, a
// three-letter one kept (its bibliographic form); anything else is "und".
func Lang639_2(lang string) string {
	l := strings.ToLower(strings.TrimSpace(lang))
	if c := lang639_2[l]; c != "" {
		return c
	}
	if len(l) == 3 && strings.Trim(l, "abcdefghijklmnopqrstuvwxyz") == "" {
		return l
	}
	return "und"
}

// subLang639_2 maps an external subtitle's two-letter code to the ISO
// 639-2 code an MP4 track carries.
func subLang639_2(lang string) string {
	switch lang {
	case "ru":
		return "rus"
	case "en":
		return "eng"
	case "uk":
		return "ukr"
	}
	return "und"
}

// DeviceCopyArgs assembles the ffmpeg command line (without the binary
// name) writing the device copy of input to out (a .part.mp4). External
// subtitles are read like the subtitle API reads them: file protocol only,
// the demuxer of their codec, CP1251 for files that are not UTF-8.
func DeviceCopyArgs(hw, input string, pl DeviceCopyPlan, out string) []string {
	a := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}
	if !pl.VideoCopy && pl.Tonemap == "cpu" && hw != HWNVENC {
		a = append(a, hwDeviceArgs(hw)...) // the CPU tone-maps system frames
	} else if !pl.VideoCopy {
		if hw == HWQSV && qsvNeedsVAAPI(pl.VideoCodec, pl.SourcePixFmt, pl.TargetHeight, pl.SourceHeight, pl.Tonemap) {
			a = append(a, qsvVAAPIDevices()...)
		}
		a = append(a, transcodeDecodeArgs(hw, pl.VideoCodec, pl.SourcePixFmt, pl.Tonemap)...)
	}
	opts, operand, err := InputArgs(input)
	if err != nil {
		// Request refuses such inputs; never hand ffmpeg a LAN URL anyway.
		opts, operand = []string{"-protocol_whitelist", "file"}, "file:/dev/null"
	}
	a = append(a, opts...)
	a = append(a, "-i", operand)
	tracks := pl.audioTracks()
	multi := len(tracks) > 1
	subInput := 1 // the first external subtitle's input
	inputOf := make([]int, len(tracks))
	for k, t := range tracks {
		if t.Input == "" {
			continue
		}
		// the external audio comes from the same source as the video: file protocol only
		a = append(a, inputOffsetArgs(t.OffsetMs)...)
		a = append(a, audioInputArgsOrNull(t.Input)...)
		inputOf[k] = subInput
		subInput++
	}
	for _, e := range pl.ExternalSubs {
		if e.CP1251 {
			a = append(a, "-sub_charenc", "CP1251")
		}
		a = append(a, "-protocol_whitelist", "file")
		if f := SubDemuxer[e.Codec]; f != "" {
			a = append(a, "-f", f)
		}
		a = append(a, "-i", "file:"+strings.TrimPrefix(e.Path, "file:"))
	}

	a = append(a, "-map", "0:v:0")
	for k, t := range tracks {
		if t.Input != "" {
			a = append(a, "-map", strconv.Itoa(inputOf[k])+":a:0")
		} else {
			a = append(a, "-map", "0:"+strconv.Itoa(t.Index))
		}
	}
	for _, i := range pl.SubIndexes {
		a = append(a, "-map", "0:"+strconv.Itoa(i))
	}
	for n := range pl.ExternalSubs {
		a = append(a, "-map", strconv.Itoa(n+subInput)+":s:0")
	}
	a = append(a, "-dn")

	if pl.VideoCopy {
		a = append(a, "-c:v", "copy")
		switch {
		case normCodec(pl.VideoCodec) == "hevc" && pl.KeepDV:
			a = append(a, "-tag:v", "dvh1", "-strict", "unofficial") // as Decision.KeepDV
		case normCodec(pl.VideoCodec) == "hevc":
			a = append(a, "-tag:v", "hvc1") // AVPlayer plays only hvc1-tagged HEVC
		}
	} else {
		a = append(a, encodeArgs(hw, encOpts{codec: pl.VideoCodec, pixFmt: pl.SourcePixFmt, h: pl.TargetHeight, sourceH: pl.SourceHeight,
			maxBitrate: pl.MaxBitrate, tonemap: pl.Tonemap, transfer: pl.HDRTransfer, hevc: pl.OutHEVC})...)
	}
	if multi {
		a = append(a, multiAudioArgs(tracks)...)
	} else if pl.AudioIndex >= 0 {
		if pl.AudioCopy {
			a = append(a, "-c:a", "copy")
		} else {
			if pl.AudioInput != "" {
				a = append(a, atempoArgs(pl.AudioInputTempo)...)
			}
			a = append(a, "-c:a", "aac", "-b:a", "192k", "-ac", "2")
		}
		if pl.AudioInput != "" {
			// a loose .ac3 carries no tags: the player names the track by them
			a = append(a, "-metadata:s:a:0", "language="+subLang639_2(pl.AudioLang))
			if pl.AudioTitle != "" {
				a = append(a, "-metadata:s:a:0", "title="+pl.AudioTitle)
			}
		}
	}
	if len(pl.SubIndexes)+len(pl.ExternalSubs) > 0 {
		a = append(a, "-c:s", "mov_text")
		k := 0
		for i := range pl.SubIndexes {
			lang := "und"
			if i < len(pl.SubLangs) && pl.SubLangs[i] != "" {
				lang = pl.SubLangs[i]
			}
			a = append(a, "-metadata:s:s:"+strconv.Itoa(k), "language="+lang)
			k++
		}
		for _, e := range pl.ExternalSubs {
			a = append(a, "-metadata:s:s:"+strconv.Itoa(k), "language="+subLang639_2(e.Lang))
			k++
		}
	}
	return append(a, "-movflags", "+faststart", "-progress", "pipe:1", "-nostats", "-f", "mp4", out)
}

// multiAudioArgs encode and tag the audio tracks of a copy that carries
// several: each copied when AVPlayer plays it, else AAC stereo; each with
// its ISO 639-2 language and title (the player's track menu shows them);
// the first is the default (the MP4 muxer enables it, the others are
// disabled and all are in one alternate group).
func multiAudioArgs(tracks []DeviceCopyAudio) []string {
	var a []string
	for k, t := range tracks {
		s := strconv.Itoa(k)
		if t.Copy {
			a = append(a, "-c:a:"+s, "copy")
		} else {
			if tempoOn(t.Tempo) && t.Input != "" {
				a = append(a, "-filter:a:"+s, "atempo="+strconv.FormatFloat(t.Tempo, 'f', -1, 64))
			}
			a = append(a, "-c:a:"+s, "aac", "-b:a:"+s, "192k", "-ac:a:"+s, "2")
		}
		a = append(a, "-metadata:s:a:"+s, "language="+Lang639_2(t.Lang))
		if t.Title != "" {
			a = append(a, "-metadata:s:a:"+s, "title="+t.Title)
		}
		disp := "0"
		if k == 0 {
			disp = "default"
		}
		a = append(a, "-disposition:a:"+s, disp)
	}
	return a
}

// DeviceCopyKey names a device copy: the same file (size and mtime), the
// same quality and audio track and the same external subtitles give the
// same copy.
type DeviceCopyKey struct {
	FileID, Size int64
	ModTime      time.Time
	MaxHeight    int
	MaxBitrate   int64
	AudioIndex   int
	ExtSubsHash  string // ExternalSubsHash of the external subtitle files
	// ExtAudioHash is ExternalAudioHash of the external audio file chosen
	// ("" = the file's own track: the id is the one it always was).
	ExtAudioHash string
	// HEVC: a re-encode may be HEVC (DeviceCopyPlan.HEVC): not the same
	// copy as the H.264 one a client without HEVC gets.
	HEVC bool
	// MoreAudio names the further audio tracks (DeviceCopyPlan.MoreAudio)
	// in order: DeviceCopyFileAudioKey or DeviceCopyExternalAudioKey of
	// each. None: the id is the one a single-track copy always had.
	MoreAudio []string
	// DV: a profile 5 picture copied as it is (DeviceCopyPlan.KeepDV): not
	// the tinted hvc1 copy earlier servers made of the same file.
	DV bool
}

// DeviceCopyFileAudioKey is DeviceCopyKey.MoreAudio's entry of the file's
// stream index.
func DeviceCopyFileAudioKey(index int) string { return "i" + strconv.Itoa(index) }

// DeviceCopyExternalAudioKey is DeviceCopyKey.MoreAudio's entry of an
// external track: hash is ExternalAudioHash of its file (with whatever
// else makes it another track).
func DeviceCopyExternalAudioKey(hash string) string { return "x" + hash }

// ID is the copy's id: the first 16 hex characters of the key's sha256.
func (k DeviceCopyKey) ID() string {
	s := fmt.Sprintf("v1|%d|%d|%d|%d|%d|%d|%s", k.FileID, k.Size, k.ModTime.UnixNano(), k.MaxHeight, k.MaxBitrate, k.AudioIndex, k.ExtSubsHash)
	if k.ExtAudioHash != "" {
		s += "|a" + k.ExtAudioHash
	}
	if k.HEVC {
		s += "|hevc"
	}
	if k.DV {
		// a copy made before it kept Dolby Vision is an hvc1 one, tinted
		s += "|dv"
	}
	if len(k.MoreAudio) > 0 {
		s += "|m" + strings.Join(k.MoreAudio, ",")
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// ExternalAudioHash is the sha256 of an external audio file's path, size
// and mtime ("" for no file).
func ExternalAudioHash(path string) string {
	if path == "" {
		return ""
	}
	var size, mod int64
	if st, err := os.Stat(path); err == nil {
		size, mod = st.Size(), st.ModTime().UnixNano()
	}
	sum := sha256.Sum256([]byte(path + "\x00" + strconv.FormatInt(size, 10) + "\x00" + strconv.FormatInt(mod, 10)))
	return hex.EncodeToString(sum[:])
}

// ExternalSubsHash is the sha256 of the sorted paths and mtimes of the
// external subtitle files (a file that is gone counts with mtime 0).
func ExternalSubsHash(paths []string) string {
	lines := make([]string, 0, len(paths))
	for _, p := range paths {
		var mod int64
		if st, err := os.Stat(p); err == nil {
			mod = st.ModTime().UnixNano()
		}
		lines = append(lines, p+"\x00"+strconv.FormatInt(mod, 10))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}
