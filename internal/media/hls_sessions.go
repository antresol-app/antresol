package media

import (
	"slices"
	"strings"
	"time"
)

// SessionInfo is what an HLS session does now, as the admin's «Задачи →
// Сейчас» shows it: whose it is, which file, how it is made and how fast.
type SessionInfo struct {
	ID     string
	UserID int64
	FileID int64
	Device string
	// Mode is the decision's: remux (the video copied) or transcode.
	Mode string
	// HW is the hardware mode of a transcode's ffmpeg ("none": software);
	// "" for a remux, which encodes no video.
	HW string
	// TargetHeight is a transcode's picture height (0: the source's);
	// OutHEVC: it encodes HEVC rather than H.264.
	TargetHeight int
	OutHEVC      bool
	StartedAt    time.Time
	// Running: ffmpeg works on it (not finished); Paused: ffmpeg stands, far
	// enough ahead of the player.
	Running, Paused bool
	// Speed is how many seconds of the film a transcode's running ffmpeg
	// makes in a second, from the segments it wrote since it started (0:
	// not known yet, paused, finished, or a remux).
	Speed float64
}

// speedAfter is how long a transcode runs before its speed is told: the
// first segments come at the burst's full speed and say little.
const speedAfter = 5 * time.Second

// maxSpeed bounds a believable transcode speed.
const maxSpeed = 60.0

// Sessions lists the sessions, the oldest first. It reads only what the
// manager keeps in memory (the segment counts of the last sweep).
func (m *HLSManager) Sessions() []SessionInfo {
	m.init()
	now := m.Now()
	m.mu.Lock()
	out := make([]SessionInfo, 0, len(m.sessions))
	for _, s := range m.sessions {
		running := s.done != nil && !isDone(s.done)
		in := SessionInfo{ID: s.id, UserID: s.uid, FileID: s.fileID, Device: s.device, Mode: s.d.Mode, StartedAt: s.created,
			Running: running, Paused: s.paused && running}
		if !s.d.VideoCopy {
			in.Mode, in.HW, in.TargetHeight, in.OutHEVC = "transcode", s.hw, s.d.TargetHeight, s.d.OutHEVC
			if elapsed := now.Sub(s.launchedAt); running && !s.paused && !s.launchedAt.IsZero() && elapsed >= speedAfter {
				// a restart's count may still see an earlier run's segments: a figure past
				// any encoder's is that, not a speed
				if made := float64(s.segs-s.firstSeg) * segmentSeconds; made > 0 && made/elapsed.Seconds() <= maxSpeed {
					in.Speed = made / elapsed.Seconds()
				}
			}
		} else {
			in.Mode = "remux"
		}
		out = append(out, in)
	}
	m.mu.Unlock()
	slices.SortFunc(out, func(a, b SessionInfo) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}
