package media

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestProbeDolbyVisionAndIndex(t *testing.T) {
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
// opens only in low-power mode.
func lowPowerQSV(t *testing.T) {
	t.Helper()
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
	a, err := OptimizeVideoArgs("/m/in.mkv", "/m/.out.mkv", OptimizeVideo{Index: 1, OutHeight: 720, Bitrate: 4_000_000, Src: src}, OptimizeEncoder{Mode: HWQSV})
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
	a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Bitrate: 5_000_000, Src: src}, OptimizeEncoder{Mode: HWQSV})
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
	a, _ := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Bitrate: 5_000_000, Src: src}, OptimizeEncoder{Mode: HWQSV})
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
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 720, Bitrate: 5_000_000, Src: src}, OptimizeEncoder{Mode: HWQSV})
	if argValue(a, "-filter:0") != "hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=720:format=p010,hwmap=derive_device=qsv,format=qsv" ||
		argValue(a, "-profile:0") != "main10" || !strings.Contains(strings.Join(a, " "), "-filter_hw_device qs -hwaccel qsv") {
		t.Errorf("10-bit resize: %v", a)
	}
	// HDR keeps its transfer and primaries
	h := hdr4K()
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 1080, Bitrate: 7_000_000, Src: h}, OptimizeEncoder{Mode: HWQSV})
	if argValue(a, "-color_trc:1") != "smpte2084" || argValue(a, "-color_primaries:1") != "bt2020" || argValue(a, "-colorspace:1") != "bt2020nc" {
		t.Errorf("HDR colour options missing: %v", a)
	}
	// HDR is scaled 10-bit (p010) and stays so: nothing tone-maps or converts it
	if argValue(a, "-filter:1") != "hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=1080:format=p010,hwmap=derive_device=qsv,format=qsv" ||
		argValue(a, "-profile:1") != "main10" {
		t.Errorf("HDR chain: %v", a)
	}
	h.ColorTransfer = "arib-std-b67"
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 1080, Bitrate: 7_000_000, Src: h}, OptimizeEncoder{Mode: HWQSV})
	if argValue(a, "-color_trc:1") != "arib-std-b67" {
		t.Errorf("HLG lost: %v", a)
	}
	// HDR at its own size: no filter at all, the colour options stay
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 2160, Bitrate: 7_000_000, Src: h}, OptimizeEncoder{Mode: HWQSV})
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
		a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 720, Bitrate: 4e6, Src: src, DataStreams: []int{0}}, enc)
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
	a, _ := OptimizeVideoArgs("/m/in.mp4", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Bitrate: 4e6, Src: src, MovTextSubs: []int{3, 5}}, OptimizeEncoder{Mode: HWQSV})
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
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 720, Bitrate: 3_000_000, Src: src}, OptimizeEncoder{})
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
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Bitrate: 3e6, Src: src}, OptimizeEncoder{})
	if s := strings.Join(a, " "); !strings.Contains(s, "format=yuv420p10le") || !strings.Contains(s, "-profile:0 main10") {
		t.Errorf("10-bit lost: %s", s)
	}
}

func TestOptimizeVideoArgsVAAPI(t *testing.T) {
	setHWOpts("", map[string]bool{"hevc_vaapi": true})
	defer setHWOpts("", nil)
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	a, _ := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 720, Bitrate: 3e6, Src: src}, OptimizeEncoder{Mode: HWVAAPI, Device: "/dev/dri/renderD129"})
	s := strings.Join(a, " ")
	for _, want := range []string{"-hwaccel vaapi -hwaccel_device /dev/dri/renderD129 -hwaccel_output_format vaapi",
		"scale_vaapi=w=-2:h=720:format=nv12", "-c:0 hevc_vaapi", "-low_power 1", "-rc_mode VBR", "-b:0 3000000"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %s", want, s)
		}
	}
	// the CPU decodes: frames are uploaded
	src.Codec = "mpeg2video"
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 720, Bitrate: 3e6, Src: src}, OptimizeEncoder{Mode: HWVAAPI})
	if s := strings.Join(a, " "); !strings.Contains(s, "hwupload") || !strings.Contains(s, "-init_hw_device vaapi=va:"+vaapiDevice()) {
		t.Errorf("software frames not uploaded: %s", s)
	}
}

func TestOptimizeVideoArgsRefusesUnsafeInput(t *testing.T) {
	if _, err := OptimizeVideoArgs("http://192.0.2.5/x.mkv", "/m/o.mkv", OptimizeVideo{Src: VideoStream{Height: 1080}}, OptimizeEncoder{}); err == nil {
		t.Fatal("a LAN URL must be refused")
	}
}

func TestOptimizeAudioArgsHiRes(t *testing.T) {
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
	cases := []struct {
		name string
		st   HWStatus
		want OptimizeEncoder
	}{
		{"qsv with hevc", HWStatus{Mode: HWQSV, HEVC: true}, OptimizeEncoder{Mode: HWQSV}},
		{"vaapi with hevc", HWStatus{Mode: HWVAAPI, HEVC: true, Device: "/dev/dri/renderD129"}, OptimizeEncoder{Mode: HWVAAPI, Device: "/dev/dri/renderD129"}},
		{"qsv without hevc", HWStatus{Mode: HWQSV}, OptimizeEncoder{}},
		{"nvenc is not used", HWStatus{Mode: HWNVENC, HEVC: true}, OptimizeEncoder{}},
		{"software", HWStatus{Mode: HWNone}, OptimizeEncoder{}},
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
	if got := nilAccel.OptimizeEncoder(); got != (OptimizeEncoder{}) {
		t.Fatalf("nil Accel: %+v", got)
	}
}

func TestOptimizeVideoArgsStreamIndices(t *testing.T) {
	lowPowerQSV(t)
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	// cover art at 0, the video at 1: the filter is the video's alone
	a, _ := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 1080, Bitrate: 4e6, Src: src}, OptimizeEncoder{Mode: HWQSV})
	s := strings.Join(a, " ")
	// 1080p out of 1080p needs no filter; a resize's is the video's alone
	if !strings.Contains(s, "-c:1 hevc_qsv") || !strings.Contains(s, "-enc_time_base:1 1:90000") || strings.Contains(s, "-filter") ||
		strings.Contains(s, "-vf") || strings.Contains(s, "-b:v") {
		t.Errorf("options not scoped to the video stream: %s", s)
	}
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 1, OutHeight: 720, Bitrate: 4e6, Src: src}, OptimizeEncoder{Mode: HWQSV})
	if s = strings.Join(a, " "); !strings.Contains(s, "-filter:1 hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=720:format=nv12,hwmap=derive_device=qsv,format=qsv") || strings.Contains(s, "-vf") {
		t.Errorf("resize filter not scoped to the video stream: %s", s)
	}
	// a data stream at 1 is dropped: the video at 2 is output stream 1,
	// the mov_text at 4 is output stream 3
	a, _ = OptimizeVideoArgs("/m/in.mp4", "/m/o.mkv", OptimizeVideo{Index: 2, OutHeight: 720, Bitrate: 4e6, Src: src,
		MovTextSubs: []int{4}, DataStreams: []int{1}}, OptimizeEncoder{Mode: HWQSV})
	s = strings.Join(a, " ")
	if !strings.Contains(s, "-c:1 hevc_qsv") || !strings.Contains(s, "-c:3 srt") || !strings.Contains(s, "-filter:1 ") ||
		!strings.Contains(s, "-enc_time_base:1 1:90000") {
		t.Errorf("indices not shifted past the data stream: %s", s)
	}
	// a data stream after the video moves nothing
	a, _ = OptimizeVideoArgs("/m/in.mp4", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: 1080, Bitrate: 4e6, Src: src, DataStreams: []int{3}}, OptimizeEncoder{})
	if s := strings.Join(a, " "); !strings.Contains(s, "-c:0 libx265") {
		t.Errorf("%s", s)
	}
}

func TestOptimizeAudioArgsDownmix(t *testing.T) {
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
			a, err := OptimizeVideoArgs("/m/in.mkv", "/m/o.mkv", OptimizeVideo{Index: 0, OutHeight: c.out, Bitrate: 5e6, Src: c.src}, OptimizeEncoder{Mode: HWQSV})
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
