package optimize

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/bgtask"
	"github.com/antresol-app/antresol/internal/library"
)

// disk makes the fixture's folder a library folder on a disk that can be
// taken away. stand says how it looks then: "gone", the folder with it, as
// StorageOffline sees it, or "empty", the bare mount point of an extra
// folder, which it does not look at.
func (x *svcFx) disk(stand string) (away, back func()) {
	x.t.Helper()
	must := func(err error) {
		x.t.Helper()
		if err != nil {
			x.t.Fatal(err)
		}
	}
	x.svc.Scanner = &library.Scanner{Movies: x.dir, StorageOffline: func() string {
		if _, err := os.Stat(x.dir); err != nil {
			return "offline"
		}
		return ""
	}}
	kept := x.dir + "-away"
	return func() {
			must(os.Rename(x.dir, kept))
			if stand == "empty" {
				must(os.Mkdir(x.dir, 0o755))
			}
		}, func() {
			if stand == "empty" {
				must(os.Remove(x.dir))
			}
			must(os.Rename(kept, x.dir))
		}
}

// A purge while the disk is away does not take the kept original for gone:
// it is deleted once the disk is back.
func TestPurgeWhileTheDiskIsAway(t *testing.T) {
	t.Parallel()
	for _, stand := range []string{"gone", "empty"} {
		t.Run(stand, func(t *testing.T) {
			t.Parallel()
			x := newSvcFx(t)
			ctx := context.Background()
			x.settings(nil)
			id, _ := x.video("a.mkv", gib, 10*time.Minute)
			if _, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "manual", false); err != nil {
				t.Fatal(err)
			}
			j := x.swap(1, -time.Hour)
			away, back := x.disk(stand)
			away()
			_ = x.svc.Purge(ctx)
			if _, err := x.svc.DeleteOriginals(ctx); !errors.Is(err, ErrOffline) {
				t.Errorf("DeleteOriginals while the disk is away: %v, want ErrOffline", err)
			}
			back()
			if got, _ := x.svc.Store.Get(ctx, j.ID); got.OrigUntil == nil || !exists(j.OrigPath) {
				t.Fatalf("the original was forgotten: %+v", got)
			}
			if err := x.svc.Purge(ctx); err != nil {
				t.Fatal(err)
			}
			if got, _ := x.svc.Store.Get(ctx, j.ID); got.OrigUntil != nil || exists(j.OrigPath) {
				t.Fatalf("the original stayed: %+v", got)
			}
		})
	}
}

// An original somebody deleted from a disk that is there is forgotten.
func TestPurgeForgetsADeletedOriginal(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	id, _ := x.video("a.mkv", gib, 10*time.Minute)
	x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "manual", false)
	j := x.swap(1, -time.Hour)
	x.disk("gone")
	if err := os.Remove(j.OrigPath); err != nil {
		t.Fatal(err)
	}
	if err := x.svc.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := x.svc.Store.Get(ctx, j.ID); got.OrigUntil != nil {
		t.Fatalf("still due: %+v", got)
	}
}

// Jobs wait for a disk that is away and run when it is back.
func TestQueueWaitsForTheDisk(t *testing.T) {
	t.Parallel()
	for _, stand := range []string{"gone", "empty"} {
		t.Run(stand, func(t *testing.T) {
			t.Parallel()
			x := newProbeFx(t)
			away, back := x.disk(stand)
			_, _, j := x.film("manual")
			away()
			x.cycle()
			if got := x.job(j.ID); got.State != StateQueued {
				t.Fatalf("while the disk is away: %+v", got)
			}
			if st := x.w.Progress.Snapshot().State; stand == "gone" && st != bgtask.StateOffline {
				t.Errorf("progress %q, want offline", st)
			}
			back()
			x.cycle()
			if got := x.job(j.ID); got.State != StateDone {
				t.Fatalf("after the disk is back: %+v; log %s", got, x.log)
			}
		})
	}
}

// A file deleted from a disk that is there still ends its job.
func TestDeletedFileEndsItsJob(t *testing.T) {
	t.Parallel()
	x := newProbeFx(t)
	x.disk("gone")
	x.video("Other.mp4", gib, time.Hour)
	_, src, j := x.film("manual")
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	x.cycle()
	if got := x.job(j.ID); got.State != StateSkipped || got.Reason != skipMissing {
		t.Fatalf("job %+v", got)
	}
}

// A swap a crash interrupted, the server starting while the disk is away:
// the job waits, and the swap is finished once the disk is back.
func TestRecoverWaitsForTheDisk(t *testing.T) {
	t.Parallel()
	for _, stand := range []string{"gone", "empty"} {
		t.Run(stand, func(t *testing.T) {
			t.Parallel()
			x := newProbeFx(t)
			ctx := context.Background()
			fileID, src, j := x.film("pass")
			out := strings.TrimSuffix(src, ".mp4") + ".mkv"
			tmp, orig := partName(out, j.ID), origName(src, j.ID)
			// the original went aside, the encode never came in
			if err := errors.Join(os.Rename(src, orig), os.WriteFile(tmp, []byte("encoded"), 0o644)); err != nil {
				t.Fatal(err)
			}
			j.State, j.TmpPath, j.OutPath, j.OrigPath = StateSwapping, tmp, out, orig
			if err := x.svc.Store.Set(ctx, j); err != nil {
				t.Fatal(err)
			}
			away, back := x.disk(stand)
			away()
			if err := x.w.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			x.cycle()
			if got := x.job(j.ID); got.State != StateSwapping {
				t.Fatalf("while the disk is away: %s (%s); log %s", got.State, got.Reason, x.log)
			}
			if r := x.skipReason(fileID); r != "" {
				t.Errorf("the file is skipped: %q", r)
			}
			back()
			x.cycle()
			if got := x.job(j.ID); got.State != StateDone || got.OrigUntil == nil {
				t.Fatalf("after the disk is back: %+v; log %s", got, x.log)
			}
			if p := x.filePath(fileID); p != out || !exists(out) || !exists(orig) || exists(tmp) {
				t.Errorf("row %q, out %v, original %v, temp %v", p, exists(out), exists(orig), exists(tmp))
			}
		})
	}
}
