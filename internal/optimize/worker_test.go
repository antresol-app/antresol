package optimize

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/bgtask"
	"github.com/antresol-app/antresol/internal/media"
)

// The fake ffmpeg and ffprobe: the test binary run again with
// GO_WANT_OPTIMIZE_HELPER set. Its answers come from files in FAKE_DIR:
//
//	probe-src.json, probe-part.json    ffprobe -show_streams of the source / the encode
//	frames-src.json, frames-part.json  ffprobe -show_frames (default: a frame without side data)
//	encode.json                        {"size": bytes, "sleepMs": ms, "fail": bool, "durUs": µs}
//	decode-err                         what a decode check prints on stderr
//	runs                               every command line, one per line (written by the fake)
func TestOptimizeHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_OPTIMIZE_HELPER") != "1" {
		return
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	dir := os.Getenv("FAKE_DIR")
	f, _ := os.OpenFile(filepath.Join(dir, "runs"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	fmt.Fprintln(f, strings.Join(args, " "))
	f.Close()
	name, rest := filepath.Base(args[0]), args[1:]
	in := rest[len(rest)-1]
	which := "src"
	if strings.Contains(in, ".optimize-") {
		which = "part"
	}
	switch name {
	case "ffprobe":
		file := "probe-" + which + ".json"
		if strings.Contains(strings.Join(rest, " "), "-show_frames") {
			file = "frames-" + which + ".json"
		}
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			b = []byte(`{"streams":[{}],"frames":[{}]}`)
		}
		os.Stdout.Write(b)
		os.Exit(0)
	case "ffmpeg":
		if strings.Contains(strings.Join(rest, " "), "-f null") {
			b, _ := os.ReadFile(filepath.Join(dir, "decode-err"))
			os.Stderr.Write(b)
			os.Exit(0)
		}
		var enc struct {
			Size    int64 `json:"size"`
			SleepMs int   `json:"sleepMs"`
			Fail    bool  `json:"fail"`
			DurUs   int64 `json:"durUs"`
		}
		b, _ := os.ReadFile(filepath.Join(dir, "encode.json"))
		json.Unmarshal(b, &enc)
		steps := max(4, enc.SleepMs/100)
		for i := 1; i <= steps; i++ {
			time.Sleep(time.Duration(enc.SleepMs/steps) * time.Millisecond)
			fmt.Printf("frame=%d\nout_time_us=%d\nprogress=continue\n", i, enc.DurUs*int64(i)/int64(steps))
		}
		if enc.Fail {
			fmt.Fprintln(os.Stderr, "Conversion failed!")
			os.Exit(1)
		}
		out := strings.TrimPrefix(in, "file:")
		if err := os.WriteFile(out, []byte("encoded"), 0o644); err != nil {
			os.Exit(2)
		}
		os.Truncate(out, enc.Size)
		fmt.Println("progress=end")
		os.Exit(0)
	}
	os.Exit(3)
}

// syncBuf is a log sink the worker's goroutines may write to.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// wfx is a Worker over a library on disk with a fake ffmpeg and ffprobe.
type wfx struct {
	*svcFx
	w      *Worker
	fake   string
	log    *syncBuf
	probe  media.ProbeResult
	now    time.Time
	free   uint64
	total  uint64
	busy   atomic.Bool
	onBusy func()
}

const filmSize = 10 * gib

func newWfx(t *testing.T) *wfx {
	x := &wfx{svcFx: newSvcFx(t), fake: t.TempDir(), log: &syncBuf{}, now: t0, free: 1 << 50, total: 1 << 50}
	x.w = &Worker{
		Svc: x.svc, FFmpeg: "ffmpeg", FFprobe: "ffprobe",
		Log: slog.New(slog.NewTextHandler(x.log, nil)),
		Now: func() time.Time { return x.now },
		Busy: func() bool {
			if x.onBusy != nil {
				x.onBusy()
			}
			return x.busy.Load()
		},
		Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestOptimizeHelperProcess$", "--", name}, args...)...)
			cmd.Env = append(os.Environ(), "GO_WANT_OPTIMIZE_HELPER=1", "FAKE_DIR="+x.fake)
			return cmd
		},
		FreeSpace: func(string) (uint64, uint64, error) { return x.free, x.total, nil },
		Probe: func(ctx context.Context, path string) (media.ProbeResult, error) {
			return x.probe, nil
		},
		poll: 20 * time.Millisecond,
	}
	// a two-hour H.264 film with an audio track, a mov_text subtitle and
	// a data stream (an MP4's timecode)
	x.probe = media.ProbeResult{Container: "mp4", DurationMs: 7200_000,
		Video:       &media.VideoStream{Index: 0, Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8, PixFmt: "yuv420p"},
		Audio:       []media.AudioStream{{Index: 1, Codec: "aac", Channels: 2, Lang: "rus"}},
		Subs:        []media.SubStream{{Index: 2, Codec: "mov_text", Lang: "eng"}},
		DataStreams: []int{3}}
	x.fakeFile("probe-src.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"h264","height":1080},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":2,"codec_type":"subtitle","codec_name":"mov_text","tags":{"language":"eng"}},
		{"index":3,"codec_type":"data","codec_name":"bin_data"}]}`)
	x.fakeFile("probe-part.json", `{"format":{"duration":"7200.400"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":1080},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`)
	x.encode(gib, 0, false)
	return x
}

func (x *wfx) fakeFile(name, body string) {
	x.t.Helper()
	if err := os.WriteFile(filepath.Join(x.fake, name), []byte(body), 0o644); err != nil {
		x.t.Fatal(err)
	}
}

// encode sets what the fake ffmpeg's encode does: write size bytes after
// sleep, or fail.
func (x *wfx) encode(size int64, sleep time.Duration, fail bool) {
	b, _ := json.Marshal(map[string]any{"size": size, "sleepMs": sleep.Milliseconds(), "fail": fail, "durUs": x.probe.DurationMs * 1000})
	x.fakeFile("encode.json", string(b))
}

func (x *wfx) runs() []string {
	b, _ := os.ReadFile(filepath.Join(x.fake, "runs"))
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (x *wfx) encodes() int {
	n := 0
	for _, r := range x.runs() {
		if strings.HasPrefix(r, "ffmpeg") && !strings.Contains(r, "-f null") {
			n++
		}
	}
	return n
}

// film is a queued job for an MP4 film of filmSize bytes.
func (x *wfx) film(source string) (fileID int64, src string, job Job) {
	x.t.Helper()
	id, path := x.video("Film.mp4", filmSize, time.Duration(x.probe.DurationMs)*time.Millisecond)
	if n, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{id}}, nil, source, false); err != nil || n != 1 {
		x.t.Fatalf("enqueue %d %v", n, err)
	}
	jobs, err := x.svc.Store.InState(context.Background(), StateQueued)
	if err != nil || len(jobs) != 1 {
		x.t.Fatalf("queued %v %v", jobs, err)
	}
	return id, path, jobs[0]
}

func (x *wfx) cycle() {
	x.t.Helper()
	x.w.init()
	x.w.cycle(context.Background())
}

func (x *wfx) job(id int64) Job {
	x.t.Helper()
	j, err := x.svc.Store.Get(context.Background(), id)
	if err != nil {
		x.t.Fatal(err)
	}
	return j
}

func (x *wfx) skipReason(fileID int64) string {
	m, err := x.svc.Store.SkipReasons(context.Background())
	if err != nil {
		x.t.Fatal(err)
	}
	return m[fileID]
}

func origName(src string, jobID int64) string {
	return filepath.Join(filepath.Dir(src), "."+filepath.Base(src)+originalMarker+strconv.FormatInt(jobID, 10))
}

func partName(out string, jobID int64) string {
	return filepath.Join(filepath.Dir(out), "."+filepath.Base(out)+".optimize-"+strconv.FormatInt(jobID, 10)+".part")
}

// noTemp fails when an encode's temp file is left in the film's folder.
func (x *wfx) noTemp() {
	x.t.Helper()
	ents, _ := os.ReadDir(x.dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".optimize-") {
			x.t.Errorf("temp file left: %s", e.Name())
		}
	}
}

// untouched fails unless the source is where it was, as it was, and
// nothing was set aside.
func (x *wfx) untouched(fileID int64, src string, jobID int64) {
	x.t.Helper()
	if fi, err := os.Stat(src); err != nil || fi.Size() != filmSize {
		x.t.Errorf("source: %v %v", fi, err)
	}
	if exists(origName(src, jobID)) {
		x.t.Errorf("an original was set aside")
	}
	if p := x.filePath(fileID); p != src {
		x.t.Errorf("row path %q, want %q", p, src)
	}
	x.noTemp()
}

func TestWorkerEncodesAndSwaps(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	fileID, src, j := x.film("pass")
	x.cycle()

	got := x.job(j.ID)
	out := strings.TrimSuffix(src, ".mp4") + ".mkv"
	orig := origName(src, j.ID)
	if got.State != StateDone || got.OutPath != out || got.OrigPath != orig || got.SizeAfter != gib {
		t.Fatalf("job %+v", got)
	}
	if got.OrigUntil == nil || !got.OrigUntil.Equal(t0.AddDate(0, 0, 7)) {
		t.Errorf("orig_until %v, want %v", got.OrigUntil, t0.AddDate(0, 0, 7))
	}
	// the row keeps its id and points at the .mkv; the probe is read again
	if p := x.filePath(fileID); p != out {
		t.Errorf("row path %q, want %q", p, out)
	}
	var probe *string
	x.db.QueryRow(`SELECT probe_json FROM files WHERE id=?`, fileID).Scan(&probe)
	if probe != nil {
		t.Errorf("probe kept: %v", *probe)
	}
	if fi, err := os.Stat(orig); err != nil || fi.Size() != filmSize {
		t.Errorf("original not kept: %v %v", fi, err)
	}
	if exists(src) {
		t.Errorf("the .mp4 is still visible")
	}
	x.noTemp()
	// the main video by its index to HEVC, the mov_text subtitle (input 2,
	// output 2: the data stream comes after it) to SRT, the data left out
	var enc string
	for _, r := range x.runs() {
		if strings.HasPrefix(r, "ffmpeg") && !strings.Contains(r, "-f null") {
			enc = r
		}
	}
	for _, want := range []string{"-map -0:d", "-c:0 libx265", "-c:2 srt", "-f matroska", partName(out, j.ID)} {
		if !strings.Contains(enc, want) {
			t.Errorf("encode %q lacks %q", enc, want)
		}
	}
	// three decode checks of the result
	n := 0
	for _, r := range x.runs() {
		if strings.Contains(r, "-f null") && strings.Contains(r, partName(out, j.ID)) {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d decode checks, want 3", n)
	}
	if p := x.w.Progress.Snapshot(); p.Running || p.Now != "" {
		t.Errorf("progress after the pass %+v", p)
	}
}

// The schedule window closes during the encode: ffmpeg is killed, the temp
// file removed, and the job waits for the next window.
func TestWorkerWindowCloseRequeues(t *testing.T) {
	x := newWfx(t)
	x.settings(func(s *Settings) {
		s.Schedule = Schedule{Mode: "windows", Windows: []Window{{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "01:00", To: "04:00"}}}
	})
	// 1.5 s before the window ends; the film (8 s: 1 s of encoding) fits
	x.now = time.Date(2026, 11, 30, 3, 59, 58, 500e6, time.Local)
	x.probe.DurationMs = 8000
	x.encode(gib, 6*time.Second, false)
	fileID, src, j := x.film("pass")
	start := time.Now()
	x.cycle()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the encode ran %v past the window", d)
	}
	got := x.job(j.ID)
	if got.State != StateQueued || got.TmpPath != "" || got.StartedAt != nil {
		t.Fatalf("job %+v", got)
	}
	x.untouched(fileID, src, j.ID)
	if x.encodes() != 1 {
		t.Errorf("%d encodes, want 1", x.encodes())
	}
}

// A film that takes longer than the longest window can never be encoded:
// it is skipped, not tried every night.
func TestWorkerWindowTooShort(t *testing.T) {
	x := newWfx(t)
	x.settings(func(s *Settings) {
		s.Schedule = Schedule{Mode: "windows", Windows: []Window{{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "01:00", To: "02:00"}}}
	})
	x.now = time.Date(2026, 11, 30, 1, 0, 0, 0, time.Local)
	// ten hours of film: 75 minutes of encoding
	id, path := x.video("Long.mp4", filmSize, 10*time.Hour)
	if _, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{id}}, nil, "pass", false); err != nil {
		t.Fatal(err)
	}
	jobs, _ := x.svc.Store.InState(context.Background(), StateQueued)
	x.cycle()
	got := x.job(jobs[0].ID)
	if got.State != StateSkipped || got.Reason != "window_too_short" {
		t.Fatalf("job %+v", got)
	}
	if r := x.skipReason(id); r != "window_too_short" {
		t.Errorf("skip %q", r)
	}
	if x.encodes() != 0 {
		t.Errorf("encoded")
	}
	x.untouched(id, path, got.ID)
}

// A closed window leaves the queue alone and says why.
func TestWorkerWindowClosedWaits(t *testing.T) {
	x := newWfx(t)
	x.settings(func(s *Settings) {
		s.Schedule = Schedule{Mode: "windows", Windows: []Window{{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "01:00", To: "05:00"}}}
	})
	x.now = time.Date(2026, 11, 30, 12, 0, 0, 0, time.Local)
	_, _, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateQueued {
		t.Fatalf("job %+v", got)
	}
	if p := x.w.Progress.Snapshot(); p.State != bgtask.StateWindow {
		t.Errorf("state %q, want window", p.State)
	}
}

func TestWorkerRecoverRunning(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	fileID, src, j := x.film("pass")
	out := strings.TrimSuffix(src, ".mp4") + ".mkv"
	tmp := partName(out, j.ID)
	os.WriteFile(tmp, []byte("half"), 0o644)
	now := t0
	j.State, j.TmpPath, j.OutPath, j.StartedAt = StateRunning, tmp, out, &now
	if err := x.svc.Store.Set(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if err := x.w.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := x.job(j.ID)
	if got.State != StateQueued || got.TmpPath != "" || got.StartedAt != nil {
		t.Fatalf("job %+v", got)
	}
	x.untouched(fileID, src, j.ID)
}

// A crash during the swap: the files are where ReplaceFile's steps left
// them, and Recover finishes or undoes it from what is on the disk.
func TestWorkerRecoverSwapping(t *testing.T) {
	cases := []struct {
		name string
		// lay out puts the files as the crash left them
		layout    func(x *wfx, fileID int64, src, tmp, out, orig string)
		wantState string
		// the film's file afterwards, and whether the original stays aside
		wantPath string // "out" or "src"
		wantOrig bool
	}{
		{"swapped, row updated", func(x *wfx, fileID int64, src, tmp, out, orig string) {
			os.Rename(src, orig)
			os.WriteFile(out, []byte("encoded"), 0o644)
			x.exec(`UPDATE files SET path=? WHERE id=?`, out, fileID)
		}, StateDone, "out", true},
		{"original aside, encode not moved", func(x *wfx, fileID int64, src, tmp, out, orig string) {
			os.Rename(src, orig)
			os.WriteFile(tmp, []byte("encoded"), 0o644)
		}, StateDone, "out", true},
		{"original aside, encode gone", func(x *wfx, fileID int64, src, tmp, out, orig string) {
			os.Rename(src, orig)
		}, StateQueued, "src", false},
		{"never started", func(x *wfx, fileID int64, src, tmp, out, orig string) {
			os.WriteFile(tmp, []byte("encoded"), 0o644)
		}, StateQueued, "src", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			x := newWfx(t)
			x.settings(nil)
			fileID, src, j := x.film("pass")
			out := strings.TrimSuffix(src, ".mp4") + ".mkv"
			tmp, orig := partName(out, j.ID), origName(src, j.ID)
			c.layout(x, fileID, src, tmp, out, orig)
			j.State, j.TmpPath, j.OutPath, j.OrigPath = StateSwapping, tmp, out, orig
			if err := x.svc.Store.Set(context.Background(), j); err != nil {
				t.Fatal(err)
			}
			if err := x.w.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := x.job(j.ID)
			if got.State != c.wantState {
				t.Fatalf("state %s (%s), want %s; log %s", got.State, got.Reason, c.wantState, x.log)
			}
			want := src
			if c.wantPath == "out" {
				want = out
			}
			if p := x.filePath(fileID); p != want {
				t.Errorf("row %q, want %q", p, want)
			}
			if !exists(want) {
				t.Errorf("%s missing", want)
			}
			if exists(orig) != c.wantOrig {
				t.Errorf("original aside: %v, want %v", exists(orig), c.wantOrig)
			}
			if !c.wantOrig {
				if fi, err := os.Stat(src); err != nil || fi.Size() != filmSize {
					t.Errorf("source not back: %v %v", fi, err)
				}
			}
			if c.wantState == StateDone && (got.SizeAfter != 7 || got.OrigUntil == nil) {
				t.Errorf("done job %+v", got)
			}
			x.noTemp()
		})
	}
}

// What Recover cannot tell apart it leaves as it is: nothing is deleted.
func TestWorkerRecoverAmbiguousDeletesNothing(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	fileID, src, j := x.film("pass")
	out := strings.TrimSuffix(src, ".mp4") + ".mkv"
	tmp, orig := partName(out, j.ID), origName(src, j.ID)
	// the source and an "original" both, and the encode: which is which?
	os.WriteFile(orig, []byte("orig"), 0o644)
	os.WriteFile(tmp, []byte("encoded"), 0o644)
	j.State, j.TmpPath, j.OutPath, j.OrigPath = StateSwapping, tmp, out, orig
	x.svc.Store.Set(context.Background(), j)
	if err := x.w.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := x.job(j.ID); got.State != StateFailed || got.Reason != "recover" {
		t.Fatalf("job %+v", got)
	}
	for _, p := range []string{src, tmp, orig} {
		if !exists(p) {
			t.Errorf("%s deleted", p)
		}
	}
	if p := x.filePath(fileID); p != src {
		t.Errorf("row %q", p)
	}
	if !strings.Contains(x.log.String(), "recover") {
		t.Errorf("no log line: %s", x.log)
	}
}

func TestWorkerChangedFileSkipped(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	fileID, src, j := x.film("pass")
	if err := os.Truncate(src, filmSize+1); err != nil {
		t.Fatal(err)
	}
	x.cycle()
	if got := x.job(j.ID); got.State != StateSkipped || got.Reason != "changed" {
		t.Fatalf("job %+v", got)
	}
	if x.encodes() != 0 {
		t.Errorf("encoded a changed file")
	}
	if p := x.filePath(fileID); p != src {
		t.Errorf("row %q", p)
	}
}

// An addon takes the file while it is being encoded: the swap does not
// happen and the encode is thrown away.
func TestWorkerRefBoundBeforeSwap(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	fileID, src, j := x.film("pass")
	var once sync.Once
	x.onBusy = func() {
		once.Do(func() { x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, fileID) })
	}
	x.cycle()
	if got := x.job(j.ID); got.State != StateSkipped || got.Reason != "addon" {
		t.Fatalf("job %+v", got)
	}
	if x.encodes() != 1 {
		t.Errorf("%d encodes", x.encodes())
	}
	x.untouched(fileID, src, j.ID)
	if exists(strings.TrimSuffix(src, ".mp4") + ".mkv") {
		t.Errorf("the encode took a place in the library")
	}
}

// Too little space: the job stays queued, the worker says why, once, and
// starts nothing.
func TestWorkerFreeFloorStopsOnce(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	x.free, x.total = uint64(filmSize), uint64(100*gib) // 10 GiB free: less than the film and 10 %
	_, _, j := x.film("pass")
	x.cycle()
	x.cycle()
	if got := x.job(j.ID); got.State != StateQueued {
		t.Fatalf("job %+v", got)
	}
	if x.encodes() != 0 {
		t.Errorf("encoded without space")
	}
	if p := x.w.Progress.Snapshot(); p.State != bgtask.StateFull {
		t.Errorf("state %q, want full", p.State)
	}
	if n := strings.Count(x.log.String(), "free space"); n != 1 {
		t.Errorf("%d log lines about space, want 1: %s", n, x.log)
	}
	// with space again the job runs
	x.free = 1 << 50
	x.cycle()
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("after space came back: %+v", got)
	}
}

// A result as big as the source is thrown away, even for a hand pick.
func TestWorkerNotSmallerDiscarded(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	x.encode(filmSize, 0, false)
	fileID, src, j := x.film("manual")
	x.cycle()
	if got := x.job(j.ID); got.State != StateSkipped || got.Reason != "not_worth" {
		t.Fatalf("job %+v", got)
	}
	if r := x.skipReason(fileID); r != "not_worth" {
		t.Errorf("skip %q", r)
	}
	x.untouched(fileID, src, j.ID)
}

// An automatic job must save the threshold.
func TestWorkerSavingBelowThreshold(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	x.encode(filmSize*90/100, 0, false)
	fileID, src, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateSkipped || got.Reason != "not_worth" {
		t.Fatalf("job %+v", got)
	}
	x.untouched(fileID, src, j.ID)
}

func TestWorkerHDRLostFails(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	yes := true
	x.probe.Video = &media.VideoStream{Index: 0, Codec: "h264", Width: 3840, Height: 2160, BitDepth: 10, PixFmt: "yuv420p10le",
		HDR: true, ColorTransfer: "smpte2084", HDRMastering: &yes}
	x.fakeFile("probe-src.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"h264","height":2160,"color_transfer":"smpte2084","color_primaries":"bt2020",
		 "side_data_list":[{"side_data_type":"Mastering display metadata"}]},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":2,"codec_type":"subtitle","codec_name":"mov_text","tags":{"language":"eng"}},
		{"index":3,"codec_type":"data","codec_name":"bin_data"}]}`)
	x.fakeFile("probe-part.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":2160,"color_transfer":"bt709","color_primaries":"bt709"},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`)
	fileID, src, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateFailed || got.Reason != "hdr_lost" {
		t.Fatalf("job %+v", got)
	}
	if r := x.skipReason(fileID); r != "failed" {
		t.Errorf("skip %q", r)
	}
	x.untouched(fileID, src, j.ID)
}

// HDR kept but the mastering metadata dropped is a loss too.
func TestWorkerHDRMasteringLostFails(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	yes := true
	x.probe.Video = &media.VideoStream{Index: 0, Codec: "h264", Width: 3840, Height: 2160, BitDepth: 10, PixFmt: "yuv420p10le",
		HDR: true, ColorTransfer: "smpte2084", HDRMastering: &yes}
	x.fakeFile("probe-src.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"h264","height":2160,"color_transfer":"smpte2084","color_primaries":"bt2020"},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":2,"codec_type":"subtitle","codec_name":"mov_text","tags":{"language":"eng"}},
		{"index":3,"codec_type":"data","codec_name":"bin_data"}]}`)
	x.fakeFile("probe-part.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":2160,"color_transfer":"smpte2084","color_primaries":"bt2020","pix_fmt":"yuv420p10le"},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`)
	_, _, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateFailed || got.Reason != "hdr_lost" {
		t.Fatalf("job %+v", got)
	}
	// with the metadata in the first frame it passes
	x.fakeFile("frames-part.json", `{"streams":[{}],"frames":[{"side_data_list":[{"side_data_type":"Mastering display metadata"}]}]}`)
	if err := x.svc.Retry(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	x.cycle()
	jobs, _ := x.svc.Store.InState(context.Background(), StateDone)
	if len(jobs) != 1 {
		t.Fatalf("retry not done: %s", x.log)
	}
}

// A result that is not the source (a stream lost, a decode error) fails.
func TestWorkerVerifyFails(t *testing.T) {
	cases := map[string]func(x *wfx){
		"stream lost": func(x *wfx) {
			x.fakeFile("probe-part.json", `{"format":{"duration":"7200.000"},"streams":[
				{"index":0,"codec_type":"video","codec_name":"hevc","height":1080},
				{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}}]}`)
		},
		"language changed": func(x *wfx) {
			x.fakeFile("probe-part.json", `{"format":{"duration":"7200.000"},"streams":[
				{"index":0,"codec_type":"video","codec_name":"hevc","height":1080},
				{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"eng"}},
				{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`)
		},
		"shorter": func(x *wfx) {
			x.fakeFile("probe-part.json", `{"format":{"duration":"7100.000"},"streams":[
				{"index":0,"codec_type":"video","codec_name":"hevc","height":1080},
				{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
				{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`)
		},
		"not hevc": func(x *wfx) {
			x.fakeFile("probe-part.json", `{"format":{"duration":"7200.000"},"streams":[
				{"index":0,"codec_type":"video","codec_name":"h264","height":1080},
				{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
				{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`)
		},
		"decode error": func(x *wfx) { x.fakeFile("decode-err", "[hevc] Invalid NAL unit size\n") },
		"ffmpeg fails": func(x *wfx) { x.encode(gib, 0, true) },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			x := newWfx(t)
			x.settings(nil)
			setup(x)
			fileID, src, j := x.film("pass")
			x.cycle()
			if got := x.job(j.ID); got.State != StateFailed {
				t.Fatalf("job %+v", got)
			}
			if r := x.skipReason(fileID); r != "failed" {
				t.Errorf("skip %q", r)
			}
			x.untouched(fileID, src, j.ID)
		})
	}
}

func TestWorkerKeepZeroDeletesOriginal(t *testing.T) {
	x := newWfx(t)
	x.settings(func(s *Settings) { s.KeepDays = 0 })
	fileID, src, j := x.film("pass")
	x.cycle()
	got := x.job(j.ID)
	if got.State != StateDone || got.OrigUntil != nil {
		t.Fatalf("job %+v", got)
	}
	if exists(origName(src, j.ID)) || exists(src) {
		t.Errorf("original still there")
	}
	out := strings.TrimSuffix(src, ".mp4") + ".mkv"
	if p := x.filePath(fileID); p != out || !exists(out) {
		t.Errorf("row %q", p)
	}
}

// With KeepDays 0 an original that cannot be deleted stays on the row as due,
// so the purge retries it and the totals do not count it as freed.
func TestWorkerKeepZeroFailedDeleteStaysDue(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root deletes from a read-only directory")
	}
	x := newWfx(t)
	x.settings(func(s *Settings) { s.KeepDays = 0 })
	_, _, j := x.film("pass")
	locked := filepath.Join(x.dir, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := origName(filepath.Join(locked, "Film.mp4"), j.ID)
	if err := os.WriteFile(orig, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	j.State, j.OrigPath = StateSwapping, orig
	j.SizeBefore = 10
	out := filepath.Join(x.dir, "Film.small")
	if err := os.WriteFile(out, []byte("four"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := x.svc.Store.Set(ctx, j); err != nil {
		t.Fatal(err)
	}
	x.w.done(ctx, j, 0, out)
	got := x.job(j.ID)
	if got.State != StateDone || got.OrigUntil == nil || got.OrigUntil.After(x.now) {
		t.Fatalf("after a failed delete: %+v", got)
	}
	saving := got.SizeBefore - got.SizeAfter
	if saving <= 0 {
		t.Fatalf("no saving to count: %+v", got)
	}
	if tot, _ := x.svc.Store.Totals(ctx); tot.Freed != 0 || tot.PendingSaving != saving {
		t.Errorf("totals count a kept original as freed: %+v", tot)
	}
	// the next purge, once the directory lets it, takes the original
	if err := os.Chmod(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := x.svc.Purge(ctx); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if exists(orig) {
		t.Error("the purge left the original")
	}
	if got := x.job(j.ID); got.OrigUntil != nil {
		t.Errorf("date not cleared: %+v", got)
	}
	if tot, _ := x.svc.Store.Totals(ctx); tot.Freed != saving || tot.PendingSaving != 0 {
		t.Errorf("totals after the purge: %+v", tot)
	}
}

// While someone plays, the encode is held stopped and the swap waits.
func TestWorkerPausesWhenBusy(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	x.encode(gib, 200*time.Millisecond, false)
	_, src, j := x.film("pass")
	x.busy.Store(true)
	done := make(chan struct{})
	go func() { x.cycle(); close(done) }()
	time.Sleep(time.Second)
	got := x.job(j.ID)
	if got.State != StateRunning {
		t.Fatalf("while busy: %+v", got)
	}
	// a 200 ms encode, held for a second: it has not written its result
	if fi, err := os.Stat(got.TmpPath); err == nil && fi.Size() > 0 {
		t.Errorf("the encode ran while busy")
	}
	if !exists(src) {
		t.Errorf("swapped while busy")
	}
	x.busy.Store(false)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not go on")
	}
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("after: %+v", got)
	}
}

// A running job asked to stop is cancelled and leaves nothing behind.
func TestWorkerAbort(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	x.encode(gib, 5*time.Second, false)
	fileID, src, j := x.film("pass")
	done := make(chan struct{})
	go func() { x.cycle(); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for x.job(j.ID).State != StateRunning && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	x.svc.Abort = x.w.Abort
	if err := x.svc.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("abort did not stop the encode")
	}
	if got := x.job(j.ID); got.State != StateCancelled {
		t.Fatalf("job %+v", got)
	}
	if r := x.skipReason(fileID); r != "cancelled" {
		t.Errorf("skip %q, want cancelled", r)
	}
	x.untouched(fileID, src, j.ID)
}

// A Revert waits for a swap in progress: the two never move the same
// file's names at once.
func TestRevertWaitsForSwap(t *testing.T) {
	x := newSvcFx(t)
	x.settings(nil)
	id, _ := x.video("a.mkv", gib, 10*time.Minute)
	if _, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{id}}, nil, "manual", false); err != nil {
		t.Fatal(err)
	}
	jobs, _ := x.svc.Store.InState(context.Background(), StateQueued)
	j := x.swap(jobs[0].ID, time.Hour)
	x.svc.swapMu.Lock()
	done := make(chan error, 1)
	go func() { done <- x.svc.Revert(context.Background(), j.ID) }()
	select {
	case err := <-done:
		t.Fatalf("revert ran during a swap: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	x.svc.swapMu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestProgressWriter(t *testing.T) {
	var got []int
	p := &progressWriter{durUs: 7200_000_000, set: func(pct int) { got = append(got, pct) }}
	p.Write([]byte("frame=1\nout_time_us=36000"))
	p.Write([]byte("00000\nout_time_us=N/A\nprogress=continue\nout_time_us=7200000000\n"))
	if len(got) != 2 || got[0] != 50 || got[1] != 100 {
		t.Fatalf("%v", got)
	}
}

// An encode slower than the estimate is measured when the window's end
// kills it: it waits for a window it fits, and one that fits none, or that
// was killed maxWindowKills times, is skipped instead of taking every
// night's window.
func TestWorkerSlowEncodeNotRetriedForever(t *testing.T) {
	setup := func(t *testing.T, durUs int64, kills int) (*wfx, int64, Job) {
		x := newWfx(t)
		x.settings(func(s *Settings) {
			s.Schedule = Schedule{Mode: "windows", Windows: []Window{{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "01:00", To: "04:00"}}}
		})
		// 1.5 s left; the 8 s film is estimated at 1 s
		x.now = time.Date(2026, 11, 30, 3, 59, 58, 500e6, time.Local)
		x.probe.DurationMs = 8000
		x.encode(gib, 6*time.Second, false)
		b, _ := json.Marshal(map[string]any{"size": gib, "sleepMs": 6000, "durUs": durUs})
		x.fakeFile("encode.json", string(b))
		fileID, _, j := x.film("pass")
		if kills > 0 {
			x.exec(`UPDATE optimize_jobs SET kills=? WHERE id=?`, kills, j.ID)
		}
		return x, fileID, j
	}
	t.Run("measured, waits for a window it fits", func(t *testing.T) {
		// 8 s of film in 6 s: some 6 s of encoding, more than is left
		x, _, j := setup(t, 8_000_000, 0)
		x.cycle()
		got := x.job(j.ID)
		if got.State != StateQueued || got.Kills != 1 || got.EncodeMs <= 1500 {
			t.Fatalf("job %+v", got)
		}
		x.cycle()
		if n := x.encodes(); n != 1 {
			t.Errorf("%d encodes: the measured time should keep it out of what is left", n)
		}
	})
	t.Run("longer than any window", func(t *testing.T) {
		// a few microseconds of film in over a second: hours of encoding
		x, fileID, j := setup(t, 20, 0)
		x.cycle()
		got := x.job(j.ID)
		if got.State != StateSkipped || got.Reason != "window_too_short" || got.EncodeMs <= (3*time.Hour).Milliseconds() {
			t.Fatalf("job %+v", got)
		}
		if r := x.skipReason(fileID); r != "window_too_short" {
			t.Errorf("skip %q", r)
		}
	})
	t.Run("killed too often", func(t *testing.T) {
		// no progress at all, so nothing is measured; the third kill ends it
		x, fileID, j := setup(t, 0, maxWindowKills-1)
		x.cycle()
		got := x.job(j.ID)
		if got.State != StateSkipped || got.Reason != "window_too_short" || got.Kills != maxWindowKills {
			t.Fatalf("job %+v", got)
		}
		if r := x.skipReason(fileID); r != "window_too_short" {
			t.Errorf("skip %q", r)
		}
	})
}

// A cancelled auto job stays cancelled: the next auto run does not queue
// the file again, while a hand pick still can.
func TestCancelledAutoJobNotRequeued(t *testing.T) {
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(func(s *Settings) { s.Auto = true })
	id, _ := x.video("new.mkv", gib, 10*time.Minute) // added after the switch
	if err := x.svc.AutoEnqueue(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	if len(jobs) != 1 || jobs[0].Source != "auto" {
		t.Fatalf("queued %+v", jobs)
	}
	if err := x.svc.Cancel(ctx, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := x.svc.AutoEnqueue(ctx); err != nil {
		t.Fatal(err)
	}
	if q, _ := x.svc.Store.InState(ctx, StateQueued); len(q) != 0 {
		t.Fatalf("queued again: %+v", q)
	}
	if n, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "manual", false); err != nil || n != 1 {
		t.Fatalf("hand pick %d %v", n, err)
	}
}

// A FLAC track becomes an MP3 in its place: the same file row, the track
// still on it, the cover kept, the original set aside.
func TestWorkerAudioJob(t *testing.T) {
	x := newWfx(t)
	x.settings(func(s *Settings) { s.Video.HEVC = false; s.Music.Lossless = true })
	item := x.item("track", 0)
	fileID, src := x.file(item, "Song.flac")
	x.track(item, fileID, 0)
	const size = 40 << 20
	if err := os.Truncate(src, size); err != nil {
		t.Fatal(err)
	}
	x.probe = media.ProbeResult{Container: "flac", DurationMs: 240_000,
		Audio: []media.AudioStream{{Index: 0, Codec: "flac", Channels: 2, SampleRate: 96000, Lang: "eng"}}}
	raw, _ := json.Marshal(x.probe)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, string(raw), fileID)
	x.fakeFile("probe-src.json", `{"format":{"duration":"240.000"},"streams":[
		{"index":0,"codec_type":"audio","codec_name":"flac","tags":{"language":"eng"}},
		{"index":1,"codec_type":"video","codec_name":"mjpeg"}]}`)
	x.fakeFile("probe-part.json", `{"format":{"duration":"240.050"},"streams":[
		{"index":0,"codec_type":"audio","codec_name":"mp3"},
		{"index":1,"codec_type":"video","codec_name":"mjpeg"}]}`)
	x.encode(9<<20, 0, false)
	if n, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{fileID}}, nil, "pass", false); err != nil || n != 1 {
		t.Fatalf("enqueue %d %v", n, err)
	}
	jobs, _ := x.svc.Store.InState(context.Background(), StateQueued)
	x.cycle()
	got := x.job(jobs[0].ID)
	out := strings.TrimSuffix(src, ".flac") + ".mp3"
	if got.State != StateDone || got.OutPath != out || got.SizeAfter != 9<<20 {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	if p := x.filePath(fileID); p != out {
		t.Errorf("row %q, want %q", p, out)
	}
	var tracks int
	x.db.QueryRow(`SELECT COUNT(*) FROM tracks WHERE file_id=?`, fileID).Scan(&tracks)
	if tracks != 1 {
		t.Errorf("%d tracks on the file", tracks)
	}
	if fi, err := os.Stat(origName(src, got.ID)); err != nil || fi.Size() != size {
		t.Errorf("original: %v %v", fi, err)
	}
	var enc string
	for _, r := range x.runs() {
		if strings.HasPrefix(r, "ffmpeg") && !strings.Contains(r, "-f null") {
			enc = r
		}
	}
	for _, want := range []string{"libmp3lame", "-b:a 320k", "-ar 48000", "-f mp3"} {
		if !strings.Contains(enc, want) {
			t.Errorf("encode %q lacks %q", enc, want)
		}
	}
	x.noTemp()
}

// The cover lost in the MP3 is a failed check.
func TestWorkerAudioCoverLostFails(t *testing.T) {
	x := newWfx(t)
	x.settings(func(s *Settings) { s.Video.HEVC = false; s.Music.Lossless = true })
	item := x.item("track", 0)
	fileID, src := x.file(item, "Song.flac")
	x.track(item, fileID, 0)
	os.Truncate(src, 40<<20)
	x.probe = media.ProbeResult{Container: "flac", DurationMs: 240_000,
		Audio: []media.AudioStream{{Index: 0, Codec: "flac", Channels: 2, SampleRate: 44100}}}
	raw, _ := json.Marshal(x.probe)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, string(raw), fileID)
	x.fakeFile("probe-src.json", `{"format":{"duration":"240.000"},"streams":[
		{"index":0,"codec_type":"audio","codec_name":"flac"},{"index":1,"codec_type":"video","codec_name":"mjpeg"}]}`)
	x.fakeFile("probe-part.json", `{"format":{"duration":"240.000"},"streams":[{"index":0,"codec_type":"audio","codec_name":"mp3"}]}`)
	x.encode(9<<20, 0, false)
	x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{fileID}}, nil, "pass", false)
	jobs, _ := x.svc.Store.InState(context.Background(), StateQueued)
	x.cycle()
	if got := x.job(jobs[0].ID); got.State != StateFailed || got.Reason != "verify" {
		t.Fatalf("job %+v", got)
	}
	if p := x.filePath(fileID); p != src || !exists(src) {
		t.Errorf("source moved: %q", p)
	}
}

// A 10-bit source that comes out 8-bit fails, HDR or not.
func TestWorkerTenBitLostFails(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	x.probe.Video = &media.VideoStream{Index: 0, Codec: "h264", Width: 1920, Height: 1080, BitDepth: 10, PixFmt: "yuv420p10le"}
	x.fakeFile("probe-part.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":1080,"pix_fmt":"yuv420p"},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`)
	fileID, src, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateFailed || got.Reason != "verify" {
		t.Fatalf("job %+v", got)
	}
	x.untouched(fileID, src, j.ID)
}

// HDR whose transfer both readings miss is not taken for kept: the fresh
// probe saw PQ.
func TestWorkerHDRUnreadTransferFails(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	x.probe.Video = &media.VideoStream{Index: 0, Codec: "h264", Width: 3840, Height: 2160, BitDepth: 10, PixFmt: "yuv420p10le",
		HDR: true, ColorTransfer: "smpte2084"}
	x.fakeFile("probe-src.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"h264","height":2160,"pix_fmt":"yuv420p10le"},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":2,"codec_type":"subtitle","codec_name":"mov_text","tags":{"language":"eng"}},
		{"index":3,"codec_type":"data","codec_name":"bin_data"}]}`)
	x.fakeFile("probe-part.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":2160,"pix_fmt":"yuv420p10le"},
		{"index":1,"codec_type":"audio","codec_name":"aac","tags":{"language":"rus"}},
		{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`)
	fileID, src, j := x.film("pass")
	x.cycle()
	if got := x.job(j.ID); got.State != StateFailed || got.Reason != "hdr_lost" {
		t.Fatalf("job %+v", got)
	}
	x.untouched(fileID, src, j.ID)
}

// Playback that starts while the worker waits for the swap lock (a Revert
// holds it) is waited for once the lock is taken.
func TestWorkerBusyRecheckedUnderSwapLock(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	_, src, j := x.film("pass")
	x.svc.swapMu.Lock()
	done := make(chan struct{})
	go func() { x.cycle(); close(done) }()
	// the encode and the checks end; the worker waits for the lock
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(x.log.String(), "optimize: encoded") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	x.busy.Store(true)
	x.svc.swapMu.Unlock()
	time.Sleep(300 * time.Millisecond)
	if !exists(src) || x.job(j.ID).State == StateDone {
		t.Fatalf("swapped while busy: %+v", x.job(j.ID))
	}
	x.busy.Store(false)
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the worker did not go on")
	}
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v", got)
	}
}

// A failed recovery remembers the file: no new job is queued for it while
// the leftovers are there.
func TestWorkerRecoverFailedSkips(t *testing.T) {
	x := newWfx(t)
	x.settings(nil)
	fileID, src, j := x.film("pass")
	out := strings.TrimSuffix(src, ".mp4") + ".mkv"
	tmp, orig := partName(out, j.ID), origName(src, j.ID)
	os.WriteFile(orig, []byte("orig"), 0o644)
	os.WriteFile(tmp, []byte("encoded"), 0o644)
	j.State, j.TmpPath, j.OutPath, j.OrigPath = StateSwapping, tmp, out, orig
	x.svc.Store.Set(context.Background(), j)
	if err := x.w.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := x.skipReason(fileID); r != "failed" {
		t.Errorf("skip %q", r)
	}
	if n, _ := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{fileID}}, nil, "pass", false); n != 0 {
		t.Errorf("queued again")
	}
}

// An ALAC .m4a with a language on its stream: the MP3 cannot carry one, and
// the check does not ask for it.
func TestWorkerAudioALACStreamLanguage(t *testing.T) {
	x := newWfx(t)
	x.settings(func(s *Settings) { s.Video.HEVC = false; s.Music.Lossless = true })
	item := x.item("track", 0)
	fileID, src := x.file(item, "Song.m4a")
	x.track(item, fileID, 0)
	os.Truncate(src, 40<<20)
	x.probe = media.ProbeResult{Container: "mp4", DurationMs: 240_000,
		Audio: []media.AudioStream{{Index: 0, Codec: "alac", Channels: 2, SampleRate: 44100, Lang: "eng"}}}
	raw, _ := json.Marshal(x.probe)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, string(raw), fileID)
	x.fakeFile("probe-src.json", `{"format":{"duration":"240.000"},"streams":[
		{"index":0,"codec_type":"audio","codec_name":"alac","tags":{"language":"eng"}}]}`)
	x.fakeFile("probe-part.json", `{"format":{"duration":"240.030"},"streams":[{"index":0,"codec_type":"audio","codec_name":"mp3"}]}`)
	x.encode(9<<20, 0, false)
	if n, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{fileID}}, nil, "pass", false); err != nil || n != 1 {
		t.Fatalf("enqueue %d %v", n, err)
	}
	jobs, _ := x.svc.Store.InState(context.Background(), StateQueued)
	x.cycle()
	got := x.job(jobs[0].ID)
	if out := strings.TrimSuffix(src, ".m4a") + ".mp3"; got.State != StateDone || x.filePath(fileID) != out {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	if r := x.skipReason(fileID); r != "" {
		t.Errorf("skip %q", r)
	}
}
