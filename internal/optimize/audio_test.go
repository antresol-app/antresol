package optimize

import (
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// The fixtures are files of the library the audio rule was measured on, as
// ffprobe saw them (codec, profile, channels, language, title and the
// Matroska statistics tags): stream 0 is the picture.

// film is a video of size bytes and dur seconds with the audio tracks a
// (indices from 1) and a 1080p picture of codec.
func film(codec string, size int64, dur float64, a ...media.AudioStream) Input {
	for i := range a {
		a[i].Index = i + 1
		if a[i].SampleRate == 0 {
			a[i].SampleRate = 48000
		}
	}
	return Input{Path: "/m/film.mkv", Size: size, Probe: media.ProbeResult{Container: "mkv", DurationMs: int64(dur * 1000),
		Video: &media.VideoStream{Codec: codec, Width: 1920, Height: 1080, BitRate: 20_000_000, PixFmt: "yuv420p10le", BitDepth: 10},
		Audio: a}}
}

// knivesOut: two Russian voice-overs, a Ukrainian one, the English TrueHD
// Atmos 7.1 and its AC-3 core.
func knivesOut() Input {
	return film("hevc", 10781903233, 7814.08,
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "rus", Title: "Russian Dub iTunes", BitRate: 384000, StatBitRate: 384000, StatBytes: 375075840},
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "rus", Title: "AVO [Kyberpunk]", BitRate: 640000, StatBitRate: 640000, StatBytes: 625039360},
		media.AudioStream{Codec: "ac3", Channels: 2, Lang: "ukr", Title: "Urainian Dub tnx hurtom", BitRate: 192000, StatBitRate: 192000, StatBytes: 187533312},
		media.AudioStream{Codec: "truehd", Profile: "Dolby TrueHD + Dolby Atmos", Channels: 8, Lang: "eng", Title: "English Original TrueHD", StatBitRate: 2585440, StatBytes: 2525281446},
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "eng", Title: "English Original", BitRate: 448000, StatBitRate: 448000, StatBytes: 437575936},
	)
}

// catchingFire: 17.9 GB of its 26 GB are audio — a dub, two DTS-HD MA 7.1
// voice-overs, the TrueHD Atmos original, its AC-3 and a FLAC commentary.
func catchingFire() Input {
	return film("h264", 26281934568, 8802.69,
		media.AudioStream{Codec: "eac3", Channels: 6, Lang: "rus", Title: "DUB (Blu-Ray)", BitRate: 448000, StatBitRate: 448000, StatBytes: 491251712},
		media.AudioStream{Codec: "dts", Profile: "DTS-HD MA", Channels: 8, Lang: "rus", Title: "AVO (Ю.Сербин)", StatBitRate: 5021426, StatBytes: 5507125816},
		media.AudioStream{Codec: "dts", Profile: "DTS-HD MA", Channels: 8, Lang: "rus", Title: "VO (А.Матвеев)", StatBitRate: 5016617, StatBytes: 5501864428},
		media.AudioStream{Codec: "truehd", Profile: "Dolby TrueHD + Dolby Atmos", Channels: 8, Lang: "eng", Title: "TrueHD Atmos 7.1", StatBitRate: 4052274, StatBytes: 4456339796},
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "eng", Title: "AC-3 5.1-EX", BitRate: 640000, StatBitRate: 640000, StatBytes: 702113280},
		media.AudioStream{Codec: "flac", Channels: 2, Lang: "eng", Title: "Commentary by Director Francis Lawrence and Producer Nina Jacobson", StatBitRate: 1103966, StatBytes: 1214734895},
	)
}

// slim is the audio rule alone (no picture rule), with the track choice.
func slim(tracks string) Params {
	return Params{Kind: "video", Quality: "balanced"}.WithAudio(AudioRule{Slim: true, Tracks: tracks})
}

// actions are the plan's actions by stream index.
func actions(d Decision) map[int]string {
	out := map[int]string{}
	for _, pl := range d.Audio {
		out[pl.Index] = pl.Action
	}
	return out
}

func enc(dur float64, rate int64) int64 { return rate * int64(dur*1000) / 8000 }

func TestSlimKnivesOutAllTracks(t *testing.T) {
	t.Parallel()
	in := knivesOut()
	d := Decide(in, slim(TracksAll), 15, false)
	if !d.Do || !d.AudioOnly || d.OutHeight != 1080 || d.Rate != (media.RateControl{}) || d.OutExt != ".mkv" {
		t.Fatalf("%+v", d)
	}
	want := map[int]string{1: "copy", 2: "copy", 3: "copy", 4: "encode", 5: "copy"}
	if got := actions(d); !sameActions(got, want) {
		t.Fatalf("actions %v, want %v", got, want)
	}
	pl := d.Audio[3]
	if pl.Bitrate != 640_000 || pl.Channels != 6 || pl.SampleRate != 0 {
		t.Fatalf("TrueHD 7.1: %+v", pl)
	}
	saving := 2525281446 - enc(7814.08, 640_000)
	if d.AudioSaving != saving || d.EstBytes != in.Size-saving {
		t.Fatalf("saving %d est %d, want %d", d.AudioSaving, d.EstBytes, saving)
	}
	// one track re-encoded and the 10 GB copied: minutes, not hours
	if d.EncodeTime < 2*time.Minute || d.EncodeTime > 6*time.Minute {
		t.Fatalf("EncodeTime %v", d.EncodeTime)
	}
}

func TestSlimKnivesOutRussianAndOriginal(t *testing.T) {
	t.Parallel()
	in := knivesOut()
	in.OrigLang = "en"
	d := Decide(in, slim(TracksRuOrig), 15, false)
	// the first Russian track and the first English one (re-encoded); the
	// cleaned voice-over pairs the 5.1 dub with the 5.1 it becomes
	want := map[int]string{1: "copy", 2: "drop", 3: "drop", 4: "encode", 5: "drop"}
	if got := actions(d); !d.Do || !sameActions(got, want) {
		t.Fatalf("%+v: actions %v, want %v", d, got, want)
	}
	saving := 625039360 + 187533312 + 437575936 + 2525281446 - enc(7814.08, 640_000)
	if d.AudioSaving != saving {
		t.Fatalf("saving %d, want %d", d.AudioSaving, saving)
	}
	// a favourite studio's voice-over is the Russian track kept
	in.Studios = []string{"Kyberpunk"}
	d = Decide(in, slim(TracksRuOrig), 15, false)
	want = map[int]string{1: "drop", 2: "copy", 3: "drop", 4: "encode", 5: "drop"}
	if got := actions(d); !sameActions(got, want) {
		t.Fatalf("with the studio: actions %v, want %v", got, want)
	}
}

func TestSlimCatchingFire(t *testing.T) {
	t.Parallel()
	in := catchingFire()
	d := Decide(in, slim(TracksAll), 15, false)
	want := map[int]string{1: "copy", 2: "encode", 3: "encode", 4: "encode", 5: "copy", 6: "encode"}
	if got := actions(d); !d.Do || !d.AudioOnly || !sameActions(got, want) {
		t.Fatalf("%+v: actions %v, want %v", d, got, want)
	}
	for _, i := range []int{1, 2, 3} { // the 7.1 tracks
		if pl := d.Audio[i]; pl.Bitrate != 640_000 || pl.Channels != 6 {
			t.Errorf("track %d: %+v", pl.Index, pl)
		}
	}
	if pl := d.Audio[5]; pl.Bitrate != 256_000 || pl.Channels != 0 {
		t.Errorf("FLAC 2.0 commentary: %+v", pl)
	}
	saving := 5507125816 + 5501864428 + 4456339796 + 1214734895 - 3*enc(8802.69, 640_000) - enc(8802.69, 256_000)
	if d.AudioSaving != saving {
		t.Fatalf("saving %d, want %d", d.AudioSaving, saving)
	}

	in.OrigLang = "en"
	d = Decide(in, slim(TracksRuOrig), 15, false)
	// the dub and the TrueHD original; the voice-overs, the AC-3 and the
	// commentary go
	want = map[int]string{1: "copy", 2: "drop", 3: "drop", 4: "encode", 5: "drop", 6: "drop"}
	if got := actions(d); !sameActions(got, want) {
		t.Fatalf("ru_orig: actions %v, want %v", got, want)
	}
}

// AC-3 at 640, E-AC-3 and a half-rate DTS core are left as they are: the
// file conforms.
func TestSlimLeavesLossyAlone(t *testing.T) {
	t.Parallel()
	for name, a := range map[string]media.AudioStream{
		"ac3 640":  {Codec: "ac3", Channels: 6, Lang: "rus", BitRate: 640000},
		"eac3":     {Codec: "eac3", Profile: "Dolby Digital Plus + Dolby Atmos", Channels: 6, Lang: "eng", BitRate: 768000},
		"dts 768":  {Codec: "dts", Profile: "DTS", Channels: 6, Lang: "eng", BitRate: 768000},
		"aac 5.1":  {Codec: "aac", Profile: "LC", Channels: 6, Lang: "eng"},
		"dts core": {Codec: "dts", Profile: "DTS", Channels: 6, Lang: "eng"}, // rate unknown
	} {
		in := film("hevc", 4<<30, 3600, a)
		if d := Decide(in, slim(TracksAll), 15, false); d.Do || d.Skip != "conforms" {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

// A DTS core at full rate is heavy (Planet Earth II: 1509 kbit/s).
func TestSlimDTSCoreFullRate(t *testing.T) {
	t.Parallel()
	in := film("h264", 7233450414, 3518.112,
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "rus", Title: "VO (Jimmy J.)", BitRate: 640000, StatBitRate: 640000, StatBytes: 281448960},
		media.AudioStream{Codec: "dts", Profile: "DTS", Channels: 6, Lang: "eng", Title: "DTS 5.1 @ 1509 kbps", BitRate: 1536000, StatBitRate: 1508994, StatBytes: 663024420})
	d := Decide(in, slim(TracksAll), 0, false)
	if got := actions(d); !d.Do || got[2] != "encode" || got[1] != "copy" {
		t.Fatalf("%+v", d)
	}
	if d.AudioSaving != 663024420-enc(3518.112, 640_000) {
		t.Fatalf("saving %d", d.AudioSaving)
	}
	// 5% of the file, below the default share, but 382 MB: an audio-only
	// job saving 300 MB is worth it whatever the share
	if d := Decide(in, slim(TracksAll), 15, false); !d.Do || d.AudioSaving < slimWorthBytes {
		t.Fatalf("300 MB: %+v", d)
	}
	// a 45-minute episode of it saves 293 MB, 5% of it: not worth it, but by hand
	in.Probe.DurationMs = 2_700_000
	in.Probe.Audio[1].StatBytes = 1508994 * 2700 / 8
	if d := Decide(in, slim(TracksAll), 15, false); d.Do || d.Skip != "not_worth" {
		t.Fatalf("threshold: %+v", d)
	}
	if d := Decide(in, slim(TracksAll), 15, true); !d.Do {
		t.Fatalf("by hand: %+v", d)
	}
	// or where the share is met: 293 MB of a 2 GB file
	in.Size = 2e9
	if d := Decide(in, slim(TracksAll), 10, false); !d.Do || !d.AudioOnly {
		t.Fatalf("share: %+v", d)
	}
}

// A picture whose re-encode is not worth its share keeps the old rule (no
// job for it), but heavy audio of 300 MB still makes an audio-only job.
func TestSlimPictureNotWorthAudioIs(t *testing.T) {
	t.Parallel()
	in := film("h264", 20e9, 7200,
		media.AudioStream{Codec: "dts", Profile: "DTS-HD MA", Channels: 6, Lang: "eng", StatBytes: 1e9})
	in.Probe.Video.BitRate = 2_000_000 // already small: HEVC gains little
	pic := hevcRule(0, "high")
	if d := Decide(in, pic, 50, false); d.Do || d.Skip != "not_worth" {
		t.Fatalf("picture alone: %+v", d)
	}
	d := Decide(in, pic.WithAudio(AudioRule{Slim: true, Tracks: TracksAll}), 50, false)
	if !d.Do || !d.AudioOnly || d.AudioSaving != 1e9-enc(7200, 640_000) {
		t.Fatalf("audio alone: %+v", d)
	}
}

// Dubs, a Hebrew track and the original, all lossy (a series episode): the
// track choice alone slims it.
func TestSlimTrackChoiceDropsDubs(t *testing.T) {
	t.Parallel()
	in := film("h264", 2<<30, 2846.365,
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "rus", Title: "TVShows", BitRate: 640000},
		media.AudioStream{Codec: "eac3", Channels: 6, Lang: "rus", Title: "Пифагор", BitRate: 640000},
		media.AudioStream{Codec: "eac3", Channels: 6, Lang: "heb", BitRate: 640000},
		media.AudioStream{Codec: "eac3", Channels: 6, Lang: "eng", BitRate: 640000})
	if d := Decide(in, slim(TracksAll), 15, false); d.Do || d.Skip != "conforms" {
		t.Fatalf("all: %+v", d)
	}
	in.OrigLang, in.Studios = "en", []string{"Pifagor"}
	d := Decide(in, slim(TracksRuOrig), 15, false)
	want := map[int]string{1: "drop", 2: "copy", 3: "drop", 4: "copy"}
	if got := actions(d); !d.Do || !d.AudioOnly || !sameActions(got, want) {
		t.Fatalf("%+v: actions %v, want %v", d, got, want)
	}
	if d.AudioSaving != 2*enc(2846.365, 640_000) {
		t.Fatalf("saving %d", d.AudioSaving)
	}
	// with no favourite, the default track among the Russian ones
	in.Studios = nil
	in.Probe.Audio[1].Default = true
	if got := actions(Decide(in, slim(TracksRuOrig), 0, false)); got[2] != "copy" || got[1] != "drop" {
		t.Fatalf("default: %v", got)
	}
	// with neither, the first; an unknown original language: the first
	// track that is not Russian (the Hebrew one)
	in.Probe.Audio[1].Default, in.OrigLang = false, ""
	want = map[int]string{1: "copy", 2: "drop", 3: "copy", 4: "drop"}
	if got := actions(Decide(in, slim(TracksRuOrig), 0, false)); !sameActions(got, want) {
		t.Fatalf("unknown language: %v, want %v", got, want)
	}
}

// The cleaned voice-over's original stays when the original-language track
// cannot be one: a 5.1 voice-over over a Japanese stereo original keeps the
// English 5.1 it is cleaned against.
func TestSlimKeepsTheCleanedVoiceOversOriginal(t *testing.T) {
	t.Parallel()
	in := film("hevc", 3<<30, 1440,
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "rus", Title: "AniLibria", BitRate: 448000},
		media.AudioStream{Codec: "flac", Channels: 2, Lang: "jpn", StatBytes: 200 << 20},
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "eng", BitRate: 448000},
		media.AudioStream{Codec: "ac3", Channels: 2, Lang: "ukr", BitRate: 192000})
	in.OrigLang = "ja"
	d := Decide(in, slim(TracksRuOrig), 0, false)
	want := map[int]string{1: "copy", 2: "encode", 3: "copy", 4: "drop"}
	if got := actions(d); !sameActions(got, want) {
		t.Fatalf("actions %v, want %v", got, want)
	}
	// a stereo voice-over is cleaned from a 5.1 or 7.1 original's centre, or
	// against stereo: the Japanese stereo serves
	in.Probe.Audio[0].Channels = 2
	want = map[int]string{1: "copy", 2: "encode", 3: "drop", 4: "drop"}
	if got := actions(Decide(in, slim(TracksRuOrig), 0, false)); !sameActions(got, want) {
		t.Fatalf("stereo voice-over: %v, want %v", got, want)
	}
}

// A Russian film keeps its Russian track only; a file whose tracks say no
// language keeps them all.
func TestSlimTrackChoiceEdges(t *testing.T) {
	t.Parallel()
	in := film("hevc", 20<<30, 6000,
		media.AudioStream{Codec: "truehd", Channels: 8, Lang: "rus", StatBytes: 3 << 30},
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "eng", Title: "Dub", BitRate: 640000})
	in.OrigLang = "ru"
	want := map[int]string{1: "encode", 2: "drop"}
	if got := actions(Decide(in, slim(TracksRuOrig), 0, false)); !sameActions(got, want) {
		t.Fatalf("Russian film: %v, want %v", got, want)
	}
	in = film("hevc", 20<<30, 6000,
		media.AudioStream{Codec: "dts", Profile: "DTS-HD MA", Channels: 6, StatBytes: 3 << 30},
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "und", BitRate: 640000})
	want = map[int]string{1: "encode", 2: "copy"}
	if got := actions(Decide(in, slim(TracksRuOrig), 0, false)); !sameActions(got, want) {
		t.Fatalf("no languages: %v, want %v", got, want)
	}
}

// A lossless track without a size of its own is estimated at a nominal
// rate; a 96 kHz one is resampled to 48 kHz.
func TestSlimUnknownSizeAndRate(t *testing.T) {
	t.Parallel()
	in := film("hevc", 9<<30, 5387.325,
		media.AudioStream{Codec: "ac3", Channels: 6, Lang: "rus", BitRate: 640000},
		media.AudioStream{Codec: "dts", Profile: "DTS-HD MA", Channels: 6, Lang: "rus"},
		media.AudioStream{Codec: "pcm_s24le", Channels: 2, Lang: "eng", SampleRate: 96000, BitRate: 4_608_000})
	d := Decide(in, slim(TracksAll), 0, false)
	if got := actions(d); got[2] != "encode" || got[3] != "encode" {
		t.Fatalf("%v", got)
	}
	nominal := int64(6*losslessNominal) * 5387325 / 8000
	if d.Audio[1].Bytes != nominal {
		t.Errorf("DTS-HD MA estimate %d, want %d", d.Audio[1].Bytes, nominal)
	}
	if pl := d.Audio[2]; pl.SampleRate != 48000 || pl.Bitrate != 256_000 || pl.Channels != 0 {
		t.Errorf("PCM 96 kHz: %+v", pl)
	}
}

// A picture that is re-encoded anyway gets its heavy audio slimmed in the
// same pass; a Dolby Vision one, which the picture rule leaves alone, gets an
// audio-only job.
func TestSlimWithThePicture(t *testing.T) {
	t.Parallel()
	in := catchingFire()
	p := hevcRule(0, "balanced").WithAudio(AudioRule{Slim: true, Tracks: TracksAll})
	d := Decide(in, p, 15, false)
	pic := Decide(in, hevcRule(0, "balanced"), 15, false)
	if !d.Do || d.AudioOnly || d.OutHeight != pic.OutHeight || d.EncodeTime != pic.EncodeTime {
		t.Fatalf("%+v", d)
	}
	if d.EstBytes != pic.EstBytes-d.AudioSaving || d.AudioSaving <= 0 {
		t.Fatalf("est %d, picture alone %d, audio %d", d.EstBytes, pic.EstBytes, d.AudioSaving)
	}
	if got := actions(d); got[4] != "encode" {
		t.Fatalf("%v", got)
	}

	in.Probe.Video.DolbyVision = true
	if d := Decide(in, hevcRule(0, "balanced"), 15, false); d.Skip != "dolby_vision" {
		t.Fatalf("picture alone: %+v", d)
	}
	if d := Decide(in, p, 15, false); !d.Do || !d.AudioOnly {
		t.Fatalf("Dolby Vision: %+v", d)
	}
	// the rule off: nothing of the audio is planned
	if d := Decide(catchingFire(), hevcRule(0, "balanced"), 15, false); d.Audio != nil || d.AudioSaving != 0 {
		t.Fatalf("rule off: %+v", d)
	}
}

// The rule's params leave the stamps of the jobs made before it alone.
func TestSlimParamsStamp(t *testing.T) {
	t.Parallel()
	s := Defaults()
	s.Video.HEVC = true
	off := ParamsFor(s, "video")
	s.Audio = AudioRule{Slim: false, Tracks: TracksRuOrig}
	if ParamsFor(s, "video") != off {
		t.Fatal("the track choice of a rule that is off changed the params")
	}
	now := time.Unix(1_700_000_000, 0)
	if got := Stamp(1, now, off); got != Stamp(1, now, Params{Kind: "video", HEVC: true, Quality: "balanced"}) {
		t.Fatal("stamp moved")
	}
	s.Audio.Slim = true
	if p := ParamsFor(s, "video"); !p.SlimAudio || p.AudioTracks != TracksRuOrig || Stamp(1, now, p) == Stamp(1, now, off) {
		t.Fatalf("%+v", p)
	}
	if p := ParamsFor(s, "audio"); p.SlimAudio {
		t.Fatal("music got the video's audio rule")
	}
}

func sameActions(a, b map[int]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
