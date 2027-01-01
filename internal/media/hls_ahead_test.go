package media

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitingSession is a session whose ffmpeg has listed what list says.
func waitingSession(t *testing.T, list string) (m *HLSManager, playlist string) {
	t.Helper()
	m = &HLSManager{FFmpeg: "ffmpeg", WorkDir: t.TempDir(), HW: "none"}
	m.init()
	dir := t.TempDir()
	playlist = filepath.Join(dir, "index.m3u8")
	if err := os.WriteFile(playlist, []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.sessions["s"] = &session{id: "s", dir: dir, done: make(chan struct{}), cancel: func() {}, last: time.Now(), lastData: time.Now(), reqSeg: -1, stderr: &tailBuf{max: 10}}
	m.mu.Unlock()
	t.Cleanup(func() {
		m.mu.Lock()
		delete(m.sessions, "s")
		m.mu.Unlock()
		m.Close()
	})
	return m, playlist
}

// A film with a keyframe every 10 s: ffmpeg has listed one segment and lists
// the next ones a moment later. The first answer has them: with one segment
// hls.js ran dry before it asked again, 10 s later.
func TestPlaylistAheadOutlastsTheReload(t *testing.T) {
	head, seg := "#EXTM3U\n#EXT-X-TARGETDURATION:10\n", "#EXTINF:10.333000,\nseg.m4s\n"
	m, playlist := waitingSession(t, head+seg)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = os.WriteFile(playlist+".new", []byte(head+strings.Repeat(seg, 4)), 0o644)
		_ = os.Rename(playlist+".new", playlist)
	}()
	p, err := m.PlaylistAhead(context.Background(), "s")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); strings.Count(string(b), "#EXTINF") != 4 {
		t.Fatalf("the first answer runs dry:\n%s", b)
	}
}

func TestListsEnough(t *testing.T) {
	t.Parallel()
	head := "#EXTM3U\n#EXT-X-TARGETDURATION:10\n"
	seg := "#EXTINF:10.333000,\nseg.m4s\n"
	for name, c := range map[string]struct {
		list string
		want bool
	}{
		"one segment":      {head + seg, false},
		"two":              {head + strings.Repeat(seg, 2), false},
		"three":            {head + strings.Repeat(seg, 3), true},
		"a short film":     {head + seg + "#EXT-X-ENDLIST\n", true},
		"nothing but head": {head, false},
	} {
		if got := listsEnough(c.list); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A source too slow to fill the list holds the first answer for listAhead at
// most, and the answers after it not at all.
func TestPlaylistAheadSlowSource(t *testing.T) {
	m, _ := waitingSession(t, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\nseg00000.ts\n")
	for i, most := range []time.Duration{listAhead + time.Second, listAhead / 2} {
		began := time.Now()
		if _, err := m.PlaylistAhead(context.Background(), "s"); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took > most {
			t.Errorf("answer %d took %v", i, took)
		}
	}
}
