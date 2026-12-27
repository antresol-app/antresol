package media

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestProbeDolbyVisionAndIndex(t *testing.T) {
	t.Parallel()
	js := `{"format":{"format_name":"matroska,webm","duration":"60","bit_rate":"30000000"},
"streams":[
{"index":0,"codec_type":"video","codec_name":"mjpeg","width":600,"height":900,"disposition":{"attached_pic":1}},
{"index":1,"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,"pix_fmt":"yuv420p10le","color_transfer":"smpte2084",
 "side_data_list":[{"side_data_type":"DOVI configuration record","dv_profile":8}]},
{"index":2,"codec_type":"audio","codec_name":"flac","channels":2,"sample_rate":"96000"}]}`
	r, err := parseProbe([]byte(js), "/x/a.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if r.Video == nil || r.Video.Index != 1 || !r.Video.DolbyVision || r.Video.Codec != "hevc" {
		t.Fatalf("%+v", r.Video)
	}
	if r.Audio[0].SampleRate != 96000 {
		t.Fatalf("%+v", r.Audio)
	}
	// a plain HDR10 stream is not Dolby Vision
	plain := strings.Replace(js, "DOVI configuration record", "Mastering display metadata", 1)
	if r, _ := parseProbe([]byte(plain), "/x/a.mkv"); r.Video.DolbyVision {
		t.Fatal("mastering metadata is not Dolby Vision")
	}
}

// lowPowerQSV makes the encoder helpers answer as a machine whose hevc_qsv
// opens only in low-power mode. The options are the process's: a parallel test
// would take them from another, so Setenv, which refuses one, guards them.
func lowPowerQSV(t *testing.T) {
	t.Helper()
	t.Setenv("ANTRESOL_TEST_HW_OPTIONS", "low-power")
	setHWOpts("", map[string]bool{"hevc_qsv": true})
	t.Cleanup(func() { setHWOpts("", nil) })
}

func hdr4K() VideoStream {
	return VideoStream{Codec: "hevc", Width: 3840, Height: 2160, HDR: true, ColorTransfer: "smpte2084", PixFmt: "yuv420p10le", BitDepth: 10}
}

func argValue(a []string, flag string) string {
	i := slices.Index(a, flag)
	if i < 0 || i+1 >= len(a) {
		return ""
	}
	return a[i+1]
}

func TestOptimizeVideoArgsQSV(t *testing.T) {
	lowPowerQSV(t)
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	a, err := OptimizeVideoArgs("/m/in.mkv", "/m/.out.mkv", OptimizeVideo{Index: 1, OutHeight: 720, Rate: RateControl{Mode: RateVBR, Bitrate: 4_000_000}, Src: src}, OptimizeEncoder{Mode: HWQSV})
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(a, " ")
	for _, want := range []string{
		// the resize is VA-API's, on the GPU the frames are on: the QSV device
		// is derived from the VA-API one, both before the decoder's
		"-init_hw_device vaapi=va:" + vaapiDevice() + " -init_hw_device qsv=qs@va -filter_hw_device qs -hwaccel qsv -hwaccel_output_format qsv",
		"-i file:/m/in.mkv", "-map 0 -map -0:d -c copy",
		"-c:1 hevc_qsv", "-low_power 1", "-preset medium", "-b:1 4000000", "-maxrate:1 6000000", "-bufsize:1 12000000",
		"-filter:1 hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=720:format=nv12,hwmap=derive_device=qsv,format=qsv",
		"-fps_mode:1 passthrough -enc_time_base:1 1:90000",
		"-map_metadata 0 -map_chapters 0", "-max_muxing_queue_size 4096", "-f matroska", "-progress pipe:1 -nostats", "/m/.out.mkv",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %s", want, s)
		}
	}
	// the QSV scalers round the frames' timestamps to 1/frame_rate; nothing is
	// downloaded to the CPU to be scaled
	if strings.Contains(s, "global_quality") || strings.Contains(s, "main10") || strings.Contains(s, "-c:0 ") ||
		strings.Contains(s, "vpp_qsv") || strings.Contains(s, "scale_qsv") || strings.Contains(s, "hwdownload") || strings.Contains(s, " -r ") {
		t.Errorf("unexpected option in %s", s)
	}
	if a[len(a)-1] != "/m/.out.mkv" {
		t.Errorf("output is not last: %v", a)
	}
}

func TestOptimizeVideoArgsQSVNoLowPowerAndNoGPUDecode(t *testing.T) {
	setHWOpts("", nil)
	// 10-bit H.264 is not decodable on the iGPU: the CPU decodes, the
	// encoder still runs on the GPU
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p10le", BitDepth: 10}
	a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Rate: RateControl{Mode: RateVBR, Bitrate: 5_000_000}, Src: src}, OptimizeEncoder{Mode: HWQSV})
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(a, " ")
	if strings.Contains(s, "-hwaccel") || strings.Contains(s, "low_power") || strings.Contains(s, "vpp_qsv") {
		t.Errorf("unexpected in %s", s)
	}
	if !strings.Contains(s, "format=p010le") || !strings.Contains(s, "-profile:0 main10") || !strings.Contains(s, "-c:0 hevc_qsv") ||
		!strings.Contains(s, "-fps_mode:0 passthrough -enc_time_base:0 1:90000") {
		t.Errorf("bad args %s", s)
	}
}

func TestOptimizeVideoArgs10Bit(t *testing.T) {
	lowPowerQSV(t)
	// an SDR 10-bit source is p010 and Main10 too
	src := VideoStream{Codec: "hevc", Width: 1920, Height: 1080, PixFmt: "yuv420p10le", BitDepth: 10}
	a, _ := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Rate: RateControl{Mode: RateVBR, Bitrate: 5_000_000}, Src: src}, OptimizeEncoder{Mode: HWQSV})
	s := strings.Join(a, " ")
	// 1080p out of 1080p: no resize, 10 bits in and out: the GPU's frames
	// go to the encoder as they are
	if strings.Contains(s, "-filter") || strings.Contains(s, "vpp_qsv") || !strings.Contains(s, "-profile:0 main10") ||
		!strings.Contains(s, "-hwaccel qsv -hwaccel_output_format qsv") || !strings.Contains(s, "-fps_mode:0 passthrough -enc_time_base:0 1:90000") {
		t.Errorf("bad args %s", s)
	}
	// and no VA-API device beside the QSV one: nothing goes through it
	if strings.Contains(s, "init_hw_device") || strings.Contains(s, "filter_hw_device") {
		t.Errorf("devices for nothing: %s", s)
	}
	if strings.Contains(s, "-color_trc") {
		t.Errorf("SDR source gets no colour options: %s", s)
	}
	// resized: scaled by VA-API and kept 10-bit (p010) for the Main10 encoder
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 720, Rate: RateControl{Mode: RateVBR, Bitrate: 5_000_000}, Src: src}, OptimizeEncoder{Mode: HWQSV})
	if argValue(a, "-filter:0") != "hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=720:format=p010,hwmap=derive_device=qsv,format=qsv" ||
		argValue(a, "-profile:0") != "main10" || !strings.Contains(strings.Join(a, " "), "-filter_hw_device qs -hwaccel qsv") {
		t.Errorf("10-bit resize: %v", a)
	}
	// HDR keeps its transfer and primaries
	h := hdr4K()
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 1080, Rate: RateControl{Mode: RateVBR, Bitrate: 7_000_000}, Src: h}, OptimizeEncoder{Mode: HWQSV})
	if argValue(a, "-color_trc:1") != "smpte2084" || argValue(a, "-color_primaries:1") != "bt2020" || argValue(a, "-colorspace:1") != "bt2020nc" {
		t.Errorf("HDR colour options missing: %v", a)
	}
	// HDR is scaled 10-bit (p010) and stays so: nothing tone-maps or converts it
	if argValue(a, "-filter:1") != "hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=1080:format=p010,hwmap=derive_device=qsv,format=qsv" ||
		argValue(a, "-profile:1") != "main10" {
		t.Errorf("HDR chain: %v", a)
	}
	h.ColorTransfer = "arib-std-b67"
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 1080, Rate: RateControl{Mode: RateVBR, Bitrate: 7_000_000}, Src: h}, OptimizeEncoder{Mode: HWQSV})
	if argValue(a, "-color_trc:1") != "arib-std-b67" {
		t.Errorf("HLG lost: %v", a)
	}
	// HDR at its own size: no filter at all, the colour options stay
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 2160, Rate: RateControl{Mode: RateVBR, Bitrate: 7_000_000}, Src: h}, OptimizeEncoder{Mode: HWQSV})
	if slices.Contains(a, "-filter:1") || argValue(a, "-color_trc:1") != "arib-std-b67" || argValue(a, "-colorspace:1") != "bt2020nc" {
		t.Errorf("HDR without a resize: %v", a)
	}
}

// Every encoder of the optimizer runs the video in the 90 kHz time base
// beside passthrough, not only the QSV one: libx265's output of a source with
// segments faster than its nominal rate has frames on the same tick too.
func TestOptimizeVideoArgsTimeBaseEveryEncoder(t *testing.T) {
	lowPowerQSV(t)
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	for _, enc := range []OptimizeEncoder{{Mode: HWQSV}, {Mode: HWVAAPI, Device: "/dev/dri/renderD128"}, {}} {
		a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 720, Rate: RateControl{Mode: RateVBR, Bitrate: 4e6}, Src: src, DataStreams: []int{0}}, enc)
		if err != nil {
			t.Fatal(err)
		}
		s := strings.Join(a, " ")
		// the video is output stream 0 (a data stream before it is left out)
		if !strings.Contains(s, "-fps_mode:0 passthrough -enc_time_base:0 1:90000") || slices.Contains(a, "-r") {
			t.Errorf("%q: %s", enc.Mode, s)
		}
	}
}

func TestOptimizeVideoArgsMovText(t *testing.T) {
	lowPowerQSV(t)
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	a, _ := OptimizeVideoArgs("/m/in.mp4", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Rate: RateControl{Mode: RateVBR, Bitrate: 4e6}, Src: src, MovTextSubs: []int{3, 5}}, OptimizeEncoder{Mode: HWQSV})
	s := strings.Join(a, " ")
	if !strings.Contains(s, "-c:3 srt") || !strings.Contains(s, "-c:5 srt") {
		t.Errorf("mov_text not converted: %s", s)
	}
	// every -c option comes after -c copy, which would otherwise override it
	if strings.Index(s, "-c copy") > strings.Index(s, "-c:3 srt") {
		t.Errorf("-c copy after the per-stream codecs: %s", s)
	}
}

func TestOptimizeVideoArgsSoftware(t *testing.T) {
	t.Parallel()
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 720, Rate: RateControl{Mode: RateVBR, Bitrate: 3_000_000}, Src: src}, OptimizeEncoder{})
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(a, " ")
	for _, want := range []string{"-c:0 libx265", "-preset medium", "-b:0 3000000", "-filter:0 scale=-2:720,format=yuv420p", "-fps_mode:0 passthrough"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %s", want, s)
		}
	}
	if strings.Contains(s, "-hwaccel") || strings.Contains(s, "qsv") {
		t.Errorf("hardware option in software args: %s", s)
	}
	// 10-bit source stays 10-bit
	src.PixFmt, src.BitDepth = "yuv420p10le", 10
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Rate: RateControl{Mode: RateVBR, Bitrate: 3e6}, Src: src}, OptimizeEncoder{})
	if s := strings.Join(a, " "); !strings.Contains(s, "format=yuv420p10le") || !strings.Contains(s, "-profile:0 main10") {
		t.Errorf("10-bit lost: %s", s)
	}
}

func TestOptimizeVideoArgsVAAPI(t *testing.T) {
	setHWOpts("", map[string]bool{"hevc_vaapi": true})
	defer setHWOpts("", nil)
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	a, _ := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 720, Rate: RateControl{Mode: RateVBR, Bitrate: 3e6}, Src: src}, OptimizeEncoder{Mode: HWVAAPI, Device: "/dev/dri/renderD129"})
	s := strings.Join(a, " ")
	for _, want := range []string{"-hwaccel vaapi -hwaccel_device /dev/dri/renderD129 -hwaccel_output_format vaapi",
		"scale_vaapi=w=-2:h=720:format=nv12", "-c:0 hevc_vaapi", "-low_power 1", "-rc_mode VBR", "-b:0 3000000"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %s", want, s)
		}
	}
	// the CPU decodes: frames are uploaded
	src.Codec = "mpeg2video"
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 720, Rate: RateControl{Mode: RateVBR, Bitrate: 3e6}, Src: src}, OptimizeEncoder{Mode: HWVAAPI})
	if s := strings.Join(a, " "); !strings.Contains(s, "hwupload") || !strings.Contains(s, "-init_hw_device vaapi=va:"+vaapiDevice()) {
		t.Errorf("software frames not uploaded: %s", s)
	}
}

func TestOptimizeVideoArgsRefusesUnsafeInput(t *testing.T) {
	t.Parallel()
	if _, err := OptimizeVideoArgs("http://192.0.2.5/x.mkv", "/m/o.mkv", OptimizeVideo{Src: VideoStream{Height: 1080}}, OptimizeEncoder{}); err == nil {
		t.Fatal("a LAN URL must be refused")
	}
}

func TestOptimizeAudioArgsHiRes(t *testing.T) {
	t.Parallel()
	a, err := OptimizeAudioArgs("/m/a.flac", "/m/.o.mp3", 96000, 2, "320")
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(a, " ")
	for _, want := range []string{"-i file:/m/a.flac", "-map 0:a:0 -map 0:v? -c:v copy -c:a libmp3lame", "-b:a 320k", "-ar 48000",
		"-map_metadata 0 -id3v2_version 3 -f mp3 -progress pipe:1 -nostats"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %s", want, s)
		}
	}
	if a[len(a)-1] != "/m/.o.mp3" {
		t.Errorf("output not last: %v", a)
	}
	a, _ = OptimizeAudioArgs("/m/a.flac", "/m/.o.mp3", 44100, 2, "v0")
	if s := strings.Join(a, " "); !strings.Contains(s, "-q:a 0") || strings.Contains(s, "-ar ") || strings.Contains(s, "-b:a") {
		t.Errorf("v0: %s", s)
	}
	a, _ = OptimizeAudioArgs("/m/a.flac", "/m/.o.mp3", 48000, 2, "256")
	if s := strings.Join(a, " "); !strings.Contains(s, "-b:a 256k") || strings.Contains(s, "-ar ") {
		t.Errorf("256: %s", s)
	}
	if _, err := OptimizeAudioArgs("/m/a.flac", "/m/.o.mp3", 44100, 2, "128"); err == nil {
		t.Fatal("an unknown MP3 choice must fail")
	}
}

func TestAccelOptimizeEncoder(t *testing.T) {
	t.Parallel()
	cpu := OptimizeEncoder{Quality: "crf"}
	cases := []struct {
		name string
		st   HWStatus
		want OptimizeEncoder
	}{
		{"qsv with hevc, no quality mode", HWStatus{Mode: HWQSV, HEVC: true}, OptimizeEncoder{Mode: HWQSV}},
		{"qsv with hevc in cqp", HWStatus{Mode: HWQSV, HEVC: true, HEVCQuality: "cqp"}, OptimizeEncoder{Mode: HWQSV, Quality: "cqp"}},
		{"qsv with hevc in icq", HWStatus{Mode: HWQSV, HEVC: true, HEVCQuality: "icq"}, OptimizeEncoder{Mode: HWQSV, Quality: "icq"}},
		{"vaapi with hevc", HWStatus{Mode: HWVAAPI, HEVC: true, Device: "/dev/dri/renderD129"}, OptimizeEncoder{Mode: HWVAAPI, Device: "/dev/dri/renderD129"}},
		{"vaapi with hevc in cqp", HWStatus{Mode: HWVAAPI, HEVC: true, HEVCQuality: "cqp", Device: "/dev/dri/renderD129"},
			OptimizeEncoder{Mode: HWVAAPI, Device: "/dev/dri/renderD129", Quality: "cqp"}},
		{"qsv without hevc", HWStatus{Mode: HWQSV}, cpu},
		{"a quality mode of an encoder that failed is not carried", HWStatus{Mode: HWQSV, HEVCQuality: "cqp"}, cpu},
		{"nvenc is not used", HWStatus{Mode: HWNVENC, HEVC: true, HEVCQuality: "cqp"}, cpu},
		{"software", HWStatus{Mode: HWNone}, cpu},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := &Accel{Resolve: func(context.Context, HWOptions) HWStatus { return c.st }}
			a.Apply(context.Background(), AccelConfig{Mode: "auto"}, false)
			if got := a.OptimizeEncoder(); got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
	var nilAccel *Accel
	if got := nilAccel.OptimizeEncoder(); got != cpu {
		t.Fatalf("nil Accel: %+v", got)
	}
}

// The quality mode to encode at: the CPU's CRF whatever the struct says (the
// zero value is the CPU), the mode the GPU's encoder opened in, else VBR.
func TestOptimizeEncoderQualityMode(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		enc  OptimizeEncoder
		want string
	}{
		{OptimizeEncoder{}, "crf"},
		{OptimizeEncoder{Quality: "crf"}, "crf"},
		{OptimizeEncoder{Mode: HWQSV}, "vbr"},
		{OptimizeEncoder{Mode: HWQSV, Quality: "cqp"}, "cqp"},
		{OptimizeEncoder{Mode: HWQSV, Quality: "icq"}, "icq"},
		{OptimizeEncoder{Mode: HWVAAPI}, "vbr"},
		{OptimizeEncoder{Mode: HWVAAPI, Quality: "cqp"}, "cqp"},
	} {
		if got := c.enc.QualityMode(); got != c.want {
			t.Errorf("%+v: %s, want %s", c.enc, got, c.want)
		}
	}
}

func TestOptimizeVideoArgsStreamIndices(t *testing.T) {
	lowPowerQSV(t)
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	// cover art at 0, the video at 1: the filter is the video's alone
	a, _ := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 1080, Rate: RateControl{Mode: RateVBR, Bitrate: 4e6}, Src: src}, OptimizeEncoder{Mode: HWQSV})
	s := strings.Join(a, " ")
	// 1080p out of 1080p needs no filter; a resize's is the video's alone
	if !strings.Contains(s, "-c:1 hevc_qsv") || !strings.Contains(s, "-enc_time_base:1 1:90000") || strings.Contains(s, "-filter") ||
		strings.Contains(s, "-vf") || strings.Contains(s, "-b:v") {
		t.Errorf("options not scoped to the video stream: %s", s)
	}
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 720, Rate: RateControl{Mode: RateVBR, Bitrate: 4e6}, Src: src}, OptimizeEncoder{Mode: HWQSV})
	if s = strings.Join(a, " "); !strings.Contains(s, "-filter:1 hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=720:format=nv12,hwmap=derive_device=qsv,format=qsv") || strings.Contains(s, "-vf") {
		t.Errorf("resize filter not scoped to the video stream: %s", s)
	}
	// a data stream at 1 is dropped: the video at 2 is output stream 1,
	// the mov_text at 4 is output stream 3
	a, _ = OptimizeVideoArgs("/m/in.mp4", "/m/o.mkv", OptimizeVideo{Index: 2, OutHeight: 720, Rate: RateControl{Mode: RateVBR, Bitrate: 4e6}, Src: src,
		MovTextSubs: []int{4}, DataStreams: []int{1}}, OptimizeEncoder{Mode: HWQSV})
	s = strings.Join(a, " ")
	if !strings.Contains(s, "-c:1 hevc_qsv") || !strings.Contains(s, "-c:3 srt") || !strings.Contains(s, "-filter:1 ") ||
		!strings.Contains(s, "-enc_time_base:1 1:90000") {
		t.Errorf("indices not shifted past the data stream: %s", s)
	}
	// a data stream after the video moves nothing
	a, _ = OptimizeVideoArgs("/m/in.mp4", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Rate: RateControl{Mode: RateVBR, Bitrate: 4e6}, Src: src, DataStreams: []int{3}}, OptimizeEncoder{})
	if s := strings.Join(a, " "); !strings.Contains(s, "-c:0 libx265") {
		t.Errorf("%s", s)
	}
}

func TestOptimizeAudioArgsDownmix(t *testing.T) {
	t.Parallel()
	a, _ := OptimizeAudioArgs("/m/a.flac", "/m/.o.mp3", 48000, 6, "320")
	if argValue(a, "-ac") != "2" {
		t.Errorf("5.1 not downmixed: %v", a)
	}
	for _, ch := range []int{1, 2, 0} {
		a, _ = OptimizeAudioArgs("/m/a.flac", "/m/.o.mp3", 48000, ch, "320")
		if slices.Contains(a, "-ac") {
			t.Errorf("%d channels: %v", ch, a)
		}
	}
}

// The VA-API device is opened beside the QSV one only for a resize of frames
// the iGPU decoded, and before the decoder that uses it.
func TestOptimizeVideoArgsQSVDevicesOnlyForAGPUResize(t *testing.T) {
	lowPowerQSV(t)
	dev := strings.Join(qsvVAAPIDevices(), " ")
	hevc8 := VideoStream{Codec: "hevc", Width: 3840, Height: 2160, PixFmt: "yuv420p", BitDepth: 8}
	for _, c := range []struct {
		name string
		src  VideoStream
		out  int
		want bool
	}{
		{"4K to 1080p", hevc8, 1080, true},
		{"4K to 4K: nothing to scale", hevc8, 2160, false},
		{"the source's size asked for with 0", hevc8, 0, false},
		{"an odd height is made even first", hevc8, 1081, true},
		{"the CPU decodes it: the CPU scales", VideoStream{Codec: "mpeg4", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}, 720, false},
		{"10-bit H.264 is the CPU's too", VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p10le", BitDepth: 10}, 720, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: c.out, Rate: RateControl{Mode: RateVBR, Bitrate: 5e6}, Src: c.src}, OptimizeEncoder{Mode: HWQSV})
			if err != nil {
				t.Fatal(err)
			}
			s := strings.Join(a, " ")
			if got := strings.Contains(s, dev+" -hwaccel qsv"); got != c.want {
				t.Errorf("devices before the decoder: %v, want %v: %s", got, c.want, s)
			}
			if !c.want && (strings.Contains(s, "init_hw_device") || strings.Contains(s, "scale_vaapi")) {
				t.Errorf("VA-API where nothing is scaled on the GPU: %s", s)
			}
			if strings.Contains(s, "vpp_qsv") || !strings.Contains(s, "-enc_time_base:0 1:90000") {
				t.Errorf("%s", s)
			}
		})
	}
}

// encOptions are the options of the encoded stream out (an output index): the
// codec and its rate control, up to the filter or the time base that follow.
func encOptions(t *testing.T, a []string, out int) []string {
	t.Helper()
	i := slices.Index(a, "-c:"+strconv.Itoa(out))
	j := slices.IndexFunc(a, func(s string) bool {
		return s == "-filter:"+strconv.Itoa(out) || s == "-fps_mode:"+strconv.Itoa(out)
	})
	if i < 0 || j < i {
		t.Fatalf("no encoder options for stream %d in %v", out, a)
	}
	return a[i:j]
}

// What each encoder gets for each rate control: the quality modes have no bit
// rate beside them, the bit rate keeps its 1.5x ceiling and 2x buffer unless
// the ceiling is given, and a mode the encoder has no spelling for is refused.
func TestOptimizeVideoArgsRate(t *testing.T) {
	setHWOpts("", map[string]bool{"hevc_qsv": true, "hevc_vaapi": true})
	t.Cleanup(func() { setHWOpts("", nil) })
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	qsv, vaapi, cpu := OptimizeEncoder{Mode: HWQSV}, OptimizeEncoder{Mode: HWVAAPI, Device: "/dev/dri/renderD128"}, OptimizeEncoder{}
	vbr := RateControl{Mode: "vbr", Bitrate: 4_000_000}
	cases := []struct {
		name string
		enc  OptimizeEncoder
		rate RateControl
		want []string // nil: refused
	}{
		{"qsv vbr", qsv, vbr, []string{"-c:0", "hevc_qsv", "-low_power", "1", "-preset", "medium",
			"-b:0", "4000000", "-maxrate:0", "6000000", "-bufsize:0", "12000000"}},
		{"qsv vbr with a ceiling", qsv, RateControl{Mode: "vbr", Bitrate: 4_000_000, MaxRate: 5_000_000}, []string{"-c:0", "hevc_qsv", "-low_power", "1", "-preset", "medium",
			"-b:0", "4000000", "-maxrate:0", "5000000", "-bufsize:0", "10000000"}},
		{"qsv no mode is vbr", qsv, RateControl{Bitrate: 4_000_000}, []string{"-c:0", "hevc_qsv", "-low_power", "1", "-preset", "medium",
			"-b:0", "4000000", "-maxrate:0", "6000000", "-bufsize:0", "12000000"}},
		{"qsv cqp", qsv, RateControl{Mode: "cqp", Value: 25}, []string{"-c:0", "hevc_qsv", "-low_power", "1", "-preset", "medium", "-q:0", "25"}},
		{"qsv icq", qsv, RateControl{Mode: "icq", Value: 24}, []string{"-c:0", "hevc_qsv", "-low_power", "1", "-preset", "medium", "-global_quality:0", "24"}},
		{"qsv crf", qsv, RateControl{Mode: "crf", Value: 23}, nil},
		{"vaapi vbr", vaapi, vbr, []string{"-c:0", "hevc_vaapi", "-low_power", "1", "-rc_mode", "VBR",
			"-b:0", "4000000", "-maxrate:0", "6000000", "-bufsize:0", "12000000"}},
		{"vaapi vbr with a ceiling", vaapi, RateControl{Mode: "vbr", Bitrate: 4_000_000, MaxRate: 4_500_000}, []string{"-c:0", "hevc_vaapi", "-low_power", "1", "-rc_mode", "VBR",
			"-b:0", "4000000", "-maxrate:0", "4500000", "-bufsize:0", "9000000"}},
		{"vaapi cqp", vaapi, RateControl{Mode: "cqp", Value: 25}, []string{"-c:0", "hevc_vaapi", "-low_power", "1", "-rc_mode", "CQP", "-qp:0", "25"}},
		{"vaapi icq", vaapi, RateControl{Mode: "icq", Value: 25}, nil},
		{"vaapi crf", vaapi, RateControl{Mode: "crf", Value: 25}, nil},
		{"cpu vbr", cpu, vbr, []string{"-c:0", "libx265", "-preset", "medium",
			"-b:0", "4000000", "-maxrate:0", "6000000", "-bufsize:0", "12000000"}},
		{"cpu crf", cpu, RateControl{Mode: "crf", Value: 22}, []string{"-c:0", "libx265", "-preset", "medium", "-crf:0", "22"}},
		{"cpu cqp", cpu, RateControl{Mode: "cqp", Value: 25}, nil},
		{"cpu icq", cpu, RateControl{Mode: "icq", Value: 25}, nil},
		{"vbr without a bit rate", cpu, RateControl{Mode: "vbr"}, nil},
		{"a quality of 0", cpu, RateControl{Mode: "crf"}, nil},
		{"a quality past 51", cpu, RateControl{Mode: "crf", Value: 52}, nil},
		{"a mode that is none", cpu, RateControl{Mode: "abr", Bitrate: 4_000_000}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := OptimizeVideo{Index: 0, OutHeight: 1080, Rate: c.rate, Src: src}
			a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", v, c.enc)
			if c.want == nil {
				if err == nil {
					t.Fatalf("refused: %v", a)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := encOptions(t, a, 0); !slices.Equal(got, c.want) {
				t.Errorf("got  %v\nwant %v", got, c.want)
			}
			// a quality mode has no bit rate beside it, anywhere in the command
			if c.rate.Mode != "" && c.rate.Mode != "vbr" {
				for _, o := range a {
					if strings.HasPrefix(o, "-b:") || strings.HasPrefix(o, "-maxrate") || strings.HasPrefix(o, "-bufsize") {
						t.Errorf("%s beside a quality mode: %v", o, a)
					}
				}
			}
			// the window of it takes the same
			w, err := OptimizeWindowArgs("/m/in.mkv", "/m/w.mkv", 0, 10_000, v, c.enc)
			if err != nil {
				t.Fatal(err)
			}
			if got := encOptions(t, w, 0); !slices.Equal(got, c.want) {
				t.Errorf("window got  %v\nwant %v", got, c.want)
			}
		})
	}
}

// The quality value is the encoded stream's alone, named by its output index
// like the bit rate: a cover picture before the video, a dropped data stream
// and a dropped audio stream shift it.
func TestOptimizeVideoArgsRateStreamIndex(t *testing.T) {
	setHWOpts("", map[string]bool{"hevc_qsv": true, "hevc_vaapi": true})
	t.Cleanup(func() { setHWOpts("", nil) })
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	for _, c := range []struct {
		enc  OptimizeEncoder
		rate RateControl
		opt  string
	}{
		{OptimizeEncoder{Mode: HWQSV}, RateControl{Mode: "cqp", Value: 25}, "-q:1"},
		{OptimizeEncoder{Mode: HWQSV}, RateControl{Mode: "icq", Value: 25}, "-global_quality:1"},
		{OptimizeEncoder{Mode: HWVAAPI}, RateControl{Mode: "cqp", Value: 25}, "-qp:1"},
		{OptimizeEncoder{}, RateControl{Mode: "crf", Value: 25}, "-crf:1"},
	} {
		// data at 0 is dropped: the video at 2 is output stream 1
		v := OptimizeVideo{Index: 2, OutHeight: 1080, Rate: c.rate, Src: src, DataStreams: []int{0}}
		a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", v, c.enc)
		if err != nil {
			t.Fatal(err)
		}
		if argValue(a, c.opt) != "25" || slices.Contains(a, "-b:1") {
			t.Errorf("%s: %v", c.opt, a)
		}
	}
}

// What the encoder padded is cropped off in the encode: the bitstream filter
// of the encoded stream, named by its output index (not by its place among
// the video streams: audio before the video would make "v:2" no stream), and
// only when something was padded.
func TestCropFixArgs(t *testing.T) {
	setHWOpts("", map[string]bool{"hevc_vaapi": true})
	t.Cleanup(func() { setHWOpts("", nil) })
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	base := OptimizeVideo{Index: 0, OutHeight: 1080, Rate: RateControl{Mode: "cqp", Value: 25}, Src: src}
	vaapi := OptimizeEncoder{Mode: HWVAAPI, Device: "/dev/dri/renderD128"}

	a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", base, vaapi)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(a, "-bsf:0") || strings.Contains(strings.Join(a, " "), "bsf") || strings.Contains(strings.Join(a, " "), "hevc_metadata") {
		t.Errorf("nothing padded, nothing cropped: %v", a)
	}

	for _, c := range []struct {
		name         string
		right, below int
		want         string
	}{
		{"rows", 0, 8, "hevc_metadata=crop_right=0:crop_bottom=8"},
		{"columns", 8, 0, "hevc_metadata=crop_right=8:crop_bottom=0"},
		{"both", 16, 8, "hevc_metadata=crop_right=16:crop_bottom=8"},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := base
			v.CropRight, v.CropBottom = c.right, c.below
			for _, enc := range []OptimizeEncoder{vaapi, {Mode: HWQSV}, {}} {
				if enc.Mode == HWQSV {
					v.Rate = RateControl{Mode: "cqp", Value: 25}
				} else if enc.Mode == "" {
					v.Rate = RateControl{Mode: "crf", Value: 25}
				}
				a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", v, enc)
				if err != nil {
					t.Fatal(err)
				}
				if argValue(a, "-bsf:0") != c.want {
					t.Errorf("%q: %v", enc.Mode, a)
				}
				// after the encoder's own options, before what ends the command
				if i, j := slices.Index(a, "-bsf:0"), slices.Index(a, "-map_metadata"); i < slices.Index(a, "-fps_mode:0") || i > j {
					t.Errorf("%q: -bsf at %d, -map_metadata at %d: %v", enc.Mode, i, j, a)
				}
			}
		})
	}

	// the output index: cover picture at 0, video at 1; two audio streams
	// before the video of another file, one of them dropped; a dropped data stream
	v := base
	v.Index, v.CropBottom = 1, 8
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", v, vaapi)
	if argValue(a, "-bsf:1") != "hevc_metadata=crop_right=0:crop_bottom=8" {
		t.Errorf("cover picture first: %v", a)
	}
	v.Index, v.DataStreams = 3, []int{0}
	v.Audio = []OptimizeAudio{{Index: 1, Action: AudioDrop}, {Index: 2, Action: AudioCopy}}
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", v, vaapi)
	if argValue(a, "-bsf:1") != "hevc_metadata=crop_right=0:crop_bottom=8" || argValue(a, "-c:1") != "hevc_vaapi" {
		t.Errorf("streams left out before the video: %v", a)
	}
	for _, o := range a {
		if strings.HasPrefix(o, "-bsf:v") {
			t.Errorf("%s names the stream by its place among the video streams: %v", o, a)
		}
	}
}

// The probe encode of a window: video only, the window cut before the input,
// and everything else as in the full command.
func TestOptimizeWindowArgs(t *testing.T) {
	setHWOpts("", map[string]bool{"hevc_qsv": true, "hevc_vaapi": true})
	t.Cleanup(func() { setHWOpts("", nil) })

	// exact, on the CPU: the video is the file's stream 2, the only stream of the output
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p10le", BitDepth: 10}
	v := OptimizeVideo{Index: 2, OutHeight: 720, Rate: RateControl{Mode: "crf", Value: 22}, Src: src,
		MovTextSubs: []int{4}, DataStreams: []int{3}, Audio: []OptimizeAudio{{Index: 1, Action: AudioEncode, Bitrate: 640_000}}}
	got, err := OptimizeWindowArgs("/m/in.mkv", "/m/.w.mkv", 12_500, 10_000, v, OptimizeEncoder{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-protocol_whitelist", "file",
		"-ss", "12.500", "-t", "10.000", "-i", "file:/m/in.mkv", "-map", "0:2", "-an", "-sn", "-dn",
		"-c:0", "libx265", "-preset", "medium", "-crf:0", "22",
		"-filter:0", "scale=-2:720,format=yuv420p10le", "-fps_mode:0", "passthrough", "-enc_time_base:0", "1:90000", "-profile:0", "main10",
		"-max_muxing_queue_size", "4096", "-f", "matroska", "/m/.w.mkv"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}

	// the same video part as the full command, on every encoder and for HDR: what the
	// window gets between its input and its muxer is what the full command gets
	// after "-c copy", and what comes before the input is the same but for the cut
	hdr := hdr4K()
	for _, c := range []struct {
		name string
		src  VideoStream
		out  int
		enc  OptimizeEncoder
		rate RateControl
	}{
		{"qsv resize", src, 720, OptimizeEncoder{Mode: HWQSV}, RateControl{Mode: "cqp", Value: 25}},
		{"qsv hdr", hdr, 1080, OptimizeEncoder{Mode: HWQSV}, RateControl{Mode: "icq", Value: 25}},
		{"qsv vbr, the file's size", VideoStream{Codec: "hevc", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}, 1080, OptimizeEncoder{Mode: HWQSV}, RateControl{Mode: "vbr", Bitrate: 4e6}},
		{"vaapi gpu decode", src, 720, OptimizeEncoder{Mode: HWVAAPI, Device: "/dev/dri/renderD129"}, RateControl{Mode: "cqp", Value: 25}},
		{"vaapi cpu decode", VideoStream{Codec: "mpeg2video", Width: 720, Height: 576, PixFmt: "yuv420p", BitDepth: 8}, 0, OptimizeEncoder{Mode: HWVAAPI}, RateControl{Mode: "vbr", Bitrate: 2e6}},
		{"cpu hdr", hdr, 0, OptimizeEncoder{}, RateControl{Mode: "crf", Value: 20}},
	} {
		t.Run(c.name, func(t *testing.T) {
			vv := OptimizeVideo{Index: 0, OutHeight: c.out, Rate: c.rate, Src: c.src, CropBottom: 8}
			full, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", vv, c.enc)
			if err != nil {
				t.Fatal(err)
			}
			vv.Index = 2 // in the file, not in the window's output
			w, err := OptimizeWindowArgs("/m/in.mkv", "/m/w.mkv", 5_000, 10_000, vv, c.enc)
			if err != nil {
				t.Fatal(err)
			}
			cut := func(a []string, from, to string) []string {
				i, j := slices.Index(a, from), slices.Index(a, to)
				if i < 0 || j < i {
					t.Fatalf("no %s..%s in %v", from, to, a)
				}
				return a[i:j]
			}
			// the encode: the codec, the rate, the filter, the time base, the profile, the colour, the crop
			f, wv := cut(full, "-c:0", "-map_metadata"), cut(w, "-c:0", "-max_muxing_queue_size")
			if c.enc.Mode == HWQSV {
				// a QSV window is decoded on the CPU: its filter takes
				// CPU frames (TestOptimizeWindowArgsQSVDecodesOnCPU)
				f, wv = withoutOpt(f, "-filter:0"), withoutOpt(wv, "-filter:0")
			}
			if !slices.Equal(f, wv) {
				t.Errorf("the encode drifted\nfull   %v\nwindow %v", f, wv)
			}
			// the hardware: before the input, as in the full command, but
			// never the QSV decoder in a window
			fh, wh := full[:slices.Index(full, "-i")], w[:slices.Index(w, "-ss")]
			if c.enc.Mode == HWQSV {
				fh = withoutOpt(withoutOpt(fh, "-hwaccel"), "-hwaccel_output_format")
				if slices.Contains(wh, "-hwaccel") {
					t.Errorf("a QSV window decoded by QSV: %v", w)
				}
			}
			if !slices.Equal(fh, wh) {
				t.Errorf("the hardware drifted\nfull   %v\nwindow %v", fh, wh)
			}
			if argValue(w, "-ss") != "5.000" || argValue(w, "-t") != "10.000" || argValue(w, "-map") != "0:2" ||
				slices.Index(w, "-ss") > slices.Index(w, "-i") || slices.Index(w, "-t") > slices.Index(w, "-i") {
				t.Errorf("the cut: %v", w)
			}
			if argValue(w, "-bsf:0") != "hevc_metadata=crop_right=0:crop_bottom=8" {
				t.Errorf("the crop: %v", w)
			}
			if w[len(w)-1] != "/m/w.mkv" || argValue(w, "-f") != "matroska" {
				t.Errorf("the output: %v", w)
			}
		})
	}

	// no audio, subtitle or data handling of the full command
	for _, o := range got {
		if o == "copy" || o == "srt" || o == "eac3" || strings.HasPrefix(o, "-c:a") || strings.HasPrefix(o, "-metadata") ||
			o == "-map_chapters" || o == "-map_metadata" || o == "-progress" || o == "-0:d" {
			t.Errorf("%s in a video-only command: %v", o, got)
		}
	}

	for _, c := range []struct {
		name       string
		in         string
		start, dur int64
		rate       RateControl
		enc        OptimizeEncoder
	}{
		{"a LAN URL", "http://192.0.2.5/x.mkv", 0, 10_000, RateControl{Mode: "crf", Value: 22}, OptimizeEncoder{}},
		{"no length", "/m/in.mkv", 0, 0, RateControl{Mode: "crf", Value: 22}, OptimizeEncoder{}},
		{"before the start", "/m/in.mkv", -1, 10_000, RateControl{Mode: "crf", Value: 22}, OptimizeEncoder{}},
		{"a rate the encoder has not", "/m/in.mkv", 0, 10_000, RateControl{Mode: "cqp", Value: 25}, OptimizeEncoder{}},
	} {
		if a, err := OptimizeWindowArgs(c.in, "/m/w.mkv", c.start, c.dur, OptimizeVideo{Rate: c.rate, Src: src}, c.enc); err == nil {
			t.Errorf("%s: %v", c.name, a)
		}
	}
}

// withoutOpt is a without the option name and its value.
func withoutOpt(a []string, name string) []string {
	var out []string
	for i := 0; i < len(a); i++ {
		if a[i] == name {
			i++
			continue
		}
		out = append(out, a[i])
	}
	return out
}

// A QSV probe window is decoded on the CPU, never with -hwaccel qsv: after
// an input -ss the QSV decoder stamped every frame of an H.264 BDRip five
// frames late (job 82, 2026-12-16), and the window measured SSIM .72 at
// QP16. The full command, which reads from the start, keeps the QSV decoder.
func TestOptimizeWindowArgsQSVDecodesOnCPU(t *testing.T) {
	setHWOpts("", map[string]bool{"hevc_qsv": true})
	t.Cleanup(func() { setHWOpts("", nil) })
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	enc := OptimizeEncoder{Mode: HWQSV, Quality: RateCQP}

	v := OptimizeVideo{Index: 0, Rate: RateControl{Mode: RateCQP, Value: 16}, Src: src}
	got, err := OptimizeWindowArgs("/m/in.mkv", "/m/.w.mkv", 600_020, 10_000, v, enc)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-protocol_whitelist", "file",
		"-ss", "600.020", "-t", "10.000", "-i", "file:/m/in.mkv", "-map", "0:0", "-an", "-sn", "-dn",
		"-c:0", "hevc_qsv", "-low_power", "1", "-preset", "medium", "-q:0", "16",
		"-filter:0", "format=nv12", "-fps_mode:0", "passthrough", "-enc_time_base:0", "1:90000",
		"-max_muxing_queue_size", "4096", "-f", "matroska", "/m/.w.mkv"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	full, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", v, enc)
	if err != nil {
		t.Fatal(err)
	}
	if argValue(full, "-hwaccel") != "qsv" {
		t.Errorf("the full command lost the QSV decoder: %v", full)
	}

	// a resize: CPU frames go up to the iGPU, VA-API scales them as in the full command
	v.OutHeight = 720
	got, err = OptimizeWindowArgs("/m/in.mkv", "/m/.w.mkv", 600_020, 10_000, v, enc)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(got, "-hwaccel") || argValue(got, "-filter_hw_device") != "qs" ||
		argValue(got, "-filter:0") != "format=nv12,hwupload=extra_hw_frames=16,"+qsvScale(720, "nv12") {
		t.Errorf("resize window: %v", got)
	}

	// 10 bits: the CPU's p010le, scaled to p010 on the GPU
	v.Src = VideoStream{Codec: "hevc", Width: 3840, Height: 2160, PixFmt: "yuv420p10le", BitDepth: 10}
	v.OutHeight = 1080
	got, err = OptimizeWindowArgs("/m/in.mkv", "/m/.w.mkv", 600_020, 10_000, v, enc)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(got, "-hwaccel") || argValue(got, "-filter:0") != "format=p010le,hwupload=extra_hw_frames=16,"+qsvScale(1080, "p010le") {
		t.Errorf("10-bit resize window: %v", got)
	}
}

// Stated languages are written on the output streams, by their place there:
// a stream left out before one lowers its index, and a dropped one gets none.
func TestOptimizeArgsStatedLanguages(t *testing.T) {
	t.Parallel()
	v := OptimizeVideo{DataStreams: []int{1}, Langs: map[int]string{3: "eng", 2: "rus", 4: "ger"},
		Audio: []OptimizeAudio{{Index: 2, Action: AudioCopy}, {Index: 3, Action: AudioCopy}, {Index: 4, Action: AudioDrop}}}
	args, err := OptimizeRemuxArgs("/x/in.mkv", "/x/out.mkv", v)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, " ")
	if !strings.Contains(got, "-metadata:s:1 language=rus -metadata:s:2 language=eng ") || strings.Contains(got, "ger") {
		t.Errorf("%s", got)
	}
}
