package media

import (
	"encoding/json"
	"math"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestWithDialogueLeavesDirectPlay(t *testing.T) {
	p := ProbeResult{Container: "mp4", Video: &VideoStream{Codec: "h264", Height: 1080, PixFmt: "yuv420p"},
		Audio: []AudioStream{{Index: 1, Codec: "aac", Channels: 6, Default: true}}}
	c := ClientCaps{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"}}
	d := Decide(p, c, -1)
	if d.Mode != "direct" {
		t.Fatalf("mode %q", d.Mode)
	}
	d = WithDialogue(d, p, c, Dialogue{Channels: 6, SpeechDB: 6, OtherDB: -6}, func(q ProbeResult) Decision { return Decide(q, c, 1) })
	if d.Mode != "remux" || !d.VideoCopy || d.AudioCopy || d.AudioIndex != 1 || d.Dialogue == nil {
		t.Fatalf("%+v", d)
	}
}

// The mix played: the speech up and the rest down by the gains asked for,
// from the start and after a seek, at the video's length.
func TestDialogueMix(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(ffmpeg, append([]string{"-v", "error", "-nostdin", "-y"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
		}
	}
	// speech: 1 kHz, quiet under the compressor's threshold; the rest: 300 Hz
	const video = "testsrc=s=160x90:r=25:d=24"
	surround, stereo, speech := filepath.Join(dir, "s.mkv"), filepath.Join(dir, "2.mkv"), filepath.Join(dir, "sp.mka")
	run("-f", "lavfi", "-i", video, "-f", "lavfi", "-i", "aevalsrc=0.02*sin(600*PI*t)|0.02*sin(600*PI*t)|0.02*sin(2000*PI*t)|0|0|0:s=48000:c=5.1:d=24",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-c:a", "flac", surround)
	run("-f", "lavfi", "-i", video, "-f", "lavfi", "-i", "aevalsrc=0.02*sin(600*PI*t)|0.02*sin(600*PI*t):s=48000:c=stereo:d=24",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-c:a", "flac", stereo)
	run("-f", "lavfi", "-i", "aevalsrc=0.02*sin(600*PI*t)|0.02*sin(600*PI*t)|0.02*sin(2000*PI*t):s=48000:c=3.0:d=24", "-c:a", "eac3", "-b:a", "320k", speech)
	level := func(playlist string, hz int) float64 {
		out, err := exec.Command(ffmpeg, "-hide_banner", "-nostdin", "-i", playlist, "-af",
			"atrim=1:5,bandpass=f="+strconv.Itoa(hz)+":width_type=h:w=60,volumedetect", "-vn", "-f", "null", "-").CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		_, v, _ := strings.Cut(string(out), "mean_volume: ")
		f, err := strconv.ParseFloat(strings.Fields(v)[0], 64)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for _, c := range []struct {
		name, input, audio string
		b                  Dialogue
	}{
		{"centre", surround, "", Dialogue{Channels: 6}},
		{"stereo", stereo, speech, Dialogue{Channels: 3}},
	} {
		for _, start := range []float64{0, 10} {
			t.Run(c.name+strconv.Itoa(int(start)), func(t *testing.T) {
				var rel [2]float64
				for i, on := range []bool{false, true} {
					b := c.b
					if on {
						b.SpeechDB, b.OtherDB = 6, -6
					}
					d := Decision{Mode: "remux", VideoCopy: true, VideoCodec: "h264", AudioIndex: 1, AudioInput: c.audio, Dialogue: &b}
					out := t.TempDir()
					cmd := exec.Command(ffmpeg, BuildArgsThrottled("none", c.input, d, start, out, Throttle{})...)
					if msg, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("%v\n%s", err, msg)
					}
					pl := filepath.Join(out, "index.m3u8")
					rel[i] = level(pl, 1000) - level(pl, 300)
					probe, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_type,start_time,duration,channels", "-of", "json", pl).Output()
					if err != nil {
						t.Skip("no ffprobe")
					}
					var r struct {
						Streams []struct {
							Type  string `json:"codec_type"`
							Start string `json:"start_time"`
							Ch    int    `json:"channels"`
						}
					}
					if err := json.Unmarshal(probe, &r); err != nil || len(r.Streams) != 2 {
						t.Fatalf("%s %v", probe, err)
					}
					var at [2]float64
					for k, s := range r.Streams {
						at[k], _ = strconv.ParseFloat(s.Start, 64)
						if s.Type == "audio" && s.Ch != 2 {
							t.Fatalf("%d channels", s.Ch)
						}
					}
					if math.Abs(at[0]-at[1]) > 0.1 {
						t.Fatalf("audio and video start apart: %v", at)
					}
				}
				if got := rel[1] - rel[0]; math.Abs(got-12) > 1.5 {
					t.Fatalf("speech over the rest moved %.1f dB, want 12", got)
				}
			})
		}
	}
}

// Speech at a film's usual level is not quieter with the switch on.
func TestDialogueKeepsLoudness(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	rms := func(src, graph string) float64 {
		t.Helper()
		out, err := exec.Command(ffmpeg, "-hide_banner", "-nostdin", "-filter_complex", src+"[0:a];"+graph+";[dlg]atrim=1:5,volumedetect[o]", "-map", "[o]", "-f", "null", "-").CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		_, v, _ := strings.Cut(string(out), "mean_volume: ")
		f, err := strconv.ParseFloat(strings.Fields(v)[0], 64)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for _, c := range []struct {
		name, src, off string
		b              Dialogue
	}{
		{"centre", "aevalsrc=0.05*sin(600*PI*t)|0.05*sin(600*PI*t)|0.2*sin(2000*PI*t)|0|0|0:s=48000:c=5.1:d=6",
			"[0:a]pan=stereo|c0=c0+0.707*c2|c1=c1+0.707*c2,volume=0.414[dlg]", Dialogue{Channels: 6, SpeechDB: 6, OtherDB: -6}},
		{"stereo", "aevalsrc=0.05*sin(600*PI*t)|0.05*sin(600*PI*t)|0.1*sin(2000*PI*t):s=48000:c=3.0:d=6",
			"[0:a]pan=stereo|c0=c0+c2|c1=c1+c2[dlg]", Dialogue{Channels: 3, SpeechDB: 4, OtherDB: -9}},
	} {
		t.Run(c.name, func(t *testing.T) {
			off, on := rms(c.src, c.off), rms(c.src, c.b.graph("0:a", 1))
			if d := on - off; d < -1 || d > 5 {
				t.Fatalf("%.1f dB with the switch, %.1f without", on, off)
			}
		})
	}
}
