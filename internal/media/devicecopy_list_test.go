package media

import (
	"testing"
	"time"
)

// Jobs lists the copy being made first (its share done, when it started),
// then the queued ones in the order they were asked for; ready copies are
// not listed.
func TestDeviceCopyJobs(t *testing.T) {
	t.Parallel()
	f := newFakeCopies(t, t.TempDir(), 10)
	f.gate = make(chan struct{})
	reenc := testPlan
	reenc.VideoCopy, reenc.DurationMs = false, 1000
	a, err := f.Request(t.Context(), 1, testKey(1), "/m/a.mkv", reenc)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, f.DeviceCopies, a.ID, CopyRunning)
	f.clock.add(time.Minute)
	b, err := f.Request(t.Context(), 2, testKey(2), "/m/b.mkv", testPlan)
	if err != nil {
		t.Fatal(err)
	}
	jobs := f.Jobs()
	if len(jobs) != 2 || jobs[0].ID != a.ID || jobs[1].ID != b.ID {
		t.Fatalf("jobs = %+v", jobs)
	}
	run, q := jobs[0], jobs[1]
	if run.State != CopyRunning || run.UserID != 1 || run.FileID != 1 || run.VideoCopy || run.HW != "none" && run.HW != "" || run.StartedAt.IsZero() {
		t.Fatalf("running = %+v", run)
	}
	if q.State != CopyQueued || q.UserID != 2 || !q.VideoCopy || !q.StartedAt.IsZero() || !q.QueuedAt.After(run.QueuedAt) {
		t.Fatalf("queued = %+v", q)
	}
	close(f.gate)
	waitState(t, f.DeviceCopies, b.ID, CopyReady)
	if jobs := f.Jobs(); len(jobs) != 0 {
		t.Fatalf("after: %+v", jobs)
	}
}
