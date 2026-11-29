package optimize

import (
	"math"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// vid is a video file of dur seconds whose video stream carries mbps Mbit/s
// and whose audio is one 5.1 track (estimated at 640 kbit/s); its size is
// what that adds up to.
func vid(codec string, h int, mbps float64, dur int) Input {
	w := h * 16 / 9
	br := int64(mbps * 1e6)
	size := (br + 640_000) * int64(dur) / 8
	return Input{
		Path: "/m/film.mkv",
		Size: size,
		Probe: media.ProbeResult{
			Container: "mkv", DurationMs: int64(dur) * 1000,
			Video: &media.VideoStream{Codec: codec, Width: w, Height: h, BitRate: br, PixFmt: "yuv420p", BitDepth: 8},
			Audio: []media.AudioStream{{Codec: "dts", Channels: 6}},
		},
	}
}

func hevcRule(max int, q string) Params {
	return Params{Kind: "video", MaxHeight: max, HEVC: true, Quality: q}
}

func TestDecideH264ToHEVCBalanced(t *testing.T) {
	in := vid("h264", 1080, 8, 3600)
	d := Decide(in, hevcRule(0, "balanced"), 15, false)
	if !d.Do || d.Skip != "" || d.OutHeight != 1080 || d.VideoBitrate != 4_000_000 || d.OutExt != ".mkv" {
		t.Fatalf("%+v", d)
	}
	// the video shrinks from 8 to 4 Mbit/s, the rest of the file stays
	want := int64(4_000_000)*3600/8 + 640_000*3600/8
	if d.EstBytes != want {
		t.Fatalf("EstBytes %d, want %d", d.EstBytes, want)
	}
	if d.EncodeTime != 450*time.Second {
		t.Fatalf("EncodeTime %v", d.EncodeTime)
	}
}

func TestDecideRemuxCapped(t *testing.T) {
	in := vid("h264", 1080, 40, 7200)
	d := Decide(in, hevcRule(0, "balanced"), 15, false)
	if !d.Do || d.VideoBitrate != 7_000_000 {
		t.Fatalf("%+v", d)
	}
	want := 7_000_000*int64(7200)/8 + (in.Size - 40_000_000*int64(7200)/8)
	if d.EstBytes != want {
		t.Fatalf("EstBytes %d, want %d", d.EstBytes, want)
	}
	for q, cap := range map[string]int64{"high": 10_000_000, "compact": 5_000_000} {
		if d := Decide(in, hevcRule(0, q), 15, false); d.VideoBitrate != cap {
			t.Errorf("%s: %d, want %d", q, d.VideoBitrate, cap)
		}
	}
}

func TestDecide4KCap1080(t *testing.T) {
	in := vid("hevc", 2160, 60, 7200)
	in.Probe.Video.HDR, in.Probe.Video.ColorTransfer = true, "smpte2084"
	d := Decide(in, hevcRule(1080, "balanced"), 15, false)
	if !d.Do || d.OutHeight != 1080 || d.VideoBitrate != 7_000_000 {
		t.Fatalf("%+v", d)
	}
	// 4K stays 4K when only HEVC is asked for: it is HEVC already
	if d := Decide(in, hevcRule(0, "balanced"), 15, true); d.Skip != "conforms" {
		t.Fatalf("%+v", d)
	}
	// a 4K cap scales the cap by the pixel count: 4K gets 7 Mbit/s * 4^0.75
	d = Decide(vid("h264", 2160, 80, 7200), hevcRule(2160, "balanced"), 15, false)
	if !d.Do || d.OutHeight != 2160 || d.VideoBitrate < 19_700_000 || d.VideoBitrate > 19_800_000 {
		t.Fatalf("%+v", d)
	}
}

func TestDecideHEVCSourceOnlyDownscaled(t *testing.T) {
	// the quality ratio does not apply to a source that is HEVC already:
	// only the smaller picture needs fewer bits
	in := vid("hevc", 1440, 6, 3600)
	d := Decide(in, hevcRule(1080, "compact"), 15, false)
	if !d.Do || d.OutHeight != 1080 {
		t.Fatalf("%+v", d)
	}
	pix := (1080.0 * 1920) / (1440.0 * 2560)
	if lo, hi := int64(6e6*math.Pow(pix, .75))-2000, int64(6e6*math.Pow(pix, .75))+2000; d.VideoBitrate < lo || d.VideoBitrate > hi {
		t.Fatalf("bitrate %d, want ~%d", d.VideoBitrate, lo+2000)
	}
}

func TestDecideConforms(t *testing.T) {
	cases := []struct {
		name string
		in   Input
		p    Params
	}{
		{"hevc, no cap", vid("hevc", 1080, 8, 3600), hevcRule(0, "balanced")},
		{"av1 under the cap", vid("av1", 720, 3, 3600), hevcRule(1080, "balanced")},
		{"vp9", vid("vp9", 1080, 4, 3600), hevcRule(1080, "balanced")},
		{"h264 under the cap, HEVC off", vid("h264", 720, 3, 3600), Params{Kind: "video", MaxHeight: 1080, Quality: "balanced"}},
		{"h264, HEVC off and no cap", vid("h264", 1080, 3, 3600), Params{Kind: "video", Quality: "balanced"}},
	}
	for _, c := range cases {
		for _, manual := range []bool{false, true} {
			if d := Decide(c.in, c.p, 15, manual); d.Do || d.Skip != "conforms" {
				t.Errorf("%s (manual %v): %+v", c.name, manual, d)
			}
		}
	}
	// over the cap even in HEVC does not conform
	if d := Decide(vid("hevc", 2160, 20, 3600), hevcRule(1080, "balanced"), 15, false); d.Skip == "conforms" {
		t.Fatalf("%+v", d)
	}
	// H.264 over the cap with HEVC off: scaled (and encoded as HEVC)
	if d := Decide(vid("h264", 2160, 40, 3600), Params{Kind: "video", MaxHeight: 1080, Quality: "balanced"}, 15, false); !d.Do {
		t.Fatalf("%+v", d)
	}
}

func TestDecideDolbyVision(t *testing.T) {
	in := vid("hevc", 2160, 50, 7200)
	in.Probe.Video.DolbyVision = true
	for _, manual := range []bool{false, true} {
		if d := Decide(in, hevcRule(1080, "balanced"), 15, manual); d.Do || d.Skip != "dolby_vision" {
			t.Errorf("manual %v: %+v", manual, d)
		}
	}
}

// Interlaced pictures would go through the encoder as progressive frames
// with woven fields: they are left alone, by hand picks too. An unknown
// field order and a file that needs no re-encode anyway are not affected.
func TestDecideInterlaced(t *testing.T) {
	for _, order := range []string{"tt", "bb", "tb", "bt"} {
		in := vid("h264", 1080, 30, 7200)
		in.Probe.Video.FieldOrder = order
		for _, manual := range []bool{false, true} {
			if d := Decide(in, hevcRule(0, "balanced"), 15, manual); d.Do || d.Skip != "interlaced" {
				t.Errorf("%s manual %v: %+v", order, manual, d)
			}
		}
	}
	for _, order := range []string{"", "progressive", "unknown"} {
		in := vid("h264", 1080, 30, 7200)
		in.Probe.Video.FieldOrder = order
		if d := Decide(in, hevcRule(0, "balanced"), 15, false); !d.Do {
			t.Errorf("field order %q: %+v", order, d)
		}
	}
	// HEVC at the cap is "conforms", whatever its field order
	in := vid("hevc", 1080, 8, 7200)
	in.Probe.Video.FieldOrder = "tt"
	if d := Decide(in, hevcRule(0, "balanced"), 15, false); d.Skip != "conforms" {
		t.Errorf("interlaced hevc: %+v", d)
	}
}

func TestDecideNotWorth(t *testing.T) {
	in := vid("h264", 1080, 1.1, 3600)
	d := Decide(in, hevcRule(0, "compact"), 15, false)
	if d.Do || d.Skip != "not_worth" {
		t.Fatalf("%+v", d)
	}
	// 1.1 * .38 would be 0.42 Mbit/s: the floor of 1.0 holds
	d = Decide(in, hevcRule(0, "compact"), 15, true)
	if !d.Do || d.VideoBitrate != 1_000_000 {
		t.Fatalf("manual: %+v", d)
	}
}

func TestDecideNoProbe(t *testing.T) {
	cases := map[string]Input{
		"no video":    {Size: 1 << 30, Probe: media.ProbeResult{DurationMs: 3600_000}},
		"no duration": func() Input { i := vid("h264", 1080, 8, 3600); i.Probe.DurationMs = 0; return i }(),
		"no size":     func() Input { i := vid("h264", 1080, 8, 3600); i.Size = 0; return i }(),
		"no height":   func() Input { i := vid("h264", 1080, 8, 3600); i.Probe.Video.Height = 0; return i }(),
	}
	for name, in := range cases {
		if d := Decide(in, hevcRule(0, "balanced"), 15, true); d.Do || d.Skip != "no_probe" {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

func TestDecideContainerRateOnly(t *testing.T) {
	// mkv often has no stream rate and the probe falls back to the
	// container's, which includes the audio: the file's own arithmetic wins
	// when it is lower
	in := vid("h264", 1080, 20, 3600)
	in.Probe.Video.BitRate = 21_000_000 // container rate: video + audio + overhead
	d := Decide(in, hevcRule(0, "high"), 15, false)
	if !d.Do || d.VideoBitrate != 10_000_000 {
		t.Fatalf("%+v", d)
	}
	// a case the stream rate would decide: the file really holds 10 Mbit/s
	in = vid("h264", 1080, 10, 3600)
	in.Probe.Video.BitRate = 20_000_000
	if d := Decide(in, hevcRule(0, "balanced"), 15, false); d.VideoBitrate != 5_000_000 {
		t.Fatalf("size arithmetic ignored: %+v", d)
	}
}

func TestDecideAudio(t *testing.T) {
	flac := Input{Path: "/m/a.flac", Size: 30 << 20, Probe: media.ProbeResult{
		Container: "flac", DurationMs: 240_000, Audio: []media.AudioStream{{Codec: "flac", Channels: 2, SampleRate: 96000}}}}
	d := Decide(flac, Params{Kind: "audio", MP3: "320"}, 15, false)
	if !d.Do || d.OutExt != ".mp3" || d.EstBytes != 320_000*240/8 {
		t.Fatalf("%+v", d)
	}
	if d := Decide(flac, Params{Kind: "audio", MP3: "v0"}, 15, false); d.EstBytes != 245_000*240/8 {
		t.Fatalf("v0: %+v", d)
	}
	if d := Decide(flac, Params{Kind: "audio", MP3: "256"}, 15, false); d.EstBytes != 256_000*240/8 {
		t.Fatalf("256: %+v", d)
	}
	for _, codec := range []string{"alac", "pcm_s16le", "pcm_s24le", "wavpack", "ape"} {
		in := flac
		in.Probe.Audio = []media.AudioStream{{Codec: codec}}
		if d := Decide(in, Params{Kind: "audio", MP3: "320"}, 15, false); !d.Do {
			t.Errorf("%s: %+v", codec, d)
		}
	}
	mp3 := flac
	mp3.Probe.Audio = []media.AudioStream{{Codec: "mp3"}}
	for _, manual := range []bool{false, true} {
		if d := Decide(mp3, Params{Kind: "audio", MP3: "320"}, 15, manual); d.Do || d.Skip != "not_lossless" {
			t.Errorf("mp3 (manual %v): %+v", manual, d)
		}
	}
	cue := flac
	cue.CueSplit = true
	for _, manual := range []bool{false, true} {
		if d := Decide(cue, Params{Kind: "audio", MP3: "320"}, 15, manual); d.Do || d.Skip != "cue_split" {
			t.Errorf("cue (manual %v): %+v", manual, d)
		}
	}
	// a lossless file that MP3 does not make 15 % smaller is not worth it
	small := flac
	small.Size = 1 << 20
	if d := Decide(small, Params{Kind: "audio", MP3: "320"}, 15, false); d.Skip != "not_worth" {
		t.Fatalf("%+v", d)
	}
	if d := Decide(small, Params{Kind: "audio", MP3: "320"}, 15, true); !d.Do {
		t.Fatalf("manual: %+v", d)
	}
	none := flac
	none.Probe.Audio = nil
	if d := Decide(none, Params{Kind: "audio", MP3: "320"}, 15, true); d.Skip != "no_probe" {
		t.Fatalf("%+v", d)
	}
}
