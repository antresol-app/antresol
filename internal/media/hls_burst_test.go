package media

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestRemuxBurstCoversTenGOPs(t *testing.T) {
	t.Parallel()
	keys := func(step float64) (out []float64) {
		for i := range 100 {
			out = append(out, float64(i)*step)
		}
		return out
	}
	for _, c := range []struct {
		name  string
		rs    remuxState
		burst float64
	}{
		{"a keyframe a second", remuxState{keyframes: keys(1)}, 60},
		{"every 10 s", remuxState{keyframes: keys(10)}, 100},
		{"after a seek", remuxState{keyframes: keys(10), streamAbs: 200, runStart: 50}, 100},
		{"near the end, few keyframes left", remuxState{keyframes: keys(10), runStart: 950}, 60},
		{"past the last keyframe", remuxState{keyframes: keys(10), runStart: 995}, 60},
	} {
		if got := c.rs.burst(30); got != c.burst {
			t.Errorf("%s: %v s, want %v", c.name, got, c.burst)
		}
	}
}

// A film with a keyframe every 10 s, read at the server's own rate: the
// segments a player asks for before it starts, two at a time, come from the
// first run, and those after a seek from one more.
func TestSparseKeyframesStartWithoutRestarts(t *testing.T) {
	t.Parallel()
	ff := needFFmpeg(t)
	clip := filepath.Join(t.TempDir(), "sparse.mkv")
	if out, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24:d=400", "-c:v", "libx264",
		"-preset", "ultrafast", "-bf", "2", "-x264-params", "keyint=240:min-keyint=240:scenecut=0", clip).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	m := &HLSManager{FFmpeg: ff, WorkDir: t.TempDir(), HW: "none"}
	defer m.Close()
	id, err := m.Start(context.Background(), StartOptions{FileID: 1, Input: clip, AudioIndex: -1, DurationSec: 400,
		Decision: Decision{Mode: "remux", VideoCopy: true, VideoCodec: "h264", AudioIndex: -1, FMP4: true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.CompletePlaylist(id); !ok {
		t.Fatal("no complete playlist")
	}
	pair := func(k int) {
		t.Helper()
		var wg sync.WaitGroup
		for _, n := range []int{k, k + 1} {
			wg.Go(func() {
				if _, err := m.segment(id, fmt.Sprintf("vseg%05d.m4s", n)); err != nil {
					t.Errorf("segment %d: %v", n, err)
				}
			})
		}
		wg.Wait()
	}
	runs := func() int {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.sessions[id].remux.run
	}
	for _, k := range []int{0, 2, 4} {
		pair(k)
	}
	if n := runs(); n != 0 {
		t.Errorf("ffmpeg restarted %d times for the first six segments", n)
	}
	before := runs()
	for _, k := range []int{25, 27} {
		pair(k)
	}
	// the later of the first pair may ask first
	if n := runs() - before; n < 1 || n > 2 {
		t.Errorf("ffmpeg restarted %d times after a seek, want once", n)
	}
}

// A restart for a segment also serves the ones before it that are waited for,
// when they are close.
func TestRestartAtServesTheWaitingNeighbour(t *testing.T) {
	t.Parallel()
	var bounds []float64
	for i := range 50 {
		bounds = append(bounds, float64(i)*6)
	}
	for _, c := range []struct {
		waiting []int
		want    int
	}{
		{nil, 20},
		{[]int{20}, 20},
		{[]int{19, 20}, 19},
		{[]int{18, 19, 20}, 18},
		{[]int{2, 20}, 20},  // an abandoned one far behind
		{[]int{20, 21}, 20}, // the run reaches the later one
	} {
		rs := &remuxState{grid: &remuxGrid{bounds: bounds, end: 300}, waitingFor: map[int]int{}}
		for _, k := range c.waiting {
			rs.waitingFor[k]++
		}
		if got := rs.restartAt(20, 30); got != c.want {
			t.Errorf("waiting %v: restart at %d, want %d", c.waiting, got, c.want)
		}
	}
}

// Two segments asked for at once past the burst: the second's restart killed
// the run the first waited for, and the first got nothing until SegmentWait.
func TestRestartKeepsTheWaitingNeighbour(t *testing.T) {
	t.Parallel()
	ff := needFFmpeg(t)
	clip := filepath.Join(t.TempDir(), "pair.mkv")
	if out, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x90:r=24:d=300", "-c:v", "libx264",
		"-preset", "ultrafast", "-bf", "2", "-x264-params", "keyint=72:min-keyint=72:scenecut=0", clip).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	m := &HLSManager{FFmpeg: ff, WorkDir: t.TempDir(), HW: "none", ReadBurst: 6, ReadRate: 0.1, SegmentWait: 20 * time.Second}
	defer m.Close()
	id, err := m.Start(context.Background(), StartOptions{FileID: 1, Input: clip, AudioIndex: -1, DurationSec: 300,
		Decision: Decision{Mode: "remux", VideoCopy: true, VideoCodec: "h264", AudioIndex: -1, FMP4: true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.CompletePlaylist(id); !ok {
		t.Fatal("no complete playlist")
	}
	if _, err := m.segment(id, "vseg00000.m4s"); err != nil {
		t.Fatal(err)
	}
	// Another request waits for segment 5 when the one for segment 6, past
	// what the burst reads, restarts ffmpeg: the new run serves both.
	m.mu.Lock()
	rs := m.sessions[id].remux
	rs.waitingFor[5]++
	m.mu.Unlock()
	for _, k := range []int{6, 5} {
		if _, err := m.segment(id, fmt.Sprintf("vseg%05d.m4s", k)); err != nil {
			t.Errorf("segment %d: %v", k, err)
		}
	}
	// a far request whose client has gone moves nothing
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Segment(gone, id, "vseg00040.m4s", true); !errors.Is(err, context.Canceled) {
		t.Errorf("abandoned: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if rs.run != 1 {
		t.Errorf("ffmpeg restarted %d times, want once for both", rs.run)
	}
}
