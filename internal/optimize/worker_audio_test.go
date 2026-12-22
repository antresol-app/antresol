package optimize

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// slimFilm is a queued audio-only job: an MKV film of filmSize bytes whose
// HEVC picture conforms, with a Russian AC-3 5.1 voice-over, a Ukrainian
// AC-3 stereo dub, the English TrueHD Atmos 7.1 original (3 GB) and a
// subtitle. tracks is the audio rule's track choice.
func slimFilm(x *wfx, tracks string) (fileID int64, src string, j Job) {
	x.t.Helper()
	x.settings(func(s *Settings) { s.Video.HEVC = false; s.Audio = AudioRule{Slim: true, Tracks: tracks} })
	x.probe = media.ProbeResult{Container: "mkv", DurationMs: 7200_000,
		Video: &media.VideoStream{Index: 0, Codec: "hevc", Width: 1920, Height: 1080, BitDepth: 10, PixFmt: "yuv420p10le"},
		Audio: []media.AudioStream{
			{Index: 1, Codec: "ac3", Channels: 6, Lang: "rus", Title: "AVO", BitRate: 640_000},
			{Index: 2, Codec: "ac3", Channels: 2, Lang: "ukr", BitRate: 192_000},
			{Index: 3, Codec: "truehd", Profile: "Dolby TrueHD + Dolby Atmos", Channels: 8, Lang: "eng", StatBytes: 3 << 30}},
		Subs: []media.SubStream{{Index: 4, Codec: "subrip", Lang: "rus"}}}
	fileID, src = x.video("Film.mkv", filmSize, 2*time.Hour)
	raw, _ := json.Marshal(x.probe)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, string(raw), fileID)
	x.exec(`UPDATE items SET meta_json='{"orig_lang":"en"}' WHERE id=(SELECT item_id FROM files WHERE id=?)`, fileID)
	x.fakeFile("probe-src.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":1080,"pix_fmt":"yuv420p10le"},
		{"index":1,"codec_type":"audio","codec_name":"ac3","channels":6,"tags":{"language":"rus"}},
		{"index":2,"codec_type":"audio","codec_name":"ac3","channels":2,"tags":{"language":"ukr"}},
		{"index":3,"codec_type":"audio","codec_name":"truehd","channels":8,"tags":{"language":"eng"}},
		{"index":4,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"rus"}}]}`)
	part := `{"format":{"duration":"7200.100"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":1080,"pix_fmt":"yuv420p10le"},
		{"index":1,"codec_type":"audio","codec_name":"ac3","channels":6,"tags":{"language":"rus"}},
		{"index":2,"codec_type":"audio","codec_name":"ac3","channels":2,"tags":{"language":"ukr"}},
		{"index":3,"codec_type":"audio","codec_name":"eac3","channels":6,"tags":{"language":"eng"}},
		{"index":4,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"rus"}}]}`
	if tracks == TracksRuOrig {
		part = `{"format":{"duration":"7200.100"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":1080,"pix_fmt":"yuv420p10le"},
		{"index":1,"codec_type":"audio","codec_name":"ac3","channels":6,"tags":{"language":"rus"}},
		{"index":2,"codec_type":"audio","codec_name":"eac3","channels":6,"tags":{"language":"eng"}},
		{"index":3,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"rus"}}]}`
	}
	x.fakeFile("probe-part.json", part)
	// a copied picture's timestamps are the source's: these would fail an
	// encode's check, and are not looked at
	x.fakeFile("packets-part.txt", "0\n0\n")
	x.encode(7*gib, 0, false)
	if n, err := x.svc.Enqueue(context.Background(), Scope{Library: true}, nil, "pass", false); err != nil || n != 1 {
		x.t.Fatalf("enqueue %d %v", n, err)
	}
	jobs, _ := x.svc.Store.InState(context.Background(), StateQueued)
	return fileID, src, jobs[0]
}

func (x *wfx) encodeRun() string {
	for _, r := range x.runs() {
		if strings.HasPrefix(r, "ffmpeg") && !strings.Contains(r, "-f null") {
			return r
		}
	}
	return ""
}

func TestWorkerAudioOnlyJob(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	fileID, src, j := slimFilm(x, TracksAll)
	if !j.Params.SlimAudio || j.Params.AudioTracks != "" || j.EstAfter != filmSize-(3<<30-640_000*7200/8) {
		t.Fatalf("job %+v", j)
	}
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateDone || got.OutPath != src || got.SizeAfter != 7*gib {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	if p := x.filePath(fileID); p != src {
		t.Errorf("row %q", p)
	}
	if fi, err := os.Stat(origName(src, j.ID)); err != nil || fi.Size() != filmSize {
		t.Errorf("original: %v %v", fi, err)
	}
	enc := x.encodeRun()
	for _, want := range []string{"-map 0 -map -0:d -c copy -c:a:2 eac3 -b:a:2 640000 -ac:a:2 6 -metadata:s:a:2 BPS=", "-map_chapters 0", "-f matroska"} {
		if !strings.Contains(enc, want) {
			t.Errorf("encode %q lacks %q", enc, want)
		}
	}
	for _, not := range []string{"libx265", "hevc_", "-hwaccel", "-c:0"} {
		if strings.Contains(enc, not) {
			t.Errorf("encode %q has %q", enc, not)
		}
	}
	x.noTemp()
}

// An audio-only result that saves 400 MB of the 10 GB film (4%, under the
// 15% share) is worth it: 300 MB is.
func TestWorkerAudioOnlyWorthByBytes(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	_, _, j := slimFilm(x, TracksAll)
	x.encode(filmSize-400_000_000, 0, false)
	x.cycle()
	if got := x.job(j.ID); got.State != StateDone || got.SizeAfter != filmSize-400_000_000 {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	// 200 MB is not
	x2 := newWfx(t)
	_, _, j2 := slimFilm(x2, TracksAll)
	x2.encode(filmSize-200_000_000, 0, false)
	x2.cycle()
	if got := x2.job(j2.ID); got.State != StateSkipped || got.Reason != "not_worth" {
		t.Fatalf("job %+v", got)
	}
}

func TestWorkerAudioOnlyDropsTracks(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	_, _, j := slimFilm(x, TracksRuOrig)
	if j.Params.AudioTracks != TracksRuOrig {
		t.Fatalf("params %+v", j.Params)
	}
	x.cycle()
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	// the Ukrainian dub (input 2) is left out: the English track is a:1
	enc := x.encodeRun()
	if !strings.Contains(enc, "-map -0:d -map -0:2 -c copy -c:a:1 eac3 -b:a:1 640000 -ac:a:1 6") {
		t.Errorf("encode %q", enc)
	}
}

// What the check refuses of an audio-only encode: a track left as it was,
// a track that should be gone, a picture that changed, Dolby Vision lost.
func TestWorkerAudioOnlyVerifyFails(t *testing.T) {
	t.Parallel()
	src := `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":1080,"pix_fmt":"yuv420p10le"%s},
		{"index":1,"codec_type":"audio","codec_name":"ac3","channels":6,"tags":{"language":"rus"}},
		{"index":2,"codec_type":"audio","codec_name":"ac3","channels":2,"tags":{"language":"ukr"}},
		{"index":3,"codec_type":"audio","codec_name":"truehd","channels":8,"tags":{"language":"eng"}},
		{"index":4,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"rus"}}]}`
	part := `{"format":{"duration":"7200.100"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"%s","height":1080,"pix_fmt":"yuv420p10le"},
		{"index":1,"codec_type":"audio","codec_name":"ac3","channels":6,"tags":{"language":"rus"}},
		{"index":2,"codec_type":"audio","codec_name":"ac3","channels":2,"tags":{"language":"ukr"}},
		{"index":3,"codec_type":"audio","codec_name":"%s","channels":%d,"tags":{"language":"eng"}},
		{"index":4,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"rus"}}]}`
	dovi := `,"side_data_list":[{"side_data_type":"DOVI configuration record"}]`
	for _, c := range []struct {
		name, dv, video, audio string
		ch                     int
		reason, detail         string
	}{
		{"track not encoded", "", "hevc", "truehd", 8, reasonVerify, "want eac3"},
		{"7.1 kept", "", "hevc", "eac3", 8, reasonVerify, "at most 6"},
		{"picture changed", "", "h264", "eac3", 6, reasonVerify, "copied"},
		{"Dolby Vision lost", dovi, "hevc", "eac3", 6, reasonHDRLost, "Dolby Vision"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newWfx(t)
			_, src0, j := slimFilm(x, TracksAll)
			x.fakeFile("probe-src.json", strings.Replace(src, "%s", c.dv, 1))
			p := strings.Replace(part, "%s", c.video, 1)
			p = strings.Replace(p, "%s", c.audio, 1)
			p = strings.Replace(p, "%d", string(rune('0'+c.ch)), 1)
			x.fakeFile("probe-part.json", p)
			x.cycle()
			got := x.job(j.ID)
			if got.State != StateFailed || got.Reason != c.reason || !strings.Contains(got.Error, c.detail) {
				t.Fatalf("job %+v", got)
			}
			x.untouched(got.FileID, src0, j.ID)
		})
	}
}

// The real ffmpeg on a tiny generated film (silent synthetic audio, never
// played): a 7.1 PCM original with statistics tags, a Russian AC-3 5.1, a
// FLAC commentary, a subtitle and chapters. The «ru_orig» job keeps the
// Russian track and the original (E-AC-3 5.1 at 640 kbit/s, its title and
// language kept, its stale statistics gone), drops the commentary, and
// copies the picture, the subtitle and the chapters.
func TestWorkerAudioOnlyRealFFmpeg(t *testing.T) {
	t.Parallel()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	fp, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("no ffprobe")
	}
	x := newWfx(t)
	x.settings(func(s *Settings) {
		s.Video.HEVC = false
		s.MinSavingPct = 0
		s.Audio = AudioRule{Slim: true, Tracks: TracksRuOrig}
	})
	id, src := x.movie("Film.mkv")
	x.exec(`UPDATE items SET meta_json='{"orig_lang":"en"}' WHERE id=(SELECT item_id FROM files WHERE id=?)`, id)
	dir := filepath.Dir(src)
	srt := filepath.Join(dir, "s.srt")
	meta := filepath.Join(dir, "ch.txt")
	os.WriteFile(srt, []byte("1\n00:00:00,500 --> 00:00:01,500\nПривет\n"), 0o644)
	os.WriteFile(meta, []byte(";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1500\ntitle=One\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=1500\nEND=3000\ntitle=Two\n"), 0o644)
	gen := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=24:duration=3",
		"-f", "lavfi", "-i", "anullsrc=r=48000:cl=5.1",
		"-f", "lavfi", "-i", "anullsrc=r=48000:cl=7.1",
		"-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo",
		"-i", srt, "-i", meta,
		"-map", "0:v", "-map", "1:a", "-map", "2:a", "-map", "3:a", "-map", "4:s", "-map_chapters", "5", "-t", "3",
		"-c:v", "libx264", "-preset", "ultrafast",
		"-c:a:0", "ac3", "-b:a:0", "448k", "-c:a:1", "pcm_s24le", "-c:a:2", "flac", "-c:s", "srt",
		"-metadata:s:a:0", "language=rus", "-metadata:s:a:0", "title=AVO",
		"-metadata:s:a:1", "language=eng", "-metadata:s:a:1", "title=English 7.1",
		"-metadata:s:a:1", "BPS-eng=9216000", "-metadata:s:a:1", "NUMBER_OF_BYTES-eng=3456000",
		"-metadata:s:a:2", "language=eng", "-metadata:s:a:2", "title=Commentary",
		"-metadata:s:s:0", "language=rus", "-disposition:a:1", "default", src)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	fi, _ := os.Stat(src)
	x.exec(`UPDATE files SET size=?, mtime=? WHERE id=?`, fi.Size(), fi.ModTime().UnixNano(), id)
	pr, err := media.Probe(context.Background(), fp, src)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(pr)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, string(raw), id)

	x.w.FFmpeg, x.w.FFprobe, x.w.Command, x.w.Probe = ff, fp, nil, nil
	if n, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{id}}, nil, "manual", false); err != nil || n != 1 {
		t.Fatalf("enqueue %d %v", n, err)
	}
	jobs, _ := x.svc.Store.InState(context.Background(), StateQueued)
	x.cycle()
	got := x.job(jobs[0].ID)
	if got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	out, err := exec.Command(fp, "-v", "error", "-print_format", "json", "-show_streams", "-show_chapters", got.OutPath).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rawOut struct {
		Streams []struct {
			Type        string            `json:"codec_type"`
			Codec       string            `json:"codec_name"`
			Channels    int               `json:"channels"`
			BitRate     string            `json:"bit_rate"`
			Tags        map[string]string `json:"tags"`
			Disposition map[string]int    `json:"disposition"`
		} `json:"streams"`
		Chapters []any `json:"chapters"`
	}
	if err := json.Unmarshal(out, &rawOut); err != nil {
		t.Fatal(err)
	}
	var desc []string
	for _, s := range rawOut.Streams {
		desc = append(desc, s.Type+"/"+s.Codec+"/"+s.Tags["language"]+"/"+s.Tags["title"])
	}
	want := []string{"video/h264//", "audio/ac3/rus/AVO", "audio/eac3/eng/English 7.1", "subtitle/subrip/rus/"}
	if !slices.Equal(desc, want) {
		t.Fatalf("streams %v, want %v", desc, want)
	}
	e := rawOut.Streams[2]
	if e.Channels != 6 || e.BitRate != "640000" && e.BitRate != "" || e.Disposition["default"] != 1 {
		t.Errorf("E-AC-3: %+v", e)
	}
	for k := range e.Tags {
		if strings.HasPrefix(k, "BPS") || strings.HasPrefix(k, "NUMBER_OF_BYTES") {
			t.Errorf("stale statistics tag %s=%s", k, e.Tags[k])
		}
	}
	if len(rawOut.Chapters) != 2 {
		t.Errorf("%d chapters", len(rawOut.Chapters))
	}
	if fi, err := os.Stat(origName(src, got.ID)); err != nil || fi.Size() != got.SizeBefore {
		t.Errorf("original: %v %v", fi, err)
	}
}
