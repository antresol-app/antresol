package optimize

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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
//	packets-src.txt, packets-part.txt  ffprobe -show_entries packet=pts: the video packets' pts, one a line (default: none)
//	<one of those four>.sleep          how long that ffprobe takes, ms
//	encode.json                        {"size": bytes, "sleepMs": ms, "fail": bool, "durUs": µs,
//	                                   "moves": the progress figures that change (default: all),
//	                                   "stillTime": what out_time_us says when it does not
//	                                   (default 1000000; the others say 0)}
//	decode-err                         what a decode check prints on stderr
//	decode-sleep                       how long a decode check takes, ms
//	trace-part.txt, trace-repaired.txt the trace_headers output of the encode before / after
//	                                   a repair of its HEVC headers (default: none in-band)
//	repair-fail                        the repair's writer fails
//	repair-sleep                       how long the repair's reader takes, ms
//	probe-repaired.json, frames-repaired.json  the ffprobes of the encode once repaired
//	                                   (default: the -part ones)
//	repaired                           the repair ran (written by the fake)
//	step                               how far the encode is (written by the fake)
//	runs                               every command line, one per line (written by the fake)
//
// The probes before a picture's encode (probe.go):
//
//	packets-q.txt                      the source's packet list (PacketArgs; default: one
//	                                   packet halfway through FAKE_DUR_MS of nine tenths of
//	                                   the source's size)
//	luma.txt                           the keyframe luma (LumaArgs's stderr; default: none)
//	probe-size.txt                     the decoded size of a probe encode (default FAKE_SIZE,
//	                                   the source's)
//	probe-bytes.json                   {"<value>": bytes} of a probe encode (default 400000)
//	scores.json                        {"<value>": {"ssim": s, "lift": l}} of a probe's
//	                                   measurement (default: SSIM .99, lift .99)
//	lift-fail                          the lift measurement fails
//	probe-sleep                        how long a probe encode takes, ms
//	probing                            a probe encode is running (written by the fake)
//	concurrent                         how many probe encodes ran when each started, one a
//	                                   line (written by the fake)
//
// The check of an encoded picture (verifyPicture) asks the same of the encode:
//
//	packets-q-part.txt                 the encode's packet list (default as packets-q.txt's,
//	                                   of the encode's size)
//	part-size.txt                      the decoded size of the encode (default FAKE_SIZE)
//	scores.json "result"               the encode's measurement (default: SSIM .99, lift .99)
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
	if fakeProbes(name, rest, dir) {
		os.Exit(0)
	}
	switch name {
	case "ffprobe":
		if strings.Contains(strings.Join(rest, " "), "-show_entries packet=pts") {
			// the packet timestamps of the check's scan, one a line (no file: none)
			b, _ := os.ReadFile(filepath.Join(dir, "packets-"+which+".txt"))
			os.Stdout.Write(b)
			os.Exit(0)
		}
		file := "probe-" + which + ".json"
		if strings.Contains(strings.Join(rest, " "), "-show_frames") {
			file = "frames-" + which + ".json"
		}
		if which == "part" {
			// the repaired encode may answer otherwise
			if _, err := os.Stat(filepath.Join(dir, "repaired")); err == nil {
				if r := strings.Replace(file, "-part", "-repaired", 1); exists(filepath.Join(dir, r)) {
					file = r
				}
			}
		}
		ms, _ := os.ReadFile(filepath.Join(dir, file+".sleep"))
		if n, _ := strconv.Atoi(string(ms)); n > 0 {
			time.Sleep(time.Duration(n) * time.Millisecond)
		}
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			b = []byte(`{"streams":[{}],"frames":[{}]}`)
		}
		os.Stdout.Write(b)
		os.Exit(0)
	case "ffmpeg":
		joined := strings.Join(rest, " ")
		if strings.Contains(joined, "trace_headers") {
			// the stored and in-band parameter sets of the encode (none
			// in-band by default), another answer once the repair ran
			file := "trace-part.txt"
			if _, err := os.Stat(filepath.Join(dir, "repaired")); err == nil {
				file = "trace-repaired.txt"
			}
			b, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				b = []byte("[trace_headers @ 0x1] Extradata\n")
			}
			os.Stderr.Write(b)
			os.Exit(0)
		}
		if in == "pipe:1" {
			// the repair's writer
			if _, err := os.Stat(filepath.Join(dir, "repair-fail")); err == nil {
				fmt.Fprintln(os.Stderr, "writer failed")
				os.Exit(1)
			}
			fmt.Print("mpegts")
			os.Exit(0)
		}
		if strings.Contains(joined, "-i pipe:0") {
			// the repair's reader: the encode (its second input) copied
			io.ReadAll(os.Stdin)
			if ms, err := os.ReadFile(filepath.Join(dir, "repair-sleep")); err == nil {
				n, _ := strconv.Atoi(string(ms))
				time.Sleep(time.Duration(n) * time.Millisecond)
			}
			var from string
			for i := len(rest) - 2; i >= 0; i-- {
				if rest[i] == "-i" {
					from = strings.TrimPrefix(rest[i+1], "file:")
					break
				}
			}
			fi, err := os.Stat(from)
			if err != nil {
				os.Exit(2)
			}
			os.WriteFile(in, []byte("repaired"), 0o644)
			os.Truncate(in, fi.Size())
			os.WriteFile(filepath.Join(dir, "repaired"), nil, 0o644)
			os.Exit(0)
		}
		if strings.Contains(joined, "-f null") {
			ms, _ := os.ReadFile(filepath.Join(dir, "decode-sleep"))
			if n, _ := strconv.Atoi(string(ms)); n > 0 {
				time.Sleep(time.Duration(n) * time.Millisecond)
			}
			b, _ := os.ReadFile(filepath.Join(dir, "decode-err"))
			os.Stderr.Write(b)
			os.Exit(0)
		}
		var enc struct {
			Size      int64    `json:"size"`
			SleepMs   int      `json:"sleepMs"`
			Fail      bool     `json:"fail"`
			DurUs     int64    `json:"durUs"`
			Moves     []string `json:"moves"`
			StillTime string   `json:"stillTime"`
		}
		b, _ := os.ReadFile(filepath.Join(dir, "encode.json"))
		json.Unmarshal(b, &enc)
		if enc.StillTime == "" {
			enc.StillTime = "1000000"
		}
		steps := max(4, enc.SleepMs/100)
		for i := 1; i <= steps; i++ {
			time.Sleep(time.Duration(enc.SleepMs/steps) * time.Millisecond)
			// a figure that does not move says the same every time
			figure := func(name string, now int64, still string) string {
				if enc.Moves == nil || slices.Contains(enc.Moves, name) {
					return strconv.FormatInt(now, 10)
				}
				return still
			}
			fmt.Printf("frame=%s\ntotal_size=%s\nout_time_us=%s\nprogress=continue\n", figure("frame", int64(i), "0"),
				figure("total_size", int64(i)*1000, "0"), figure("out_time_us", enc.DurUs*int64(i)/int64(steps), enc.StillTime))
			os.WriteFile(filepath.Join(dir, "step"), []byte(strconv.Itoa(i)), 0o644)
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

// probeValue is the quality parameter (kbit/s for a bit rate) of a probe
// encode's command line.
func probeValue(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-crf:0", "-qp:0", "-q:0", "-global_quality:0":
			return args[i+1]
		case "-b:0":
			n, _ := strconv.ParseInt(args[i+1], 10, 64)
			return strconv.FormatInt(n/1000, 10)
		}
	}
	return "?"
}

// fakeProbes answers the commands of the probes (see TestOptimizeHelperProcess);
// false for any other command.
func fakeProbes(name string, rest []string, dir string) bool {
	joined := strings.Join(rest, " ")
	in := rest[len(rest)-1]
	read := func(file, def string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			return []byte(def)
		}
		return b
	}
	// the value a probe encode was made at, which it wrote in its file
	valueOf := func(path string) string {
		b, _ := os.ReadFile(strings.TrimPrefix(path, "file:"))
		return strings.TrimPrefix(string(b), "q=")
	}
	switch {
	case name == "ffprobe" && strings.Contains(joined, "packet=pts_time,dts_time,size"):
		// by default nine tenths of the source in one window: one window to
		// probe, and what the probes save is most of the file
		var size int64
		if fi, err := os.Stat(strings.TrimPrefix(in, "file:")); err == nil {
			size = fi.Size()
		}
		durMs, _ := strconv.ParseInt(os.Getenv("FAKE_DUR_MS"), 10, 64)
		at := float64(durMs) / 2000
		file := "packets-q.txt"
		if strings.Contains(in, ".optimize-") {
			file = "packets-q-part.txt"
		}
		os.Stdout.Write(read(file, fmt.Sprintf("%f,%f,%d,\n0.000000\n", at, at, size*9/10)))
	case name == "ffprobe" && strings.Contains(joined, "frame=width,height"):
		file := "probe-size.txt"
		if strings.Contains(in, ".optimize-") {
			file = "part-size.txt"
		}
		os.Stdout.Write(read(file, os.Getenv("FAKE_SIZE")+"\n"))
	case name == "ffprobe" && strings.Contains(joined, "packet=size") && strings.Contains(in, probeMarker):
		var sizes map[string]int64
		json.Unmarshal(read("probe-bytes.json", "{}"), &sizes)
		n, ok := sizes[valueOf(in)]
		if !ok {
			n = 400000
		}
		fmt.Printf("%d\n", n)
	case name == "ffmpeg" && in == "-filters": // by default an ffmpeg 6.1, without xpsnr
		os.Stdout.Write(read("filters.txt", ""))
	case name == "ffmpeg" && strings.Contains(joined, "-skip_frame nokey"):
		os.Stderr.Write(read("luma.txt", ""))
	case name == "ffmpeg" && strings.Contains(joined, "-filter_complex") && strings.Contains(joined, "stats_file="):
		if strings.Contains(joined, "xpsnr") && !strings.Contains(string(read("filters.txt", "")), "xpsnr") {
			fmt.Fprintln(os.Stderr, "No such filter: 'xpsnr'")
			os.Exit(8)
		}
		// a measurement: the second input is the probe encode
		var dist string
		for i, n := 0, 0; i+1 < len(rest); i++ {
			if rest[i] == "-i" {
				if n++; n == 2 {
					dist = rest[i+1]
				}
			}
		}
		var scores map[string]struct{ SSIM, Lift float64 }
		json.Unmarshal(read("scores.json", "{}"), &scores)
		key := "result" // the encode itself, too big to read
		if !strings.Contains(dist, ".optimize-") {
			key = valueOf(dist)
		}
		sc, ok := scores[key]
		if !ok {
			sc.SSIM, sc.Lift = .99, .99
		}
		for _, m := range regexp.MustCompile(`stats_file=([^\[;]+)\[`).FindAllStringSubmatch(joined, -1) {
			path := strings.ReplaceAll(m[1], `\\`, "")
			v := sc.SSIM
			if strings.HasSuffix(path, media.MeasureLiftLog) {
				if exists(filepath.Join(dir, "lift-fail")) {
					fmt.Fprintln(os.Stderr, "lift failed")
					os.Exit(1)
				}
				v = sc.Lift
			}
			// one frame: the fake windows hold one packet each, and the
			// probe encode one (checkFrames)
			var b strings.Builder
			fmt.Fprintf(&b, "n:1 Y:%f U:%f V:%f All:%f (20.0)\n", v, v, v, v)
			os.WriteFile(path, []byte(b.String()), 0o644)
		}
	case name == "ffmpeg" && strings.Contains(in, probeMarker):
		os.WriteFile(filepath.Join(dir, "probing"), nil, 0o644)
		// how many probe encodes run at once: each marks itself while it
		// runs and notes how many marks it saw
		mark := filepath.Join(dir, fmt.Sprintf("active-%d", os.Getpid()))
		os.WriteFile(mark, nil, 0o644)
		seen, _ := filepath.Glob(filepath.Join(dir, "active-*"))
		if f, err := os.OpenFile(filepath.Join(dir, "concurrent"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintln(f, len(seen))
			f.Close()
		}
		if ms, err := os.ReadFile(filepath.Join(dir, "probe-sleep")); err == nil {
			n, _ := strconv.Atoi(string(ms))
			time.Sleep(time.Duration(n) * time.Millisecond)
		}
		os.Remove(mark)
		os.WriteFile(in, []byte("q="+probeValue(rest)), 0o644)
	default:
		return false
	}
	return true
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
	now    atomic.Pointer[time.Time]
	free   uint64
	total  uint64
	busy   atomic.Bool
	onBusy func()
}

const filmSize = 10 * gib

// statsDir is a temp folder whose path does not carry the test's name, which
// t.TempDir's does: the path goes into an ffmpeg filter, and the fake ffmpeg
// reads it back out of one.
func statsDir(t *testing.T) string {
	dir, err := os.MkdirTemp("", "stats")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newWfx(t *testing.T) *wfx {
	x := &wfx{svcFx: newSvcFx(t), fake: t.TempDir(), log: &syncBuf{}, free: 1 << 50, total: 1 << 50}
	x.setNow(t0)
	x.w = &Worker{
		Svc: x.svc, FFmpeg: "ffmpeg", FFprobe: "ffprobe",
		// its own: the worker removes a job's old measurement folders from here,
		// and every test's job is number 1
		TmpDir: statsDir(t),
		Log:    slog.New(slog.NewTextHandler(x.log, nil)),
		Now:    x.clock,
		Busy: func() bool {
			if x.onBusy != nil {
				x.onBusy()
			}
			return x.busy.Load()
		},
		Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestOptimizeHelperProcess$", "--", name}, args...)...)
			// no second of the race detector's wait at every exit of the fake:
			// the tests measure what a check or an encode takes
			cmd.Env = append(os.Environ(), "GO_WANT_OPTIMIZE_HELPER=1", "FAKE_DIR="+x.fake, "GORACE=atexit_sleep_ms=0",
				fmt.Sprintf("FAKE_DUR_MS=%d", x.probe.DurationMs))
			if v := x.probe.Video; v != nil {
				// the probes' default answers: a probe encode as big as the source
				cmd.Env = append(cmd.Env, fmt.Sprintf("FAKE_SIZE=%d,%d", v.Width, v.Height))
			}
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

func (x *wfx) clock() time.Time     { return *x.now.Load() }
func (x *wfx) setNow(now time.Time) { x.now.Store(&now) }

func (x *wfx) fakePath(name string) string { return filepath.Join(x.fake, name) }

func (x *wfx) fakeFile(name, body string) {
	x.t.Helper()
	if err := os.WriteFile(x.fakePath(name), []byte(body), 0o644); err != nil {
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
		if strings.HasPrefix(r, "ffmpeg") && !strings.Contains(r, "-f null") && !strings.Contains(r, "-f mpegts") &&
			!strings.Contains(r, probeMarker) && !strings.HasSuffix(r, "-filters") {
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
	t.Parallel()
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
		if strings.Contains(r, "-f null") && !strings.Contains(r, "trace_headers") && !strings.Contains(r, "-filter_complex") && strings.Contains(r, partName(out, j.ID)) {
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

func TestWorkerRecoverRunning(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	// the skip row keeps the real reason: the list of left-out files says it
	if r := x.skipReason(fileID); r != "hdr_lost" {
		t.Errorf("skip %q", r)
	}
	x.untouched(fileID, src, j.ID)
}

// hdr makes the film an HDR10 one with mastering metadata, whose encode's
// container says nothing of that metadata: the first frame is asked.
func (x *wfx) hdr() {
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
}

// HDR kept but the mastering metadata dropped is a loss too.
func TestWorkerHDRMasteringLostFails(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.hdr()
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

// A result that is not the source (a stream lost, a decode error) fails,
// and its skip row says why: the check ("verify") or the encoder ("ffmpeg").
func TestWorkerVerifyFails(t *testing.T) {
	t.Parallel()
	why := map[string]string{"ffmpeg fails": "ffmpeg"}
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
			want := cmp.Or(why[name], "verify")
			if r := x.skipReason(fileID); r != want {
				t.Errorf("skip %q, want %q", r, want)
			}
			x.untouched(fileID, src, j.ID)
		})
	}
}

func TestWorkerKeepZeroDeletesOriginal(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	if got.State != StateDone || got.OrigUntil == nil || got.OrigUntil.After(x.clock()) {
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

// A running job asked to stop is cancelled and leaves nothing behind.
func TestWorkerAbort(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	var got []int
	p := &progressWriter{durUs: 7200_000_000, set: func(pct int) { got = append(got, pct) }}
	p.Write([]byte("frame=1\nout_time_us=36000"))
	p.Write([]byte("00000\nprogress=continue\nframe=2\nout_time_us=7200000000\nprogress=end\n"))
	if len(got) != 2 || got[0] != 50 || got[1] != 100 {
		t.Fatalf("%v", got)
	}
}

// How far an encode has come is its media time while that goes on; where the
// time stands still or says nothing while the encode goes on (ffmpeg 7.1
// behind a sparse subtitle track), the frames at the source's rate; and
// without a rate, not known. The percentage says the same.
func TestProgressWriterReached(t *testing.T) {
	t.Parallel()
	type step struct {
		frame, size, time string
		reached           int64 // µs; -1: further, but not known how far
		pct               int   // -1: nothing new is said
	}
	// a film of 100 s
	for name, c := range map[string]struct {
		rate  float64
		steps []step
	}{
		"the time goes on": {25, []step{
			{"0", "N/A", "N/A", 0, -1},
			{"250", "1000", "10000000", 10_000_000, 10},
			{"500", "2000", "19900000", 19_900_000, 19},
		}},
		"the time stands still": {25, []step{
			{"250", "1000", "2000000", 2_000_000, 2},
			{"1250", "2000", "2000000", 50_000_000, 50},
			{"1250", "2000", "2000000", 50_000_000, 50}, // nothing moves: as before
			{"1300", "3000", "52000000", 52_000_000, 52},
		}},
		"no time at all": {25, []step{
			{"250", "N/A", "N/A", 10_000_000, 10},
			{"500", "1000", "0", 20_000_000, 20},
		}},
		"no more than the film": {25, []step{{"9000", "1000", "N/A", 100_000_000, 100}}},
		"the time stands still, no rate": {0, []step{
			{"250", "1000", "2000000", 2_000_000, 2},
			{"1250", "2000", "2000000", -1, -1},
			{"1250", "2000", "2000000", -1, -1},
			{"1300", "3000", "52000000", 52_000_000, 52},
		}},
		"no time, no rate": {0, []step{{"250", "1000", "N/A", -1, -1}}},
		// the frames counted are a cover picture's, copied: one, for good
		"the time stands still behind a cover": {25, []step{
			{"1", "1000", "2000000", 2_000_000, 2},
			{"1", "900000", "2000000", -1, -1},
		}},
		"music": {0, []step{
			{"", "1000", "40000000", 40_000_000, 40},
			{"", "2000", "60000000", 60_000_000, 60},
		}},
		"nothing happens": {25, []step{
			{"0", "0", "0", 0, -1},
			{"0", "0", "0", 0, -1},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			pct := -1
			p := &progressWriter{durUs: 100_000_000, rate: c.rate, set: func(n int) { pct = n }}
			for i, s := range c.steps {
				report := "total_size=" + s.size + "\nout_time_us=" + s.time + "\nprogress=continue\n"
				if s.frame != "" {
					report = "frame=" + s.frame + "\n" + report
				}
				pct = -1
				p.Write([]byte(report))
				if got := p.reached.Load(); got != s.reached || pct != s.pct {
					t.Fatalf("report %d: reached %d (%d %%), want %d (%d %%)", i, got, pct, s.reached, s.pct)
				}
			}
		})
	}
}

// An encode gets somewhere whenever its frame count, its size or its time
// changes; nothing else ffmpeg reports says so (its speed falls while it
// hangs).
func TestProgressWriterMoves(t *testing.T) {
	t.Parallel()
	p := &progressWriter{}
	for _, c := range []struct {
		report string
		moved  bool
	}{
		{"frame=0\ntotal_size=N/A\nout_time_us=N/A\n", true},
		{"frame=0\ntotal_size=N/A\nout_time_us=N/A\nspeed=0.5x\n", false},
		{"frame=1\ntotal_size=N/A\nout_time_us=N/A\n", true},
		{"frame=1\ntotal_size=48\nout_time_us=N/A\n", true},
		{"frame=1\ntotal_size=48\nout_time_us=40000\n", true},
		{"frame=1\nfps=0.1\nbitrate=1k\ntotal_size=48\nout_time_us=40000\ndup_frames=3\nspeed=0.1x\nprogress=continue\n", false},
		{"frame=1\r\ntotal_size=48\r\nout_time_us=40000\r\n", false},
	} {
		before := p.moves.Load()
		p.Write([]byte(c.report))
		if got := p.moves.Load() != before; got != c.moved {
			t.Errorf("%q: moved %v, want %v", c.report, got, c.moved)
		}
	}
}

// A cancelled auto job stays cancelled: the next auto run does not queue
// the file again, while a hand pick still can.
func TestCancelledAutoJobNotRequeued(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	// a music file's packets are not looked at for timestamps shared by video
	// frames: these would fail a video's check
	x.fakeFile("packets-part.txt", "0\n0\n")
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	if r := x.skipReason(fileID); r != "recover" {
		t.Errorf("skip %q", r)
	}
	if n, _ := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{fileID}}, nil, "pass", false); n != 0 {
		t.Errorf("queued again")
	}
}

// An ALAC .m4a with a language on its stream: the MP3 cannot carry one, and
// the check does not ask for it.
func TestWorkerAudioALACStreamLanguage(t *testing.T) {
	t.Parallel()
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

// Running says which job is being encoded and how far it is, for the page
// that shows the queue.
func TestWorkerRunning(t *testing.T) {
	t.Parallel()
	w := &Worker{}
	if id, pct := w.Running(); id != 0 || pct != 0 {
		t.Errorf("idle: %d %d", id, pct)
	}
	w.setEncodePct(7, "A film", 42) // no job is running
	if id, pct := w.Running(); id != 0 || pct != 0 {
		t.Errorf("no job is current: %d %d", id, pct)
	}
	w.startRun(7, func(error) {}, 1)
	w.setEncodePct(7, "A film", 42)
	if id, pct := w.Running(); id != 7 || pct != 42 {
		t.Errorf("running: %d %d", id, pct)
	}
	if p := w.Progress.Snapshot(); p.NowPercent != 42 {
		t.Errorf("the tracker: %+v", p)
	}
	// a second job: Running names the first, Runs both in their order
	w.startRun(9, func(error) {}, 1)
	w.setEncodePct(9, "Another", 10)
	if id, pct := w.Running(); id != 7 || pct != 42 {
		t.Errorf("two running: %d %d", id, pct)
	}
	if r := w.Runs(); len(r) != 2 || r[0].JobID != 7 || r[1].JobID != 9 || r[1].Percent != 10 {
		t.Errorf("runs %+v", r)
	}
	w.endRun(7)
	if id, pct := w.Running(); id != 9 || pct != 10 {
		t.Errorf("the second left: %d %d", id, pct)
	}
	w.endRun(9)
	if id, pct := w.Running(); id != 0 || pct != 0 {
		t.Errorf("over: %d %d", id, pct)
	}
}

// Phase says the stage of the running job and how far it is: the encode's is
// the encode's progress, the others their own; a stage left does not take a
// late figure, and the job's end clears it.
func TestWorkerPhase(t *testing.T) {
	t.Parallel()
	w := &Worker{}
	if id, ph, pct := w.Phase(); id != 0 || ph != "" || pct != 0 {
		t.Errorf("idle: %d %q %d", id, ph, pct)
	}
	w.startRun(7, func(error) {}, 1)
	if id, ph, pct := w.Phase(); id != 7 || ph != "" || pct != 0 {
		t.Errorf("no stage yet: %d %q %d", id, ph, pct)
	}
	w.setPhase(7, PhaseScan)
	w.setPhasePct(7, PhaseScan, 30)
	if _, ph, pct := w.Phase(); ph != PhaseScan || pct != 30 {
		t.Errorf("scan: %q %d", ph, pct)
	}
	w.setPhase(7, PhaseProbe)
	w.setPhasePct(7, PhaseScan, 90) // late
	if _, ph, pct := w.Phase(); ph != PhaseProbe || pct != 0 {
		t.Errorf("probe: %q %d", ph, pct)
	}
	w.setPhasePct(7, PhaseProbe, 140)
	if _, _, pct := w.Phase(); pct != 100 {
		t.Errorf("probe past 100: %d", pct)
	}
	// another job's stage is its own
	w.startRun(8, func(error) {}, 1)
	w.setPhase(8, PhaseVerify)
	if r := w.Runs(); len(r) != 2 || r[0].Phase != PhaseProbe || r[1].Phase != PhaseVerify || r[1].PhasePct != 0 {
		t.Errorf("runs %+v", r)
	}
	w.endRun(8)
	w.setPhase(7, PhaseEncode)
	w.setEncodePct(7, "A film", 42)
	if _, ph, pct := w.Phase(); ph != PhaseEncode || pct != 42 {
		t.Errorf("encode: %q %d", ph, pct)
	}
	w.setPhase(7, PhaseVerify)
	s := &phaseSteps{w: w, job: 7, phase: PhaseVerify, total: 4}
	s.step()
	if _, ph, pct := w.Phase(); ph != PhaseVerify || pct != 25 {
		t.Errorf("verify: %q %d", ph, pct)
	}
	for range 6 {
		s.step()
	}
	if _, _, pct := w.Phase(); pct != 100 {
		t.Errorf("verify done: %d", pct)
	}
	var none *phaseSteps
	none.step()
	w.endRun(7)
	if id, ph, pct := w.Phase(); id != 0 || ph != "" || pct != 0 {
		t.Errorf("over: %d %q %d", id, ph, pct)
	}
}

// The verify stage counts each of its checks: a picture's include the header
// repair, the stretches, the timestamps and each probe window; music's only
// the streams and the decodes.
func TestVerifySteps(t *testing.T) {
	t.Parallel()
	w := &Worker{}
	if s := w.verifySteps(1, "audio", Decision{}, nil); s.total != 1+verifyDecodes {
		t.Errorf("music: %d", s.total)
	}
	if s := w.verifySteps(1, "video", Decision{AudioOnly: true}, nil); s.total != 1+verifyDecodes {
		t.Errorf("audio only: %d", s.total)
	}
	pc := &pictureCheck{windows: make([]media.QWindow, 6)}
	if s := w.verifySteps(1, "video", Decision{}, pc); s.total != 1+verifyDecodes+2+1+6 {
		t.Errorf("picture: %d", s.total)
	}
	reused := &pictureCheck{report: QualityReport{ProbeWindows: make([]media.QWindow, 5)}}
	if s := w.verifySteps(1, "video", Decision{}, reused); s.total != 1+verifyDecodes+2+1+5 {
		t.Errorf("reused choice: %d", s.total)
	}
}

// A name taken since the job was queued: the job fails and says by what.
func TestResultNameTakenMeanwhile(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	_, src, j := x.film("pass")
	if err := os.WriteFile(strings.TrimSuffix(src, ".mp4")+".mkv", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	x.cycle()
	if got := x.job(j.ID); got.State != StateFailed || got.Reason != reasonExists || got.Error != "Film.mkv already exists" {
		t.Fatalf("%s %s %q", got.State, got.Reason, got.Error)
	}
	if x.encodes() != 0 {
		t.Error("encoded for nothing")
	}
}
