package media

import (
	"context"
	"testing"
	"time"
)

// Sessions tells each session's owner, device, mode, hardware and speed:
// a transcode's speed only once it ran speedAfter and while it is not
// paused; a remux has no hardware and no speed.
func TestHLSSessions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC)
	m := &HLSManager{FFmpeg: fakeFFmpeg(t), WorkDir: t.TempDir(), HW: "none", SweepInterval: time.Hour, Now: func() time.Time { return now }}
	defer m.Close()
	tr, err := m.Start(context.Background(), StartOptions{UserID: 7, FileID: 3, Input: "in", Device: "iPhone",
		Decision: Decision{Mode: "transcode", VideoCodec: "hevc", TargetHeight: 720, AudioIndex: -1}, AudioIndex: -1})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	rx, err := m.Start(context.Background(), StartOptions{UserID: 8, FileID: 4, Input: "in2",
		Decision: Decision{Mode: "remux", VideoCopy: true, VideoCodec: "h264", AudioIndex: -1}, AudioIndex: -1})
	if err != nil {
		t.Fatal(err)
	}
	list := m.Sessions()
	if len(list) != 2 || list[0].ID != tr || list[1].ID != rx {
		t.Fatalf("sessions = %+v, want the transcode then the remux", list)
	}
	a, b := list[0], list[1]
	if a.UserID != 7 || a.FileID != 3 || a.Device != "iPhone" || a.Mode != "transcode" || a.HW != "none" || a.TargetHeight != 720 || !a.Running || a.Speed != 0 {
		t.Fatalf("transcode = %+v", a)
	}
	if b.Mode != "remux" || b.HW != "" || b.Speed != 0 || b.UserID != 8 {
		t.Fatalf("remux = %+v", b)
	}

	// 10 s later ffmpeg wrote 5 segments of 6 s: 3×
	now = now.Add(9 * time.Second)
	m.mu.Lock()
	m.sessions[tr].segs = 5
	m.mu.Unlock()
	if got := m.Sessions()[0].Speed; got != 3 {
		t.Fatalf("speed = %v, want 3", got)
	}
	// paused far ahead of the player: no speed, Paused
	m.mu.Lock()
	m.sessions[tr].paused = true
	m.mu.Unlock()
	if got := m.Sessions()[0]; got.Speed != 0 || !got.Paused {
		t.Fatalf("paused = %+v", got)
	}
	// an earlier run's segments seen right after a restart: no speed
	m.mu.Lock()
	m.sessions[tr].paused, m.sessions[tr].segs = false, 10000
	m.mu.Unlock()
	if got := m.Sessions()[0].Speed; got != 0 {
		t.Fatalf("speed past maxSpeed = %v, want 0", got)
	}
}
