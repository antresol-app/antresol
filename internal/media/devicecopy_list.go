package media

import (
	"cmp"
	"slices"
	"time"
)

// CopyJob is a device copy being made or waiting for its turn, as the
// admin's «Задачи → Сейчас» shows it.
type CopyJob struct {
	ID     string
	UserID int64
	FileID int64
	State  string  // CopyQueued or CopyRunning
	Done   float64 // 0..1
	// VideoCopy: the video is copied, not re-encoded; HW the hardware mode
	// of a re-encode ("none": software; "" before it starts).
	VideoCopy bool
	HW        string
	QueuedAt  time.Time
	StartedAt time.Time // zero while queued
}

// setHW records the hardware mode the job's ffmpeg runs with.
func (c *DeviceCopies) setHW(j *copyJob, hw string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !j.plan.VideoCopy {
		j.hw = hw
	}
}

// Jobs lists the copies being made, then the queued ones in their order.
func (c *DeviceCopies) Jobs() []CopyJob {
	c.init()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []CopyJob
	for _, j := range c.jobs {
		if j.state != CopyQueued && j.state != CopyRunning {
			continue
		}
		out = append(out, CopyJob{ID: j.id, UserID: j.uid, FileID: j.key.FileID, State: j.state, Done: j.progress,
			VideoCopy: j.plan.VideoCopy, HW: j.hw, QueuedAt: j.queuedAt, StartedAt: j.startedAt})
	}
	slices.SortFunc(out, func(a, b CopyJob) int {
		if a.State != b.State {
			if a.State == CopyRunning {
				return -1
			}
			return 1
		}
		return cmp.Or(a.QueuedAt.Compare(b.QueuedAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}
