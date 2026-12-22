package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A single-track copy's command line is what it always was (an old app
// asks for one track, or none, and gets the same copy).
func TestDeviceCopyArgsSingleTrackUnchanged(t *testing.T) {
	t.Parallel()
	own := DeviceCopyPlan{VideoCopy: true, VideoCodec: "h264", AudioIndex: 2, AudioLang: "eng", AudioTitle: "Original",
		ExternalSubs: []ExternalSub{{Path: "/m/a.ru.srt", Lang: "ru", Codec: "subrip"}}}
	want := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-protocol_whitelist", "file", "-i", "file:/m/a.mkv",
		"-protocol_whitelist", "file", "-f", "srt", "-i", "file:/m/a.ru.srt",
		"-map", "0:v:0", "-map", "0:2", "-map", "1:s:0", "-dn", "-c:v", "copy", "-c:a", "aac", "-b:a", "192k", "-ac", "2",
		"-c:s", "mov_text", "-metadata:s:s:0", "language=rus",
		"-movflags", "+faststart", "-progress", "pipe:1", "-nostats", "-f", "mp4", "/d/x.part.mp4"}
	if got := DeviceCopyArgs("none", "/m/a.mkv", own, "/d/x.part.mp4"); !slices.Equal(got, want) {
		t.Errorf("own track:\n got %q\nwant %q", got, want)
	}
	ext := DeviceCopyPlan{VideoCopy: true, VideoCodec: "h264", AudioIndex: 0, AudioInput: "/m/S/a.ac3", AudioLang: "ru", AudioTitle: "Studio A",
		AudioInputOffsetMs: 21, AudioInputTempo: 1.04}
	want = []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-protocol_whitelist", "file", "-i", "file:/m/a.mkv",
		"-itsoffset", "0.021", "-protocol_whitelist", "file", "-format_whitelist", AudioFormats, "-i", "file:/m/S/a.ac3",
		"-map", "0:v:0", "-map", "1:a:0", "-dn", "-c:v", "copy", "-af", "atempo=1.04", "-c:a", "aac", "-b:a", "192k", "-ac", "2",
		"-metadata:s:a:0", "language=rus", "-metadata:s:a:0", "title=Studio A",
		"-movflags", "+faststart", "-progress", "pipe:1", "-nostats", "-f", "mp4", "/d/x.part.mp4"}
	if got := DeviceCopyArgs("none", "/m/a.mkv", ext, "/d/x.part.mp4"); !slices.Equal(got, want) {
		t.Errorf("external track:\n got %q\nwant %q", got, want)
	}
}

// Several tracks: each mapped (external files as further inputs, before
// the subtitles), copied or AAC stereo by its own codec, tagged with its
// ISO 639-2 language and title; the first is the default one.
func TestDeviceCopyArgsMultiAudio(t *testing.T) {
	t.Parallel()
	pl := DeviceCopyPlan{VideoCopy: true, VideoCodec: "h264", AudioIndex: 1, AudioCopy: true, AudioLang: "eng", AudioTitle: "Original",
		MoreAudio: []DeviceCopyAudio{
			{Input: "/m/S/a.ac3", Copy: true, Lang: "ru", Title: "Studio A", OffsetMs: 21},
			{Index: 3, Lang: "rus"},
			{Input: "/m/S/b.mka", Lang: "uk", Title: "Studio B", Tempo: 1.04},
		},
		ExternalSubs: []ExternalSub{{Path: "/m/a.ru.srt", Lang: "ru", Codec: "subrip"}}}
	want := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-protocol_whitelist", "file", "-i", "file:/m/a.mkv",
		"-itsoffset", "0.021", "-protocol_whitelist", "file", "-format_whitelist", AudioFormats, "-i", "file:/m/S/a.ac3",
		"-protocol_whitelist", "file", "-format_whitelist", AudioFormats, "-i", "file:/m/S/b.mka",
		"-protocol_whitelist", "file", "-f", "srt", "-i", "file:/m/a.ru.srt",
		"-map", "0:v:0", "-map", "0:1", "-map", "1:a:0", "-map", "0:3", "-map", "2:a:0", "-map", "3:s:0", "-dn", "-c:v", "copy",
		"-c:a:0", "copy", "-metadata:s:a:0", "language=eng", "-metadata:s:a:0", "title=Original", "-disposition:a:0", "default",
		"-c:a:1", "copy", "-metadata:s:a:1", "language=rus", "-metadata:s:a:1", "title=Studio A", "-disposition:a:1", "0",
		"-c:a:2", "aac", "-b:a:2", "192k", "-ac:a:2", "2", "-metadata:s:a:2", "language=rus", "-disposition:a:2", "0",
		"-filter:a:3", "atempo=1.04", "-c:a:3", "aac", "-b:a:3", "192k", "-ac:a:3", "2", "-metadata:s:a:3", "language=ukr",
		"-metadata:s:a:3", "title=Studio B", "-disposition:a:3", "0",
		"-c:s", "mov_text", "-metadata:s:s:0", "language=rus",
		"-movflags", "+faststart", "-progress", "pipe:1", "-nostats", "-f", "mp4", "/d/x.part.mp4"}
	if got := DeviceCopyArgs("none", "/m/a.mkv", pl, "/d/x.part.mp4"); !slices.Equal(got, want) {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
	// an external first track: its input first, the file's tracks after it
	pl = DeviceCopyPlan{VideoCopy: true, VideoCodec: "h264", AudioIndex: 0, AudioInput: "/m/S/a.ac3", AudioCopy: true, AudioLang: "ru",
		AudioTitle: "Studio A", MoreAudio: []DeviceCopyAudio{{Index: 1, Copy: true, Lang: "eng"}}}
	j := strings.Join(DeviceCopyArgs("none", "/m/a.mkv", pl, "/d/x.part.mp4"), " ")
	for _, s := range []string{"-map 0:v:0 -map 1:a:0 -map 0:1", "-metadata:s:a:0 title=Studio A -disposition:a:0 default",
		"-c:a:1 copy -metadata:s:a:1 language=eng -disposition:a:1 0"} {
		if !strings.Contains(j, s) {
			t.Errorf("missing %q in %s", s, j)
		}
	}
}

func TestDeviceCopyFileAndExternalAudio(t *testing.T) {
	t.Parallel()
	p := ProbeResult{Audio: []AudioStream{{Index: 1, Codec: "eac3", Lang: "eng", Title: "Original"}, {Index: 2, Codec: "dts", Lang: "rus"}}}
	if a, ok := DeviceCopyFileAudio(p, 1); !ok || !a.Copy || a.Index != 1 || a.Lang != "eng" || a.Title != "Original" || a.Input != "" {
		t.Fatalf("%+v", a)
	}
	if a, ok := DeviceCopyFileAudio(p, 2); !ok || a.Copy {
		t.Fatalf("dts copied: %+v", a)
	}
	if _, ok := DeviceCopyFileAudio(p, 5); ok {
		t.Fatal("a stream the file has not")
	}
	e := ExternalAudio{Path: "/m/a.ac3", Stream: AudioStream{Codec: "ac3", Lang: "ru", Title: "Studio A"}, Kind: KindCleaned, OffsetMs: 12}
	a := DeviceCopyExternalAudio(e, "en")
	if a.Input != "/m/a.ac3" || !a.Copy || a.Title != "Studio A (cleaned)" || a.OffsetMs != 12 || a.Lang != "ru" {
		t.Fatalf("%+v", a)
	}
	e.Tempo = 1.04
	if a := DeviceCopyExternalAudio(e, "ru"); a.Copy || a.Tempo != 1.04 {
		t.Fatalf("tempo copied: %+v", a)
	}
	// the plan keeps the file's track's tags for a copy of several
	pl := PlanDeviceCopy(p, nil, 0, 0, 1)
	if pl.AudioLang != "eng" || pl.AudioTitle != "Original" || len(pl.audioTracks()) != 1 {
		t.Fatalf("%+v", pl)
	}
	if (DeviceCopyPlan{AudioIndex: -1}).audioTracks() != nil {
		t.Fatal("tracks of a copy without audio")
	}
}

func TestLang639_2(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"ru": "rus", "RUS": "rus", "en": "eng", "deu": "ger", "fr": "fre", "zh": "chi", "jpn": "jpn",
		"tur": "tur", "": "und", "und": "und", "Russian": "und", "r1": "und", "x": "und"} {
		if got := Lang639_2(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// The further tracks are part of the copy's id, in order; without them
// the id is the one a single-track copy always had.
func TestDeviceCopyKeyMoreAudio(t *testing.T) {
	t.Parallel()
	k := DeviceCopyKey{FileID: 7, Size: 100, ModTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), AudioIndex: 1, ExtSubsHash: ExternalSubsHash(nil)}
	single := k.ID()
	k.MoreAudio = []string{}
	if k.ID() != single {
		t.Fatal("an empty list changed the id")
	}
	ids := map[string]bool{single: true}
	for _, more := range [][]string{
		{DeviceCopyFileAudioKey(2)},
		{DeviceCopyFileAudioKey(3)},
		{DeviceCopyFileAudioKey(2), DeviceCopyFileAudioKey(3)},
		{DeviceCopyFileAudioKey(3), DeviceCopyFileAudioKey(2)},
		{DeviceCopyExternalAudioKey("abc")},
		{DeviceCopyExternalAudioKey("abd")},
	} {
		k.MoreAudio = more
		if id := k.ID(); ids[id] {
			t.Fatalf("%v: id %s seen", more, id)
		} else {
			ids[id] = true
		}
	}
}

func TestDeviceCopySizes(t *testing.T) {
	t.Parallel()
	const ms = 3_600_000 // an hour
	aac := DeviceCopyAACBitRate * int64(ms) / 8000
	for _, c := range []struct {
		name string
		a    AudioStream
		copy bool
		file int64
		want int64
	}{
		{"re-encoded", AudioStream{Codec: "dts", BitRate: 1_536_000}, false, 0, aac},
		{"bit rate", AudioStream{Codec: "ac3", BitRate: 640_000}, true, 0, 640_000 * ms / 8000},
		{"matroska statistics", AudioStream{Codec: "ac3", StatBytes: 12345, StatBitRate: 1}, true, 0, 12345},
		{"stat bit rate", AudioStream{Codec: "eac3", StatBitRate: 768_000}, true, 0, 768_000 * ms / 8000},
		{"external file", AudioStream{Codec: "ac3"}, true, 999, 999},
		{"usual 5.1 ac3", AudioStream{Codec: "ac3", Channels: 6}, true, 0, 448_000 * ms / 8000},
	} {
		if got := DeviceCopyAudioBytes(c.a, c.copy, ms, c.file); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	p := ProbeResult{DurationMs: ms, Video: &VideoStream{Codec: "h264", Height: 1080, BitDepth: 8, BitRate: 10_000_000},
		Audio: []AudioStream{{Index: 1, Codec: "ac3", BitRate: 640_000}}}
	if got := DeviceCopyVideoBytes(p, PlanDeviceCopy(p, nil, 0, 0, -1), 0); got != 10_000_000*ms/8000 {
		t.Errorf("copied: %d", got)
	}
	if got := DeviceCopyVideoBytes(p, PlanDeviceCopy(p, nil, 720, 4_000_000, -1), 0); got != 4_000_000*ms/8000 {
		t.Errorf("capped: %d", got)
	}
	p.Video.BitRate = 0 // a Matroska file: what the file's size leaves after its audio
	if got := DeviceCopyVideoBytes(p, PlanDeviceCopy(p, nil, 0, 0, -1), 5_000_000_000); got != 5_000_000_000-640_000*ms/8000 {
		t.Errorf("from the file's size: %d", got)
	}
	// the disk check counts each re-encoded track
	pl := DeviceCopyPlan{MaxBitrate: 4_000_000, DurationMs: ms, MoreAudio: make([]DeviceCopyAudio, 2)}
	if got := estimate(DeviceCopyKey{Size: 1}, pl); got != (4_000_000+3*DeviceCopyAACBitRate)*ms/8000 {
		t.Errorf("estimate %d", got)
	}
	// a copied further track counts at its own rate (else its codec's usual
	// 5.1 rate), not at the AAC one: the disk check must not run short
	pl.MoreAudio = []DeviceCopyAudio{{Copy: true, Codec: "eac3", BitRate: 768_000}, {Copy: true, Codec: "ac3"}}
	if got := estimate(DeviceCopyKey{Size: 1}, pl); got != (4_000_000+DeviceCopyAACBitRate+768_000+448_000)*ms/8000 {
		t.Errorf("estimate of copied tracks %d", got)
	}
	// a copied video: the file holds its own tracks, an external one is added
	pl.VideoCopy, pl.MoreAudio = true, []DeviceCopyAudio{{Index: 2, Copy: true, Codec: "eac3"}, {Input: "/m/a.ac3", Copy: true, Codec: "ac3", BitRate: 640_000}}
	if got := estimate(DeviceCopyKey{Size: 1}, pl); got != 1+640_000*ms/8000 {
		t.Errorf("estimate of a copied video %d", got)
	}
	p.Audio[0].BitRate, p.Audio[0].StatBitRate = 0, 448_000
	if a, _ := DeviceCopyFileAudio(p, 1); a.BitRate != 448_000 {
		t.Errorf("file track bit rate %d", a.BitRate)
	}
	if a := DeviceCopyExternalAudio(ExternalAudio{Path: "/m/a.ac3", Stream: AudioStream{Codec: "ac3", BitRate: 384_000}}, "en"); a.BitRate != 384_000 {
		t.Errorf("external track bit rate %d", a.BitRate)
	}
}

// The command of a copy of several tracks makes an MP4 whose audio tracks
// carry their languages and titles, the first one the default (ffmpeg on
// this machine; skipped without it).
func TestDeviceCopyMultiAudioFFmpeg(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip()
	}
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	fp, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("no ffprobe")
	}
	dir := t.TempDir()
	src, ext := filepath.Join(dir, "a.mkv"), filepath.Join(dir, "a.ac3")
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(ff, append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	run("-f", "lavfi", "-i", "testsrc2=size=160x90:rate=10:duration=1", "-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=660:duration=1", "-map", "0:v", "-map", "1:a", "-map", "2:a",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a:0", "ac3", "-c:a:1", "flac", "-metadata:s:a:0", "language=eng", src)
	run("-f", "lavfi", "-i", "sine=frequency=880:duration=1", "-c:a", "ac3", ext)
	p := ProbeResult{DurationMs: 1000, Video: &VideoStream{Codec: "h264", Height: 90, BitDepth: 8},
		Audio: []AudioStream{{Index: 1, Codec: "ac3", Lang: "eng"}, {Index: 2, Codec: "flac", Lang: "rus", Title: "Studio B"}}}
	pl := PlanDeviceCopyExternal(p, nil, 0, 0, AudioStream{Codec: "ac3", Lang: "ru", Title: "Studio A"}, ext)
	for _, i := range []int{2, 1} {
		a, _ := DeviceCopyFileAudio(p, i)
		pl.MoreAudio = append(pl.MoreAudio, a)
	}
	out := filepath.Join(dir, "x.part.mp4")
	args := DeviceCopyArgs("none", src, pl, out)
	args = slices.DeleteFunc(args, func(s string) bool { return s == "pipe:1" || s == "-progress" })
	run(args[5:]...)
	b, err := exec.CommandContext(context.Background(), fp, "-v", "error", "-show_entries",
		"stream=codec_name:stream_tags=language,title:stream_disposition=default", "-select_streams", "a", "-of", "compact=nk=1", out).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	want := []string{"stream|ac3|1|rus", "stream|aac|0|rus", "stream|ac3|0|eng"}
	if len(got) != len(want) {
		t.Fatalf("%q", got)
	}
	for i := range want {
		if strings.TrimSuffix(got[i], "|") != want[i] {
			t.Errorf("track %d: %q, want %q", i, got[i], want[i])
		}
	}
	// the titles are the tracks' udta names (ffprobe reads none of an MP4's)
	raw, _ := os.ReadFile(out)
	for _, s := range []string{"nameStudio A", "nameStudio B"} {
		if !strings.Contains(string(raw), s) {
			t.Errorf("no %q in the copy", s)
		}
	}
}
