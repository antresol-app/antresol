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

// est is the prior's estimate of vid(codec, h, mbps, dur) at share: the
// video part shrinks to share of itself, the 5.1 track's 640 kbit/s stays.
func est(mbps float64, dur int, share float64) int64 {
	video := int64(mbps*1e6) * int64(dur) / 8
	return 640_000*int64(dur)/8 + int64(math.Round(float64(video)*share))
}

func TestDecideH264ToHEVCBalanced(t *testing.T) {
	t.Parallel()
	in := vid("h264", 1080, 8, 3600)
	d := Decide(in, hevcRule(0, "balanced"), 15, false)
	if !d.Do || d.Skip != "" || d.OutHeight != 1080 || d.OutExt != ".mkv" || d.Rate != (media.RateControl{}) {
		t.Fatalf("%+v", d)
	}
	// before the probes the picture is taken to keep the tier's prior share
	if want := est(8, 3600, .45); d.EstBytes != want {
		t.Fatalf("EstBytes %d, want %d", d.EstBytes, want)
	}
	// the encode at 8x, and the probes: the scans (1/8 of the duration),
	// five rounds of 60 s of windows and the lift refs' round of 20 s, at
	// 1.2 at 1080p
	if d.EncodeTime != 450*time.Second+450*time.Second+360*time.Second+24*time.Second {
		t.Fatalf("EncodeTime %v", d.EncodeTime)
	}
}

func TestProbeTime(t *testing.T) {
	t.Parallel()
	const p1080, p720, p576, p2160 = 1920 * 1080, 1280 * 720, 1024 * 576, 3840 * 2160
	secs := func(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }
	for _, c := range []struct {
		name   string
		durMs  int64
		pixels float64
		want   time.Duration
	}{
		// 24 min 1080p: 180 s of scans, 5 x 60 s x 1.2, 20 s x 1.2
		{"24 min 1080p", 24 * 60_000, p1080, 180*time.Second + 360*time.Second + 24*time.Second},
		// 720p: the rounds at 1.2 x 0.444
		{"37 min 720p", 37 * 60_000, p720, 277500*time.Millisecond + secs(384.0*p720/p1080)},
		// 576p is under the floor of 0.35 of 1080p's pixels
		{"47 min 576p", 47 * 60_000, p576, 352500*time.Millisecond + secs(384*0.35)},
		// 4K: four times 1080p's
		{"2 h 2160p", 120 * 60_000, p2160, 900*time.Second + 4*384*time.Second},
		// 3 min: three windows, 30 s a round, 20 s of lift refs
		{"3 min 1080p", 3 * 60_000, p1080, 22500*time.Millisecond + 180*time.Second + 24*time.Second},
		// 90 s: one window
		{"90 s 1080p", 90_000, p1080, 11250*time.Millisecond + 60*time.Second + 12*time.Second},
		// 8 s: the file is shorter than a window
		{"8 s 1080p", 8000, p1080, 1000*time.Millisecond + 48*time.Second + 9600*time.Millisecond},
		{"nothing", 0, p1080, 0},
	} {
		for _, mode := range []string{"", media.RateCQP, media.RateICQ, media.RateCRF} {
			if got := probeTime(c.durMs, c.pixels, mode); (got - c.want).Abs() > time.Millisecond {
				t.Errorf("%s %q: probeTime %v, want %v", c.name, mode, got, c.want)
			}
		}
	}
	// vbr searches six rounds: 24 min 1080p, 6 x 60 s x 1.2
	if got, want := probeTime(24*60_000, p1080, media.RateVBR), 180*time.Second+432*time.Second+24*time.Second; (got - want).Abs() > time.Millisecond {
		t.Errorf("vbr: probeTime %v, want %v", got, want)
	}
	// and Decide counts them when it is told the mode
	in := vid("h264", 1080, 8, 3600)
	in.RateMode = media.RateVBR
	if d := Decide(in, hevcRule(0, "balanced"), 15, false); d.EncodeTime != 450*time.Second+450*time.Second+432*time.Second+24*time.Second {
		t.Errorf("vbr EncodeTime %v", d.EncodeTime)
	}
}

func TestDecidePriorShareByTier(t *testing.T) {
	t.Parallel()
	in := vid("h264", 1080, 40, 7200)
	for q, share := range map[string]float64{"high": .55, "balanced": .45, "compact": .35, "": .45, "odd": .45} {
		if d := Decide(in, hevcRule(0, q), 15, false); !d.Do || d.EstBytes != est(40, 7200, share) {
			t.Errorf("%q: %+v, want est %d", q, d, est(40, 7200, share))
		}
	}
}

func TestDecide4KCap1080(t *testing.T) {
	t.Parallel()
	in := vid("hevc", 2160, 60, 7200)
	in.Probe.Video.HDR, in.Probe.Video.ColorTransfer = true, "smpte2084"
	d := Decide(in, hevcRule(1080, "balanced"), 15, false)
	if !d.Do || d.OutHeight != 1080 || d.EstBytes != est(60, 7200, .45) {
		t.Fatalf("%+v", d)
	}
	// 4K stays 4K when only HEVC is asked for: it is HEVC already
	if d := Decide(in, hevcRule(0, "balanced"), 15, true); d.Skip != "conforms" {
		t.Fatalf("%+v", d)
	}
	d = Decide(vid("h264", 2160, 80, 7200), hevcRule(2160, "balanced"), 15, false)
	if !d.Do || d.OutHeight != 2160 {
		t.Fatalf("%+v", d)
	}
}

func TestDecideHEVCSourceOnlyDownscaled(t *testing.T) {
	t.Parallel()
	in := vid("hevc", 1440, 6, 3600)
	d := Decide(in, hevcRule(1080, "compact"), 15, false)
	if !d.Do || d.OutHeight != 1080 || d.EstBytes != est(6, 3600, .35) {
		t.Fatalf("%+v", d)
	}
}

func TestDecideConforms(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	// balanced keeps .45 of the picture: a 60 % minimum saving is out of
	// reach of the prior
	in := vid("h264", 1080, 8, 3600)
	d := Decide(in, hevcRule(0, "balanced"), 60, false)
	if d.Do || d.Skip != "not_worth" {
		t.Fatalf("%+v", d)
	}
	d = Decide(in, hevcRule(0, "balanced"), 60, true)
	if !d.Do || d.EstBytes != est(8, 3600, .45) {
		t.Fatalf("manual: %+v", d)
	}
	// a source already near 1 Mbit/s at 1080p is not expected to shrink
	// below that: not worth it at compact either
	in = vid("h264", 1080, 1.1, 3600)
	if d := Decide(in, hevcRule(0, "compact"), 15, false); d.Do || d.Skip != "not_worth" {
		t.Fatalf("lean source: %+v", d)
	}
	if d := Decide(in, hevcRule(0, "compact"), 15, true); !d.Do || d.EstBytes != est(1, 3600, 1) {
		t.Fatalf("lean source, manual: %+v", d)
	}
}

func TestDecideNoProbe(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	// mkv often has no stream rate and the probe falls back to the
	// container's, which includes the audio: the file's own arithmetic wins
	// when it is lower
	in := vid("h264", 1080, 20, 3600)
	in.Probe.Video.BitRate = 21_000_000 // container rate: video + audio + overhead
	d := Decide(in, hevcRule(0, "high"), 15, false)
	if !d.Do || d.EstBytes != est(20, 3600, .55) {
		t.Fatalf("%+v", d)
	}
	// a case the stream rate would decide: the file really holds 10 Mbit/s
	in = vid("h264", 1080, 10, 3600)
	in.Probe.Video.BitRate = 20_000_000
	if d := Decide(in, hevcRule(0, "balanced"), 15, false); d.EstBytes != est(10, 3600, .45) {
		t.Fatalf("size arithmetic ignored: %+v", d)
	}
}

func TestDecideAudio(t *testing.T) {
	t.Parallel()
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
