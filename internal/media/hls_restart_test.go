package media

import (
	"context"
	"errors"
	"fmt"
	"github.com/antresol-app/antresol/internal/testexec"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// slowExitFFmpeg is a fake ffmpeg that takes cmd.WaitDelay (2 s) to be
// reaped after the kill: a child holds its stderr well past that, so the
// window does not depend on how loaded the machine is. A restart's wait
// for the old run is a window other requests can land in. Each run notes
// its child's pid in <fake>.children (startSlow waits for it; the test's
// cleanup kills them).
func slowExitFFmpeg(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("process tests skipped in -short")
	}
	p := filepath.Join(t.TempDir(), "ffmpeg")
	if err := testexec.Write(p, []byte("#!/bin/sh\nsleep 20 &\necho $! >> \"$0.children\"\nexec sleep 1000\n")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b, _ := os.ReadFile(p + ".children")
		for _, f := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(f); err == nil {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	return p
}

// startSlow starts a 10-minute transcode session on slowExitFFmpeg and
// waits until the fake has started its stderr-holding child.
func startSlow(t *testing.T, m *HLSManager) string {
	t.Helper()
	id, err := m.Start(context.Background(), StartOptions{FileID: 1, Input: "in", AudioIndex: -1, DurationSec: 600,
		Decision: Decision{Mode: "transcode", VideoCodec: "h264", AudioIndex: -1}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "the fake ffmpeg's child", func() bool {
		b, _ := os.ReadFile(m.FFmpeg + ".children")
		return len(strings.Fields(string(b))) > 0
	})
	return id
}

func (m *HLSManager) state(id string) (cmd *exec.Cmd, done chan struct{}, firstSeg int, restarting bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	return s.cmd, s.done, s.firstSeg, s.restarting
}

// segment is Segment for a client that stays and has the complete playlist.
func (m *HLSManager) segment(id, name string) (string, error) {
	return m.Segment(context.Background(), id, name, true)
}

// list writes the segment and an ffmpeg playlist listing it (the test
// plays ffmpeg).
func list(t *testing.T, dir, name string) {
	t.Helper()
	os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "index.m3u8"), []byte("#EXTM3U\n#EXTINF:6.0,\n"+name+"\n"), 0o644)
}

// A far request that lands while another far request is restarting
// ffmpeg gets its own restart check once that one is done, instead of
// waiting the whole SegmentWait for a segment the new run will not reach.
//
// Each restart waits out the old run's 2 s reap (slowExitFFmpeg), so B's
// restart lands about 4 s in; the waits leave room for a loaded machine
// (it failed 1 in 4 under load with 6 s), and B's own restart still has
// to come well before SegmentWait would have run out.
func TestConcurrentFarRequestRestartsAgain(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: slowExitFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 20 * time.Second}
	defer m.Close()
	id := startSlow(t, m)
	dir := filepath.Join(m.WorkDir, id)
	go m.segment(id, "seg00010.ts") // A: restarts at 10, waits ~2 s for the old run
	waitFor(t, 10*time.Second, "A's restart", func() bool { _, _, _, r := m.state(id); return r })
	got := make(chan error, 1)
	go func() { _, err := m.segment(id, "seg00050.ts"); got <- err }() // B, during A's restart
	waitFor(t, 15*time.Second, "B's own restart", func() bool { _, _, f, r := m.state(id); return f == 50 && !r })
	list(t, dir, "seg00050.ts")
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("B: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("B was not served")
	}
}

// startFar starts a 10-minute transcode session whose ffmpeg writes nothing,
// and a request for segment idx, which moves ffmpeg there and waits. The
// request's answer comes on the channel.
func startFar(t *testing.T, m *HLSManager, idx int) (s *session, served chan error) {
	t.Helper()
	id, err := m.Start(context.Background(), StartOptions{FileID: 1, Input: "in", AudioIndex: -1, DurationSec: 600, Decision: tdec})
	if err != nil {
		t.Fatal(err)
	}
	served = askSegment(m, id, idx)
	waitFor(t, 10*time.Second, "the restart", func() bool { _, _, f, r := m.state(id); return f == idx && !r })
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id], served
}

func askSegment(m *HLSManager, id string, idx int) chan error {
	served := make(chan error, 1)
	go func() { _, err := m.segment(id, fmt.Sprintf("seg%05d.ts", idx)); served <- err }()
	return served
}

// Players ask for the next segments right after the one they seek to, before
// ffmpeg has written anything there: they come from the same run. (Each took
// the run away from the one before it, which then got nothing.)
func TestSegmentsAfterASeekShareOneRun(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 20 * time.Second}
	defer m.Close()
	s, first := startFar(t, m, 50)
	run, _, _, _ := m.state(s.id)
	for _, idx := range []int{51, 52, 54} { // 54: the last one of the burst
		if again, err := m.restartIfFar(context.Background(), s, idx, fmt.Sprintf("seg%05d.ts", idx)); again || err != nil {
			t.Fatalf("segment %d: again %v, %v", idx, again, err)
		}
		if cur, _, f, _ := m.state(s.id); cur != run || f != 50 {
			t.Fatalf("the request for segment %d moved ffmpeg to %d", idx, f)
		}
	}
	list(t, s.dir, "seg00050.ts")
	select {
	case err := <-first:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("segment 50 was not served")
	}
}

// Past the burst a far request does restart ffmpeg, at the segment shortly
// before it that another request waits for.
func TestTranscodeRestartKeepsTheWaitingNeighbour(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 20 * time.Second}
	defer m.Close()
	s, _ := startFar(t, m, 40)
	for i := 40; i < 49; i++ {
		list(t, s.dir, fmt.Sprintf("seg%05d.ts", i))
	}
	near := askSegment(m, s.id, 49) // the next one ffmpeg writes: it waits
	waitFor(t, 5*time.Second, "the request for 49", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return s.waitingFor[49] == 1 })
	far := askSegment(m, s.id, 51)
	waitFor(t, 10*time.Second, "the restart at 49", func() bool { _, _, f, r := m.state(s.id); return f == 49 && !r })
	os.WriteFile(filepath.Join(s.dir, "seg00049.ts"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(s.dir, "seg00050.ts"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(s.dir, "seg00051.ts"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(s.dir, "index.m3u8"), []byte("#EXTM3U\n#EXTINF:6.0,\nseg00049.ts\n#EXTINF:6.0,\nseg00050.ts\n#EXTINF:6.0,\nseg00051.ts\n"), 0o644)
	for _, c := range []chan error{near, far} {
		select {
		case err := <-c:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("not served")
		}
	}
}

func (m *HLSManager) isPaused(s *session) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return s.paused
}

// listUpTo writes segments from..to and an ffmpeg playlist listing them.
func listUpTo(dir string, from, to int) {
	pl := "#EXTM3U\n"
	for i := from; i <= to; i++ {
		name := fmt.Sprintf("seg%05d.ts", i)
		os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644)
		pl += "#EXTINF:6.0,\n" + name + "\n"
	}
	os.WriteFile(filepath.Join(dir, "index.m3u8"), []byte(pl), 0o644)
}

// A seek further ahead than the sweep lets ffmpeg run: the segment being
// written there is not "far ahead of the player", whether the request still
// waits for it or has given up (the player asks again).
func TestSweepLetsAFarRestartRun(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 2 * time.Second, SweepInterval: time.Hour}
	defer m.Close()
	s, served := startFar(t, m, 90)
	os.WriteFile(filepath.Join(s.dir, "seg00090.ts"), []byte("half"), 0o644)
	m.throttle(time.Now())
	if m.isPaused(s) {
		t.Fatal("ffmpeg was stopped while it wrote the segment asked for")
	}
	if err := <-served; !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	m.throttle(time.Now())
	if m.isPaused(s) {
		t.Fatal("ffmpeg was stopped before the player asked again")
	}
}

// A request that waits for the next segment keeps ffmpeg running, however
// far ahead of the last one served it is.
func TestSweepDoesNotPauseWhileARequestWaits(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 20 * time.Second, SweepInterval: time.Hour, AheadSegments: 10}
	defer m.Close()
	id, err := m.Start(context.Background(), StartOptions{FileID: 1, Input: "in", AudioIndex: -1, DurationSec: 600, Decision: tdec})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	s := m.sessions[id]
	m.mu.Unlock()
	listUpTo(s.dir, 0, 30)
	m.throttle(time.Now())
	if !m.isPaused(s) {
		t.Fatal("30 segments ahead with nothing asked for: ffmpeg must be paused")
	}
	served := askSegment(m, id, 31)
	waitFor(t, 5*time.Second, "ffmpeg to go on", func() bool { return !m.isPaused(s) })
	m.throttle(time.Now())
	if m.isPaused(s) {
		t.Fatal("ffmpeg was stopped while a request waited for it")
	}
	listUpTo(s.dir, 0, 31)
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}

// A seek back past what is kept behind the player: the sweep leaves the
// segment the restarted ffmpeg writes there.
func TestSweepKeepsWhatARestartBehindWrites(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 20 * time.Second, SweepInterval: time.Hour, KeepBehind: 2}
	defer m.Close()
	s, served := startFar(t, m, 90)
	list(t, s.dir, "seg00090.ts")
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	served = askSegment(m, s.id, 20)
	waitFor(t, 10*time.Second, "the restart at 20", func() bool { _, _, f, r := m.state(s.id); return f == 20 && !r })
	list(t, s.dir, "seg00020.ts")
	m.throttle(time.Now())
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "seg00020.ts")); err != nil {
		t.Fatal("the sweep deleted the segment asked for")
	}
}

// A rewind to a segment the sweep deleted far behind the player: the complete
// playlist lists it, so ffmpeg makes it again. A player of ffmpeg's own
// playlist, which a restart would rewrite, is told it is gone.
func TestRewindPastWhatIsKept(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 20 * time.Second, SweepInterval: time.Hour, KeepBehind: 5}
	defer m.Close()
	id, err := m.Start(context.Background(), StartOptions{FileID: 1, Input: "in", AudioIndex: -1, DurationSec: 600, Decision: tdec})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(m.WorkDir, id)
	listUpTo(dir, 0, 30)
	if _, err := m.segment(id, "seg00030.ts"); err != nil {
		t.Fatal(err)
	}
	m.throttle(time.Now())
	if _, err := os.Stat(filepath.Join(dir, "seg00010.ts")); err == nil {
		t.Fatal("nothing was trimmed: the test checks nothing")
	}
	if _, err := m.Segment(context.Background(), id, "seg00010.ts", false); !errors.Is(err, ErrSegmentGone) {
		t.Fatalf("a player of ffmpeg's playlist: %v, want ErrSegmentGone", err)
	}
	if _, _, f, _ := m.state(id); f != 0 {
		t.Fatalf("it moved ffmpeg to %d", f)
	}
	// 10 first, then further back: neither is on disk, whatever was listed
	for _, idx := range []int{10, 4} {
		served := askSegment(m, id, idx)
		waitFor(t, 10*time.Second, "the restart", func() bool { _, _, f, r := m.state(id); return f == idx && !r })
		listUpTo(dir, idx, idx+2)
		m.throttle(time.Now())
		if err := <-served; err != nil {
			t.Fatalf("segment %d: %v", idx, err)
		}
	}
	// kept behind the new position
	if _, err := m.segment(id, "seg00005.ts"); err != nil {
		t.Fatal(err)
	}
}

// A request whose client has gone (the viewer seeked on) while another one
// moves ffmpeg does not move it after that.
func TestAbandonedRequestDoesNotRestart(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: slowExitFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 20 * time.Second}
	defer m.Close()
	id := startSlow(t, m)
	go m.segment(id, "seg00010.ts") // waits ~2 s for the old run
	waitFor(t, 10*time.Second, "the restart", func() bool { _, _, _, r := m.state(id); return r })
	ctx, cancel := context.WithCancel(context.Background())
	gone := make(chan error, 1)
	go func() { _, err := m.Segment(ctx, id, "seg00050.ts", true); gone <- err }()
	waitFor(t, 5*time.Second, "the request for 50", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.sessions[id].waitingFor[50] == 1
	})
	cancel()
	select {
	case err := <-gone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("abandoned: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the abandoned request still waits")
	}
	waitFor(t, 15*time.Second, "the restart at 10", func() bool { _, _, f, r := m.state(id); return f == 10 && !r })
	// nor does one that comes with its client already gone
	if _, err := m.Segment(ctx, id, "seg00050.ts", true); !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned: %v", err)
	}
	if _, _, f, r := m.state(id); f != 10 || r {
		t.Fatalf("ffmpeg at %d, restarting %v", f, r)
	}
}

// A run that replaced the one a restart waited for (Playlist's hw→software
// fallback) is not orphaned: the restart does not launch over it, and the
// session ends up with one ffmpeg, at the requested segment.
func TestRestartDoesNotOrphanAReplacedRun(t *testing.T) {
	t.Parallel()
	m := &HLSManager{FFmpeg: slowExitFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 10 * time.Second}
	defer m.Close()
	id := startSlow(t, m)
	dir := filepath.Join(m.WorkDir, id)
	got := make(chan error, 1)
	go func() { _, err := m.segment(id, "seg00010.ts"); got <- err }()
	waitFor(t, 5*time.Second, "the restart", func() bool { _, _, _, r := m.state(id); return r })
	// the fallback relaunches while the restart waits for the old run
	m.mu.Lock()
	s := m.sessions[id]
	if err := m.launchLocked(s, "none"); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	replacement := s.cmd.Process.Pid
	m.mu.Unlock()
	waitFor(t, 8*time.Second, "the restart at 10", func() bool { _, _, f, r := m.state(id); return f == 10 && !r })
	waitFor(t, 3*time.Second, "the replaced run to end", func() bool { return !alive(replacement) })
	if cur := m.pid(id); cur == replacement || !alive(cur) {
		t.Fatalf("session ffmpeg %d (replacement %d)", cur, replacement)
	}
	list(t, dir, "seg00010.ts")
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("segment: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("not served")
	}
}

// When the old ffmpeg has not exited by restartExitWait (a stalled disk),
// the restart neither deletes its files nor launches beside it: it asks
// again, and relaunches only once the old run is gone.
func TestRestartWaitsForTheOldRunToExit(t *testing.T) {
	defer func(d time.Duration) { restartExitWait = d }(restartExitWait)
	restartExitWait = 200 * time.Millisecond
	m := &HLSManager{FFmpeg: slowExitFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SegmentWait: 10 * time.Second}
	defer m.Close()
	id := startSlow(t, m)
	dir := filepath.Join(m.WorkDir, id)
	oldCmd, oldDone, _, _ := m.state(id)
	// a segment the old run is still writing (unlisted)
	os.WriteFile(filepath.Join(dir, "seg00000.ts"), []byte("half"), 0o644)
	got := make(chan error, 1)
	go func() { _, err := m.segment(id, "seg00010.ts"); got <- err }()
	deadline := time.Now().Add(6 * time.Second)
	for {
		cmd, _, _, _ := m.state(id)
		if cmd != oldCmd {
			if !isDone(oldDone) {
				t.Fatal("relaunched while the old ffmpeg had not exited")
			}
			break
		}
		if !isDone(oldDone) {
			if _, err := os.Stat(filepath.Join(dir, "seg00000.ts")); err != nil {
				t.Fatal("the old run's file was deleted while it was still running")
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("never relaunched")
		}
		time.Sleep(20 * time.Millisecond)
	}
	list(t, dir, "seg00010.ts")
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("segment: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("not served")
	}
}

// The restart against a real ffmpeg with fMP4 segments (Apple's HEVC
// path): the far segment's decode time continues the grid (tfdt), and the
// rewritten init.mp4 still decodes the earlier run's segment.
func TestCompleteFarRequestRestartsFMP4(t *testing.T) {
	t.Parallel()
	ff := needFFmpeg(t)
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not on PATH")
	}
	clip := filepath.Join(t.TempDir(), "long.mkv")
	if b, err := exec.Command(ff, "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "90", "-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-c:a", "aac", clip).CombinedOutput(); err != nil {
		t.Fatalf("clip: %v %s", err, b)
	}
	m := &HLSManager{FFmpeg: ff, WorkDir: t.TempDir(), HW: "none", ReadRate: 3, ReadBurst: 1}
	defer m.Close()
	d := Decision{Mode: "transcode", TargetHeight: 144, VideoCodec: "h264", AudioIndex: 1, FMP4: true}
	id, err := m.Start(context.Background(), StartOptions{FileID: 1, Input: clip, Decision: d, AudioIndex: -1, DurationSec: 90})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(m.WorkDir, id)
	if _, err := m.Playlist(id); err != nil {
		t.Fatal(err)
	}
	first, err := m.segment(id, "seg00000.m4s")
	if err != nil {
		t.Fatal(err)
	}
	firstBytes, _ := os.ReadFile(first)
	far, err := m.segment(id, "seg00010.m4s")
	if err != nil {
		t.Fatalf("far segment: %v", err)
	}
	init, err := m.segment(id, "init.mp4")
	if err != nil {
		t.Fatal(err)
	}
	initBytes, _ := os.ReadFile(init)
	// init.mp4 + segment = a playable fragment; its start time is the tfdt
	startTime := func(seg []byte) float64 {
		p := filepath.Join(t.TempDir(), "frag.mp4")
		os.WriteFile(p, append(append([]byte{}, initBytes...), seg...), 0o644)
		out, err := exec.Command(probe, "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pts_time",
			"-read_intervals", "%+#1", "-of", "csv=p=0", p).Output()
		if err != nil {
			t.Fatalf("ffprobe: %v", err)
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(strings.Split(string(out), "\n")[0]), 64)
		if err != nil {
			t.Fatalf("pts %q: %v", out, err)
		}
		return f
	}
	farBytes, _ := os.ReadFile(far)
	if gap := startTime(farBytes) - startTime(firstBytes); math.Abs(gap-60) > 0.3 {
		t.Fatalf("segment 10 starts %.3f s after segment 0, want 60", gap)
	}
	if got, ok := listedDuration(dir, "seg00010.m4s"); !ok || math.Abs(got-6) > 0.1 {
		t.Fatalf("segment 10 lasts %v (%v)", got, ok)
	}
	if _, err := m.segment(id, "seg00011.m4s"); err != nil {
		t.Fatalf("next segment: %v", err)
	}
	if _, err := m.segment(id, "seg00000.m4s"); err != nil {
		t.Fatalf("earlier segment: %v", err)
	}
}
