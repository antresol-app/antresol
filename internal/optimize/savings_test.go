package optimize

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/disk"
)

// savingsFx is a Service over disks that are given, not read.
type savingsFx struct {
	*fx
	svc  *Service
	vols []disk.Volume
	n    int
}

func newSavingsFx(t *testing.T, vols ...disk.Volume) *savingsFx {
	x := &savingsFx{fx: newFx(t), vols: vols}
	x.svc = &Service{DB: x.db, Store: Store{DB: x.db, Now: func() time.Time { return t0 }}, Now: func() time.Time { return t0 },
		Volumes: func() []disk.Volume { return x.vols }}
	return x
}

// done stores a finished job of a file at path: the original of before bytes
// became after bytes, finished at `at`; kept: the original is still there
// until `until`.
func (x *savingsFx) done(path string, before, after int64, at time.Time, until *time.Time) {
	x.t.Helper()
	ctx := context.Background()
	x.n++
	f := addFile(x.t, x.db, path)
	if _, err := x.svc.Store.Enqueue(ctx, []Job{{FileID: f, Source: "auto", SrcPath: path, SizeBefore: before}}); err != nil {
		x.t.Fatal(err)
	}
	j, err := x.svc.Store.Get(ctx, int64(x.n))
	if err != nil {
		x.t.Fatal(err)
	}
	j.State, j.OutPath, j.SizeAfter, j.FinishedAt = StateDone, path, after, &at
	if until != nil {
		j.OrigPath, j.OrigUntil = filepath.Join(filepath.Dir(path), ".o"+filepath.Base(path)+originalMarker+"1"), until
	}
	if err := x.svc.Store.Set(ctx, j); err != nil {
		x.t.Fatal(err)
	}
}

func TestSavingsEmpty(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t, disk.Volume{Roots: []string{"/m"}, Used: 600, Total: 1000})
	got, err := x.svc.Savings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Files != 0 || got.Saved != 0 || got.Pending != 0 || got.PendingDate != nil || got.PendingLastDate != nil || got.SavedLast30Days != 0 {
		t.Errorf("nothing compressed: %+v", got)
	}
	if len(got.Disks) != 1 || got.Disks[0].Total != 1000 || got.Disks[0].Used != 600 || got.Disks[0].Free != 400 || got.Disks[0].Saved != 0 {
		t.Errorf("the disk is still reported: %+v", got.Disks)
	}
}

func TestSavingsOneDisk(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t, disk.Volume{Roots: []string{"/m/movies"}, Used: 600, Total: 1000})
	x.done("/m/movies/a.mkv", 100, 40, t0.Add(-24*time.Hour), nil)
	x.done("/m/movies/b.mkv", 50, 30, t0.Add(-40*24*time.Hour), nil)
	// a file under no folder is on no disk, even when there is only one: the headline has it
	x.done("/elsewhere/c.mkv", 10, 5, t0.Add(-time.Hour), nil)
	// a failed job saved nothing
	x.exec(`INSERT INTO optimize_jobs(file_id, source, params_json, state, src_path, size_before, size_after, created_at) VALUES(99, 'auto', '{}', 'failed', '/m/movies/x.mkv', 900, 1, '2026-11-01T00:00:00Z')`)
	got, err := x.svc.Savings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Saved != 85 || got.Files != 3 || got.SavedLast30Days != 65 || got.Pending != 0 || got.PendingDate != nil {
		t.Errorf("overall: %+v", got)
	}
	if len(got.Disks) != 1 || got.Disks[0].Saved != 80 {
		t.Errorf("the disk gets what is under its folder: %+v", got.Disks)
	}
}

// A job that was reverted or cancelled saved nothing: it is in no sum, and not
// among the files compressed.
func TestSavingsRevertedJobIsNotCounted(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t, disk.Volume{Roots: []string{"/m"}, Used: 600, Total: 1000})
	x.done("/m/a.mkv", 100, 40, t0, nil)
	x.done("/m/b.mkv", 200, 50, t0, nil)
	x.done("/m/c.mkv", 300, 100, t0, nil)
	x.exec(`UPDATE optimize_jobs SET state='reverted' WHERE id=2`)
	x.exec(`UPDATE optimize_jobs SET state='cancelled' WHERE id=3`)
	got, err := x.svc.Savings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Saved != 60 || got.Files != 1 || got.SavedLast30Days != 60 || got.Disks[0].Saved != 60 {
		t.Errorf("only the finished job counts: %+v", got)
	}
}

// A file that was deleted keeps its saving in the headline (the history) and
// leaves the disk's bar: there is nothing on the disk for it. A file that the
// library marked missing is the same.
func TestSavingsDeletedFileIsOnNoDisk(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t, disk.Volume{Roots: []string{"/m"}, Used: 600, Total: 1000})
	x.done("/m/kept.mkv", 100, 40, t0, nil)
	x.done("/m/deleted.mkv", 200, 50, t0, nil)
	x.done("/m/trashed.mkv", 300, 100, t0, nil)
	x.exec(`DELETE FROM files WHERE path='/m/deleted.mkv'`)
	x.exec(`UPDATE files SET missing_since='2026-11-28T00:00:00Z' WHERE path='/m/trashed.mkv'`)
	got, err := x.svc.Savings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Saved != 60+150+200 || got.Files != 3 || got.SavedLast30Days != 410 {
		t.Errorf("the headline is the history: %+v", got)
	}
	if got.Disks[0].Saved != 60 {
		t.Errorf("the bar has only what is still there: %+v", got.Disks)
	}
}

// A file that was moved is put on the disk of the folder it is in now.
func TestSavingsMovedFileFollowsItsPath(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t,
		disk.Volume{Roots: []string{"/a"}, Used: 600, Total: 1000},
		disk.Volume{Roots: []string{"/b"}, Used: 100, Total: 2000})
	x.done("/a/1.mkv", 100, 40, t0, nil)
	x.done("/a/2.mkv", 200, 50, t0, nil)
	x.exec(`UPDATE files SET path='/b/sub/2.mkv' WHERE path='/a/2.mkv'`) // its row moved; the job still names /a
	got, err := x.svc.Savings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Saved != 210 || got.Disks[0].Saved != 60 || got.Disks[1].Saved != 150 {
		t.Errorf("by the current path: %+v", got)
	}
	// moved out of every folder: on no disk
	x.exec(`UPDATE files SET path='/elsewhere/2.mkv' WHERE path='/b/sub/2.mkv'`)
	if got, _ = x.svc.Savings(context.Background()); got.Saved != 210 || got.Disks[0].Saved != 60 || got.Disks[1].Saved != 0 {
		t.Errorf("under no folder: %+v", got)
	}
}

// What lies under the folder of a disk that is away is never put on another
// disk's bar: it is in the headline only.
func TestSavingsAwayDiskIsNotAnotherDisk(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t,
		disk.Volume{Roots: []string{"/a"}, Used: 600, Total: 1000},
		disk.Volume{Roots: []string{"/b"}, Away: true})
	x.done("/a/1.mkv", 100, 40, t0, nil)
	x.done("/b/2.mkv", 500, 100, t0, nil)
	got, err := x.svc.Savings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Saved != 460 || len(got.Disks) != 1 || got.Disks[0].Saved != 60 {
		t.Errorf("one bar, with its own files only: %+v", got)
	}
	// the same with the away disk alone: no bar, the headline stands
	x.vols = []disk.Volume{{Roots: []string{"/b"}, Away: true}}
	if got, _ = x.svc.Savings(context.Background()); got.Saved != 460 || got.Disks == nil || len(got.Disks) != 0 {
		t.Errorf("no disk to draw: %+v", got)
	}
}

func TestSavingsTwoDisks(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t,
		disk.Volume{Roots: []string{"/a/movies", "/a/series"}, Used: 600, Total: 1000},
		disk.Volume{Roots: []string{"/b/movies"}, Used: 100, Total: 2000})
	x.done("/a/movies/1.mkv", 100, 40, t0, nil)
	x.done("/a/series/s/2.mkv", 200, 100, t0, nil)
	x.done("/b/movies/3.mkv", 1000, 300, t0, nil)
	x.done("/gone/4.mkv", 70, 20, t0, nil) // in no folder: in the total only
	got, err := x.svc.Savings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Saved != 60+100+700+50 || len(got.Disks) != 2 {
		t.Fatalf("overall: %+v", got)
	}
	if a, b := got.Disks[0], got.Disks[1]; a.Saved != 160 || a.Free != 400 || b.Saved != 700 || b.Free != 1900 || len(a.Roots) != 2 {
		t.Errorf("per disk: %+v %+v", a, b)
	}
}

func TestSavingsPendingIsNotSaved(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t, disk.Volume{Roots: []string{"/m"}, Used: 600, Total: 1000})
	soon, later := t0.Add(24*time.Hour), t0.Add(72*time.Hour)
	x.done("/m/a.mkv", 100, 40, t0, &later)
	x.done("/m/b.mkv", 100, 60, t0, &soon)
	got, err := x.svc.Savings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.Saved != 0 || got.Disks[0].Saved != 0 || got.SavedLast30Days != 0 {
		t.Errorf("an original that is kept has freed nothing: %+v", got)
	}
	if got.Pending != 100 || got.PendingDate == nil || !got.PendingDate.Equal(soon) || got.Files != 2 {
		t.Errorf("pending: %+v", got)
	}
	// the first purge and the last: the app says «до» when they are on different days
	if got.PendingLastDate == nil || !got.PendingLastDate.Equal(later) {
		t.Errorf("last purge: %+v", got.PendingLastDate)
	}
	// the purge clears the date: the saving moves from pending to saved
	if _, err := x.db.Exec(`UPDATE optimize_jobs SET orig_until=NULL WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	got, _ = x.svc.Savings(context.Background())
	if got.Saved != 40 || got.Pending != 60 || got.PendingDate == nil || !got.PendingDate.Equal(later) || got.PendingLastDate == nil || !got.PendingLastDate.Equal(later) {
		t.Errorf("after one purge: %+v", got)
	}
}

func TestSavingsAFileCompressedTwiceIsOneFile(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t, disk.Volume{Roots: []string{"/m"}, Used: 600, Total: 1000})
	x.done("/m/a.mkv", 100, 60, t0, nil)
	x.exec(`INSERT INTO optimize_jobs(file_id, source, params_json, state, src_path, out_path, size_before, size_after, created_at, finished_at)
		VALUES(1, 'manual', '{}', 'done', '/m/a.mkv', '/m/a.mkv', 60, 30, '2026-11-28T00:00:00Z', '2026-11-28T00:00:00Z')`)
	got, _ := x.svc.Savings(context.Background())
	if got.Files != 1 || got.Saved != 70 {
		t.Errorf("%+v", got)
	}
}

func TestSavingsWithoutDisks(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t)
	x.done("/m/a.mkv", 100, 40, t0, nil)
	got, err := x.svc.Savings(context.Background())
	if err != nil || got.Saved != 60 || got.Disks == nil || len(got.Disks) != 0 {
		t.Errorf("a server whose folders cannot be read still counts: %+v %v", got, err)
	}
}
