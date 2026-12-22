package media

import (
	"slices"
	"strings"
	"testing"
)

// clears are the -metadata options that empty the statistics tags of the
// output audio stream a:n.
func clears(n string) []string {
	var out []string
	for _, t := range statsTags {
		out = append(out, "-metadata:s:a:"+n, t+"=", "-metadata:s:a:"+n, t+"-eng=")
	}
	return out
}

// A video whose picture conforms: the picture and everything else copied,
// the TrueHD 7.1 (input 4) to E-AC-3 5.1 at 640 kbit/s, the 96 kHz FLAC
// commentary (input 6) to stereo at 256 kbit/s, the Ukrainian dub (input 3)
// left out; the mov_text subtitle at input 7 is output 5 (one data stream
// and one audio track before it are left out).
func TestOptimizeRemuxArgs(t *testing.T) {
	t.Parallel()
	v := OptimizeVideo{Index: 0, MovTextSubs: []int{7}, DataStreams: []int{2},
		Audio: []OptimizeAudio{
			{Index: 1, Action: AudioCopy},
			{Index: 3, Action: AudioDrop},
			{Index: 4, Action: AudioEncode, Bitrate: 640_000, Channels: 6},
			{Index: 5, Action: AudioCopy},
			{Index: 6, Action: AudioEncode, Bitrate: 256_000, SampleRate: 48000},
		}}
	a, err := OptimizeRemuxArgs("/m/in.mkv", "/m/.out.mkv", v)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-protocol_whitelist", "file", "-i", "file:/m/in.mkv", "-map", "0", "-map", "-0:d", "-map", "-0:3", "-c", "copy",
		"-c:a:1", "eac3", "-b:a:1", "640000", "-ac:a:1", "6"}
	want = append(want, clears("1")...)
	want = append(want, "-c:a:3", "eac3", "-b:a:3", "256000", "-ar:a:3", "48000")
	want = append(want, clears("3")...)
	want = append(want, "-c:5", "srt", "-map_metadata", "0", "-map_chapters", "0", "-max_muxing_queue_size", "4096",
		"-f", "matroska", "-progress", "pipe:1", "-nostats", "/m/.out.mkv")
	if !slices.Equal(a, want) {
		t.Fatalf("args\n%q\nwant\n%q", a, want)
	}
}

// The picture re-encoded and the audio slimmed in the same pass: the
// encoder's options name the video by its output index, the audio by a:N.
func TestOptimizeVideoArgsWithAudio(t *testing.T) {
	t.Parallel()
	src := VideoStream{Codec: "h264", Width: 1920, Height: 1080, PixFmt: "yuv420p", BitDepth: 8}
	v := OptimizeVideo{Index: 2, Rate: RateControl{Mode: RateVBR, Bitrate: 7_000_000}, Src: src,
		Audio: []OptimizeAudio{{Index: 0, Action: AudioDrop}, {Index: 1, Action: AudioEncode, Bitrate: 640_000}}}
	a, err := OptimizeVideoArgs("/m/in.mkv", "/m/.out.mkv", v, OptimizeEncoder{})
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(a, " ")
	for _, want := range []string{"-map 0 -map -0:d -map -0:0 -c copy -c:1 libx265", "-c:a:0 eac3 -b:a:0 640000 -metadata:s:a:0 BPS=",
		"-filter:1 ", "-fps_mode:1 passthrough"} {
		if !strings.Contains(line, want) {
			t.Errorf("%q lacks %q", line, want)
		}
	}
	if strings.Contains(line, "-ac:") {
		t.Errorf("a 5.1 track is mixed down: %q", line)
	}
	// every track copied: no audio option at all
	v.Audio = []OptimizeAudio{{Index: 0, Action: AudioCopy}, {Index: 1, Action: AudioCopy}}
	a, _ = OptimizeVideoArgs("/m/in.mkv", "/m/.out.mkv", v, OptimizeEncoder{})
	if line := strings.Join(a, " "); strings.Contains(line, ":a:") || !strings.Contains(line, "-c:2 libx265") {
		t.Errorf("%q", line)
	}
}

func TestOptimizeAudioArgsRefused(t *testing.T) {
	t.Parallel()
	for _, au := range []OptimizeAudio{{Index: 1, Action: AudioEncode}, {Index: 1, Action: "mix"}} {
		if _, err := OptimizeRemuxArgs("/m/in.mkv", "/m/.out.mkv", OptimizeVideo{Audio: []OptimizeAudio{au}}); err == nil {
			t.Errorf("%+v accepted", au)
		}
	}
}

// The statistics tags of a Matroska stream: NUMBER_OF_BYTES and BPS, bare
// or with mkvmerge's -eng.
func TestProbeAudioStatTags(t *testing.T) {
	t.Parallel()
	js := `{"format":{"format_name":"matroska,webm","duration":"7814.08"},
"streams":[
{"index":0,"codec_type":"video","codec_name":"hevc","width":1920,"height":1080},
{"index":1,"codec_type":"audio","codec_name":"truehd","profile":"Dolby TrueHD + Dolby Atmos","channels":8,
 "tags":{"language":"eng","BPS-eng":"2585440","NUMBER_OF_BYTES-eng":"2525281446"}},
{"index":2,"codec_type":"audio","codec_name":"eac3","channels":6,"bit_rate":"448000","tags":{"BPS":"448000","NUMBER_OF_BYTES":"491251712"}},
{"index":3,"codec_type":"audio","codec_name":"ac3","channels":2,"bit_rate":"192000"}]}`
	r, err := parseProbe([]byte(js), "/x/a.mkv")
	if err != nil {
		t.Fatal(err)
	}
	got := [][3]int64{}
	for _, a := range r.Audio {
		got = append(got, [3]int64{a.BitRate, a.StatBitRate, a.StatBytes})
	}
	want := [][3]int64{{0, 2585440, 2525281446}, {448000, 448000, 491251712}, {192000, 0, 0}}
	if !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}
