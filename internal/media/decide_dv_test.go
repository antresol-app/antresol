package media

import (
	"encoding/json"
	"strings"
	"testing"
)

// The probe of the file that played tinted on an Android TV: HEVC Main 10
// in MP4 (dvhe), no transfer of its own, a Dolby Vision profile 5 record.
const dvP5ProbeJSON = `{"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2","duration":"3600"},
"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","codec_tag_string":"dvhe","profile":"Main 10",
"width":3840,"height":2160,"pix_fmt":"yuv420p10le","color_transfer":"unknown",
"side_data_list":[{"side_data_type":"DOVI configuration record","dv_version_major":1,"dv_profile":5,"dv_level":6,
"rpu_present_flag":1,"el_present_flag":0,"bl_present_flag":1,"dv_bl_signal_compatibility_id":0}]},
{"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"disposition":{"default":1}}]}`

func dvP5(t *testing.T) ProbeResult {
	t.Helper()
	p, err := parseProbe([]byte(dvP5ProbeJSON), "/m/a.mp4")
	if err != nil || p.Video == nil {
		t.Fatalf("%+v %v", p, err)
	}
	return p
}

// dvP81 is profile 8.1: an HDR10 base layer any HEVC decoder shows.
func dvP81(tag string) ProbeResult {
	return ProbeResult{Container: "mp4", Video: &VideoStream{Codec: "hevc", CodecTag: tag, Height: 2160, BitDepth: 10,
		HDR: true, ColorTransfer: "smpte2084", DolbyVision: true, DVProfile: 8, DVCompat: 1},
		Audio: []AudioStream{{Index: 1, Codec: "eac3", Default: true}}}
}

var androidCaps = ClientCaps{
	VideoCodecs: []string{"h264", "hevc"},
	AudioCodecs: []string{"aac", "eac3"},
	Containers:  []string{"mp4", "mkv"},
}

func withDV(c ClientCaps, profiles ...int) ClientCaps {
	c.DVProfiles = append([]int{}, profiles...)
	return c
}

func TestParseProbeDolbyVisionProfile(t *testing.T) {
	t.Parallel()
	v := dvP5(t).Video
	if !v.DolbyVision || v.DVProfile != 5 || v.DVCompat != 0 || v.HDR || !v.DVNoCompatibleBase() || !v.DVSampleEntry() {
		t.Fatalf("%+v", v)
	}
}

func TestDVNoCompatibleBase(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		v    *VideoStream
		want bool
	}{
		{"nil", nil, false},
		{"SDR", &VideoStream{Codec: "hevc"}, false},
		{"P5", &VideoStream{DolbyVision: true, DVProfile: 5}, true},
		{"P8.1", &VideoStream{DolbyVision: true, DVProfile: 8, DVCompat: 1, HDR: true, ColorTransfer: "smpte2084"}, false},
		{"P8.4", &VideoStream{DolbyVision: true, DVProfile: 8, DVCompat: 4, HDR: true, ColorTransfer: "arib-std-b67"}, false},
		{"P7 HDR10 base", &VideoStream{DolbyVision: true, DVProfile: 7, DVCompat: 6}, false},
		{"P10.0", &VideoStream{DolbyVision: true, DVProfile: 10, DVCompat: 0}, true},
		// probe-cache rows made before the profile was recorded
		{"old row, no transfer", &VideoStream{DolbyVision: true}, true},
		{"old row, unknown transfer", &VideoStream{DolbyVision: true, ColorTransfer: "unknown"}, true},
		{"old row, PQ", &VideoStream{DolbyVision: true, HDR: true, ColorTransfer: "smpte2084"}, false},
		{"old row, BT.709", &VideoStream{DolbyVision: true, ColorTransfer: "bt709"}, false},
	} {
		if got := c.v.DVNoCompatibleBase(); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestClientCapsDVProfilesJSON(t *testing.T) {
	t.Parallel()
	var none, empty, some ClientCaps
	for js, c := range map[string]*ClientCaps{`{}`: &none, `{"dvProfiles":[]}`: &empty, `{"dvProfiles":[5,8]}`: &some} {
		if err := json.Unmarshal([]byte(js), c); err != nil {
			t.Fatal(err)
		}
	}
	if none.DVProfiles != nil || empty.DVProfiles == nil || len(empty.DVProfiles) != 0 || len(some.DVProfiles) != 2 {
		t.Fatalf("%v %v %v", none.DVProfiles, empty.DVProfiles, some.DVProfiles)
	}
}

// The bug: a client without Dolby Vision got profile 5 direct (or as a
// transcode the RPU is not applied to) and showed it green and purple.
// Now nothing plays it wrong: the decision says why it cannot play.
func TestDecideDVP5ClientWithoutDV(t *testing.T) {
	t.Parallel()
	d := Decide(dvP5(t), withDV(androidCaps), -1)
	if d.Mode != "transcode" || d.VideoCopy || d.Unplayable != MsgDolbyVisionUnplayable || !strings.Contains(d.Reason, "Dolby Vision профиля 5") {
		t.Fatalf("%+v", d)
	}
}

func TestDecideDVP5ClientWithDV(t *testing.T) {
	t.Parallel()
	d := Decide(dvP5(t), withDV(androidCaps, 5, 8), -1)
	if d.Mode != "direct" || d.Unplayable != "" {
		t.Fatalf("%+v", d)
	}
}

// AVPlayer shows profile 5, but not from a dvhe sample entry: the remux
// keeps the Dolby Vision signalling (an hvc1 copy would drop it and tint
// the picture).
func TestDecideDVP5AppleRemuxKeepsDV(t *testing.T) {
	t.Parallel()
	d := Decide(dvP5(t), withDV(appleCaps, 5, 8), -1)
	if d.Mode != "remux" || !d.VideoCopy || !d.KeepDV || !d.FMP4 || d.Unplayable != "" {
		t.Fatalf("%+v", d)
	}
	args := strings.Join(BuildArgs("none", "/m/a.mp4", d, 0, "/w/s1"), " ")
	if !strings.Contains(args, "-tag:v dvh1 -strict unofficial") || strings.Contains(args, "hvc1") {
		t.Fatalf("args: %s", args)
	}
	p := dvP5(t)
	p.Video.CodecTag = "dvh1"
	if d := Decide(p, withDV(appleCaps, 5, 8), -1); d.Mode != "direct" {
		t.Fatalf("dvh1 to AVPlayer: %+v", d)
	}
}

// The quality caps would re-encode it, which tints it: a client that shows
// it gets the original.
func TestDecideDVP5QualityCapKeepsOriginal(t *testing.T) {
	t.Parallel()
	c := withDV(androidCaps, 5)
	c.MaxHeight = 1080
	d := Decide(dvP5(t), c, -1)
	if !d.VideoCopy || d.TargetHeight != 0 || d.Unplayable != "" {
		t.Fatalf("%+v", d)
	}
}

// A client that did not say (an old app, the Jellyfin API) is served as
// before, except that a re-encode of profile 5 is refused and a remux
// keeps the signalling.
func TestDecideDVP5UnknownClient(t *testing.T) {
	t.Parallel()
	if d := Decide(dvP5(t), androidCaps, -1); d.Mode != "direct" {
		t.Fatalf("direct: %+v", d)
	}
	if d := Decide(dvP5(t), chromeCaps, -1); d.Unplayable == "" {
		t.Fatalf("transcode: %+v", d)
	}
}

// Burning an image subtitle in re-encodes the picture: for a client that
// shows profile 5 the refusal names the subtitle, not the device.
func TestDecideDVP5BurnRefusal(t *testing.T) {
	t.Parallel()
	if d := DecideBurn(dvP5(t), withDV(androidCaps, 5), -1, 3); d.Unplayable != MsgDolbyVisionNoBurn {
		t.Fatalf("shows P5: %+v", d)
	}
	if d := DecideBurn(dvP5(t), withDV(androidCaps, 8), -1, 3); d.Unplayable != MsgDolbyVisionUnplayable {
		t.Fatalf("does not: %+v", d)
	}
	if d := DecideBurn(hevcMP4("hvc1"), withDV(androidCaps, 8), -1, 3); d.Unplayable != "" {
		t.Fatalf("not Dolby Vision: %+v", d)
	}
}

// Android announces [8] (Media3's base-layer fallback) when it has no Dolby
// Vision decoder: everything that is not Dolby Vision without a compatible
// base layer plays as before.
func TestDecideAndroidWithoutDVPlaysTheRest(t *testing.T) {
	t.Parallel()
	c := withDV(androidCaps, 8)
	for name, v := range map[string]*VideoStream{
		"10-bit HEVC, no Dolby Vision":         {Codec: "hevc", CodecTag: "hev1", Height: 2160, BitDepth: 10, PixFmt: "yuv420p10le"},
		"8-bit HEVC, colour not tagged":        {Codec: "hevc", CodecTag: "hvc1", Height: 1080, BitDepth: 8, ColorTransfer: ""},
		"old cache row without the DOVI flag":  {Codec: "hevc", Height: 2160, BitDepth: 10},
		"profile 8.1, its record in Matroska":  {Codec: "hevc", Height: 2160, BitDepth: 10, HDR: true, ColorTransfer: "smpte2084", DolbyVision: true, DVProfile: 8, DVCompat: 1},
		"10-bit HEVC, unknown transfer, no DV": {Codec: "hevc", Height: 2160, BitDepth: 10, ColorTransfer: "unknown"},
	} {
		p := ProbeResult{Container: "mkv", Video: v, Audio: []AudioStream{{Index: 1, Codec: "aac", Default: true}}}
		if d := Decide(p, c, -1); d.Mode != "direct" || d.Unplayable != "" || d.KeepDV {
			t.Errorf("%s: %+v", name, d)
		}
	}
}

// Profile 8.1 to a client without Dolby Vision: its HDR10 base layer
// plays; only a Dolby Vision sample entry is retagged by a remux.
func TestDecideDVP8ClientWithoutDV(t *testing.T) {
	t.Parallel()
	d := Decide(dvP81("dvh1"), withDV(androidCaps), -1)
	if d.Mode != "remux" || !d.VideoCopy || d.KeepDV || d.Unplayable != "" {
		t.Fatalf("dvh1: %+v", d)
	}
	args := strings.Join(BuildArgs("none", "/m/a.mp4", d, 0, "/w/s1"), " ")
	if !strings.Contains(args, "-tag:v hvc1") || strings.Contains(args, "dvh1") {
		t.Fatalf("args: %s", args)
	}
	mkv := dvP81("")
	mkv.Container = "mkv"
	if d := Decide(mkv, withDV(androidCaps), -1); d.Mode != "direct" {
		t.Fatalf("mkv: %+v", d)
	}
	// re-encoded, it is tone-mapped HDR10 as before
	c := withDV(androidCaps)
	c.MaxHeight = 1080
	if d := Decide(dvP81("dvh1"), c, -1); d.Mode != "transcode" || d.Unplayable != "" || d.HDRTransfer != "smpte2084" {
		t.Fatalf("transcode: %+v", d)
	}
}

// A device copy of profile 5 is the original as it is for an app that
// shows it (even over the quality caps), refused for one that does not,
// and never the tinted hvc1 copy an earlier server made.
func TestDeviceCopyDVP5(t *testing.T) {
	t.Parallel()
	p := dvP5(t)
	if pl := PlanDeviceCopy(p, nil, 1080, 0, -1); pl.Unplayable != MsgDolbyVisionUnplayable || pl.KeepDV {
		t.Fatalf("not said: %+v", pl)
	}
	if pl := PlanDeviceCopy(p, nil, 1080, 0, -1).WithDolbyVision(p, []int{8}); pl.Unplayable != MsgDolbyVisionUnplayable {
		t.Fatalf("[8]: %+v", pl)
	}
	pl := PlanDeviceCopy(p, nil, 1080, 4_000_000, -1).WithDolbyVision(p, []int{5, 8})
	if !pl.VideoCopy || !pl.KeepDV || pl.Unplayable != "" || pl.TargetHeight != 0 || pl.MaxBitrate != 0 {
		t.Fatalf("[5, 8]: %+v", pl)
	}
	args := strings.Join(DeviceCopyArgs("none", "/m/a.mp4", pl, "/w/out.mp4"), " ")
	if !strings.Contains(args, "-tag:v dvh1 -strict unofficial") {
		t.Fatalf("args: %s", args)
	}
	if pl := PlanDeviceCopy(dvP81("dvh1"), nil, 0, 0, -1).WithDolbyVision(dvP81("dvh1"), []int{5, 8}); pl.KeepDV || pl.Unplayable != "" {
		t.Fatalf("P8: %+v", pl)
	}
	k := DeviceCopyKey{FileID: 1, Size: 2}
	old := k.ID()
	k.DV = true
	if k.ID() == old {
		t.Fatal("a Dolby Vision copy reuses the old copy's id")
	}
}
