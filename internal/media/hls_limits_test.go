package media

import (
	"context"
	"errors"
	"fmt"
	"github.com/antresol-app/antresol/internal/testexec"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// procState is the ps state letter of pid ("T" = stopped).
func procState(pid int) string {
	b, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return ""
	}
	return s[:1]
}

// segWriter is a fake ffmpeg that writes a segment of `size` bytes every
// `every` seconds into the output dir and lists it in the playlist.
func segWriter(t *testing.T, size int, every string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("process tests skipped in -short")
	}
	script := fmt.Sprintf(`#!/bin/sh
for a; do last=$a; done
dir=$(dirname "$last")
i=0
printf '#EXTM3U\n' > "$last"
while :; do
  n=$(printf %%05d $i)
  head -c %d /dev/zero > "$dir/seg$n.ts"
  printf '#EXTINF:6.0,\nseg%%s.ts\n' "$n" >> "$last"
  i=$((i+1))
  sleep %s
done
`, size, every)
	p := filepath.Join(t.TempDir(), "ffmpeg")
	if err := testexec.Write(p, []byte(script)); err != nil {
		t.Fatal(err)
	}
	return p
}

var tdec = Decision{Mode: "transcode", VideoCodec: "h264", AudioIndex: -1}

func start(t *testing.T, m *HLSManager, uid int64) string {
	t.Helper()
	id, err := m.Start(context.Background(), StartOptions{UserID: uid, FileID: 1, Input: "in", Decision: tdec, AudioIndex: -1})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func segCount(dir string) int {
	es, _ := os.ReadDir(dir)
	n := 0
	for _, e := range es {
		if strings.HasPrefix(e.Name(), "seg") {
			n++
		}
	}
	return n
}

func TestHLSWipesStaleSessionDirsOnStart(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	stale := filepath.Join(work, "0123456789abcdef")
	os.MkdirAll(stale, 0o755)
	os.WriteFile(filepath.Join(stale, "seg00000.ts"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(work, "movies"), 0o755) // not ours: a misconfigured dir must survive
	os.WriteFile(filepath.Join(work, "keep.txt"), []byte("x"), 0o644)
	m := &HLSManager{FFmpeg: "ffmpeg", WorkDir: work, HW: "none"}
	m.Close()
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale session dir kept: %v", err)
	}
	for _, n := range []string{"movies", "keep.txt"} {
		if _, err := os.Stat(filepath.Join(work, n)); err != nil {
			t.Fatalf("%s removed: %v", n, err)
		}
	}
}

func TestHLSSessionLimits(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", UserLimit: 2, GlobalLimit: 3}
	defer m.Close()
	a := start(t, m, 1)
	if _, err := m.Start(context.Background(), StartOptions{UserID: 1, FileID: 2, Input: "in", Decision: tdec, AudioIndex: -1}); err != nil {
		t.Fatal(err)
	}
	_, err := m.Start(context.Background(), StartOptions{UserID: 1, Input: "in", Decision: tdec, AudioIndex: -1})
	if !errors.Is(err, ErrUserLimit) {
		t.Fatalf("third session of a user: %v, want ErrUserLimit", err)
	}
	// A reload replaces its own session instead of counting against the limit.
	b, err := m.Start(context.Background(), StartOptions{UserID: 1, Input: "in", Decision: tdec, AudioIndex: -1, Replace: a})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	if _, err := m.Touch(a); !errors.Is(err, ErrNoSession) {
		t.Fatalf("replaced session still alive: %v", err)
	}
	// Another user cannot replace (stop) someone else's session.
	if _, err := m.Start(context.Background(), StartOptions{UserID: 2, Input: "in", Decision: tdec, AudioIndex: -1, Replace: b}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Touch(b); err != nil {
		t.Fatalf("other user's replace stopped the session: %v", err)
	}
	_, err = m.Start(context.Background(), StartOptions{UserID: 3, Input: "in", Decision: tdec, AudioIndex: -1})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("global limit: %v, want ErrBusy", err)
	}
}

func TestHLSRefusesStartWhenDiskIsFull(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", MinFreeBytes: 1 << 62}
	defer m.Close()
	_, err := m.Start(context.Background(), StartOptions{UserID: 1, Input: "in", Decision: tdec, AudioIndex: -1})
	if !errors.Is(err, ErrNoSpace) {
		t.Fatalf("err=%v, want ErrNoSpace", err)
	}
}

// The sweep lists and stats every file of every session dir: not every second.
func TestHLSSweepIntervalDefault(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none"}
	defer m.Close()
	m.init()
	if m.SweepInterval != 3*time.Second {
		t.Fatalf("SweepInterval %v", m.SweepInterval)
	}
}

func TestHLSPausesFFmpegFarAheadAndResumes(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: segWriter(t, 10, "0.02"), WorkDir: t.TempDir(), HW: "none",
		AheadSegments: 6, SweepInterval: 20 * time.Millisecond}
	defer m.Close()
	id := start(t, m, 1)
	if _, err := m.Playlist(id); err != nil {
		t.Fatal(err)
	}
	pid := m.pid(id)
	waitFor(t, 5*time.Second, "ffmpeg paused", func() bool { return procState(pid) == "T" })
	n := segCount(filepath.Join(m.WorkDir, id))
	if n > 6+4 {
		t.Fatalf("%d segments written with nothing requested, want about 6", n)
	}
	time.Sleep(150 * time.Millisecond)
	if n2 := segCount(filepath.Join(m.WorkDir, id)); n2 != n {
		t.Fatalf("segments grew while paused: %d → %d", n, n2)
	}
	if st, _ := m.Touch(id); !st.Paused || !st.Running {
		t.Fatalf("status %+v, want paused and running", st)
	}
	// The player catches up: ffmpeg continues.
	if _, err := m.segment(id, fmt.Sprintf("seg%05d.ts", n-1)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "ffmpeg resumed", func() bool { return segCount(filepath.Join(m.WorkDir, id)) > n })
	// Stop kills a paused ffmpeg too.
	waitFor(t, 5*time.Second, "paused again", func() bool { return procState(pid) == "T" })
	m.Stop(id)
	if alive(pid) {
		t.Fatal("paused ffmpeg survived Stop")
	}
}

func TestHLSTrimsSegmentsFarBehind(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: segWriter(t, 10, "0.01"), WorkDir: t.TempDir(), HW: "none",
		AheadSegments: 1000, KeepBehind: 3, SweepInterval: 20 * time.Millisecond}
	defer m.Close()
	id := start(t, m, 1)
	dir := filepath.Join(m.WorkDir, id)
	waitFor(t, 5*time.Second, "segments", func() bool { return segCount(dir) > 12 })
	if _, err := m.segment(id, "seg00010.ts"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "trim", func() bool {
		_, err := os.Stat(filepath.Join(dir, "seg00006.ts"))
		return errors.Is(err, os.ErrNotExist)
	})
	if _, err := os.Stat(filepath.Join(dir, "seg00007.ts")); err != nil {
		t.Fatalf("kept window trimmed: %v", err)
	}
	if _, err := m.segment(id, "seg00002.ts"); !errors.Is(err, ErrSegmentGone) {
		t.Fatalf("trimmed segment: %v, want ErrSegmentGone", err)
	}
}

func TestHLSByteBudgetEvictsOldestIdleSession(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{t: time.Unix(1000, 0)}
	m := &HLSManager{FFmpeg: segWriter(t, 4096, "0.01"), WorkDir: t.TempDir(), HW: "none",
		MaxBytes: 64 << 10, AheadSegments: 1000, KeepBehind: 1000, IdleTimeout: time.Hour,
		SweepInterval: 20 * time.Millisecond, Now: clk.Now}
	defer m.Close()
	old := start(t, m, 1)
	clk.Add(10 * time.Minute) // `old` has not been watched for 10 minutes
	cur := start(t, m, 2)
	waitFor(t, 10*time.Second, "eviction", func() bool { _, err := m.Touch(old); return errors.Is(err, ErrNoSession) })
	if _, err := m.Touch(cur); err != nil {
		t.Fatalf("the session being watched was evicted: %v", err)
	}
}

// A session watched again while the eviction stops the ones before it stays.
func TestHLSEvictionSparesASessionWatchedAgain(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{t: time.Unix(1000, 0)}
	var back *session // asked for a segment whenever the eviction looks at the clock
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", MaxBytes: 1,
		IdleTimeout: time.Hour, SweepInterval: time.Hour}
	m.Now = func() time.Time { // called under m.mu
		if back != nil {
			back.lastData = clk.Now()
		}
		return clk.Now()
	}
	defer m.Close()
	oldest := start(t, m, 1)
	clk.Add(time.Minute)
	watched := start(t, m, 2)
	clk.Add(10 * time.Minute)
	m.mu.Lock()
	for _, id := range []string{oldest, watched} {
		if err := os.WriteFile(filepath.Join(m.sessions[id].dir, "seg00000.ts"), make([]byte, 1000), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	back = m.sessions[watched]
	m.mu.Unlock()
	m.throttle(clk.Now())
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[oldest] != nil {
		t.Error("the oldest idle session was not stopped")
	}
	if m.sessions[watched] == nil {
		t.Error("a session watched again was stopped")
	}
}

func TestHLSTouchKeepsPausedSessionAlive(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{t: time.Unix(1000, 0)}
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none",
		IdleTimeout: 60 * time.Second, SweepInterval: 10 * time.Millisecond, Now: clk.Now}
	defer m.Close()
	id := start(t, m, 1)
	for i := 0; i < 5; i++ {
		clk.Add(40 * time.Second)
		if _, err := m.Touch(id); err != nil {
			t.Fatalf("heartbeat %d: %v", i, err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if _, err := m.Touch(id); err != nil {
		t.Fatalf("session with heartbeats expired: %v", err)
	}
	clk.Add(61 * time.Second)
	waitFor(t, 5*time.Second, "idle kill", func() bool { return m.pid(id) == 0 })
}

func TestHLSPlaylistNotReadyWhileFFmpegRuns(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", PlaylistWait: 100 * time.Millisecond}
	defer m.Close()
	id := start(t, m, 1)
	if _, err := m.Playlist(id); !errors.Is(err, ErrNotReady) {
		t.Fatalf("err=%v, want ErrNotReady", err)
	}
}

func TestHLSCloseIsQuickWithManySessions(t *testing.T) {
	// Ignores SIGTERM like a stuck ffmpeg; Close must still be bounded and parallel.
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", UserLimit: -1, GlobalLimit: -1}
	for i := 0; i < 6; i++ {
		start(t, m, int64(i))
	}
	t0 := time.Now()
	m.Close()
	if d := time.Since(t0); d > 4*time.Second {
		t.Fatalf("Close took %v", d)
	}
	es, _ := os.ReadDir(m.WorkDir)
	if len(es) != 0 {
		t.Fatalf("session dirs left after Close: %d", len(es))
	}
}

func TestBuildArgsThrottleAndRemoteInput(t *testing.T) {
	t.Parallel()
	d := Decision{Mode: "remux", VideoCopy: true, AudioCopy: true, VideoCodec: "h264", AudioIndex: 1}
	args := strings.Join(BuildArgsThrottled("none", "http://127.0.0.1:1/s", d, 30, "/w", Throttle{Rate: 2, Burst: 30}), " ")
	i := strings.Index(args, "-i http://")
	for _, want := range []string{"-readrate 2", "-readrate_initial_burst 30"} {
		j := strings.Index(args, want)
		if j < 0 || j > i {
			t.Errorf("%q missing or after -i: %s", want, args)
		}
	}
	// A stalled source must not end the stream: no short I/O timeout, reconnects
	// do not give up after a few seconds.
	if strings.Contains(args, "-rw_timeout 30000000") || strings.Contains(args, "-reconnect_delay_max 5 ") {
		t.Errorf("short loopback input timeouts: %s", args)
	}
	for _, want := range []string{"-reconnect_max_retries -1", "-reconnect_delay_max 30"} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q: %s", want, args)
		}
	}
	if plain := strings.Join(BuildArgs("none", "/m/a.mkv", d, 0, "/w"), " "); strings.Contains(plain, "readrate") {
		t.Errorf("BuildArgs throttles: %s", plain)
	}
}

func TestBuildArgsQSVScaleKeepsTimestamps(t *testing.T) {
	t.Parallel()
	// vpp_qsv scaling duplicated ~40 frames at the start (A/V offset);
	// passthrough keeps the source timestamps. The QSV scalers also round
	// every frame's timestamp to 1/frame_rate: a segment that runs faster
	// than the nominal rate got frames on the same tick. VA-API scales on the
	// same GPU (its device beside the QSV one, before the decoder), and the
	// encoder's time base is the fine 90 kHz one (of the video alone: the
	// audio encoder's stays).
	d := Decision{Mode: "transcode", TargetHeight: 720, VideoCodec: "h264", SourceHeight: 1080, AudioIndex: 1}
	args := strings.Join(BuildArgs("qsv", "/m/in.mkv", d, 0, "/w"), " ")
	if strings.Contains(args, "vpp_qsv") || strings.Contains(args, "scale_qsv") || strings.Contains(args, "hwdownload") ||
		!strings.Contains(args, "-init_hw_device vaapi=va:/dev/dri/renderD128 -init_hw_device qsv=qs@va -filter_hw_device qs -hwaccel qsv -hwaccel_output_format qsv") ||
		!strings.Contains(args, "-vf hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=720:format=nv12,hwmap=derive_device=qsv,format=qsv -fps_mode passthrough -enc_time_base:v 1:90000 -c:v h264_qsv") {
		t.Fatalf("%s", args)
	}
	if strings.Contains(args, "-r ") || strings.Contains(args, "-enc_time_base 1") {
		t.Fatalf("a frame rate, or a time base for the audio too: %s", args)
	}
}

// A QSV transcode that needs no resize and no conversion hands the decoder's
// frames to the encoder as they are: no filter, so nothing touches their
// timestamps (and no download for nothing, no VA-API device). A resize is
// VA-API's on the GPU, whatever the depth of the source; only a conversion of
// 10 bits to 8 with no resize is the CPU's.
func TestBuildArgsQSVNoFilterWhenNothingToDo(t *testing.T) {
	const gpuScale = "hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=1080:format=nv12,hwmap=derive_device=qsv,format=qsv"
	for _, c := range []struct {
		name    string
		d       Decision
		vf      string // "" = no -vf at all
		vaapiOn bool   // the VA-API device is opened
	}{
		{"no target height", Decision{VideoCodec: "h264", SourcePixFmt: "yuv420p", SourceHeight: 1080}, "", false},
		{"target is the source's height", Decision{VideoCodec: "h264", SourcePixFmt: "yuv420p", SourceHeight: 1080, TargetHeight: 1080}, "", false},
		{"hevc out of 8 bits", Decision{VideoCodec: "hevc", SourcePixFmt: "yuv420p", SourceHeight: 1080, OutHEVC: true, FMP4: true}, "", false},
		// the 8-bit encoder cannot take 10-bit frames: they are converted
		{"10-bit source", Decision{VideoCodec: "hevc", SourcePixFmt: "yuv420p10le", SourceHeight: 1080}, "hwdownload,format=p010le,format=nv12", false},
		{"10-bit, resized", Decision{VideoCodec: "hevc", SourcePixFmt: "yuv420p10le", SourceHeight: 2160, TargetHeight: 1080}, gpuScale, true},
		{"8-bit, resized", Decision{VideoCodec: "hevc", SourcePixFmt: "yuv420p", SourceHeight: 2160, TargetHeight: 1080, OutHEVC: true, FMP4: true}, gpuScale, true},
		{"an odd target is made even", Decision{VideoCodec: "h264", SourcePixFmt: "yuv420p", SourceHeight: 2160, TargetHeight: 1081}, gpuScale, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			setHWOpts("", map[string]bool{"hevc_qsv": true})
			defer setHWOpts("", nil)
			c.d.Mode, c.d.AudioIndex = "transcode", -1
			args := strings.Join(BuildArgs("qsv", "/m/in.mkv", c.d, 0, "/w"), " ")
			if !strings.Contains(args, "-hwaccel qsv -hwaccel_output_format qsv") || strings.Contains(args, "vpp_qsv") ||
				!strings.Contains(args, "-fps_mode passthrough -enc_time_base:v 1:90000 -c:v ") {
				t.Fatalf("%s", args)
			}
			dev := "-init_hw_device vaapi=va:/dev/dri/renderD128 -init_hw_device qsv=qs@va -filter_hw_device qs -hwaccel qsv"
			if got := strings.Contains(args, dev); got != c.vaapiOn || !c.vaapiOn && strings.Contains(args, "init_hw_device") {
				t.Fatalf("VA-API device %v, want %v: %s", got, c.vaapiOn, args)
			}
			if c.vf == "" {
				if strings.Contains(args, "-vf") {
					t.Fatalf("a filter where there is nothing to do: %s", args)
				}
			} else if !strings.Contains(args, "-vf "+c.vf+" -fps_mode") {
				t.Fatalf("want -vf %s in %s", c.vf, args)
			}
		})
	}
}

// A burned-in subtitle is overlaid on system frames: the QSV encoder gets the
// CPU's chain, not a download of frames that were never on the GPU, and no
// VA-API device to scale them.
func TestBuildArgsQSVBurnUsesSystemFrames(t *testing.T) {
	t.Parallel()
	d := Decision{Mode: "transcode", AudioIndex: 1, VideoCodec: "h264", SourcePixFmt: "yuv420p", SourceHeight: 1080, TargetHeight: 720, BurnSub: 4}
	args := strings.Join(BuildArgs("qsv", "/m/x.mkv", d, 0, "/w"), " ")
	if strings.Contains(args, "hwdownload") || strings.Contains(args, "vpp_qsv") || strings.Contains(args, "-hwaccel") ||
		strings.Contains(args, "init_hw_device") || strings.Contains(args, "scale_vaapi") ||
		!strings.Contains(args, "overlay=eof_action=pass:format=auto,scale=-2:720,format=nv12[v]") ||
		!strings.Contains(args, "-fps_mode passthrough -enc_time_base:v 1:90000 -c:v h264_qsv") {
		t.Fatal(args)
	}
}

// The other encoders keep their own sync and time base: only the QSV paths
// (whose scalers and passthrough were the cause) and the optimizer change.
// -enc_time_base 1:90000 without -fps_mode passthrough is a trap, not a
// harmless extra: under the constant-rate sync of the hls muxer it is the
// output's frame rate, and the frames are multiplied to 90000 a second
// (TestSoftwareHLSDoesNotMultiplyFrames).
func TestBuildArgsOtherEncodersKeepTimeBase(t *testing.T) {
	t.Parallel()
	d := Decision{Mode: "transcode", TargetHeight: 720, VideoCodec: "h264", SourcePixFmt: "yuv420p", SourceHeight: 1080, AudioIndex: 1}
	for _, hw := range []string{"", HWVAAPI, HWNVENC, HWVideoToolbox} {
		if a := strings.Join(BuildArgs(hw, "/m/in.mkv", d, 0, "/w"), " "); strings.Contains(a, "enc_time_base") {
			t.Errorf("%q: %s", hw, a)
		}
	}
}

func TestKeyframeBefore(t *testing.T) {
	t.Parallel()
	ff := needFFmpeg(t)
	clip := filepath.Join(t.TempDir(), "gop.mkv")
	// Keyframes every 2 s (GOP 50 at 25 fps).
	if b, err := exec.Command(ff, "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc=size=160x120:rate=25",
		"-t", "12", "-c:v", "libx264", "-g", "50", "-keyint_min", "50", "-sc_threshold", "0", "-pix_fmt", "yuv420p", clip).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	k, err := KeyframeBefore(context.Background(), "ffprobe", clip, 5.3)
	if err != nil {
		t.Fatal(err)
	}
	if k < 3.99 || k > 4.01 {
		t.Fatalf("keyframe before 5.3 = %v, want 4", k)
	}
	if k, err := KeyframeBefore(context.Background(), "ffprobe", clip, 6); err != nil || k < 5.99 || k > 6.01 {
		t.Fatalf("keyframe at 6 = %v, %v", k, err)
	}
	if _, err := KeyframeBefore(context.Background(), "ffprobe", "http://10.0.0.1/x", 5); !errors.Is(err, ErrUnsafeInput) {
		t.Fatalf("LAN url: %v", err)
	}
}

func TestHLSRemuxReadRateIsThrottled(t *testing.T) {
	t.Parallel()
	ff := needFFmpeg(t)
	clip := makeClip(t, ff, 40)
	m := &HLSManager{FFmpeg: ff, WorkDir: t.TempDir(), HW: "none", ReadRate: 1, ReadBurst: 6}
	defer m.Close()
	d := Decision{Mode: "remux", VideoCopy: true, AudioCopy: false, VideoCodec: "h264", AudioIndex: 1}
	id, err := m.Start(context.Background(), StartOptions{UserID: 1, FileID: 1, Input: clip, Decision: d, AudioIndex: -1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Playlist(id); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	b, _ := os.ReadFile(filepath.Join(m.WorkDir, id, "index.m3u8"))
	if strings.Contains(string(b), "#EXT-X-ENDLIST") {
		t.Fatalf("a 40 s clip was remuxed to the end within seconds: readrate not applied\n%s", b)
	}
}

func TestHLSSameFileStartReplacesOldSession(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", UserLimit: 2, GlobalLimit: 4}
	defer m.Close()
	a := start(t, m, 1) // file 1
	b := start(t, m, 1) // a page reload: same user, same file
	c := start(t, m, 1) // and again, without any Replace
	if _, err := m.Touch(a); !errors.Is(err, ErrNoSession) {
		t.Fatalf("first orphan alive: %v", err)
	}
	if _, err := m.Touch(b); !errors.Is(err, ErrNoSession) {
		t.Fatalf("second orphan alive: %v", err)
	}
	if _, err := m.Touch(c); err != nil {
		t.Fatalf("latest session: %v", err)
	}
	// Another profile watching the same file is untouched.
	d := start(t, m, 2)
	if _, err := m.Touch(c); err != nil {
		t.Fatalf("other user's start stopped it: %v", err)
	}
	_ = d
}

func TestHLSStartRefusedWhenBudgetFull(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", MaxBytes: 1 << 20}
	defer m.Close()
	a := start(t, m, 1)
	m.mu.Lock()
	m.sessions[a].bytes = 2 << 20 // an active session holding more than the budget
	m.mu.Unlock()
	_, err := m.Start(context.Background(), StartOptions{UserID: 2, FileID: 9, Input: "in", Decision: tdec, AudioIndex: -1})
	if !errors.Is(err, ErrNoSpace) {
		t.Fatalf("start over budget: %v, want ErrNoSpace", err)
	}
	es, _ := os.ReadDir(m.WorkDir)
	if len(es) != 1 {
		t.Fatalf("refused start left a dir behind: %d entries", len(es))
	}
}

// A device copy on QSV scales on the GPU as the on-demand transcode does, and
// opens the VA-API device for it only then.
func TestDeviceCopyArgsQSVScalesOnTheGPU(t *testing.T) {
	t.Parallel()
	pl := DeviceCopyPlan{VideoCodec: "hevc", SourcePixFmt: "yuv420p10le", SourceHeight: 2160, TargetHeight: 1080, AudioIndex: 1}
	a := strings.Join(DeviceCopyArgs(HWQSV, "/m/a.mkv", pl, "/d/x.part.mp4"), " ")
	if !strings.Contains(a, "-init_hw_device vaapi=va:/dev/dri/renderD128 -init_hw_device qsv=qs@va -filter_hw_device qs -hwaccel qsv -hwaccel_output_format qsv") ||
		!strings.Contains(a, "-vf hwmap=derive_device=vaapi,scale_vaapi=w=-2:h=1080:format=nv12,hwmap=derive_device=qsv,format=qsv -fps_mode passthrough -enc_time_base:v 1:90000 -c:v h264_qsv") ||
		strings.Contains(a, "hwdownload") || strings.Contains(a, "vpp_qsv") {
		t.Fatal(a)
	}
	pl.TargetHeight = 0
	pl.SourcePixFmt = "yuv420p"
	if a := strings.Join(DeviceCopyArgs(HWQSV, "/m/a.mkv", pl, "/d/x.part.mp4"), " "); strings.Contains(a, "init_hw_device") || strings.Contains(a, "-vf") ||
		!strings.Contains(a, "-hwaccel qsv -hwaccel_output_format qsv") {
		t.Fatal(a)
	}
	// the CPU decodes it (a codec the iGPU cannot) and scales it
	pl.VideoCodec, pl.TargetHeight = "mpeg4", 720
	if a := strings.Join(DeviceCopyArgs(HWQSV, "/m/a.mkv", pl, "/d/x.part.mp4"), " "); strings.Contains(a, "init_hw_device") || strings.Contains(a, "-hwaccel") ||
		!strings.Contains(a, "-vf scale=-2:720,format=nv12 -fps_mode passthrough") {
		t.Fatal(a)
	}
}
