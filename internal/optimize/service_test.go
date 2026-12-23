package optimize

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/schedule"
)

// anytime is a shared window that is always open.
var anytime = schedule.Schedule{Mode: "now", Windows: []schedule.Window{}}

// never is a viewer who is never there.
func never() bool { return false }

// svcFx is a Service over a library on disk.
type svcFx struct {
	*fx
	svc    *Service
	kicked int
	abort  []int64
}

func newSvcFx(t *testing.T) *svcFx {
	x := &svcFx{fx: newFx(t)}
	x.svc = &Service{
		DB:      x.db,
		Store:   Store{DB: x.db, Now: func() time.Time { return t0 }},
		Checker: Checker{DB: x.db},
		Now:     func() time.Time { return t0 },
		Abort:   func(id int64) { x.abort = append(x.abort, id) },
		Kick:    func() { x.kicked++ },
	}
	return x
}

// settings stores the settings with the video rule (HEVC) on.
func (x *svcFx) settings(mut func(*Settings)) Settings {
	x.t.Helper()
	s := Defaults()
	s.Video.HEVC = true
	if mut != nil {
		mut(&s)
	}
	out, err := Save(context.Background(), x.db, s)
	if err != nil {
		x.t.Fatal(err)
	}
	return out
}

// video is a movie of an H.264 file of size bytes that plays for dur, with
// a cached probe; a sparse file, so a few gigabytes cost nothing.
func (x *svcFx) video(name string, size int64, dur time.Duration) (int64, string) {
	x.t.Helper()
	id, path := x.movie(name)
	if err := os.Truncate(path, size); err != nil {
		x.t.Fatal(err)
	}
	pr := media.ProbeResult{DurationMs: dur.Milliseconds(),
		Video: &media.VideoStream{Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8},
		Audio: []media.AudioStream{{Codec: "ac3", Channels: 2}}}
	raw, _ := json.Marshal(pr)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, string(raw), id)
	return id, path
}

const gib = int64(1) << 30

// swap does what the worker does for a queued job: moves the original
// aside, puts a smaller file in its place and marks the job done.
func (x *svcFx) swap(jobID int64, keep time.Duration) Job {
	x.t.Helper()
	ctx := context.Background()
	j, err := x.svc.Store.Get(ctx, jobID)
	if err != nil {
		x.t.Fatal(err)
	}
	tmp := j.SrcPath + ".part"
	if err := os.WriteFile(tmp, make([]byte, 50), 0o644); err != nil {
		x.t.Fatal(err)
	}
	orig := filepath.Join(filepath.Dir(j.SrcPath), "."+filepath.Base(j.SrcPath)+".vault-optimized-"+"1")
	out := j.SrcPath[:len(j.SrcPath)-len(filepath.Ext(j.SrcPath))] + ".new.mkv"
	if err := (*library.Scanner)(nil).ReplaceFile(ctx, x.db, j.FileID, j.SrcPath, tmp, out, orig); err != nil {
		x.t.Fatal(err)
	}
	until := t0.Add(keep)
	j.State, j.OutPath, j.OrigPath, j.SizeAfter, j.OrigUntil = StateDone, out, orig, 50, &until
	if err := x.svc.Store.Set(ctx, j); err != nil {
		x.t.Fatal(err)
	}
	return j
}

func (x *svcFx) filePath(id int64) string {
	x.t.Helper()
	var p string
	if err := x.db.QueryRow(`SELECT path FROM files WHERE id=?`, id).Scan(&p); err != nil {
		x.t.Fatal(err)
	}
	return p
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestEstimateLibrary(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	a, _ := x.video("a.mkv", gib, 10*time.Minute)
	b, _ := x.video("b.mkv", gib, 10*time.Minute)
	x.exec(`UPDATE files SET probe_json=NULL WHERE id=?`, b) // nothing is known of it
	_, linked := x.video("hl.mkv", gib, 10*time.Minute)
	if err := os.Link(linked, filepath.Join(x.dir, "other.mkv")); err != nil {
		t.Fatal(err)
	}
	hevc, _ := x.video("hevc.mkv", gib, 10*time.Minute)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, `{"DurationMs":600000,"Video":{"Codec":"hevc","Width":1920,"Height":1080},"Audio":[]}`, hevc)

	est, err := x.svc.Estimate(ctx, Scope{Library: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if est.Files != 1 || est.Bytes != gib {
		t.Fatalf("estimate %+v, want only file %d (%d bytes)", est, a, gib)
	}
	if est.EstBytes <= 0 || est.EstBytes >= est.Bytes {
		t.Errorf("EstBytes %d should be a saving on %d", est.EstBytes, est.Bytes)
	}
	want := map[string]int{"hardlink": 1, "no_probe": 1, "conforms": 1}
	for k, v := range want {
		if est.Skipped[k] != v {
			t.Errorf("skipped[%s] = %d, want %d (%v)", k, est.Skipped[k], v, est.Skipped)
		}
	}
	// an estimate changes nothing
	if n, _ := x.svc.Store.InState(ctx, StateQueued); len(n) != 0 {
		t.Errorf("estimate queued %d jobs", len(n))
	}
	if sk, _ := x.svc.Store.Skipped(ctx); len(sk) != 0 {
		t.Errorf("estimate remembered skips: %v", sk)
	}
	// params from the caller replace the settings
	est, err = x.svc.Estimate(ctx, Scope{Library: true}, &Params{Kind: "video", MaxHeight: 720, Quality: "compact"})
	if err != nil || est.Files != 2 || est.Skipped["conforms"] != 0 {
		t.Errorf("with a 720p cap the HEVC file is taller than the cap and goes too: %+v %v", est, err)
	}
}

func TestEnqueuePassPriority(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	small, sp := x.video("small.mkv", gib, 10*time.Minute)
	big, bp := x.video("big.mkv", 4*gib, 10*time.Minute)
	n, err := x.svc.Enqueue(ctx, Scope{Library: true}, nil, "pass", false)
	if err != nil || n != 2 {
		t.Fatalf("Enqueue: %d %v", n, err)
	}
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	byFile := map[int64]Job{}
	for _, j := range jobs {
		byFile[j.FileID] = j
	}
	s, b := byFile[small], byFile[big]
	if s.Priority <= 0 || b.Priority <= s.Priority {
		t.Errorf("priorities small %d big %d: the bigger saving goes first, in MB", s.Priority, b.Priority)
	}
	if wantMB := (b.SizeBefore - b.EstAfter) >> 20; int64(b.Priority) != wantMB {
		t.Errorf("big priority %d, want est saving %d MB", b.Priority, wantMB)
	}
	if b.Source != "pass" || b.SrcPath != bp || s.SrcPath != sp || b.Title == "" || b.State != StateQueued || b.Now {
		t.Errorf("job %+v", b)
	}
	fi, _ := os.Stat(bp)
	if b.SizeBefore != fi.Size() || b.Stamp != Stamp(fi.Size(), fi.ModTime(), b.Params) || !b.Params.HEVC {
		t.Errorf("stamp/params %+v", b)
	}
	if x.kicked != 1 {
		t.Errorf("worker kicked %d times", x.kicked)
	}
	// the same again queues nothing, and does not kick
	if n, _ := x.svc.Enqueue(ctx, Scope{Library: true}, nil, "pass", false); n != 0 || x.kicked != 1 {
		t.Errorf("second pass: %d jobs, %d kicks", n, x.kicked)
	}
}

func TestEnqueueManualAndNow(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	// at 1.1 Mbit/s the picture is already at HEVC's floor rate: the saving
	// is under the threshold (not_worth) for a pass, but a hand pick takes it
	id, _ := x.video("lean.mkv", 1_400_000, 10*time.Second)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, `{"DurationMs":10000,"Video":{"Codec":"h264","Width":1920,"Height":1080,"BitRate":1100000},"Audio":[]}`, id)
	if n, _ := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "pass", false); n != 0 {
		t.Fatalf("a pass took a file that is not worth it: %d", n)
	}
	n, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "manual", true)
	if err != nil || n != 1 {
		t.Fatalf("manual: %d %v", n, err)
	}
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	if len(jobs) != 1 || !jobs[0].Now || jobs[0].Source != "manual" {
		t.Errorf("jobs %+v", jobs)
	}
}

func TestEnqueueRuleOffAndNoProbe(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	// only the video rule is on: a lossless track is not the optimizer's business
	x.settings(nil)
	item := x.item("track", 0)
	fl, flPath := x.file(item, "song.flac")
	x.track(item, fl, 0)
	os.Truncate(flPath, 30<<20)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, `{"DurationMs":240000,"Audio":[{"Codec":"flac","Channels":2}]}`, fl)
	noprobe, _ := x.movie("fresh.mkv") // probe_json NULL: the scan has not read it yet
	n, err := x.svc.Enqueue(ctx, Scope{Library: true}, nil, "pass", false)
	if err != nil || n != 0 {
		t.Fatalf("Enqueue: %d %v", n, err)
	}
	// the music rule on: the track is taken
	x.settings(func(s *Settings) { s.Music.Lossless = true })
	if n, err := x.svc.Enqueue(ctx, Scope{Library: true}, nil, "pass", false); err != nil || n != 1 {
		t.Fatalf("with the music rule: %d %v", n, err)
	}
	// a file nobody probed yet is not remembered as judged: its stamp would
	// never change when the probe arrives
	if sk, _ := x.svc.Store.Skipped(ctx); len(sk) != 0 {
		_, has := sk[noprobe]
		t.Errorf("skip remembered (for the unprobed file: %v): %v", has, sk)
	}
}

func TestEnqueueRemembersJudgedFile(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	id, _ := x.video("a.mkv", gib, 10*time.Minute)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, `{"DurationMs":600000,"Video":{"Codec":"hevc","Width":1920,"Height":1080,"BitRate":9000000},"Audio":[]}`, id)
	if n, _ := x.svc.Enqueue(ctx, Scope{Library: true}, nil, "pass", false); n != 0 {
		t.Fatalf("queued %d", n)
	}
	if sk, _ := x.svc.Store.SkipReasons(ctx); sk[id] != "conforms" {
		t.Errorf("reasons %v, want conforms for %d", sk, id)
	}
	est, _ := x.svc.Estimate(ctx, Scope{Library: true}, nil)
	if est.Skipped["tried"] != 1 {
		t.Errorf("a judged file is counted as tried: %v", est.Skipped)
	}
}

func TestAutoEnqueueOnlyNewFiles(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	old, _ := x.video("old.mkv", gib, 10*time.Minute)
	// no rule on: nothing happens
	if err := x.svc.AutoEnqueue(ctx); err != nil {
		t.Fatal(err)
	}
	x.settings(func(s *Settings) { s.Auto = true })
	fresh, _ := x.video("new.mkv", gib, 10*time.Minute)
	if err := x.svc.AutoEnqueue(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	if len(jobs) != 1 || jobs[0].FileID != fresh || jobs[0].Source != "auto" {
		t.Fatalf("jobs %+v, want one auto job for %d (not %d)", jobs, fresh, old)
	}
	// with Auto off the existing rule queues nothing
	x.exec(`DELETE FROM optimize_jobs`)
	x.settings(func(s *Settings) { s.Auto = false })
	x.video("newer.mkv", gib, 10*time.Minute)
	if err := x.svc.AutoEnqueue(ctx); err != nil {
		t.Fatal(err)
	}
	if jobs, _ := x.svc.Store.InState(ctx, StateQueued); len(jobs) != 0 {
		t.Errorf("auto off, yet %d jobs", len(jobs))
	}
}

func TestRevertRestoresAndSkips(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	id, src := x.video("a.mkv", gib, 10*time.Minute)
	if n, _ := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "manual", false); n != 1 {
		t.Fatal("not queued")
	}
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	before, _ := os.Stat(src)
	j := x.swap(jobs[0].ID, time.Hour)
	if x.filePath(id) == src {
		t.Fatal("the swap did not move the row")
	}
	if err := x.svc.Revert(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if x.filePath(id) != src {
		t.Errorf("row at %s, want %s", x.filePath(id), src)
	}
	fi, err := os.Stat(src)
	if err != nil || fi.Size() != before.Size() || exists(j.OutPath) || exists(j.OrigPath) {
		t.Errorf("disk: %v out %v orig %v", err, exists(j.OutPath), exists(j.OrigPath))
	}
	got, _ := x.svc.Store.Get(ctx, j.ID)
	if got.State != StateReverted || got.OrigPath != "" || got.OrigUntil != nil {
		t.Errorf("job %+v", got)
	}
	// the file is remembered as judged, so no auto or pass takes it again
	sk, _ := x.svc.Store.Skipped(ctx)
	if sk[id] != Stamp(fi.Size(), fi.ModTime(), j.Params) {
		t.Errorf("skip stamp %q", sk[id])
	}
	if r, _ := x.svc.Store.SkipReasons(ctx); r[id] != "reverted" {
		t.Errorf("reason %q", r[id])
	}
	if n, _ := x.svc.Enqueue(ctx, Scope{Library: true}, nil, "pass", false); n != 0 {
		t.Errorf("a pass took the reverted file again")
	}
	// the totals no longer count the original as kept
	if tot, _ := x.svc.Store.Totals(ctx); tot.PendingOriginals != 0 || tot.Freed != 0 {
		t.Errorf("totals %+v", tot)
	}
}

func TestRevertOnlyLatest(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	id, _ := x.video("a.mkv", gib, 10*time.Minute)
	x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "manual", false)
	old := x.swap(1, time.Hour)
	// a second job of the same file, finished later (a hand-made one: the
	// optimized file is encoded again)
	x.exec(`INSERT INTO optimize_jobs(file_id, source, params_json, state, src_path, out_path, orig_path, created_at) VALUES(?, 'manual', '{}', 'done', ?, ?, ?, '2026-11-28T12:00:00Z')`,
		id, old.OutPath, old.OutPath, old.OrigPath+"2")
	if err := x.svc.Revert(ctx, old.ID); !errors.Is(err, ErrNotLatest) {
		t.Errorf("Revert of an older job: %v, want ErrNotLatest", err)
	}
	if !exists(old.OutPath) || !exists(old.OrigPath) {
		t.Error("the refused revert touched the disk")
	}
	// a job that is not done cannot be reverted
	x.exec(`UPDATE optimize_jobs SET state='failed' WHERE id=2`)
	x.exec(`UPDATE optimize_jobs SET state='failed' WHERE id=1`)
	if err := x.svc.Revert(ctx, 1); !errors.Is(err, ErrNotLatest) {
		t.Errorf("Revert of a failed job: %v", err)
	}
	if err := x.svc.Revert(ctx, 99); err == nil {
		t.Error("Revert of no job succeeded")
	}
}

func TestRevertAfterPurge(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	id, _ := x.video("a.mkv", gib, 10*time.Minute)
	x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "manual", false)
	j := x.swap(1, -time.Hour)
	if err := x.svc.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if err := x.svc.Revert(ctx, j.ID); !errors.Is(err, ErrOriginalGone) {
		t.Fatalf("Revert after the purge: %v, want ErrOriginalGone", err)
	}
	if !exists(j.OutPath) {
		t.Error("the optimized file is gone")
	}
	if got, _ := x.svc.Store.Get(ctx, j.ID); got.State != StateDone {
		t.Errorf("state %s", got.State)
	}
}

func TestPurgeDue(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	a, _ := x.video("a.mkv", gib, 10*time.Minute)
	b, _ := x.video("b.mkv", gib, 10*time.Minute)
	c, _ := x.video("c.mkv", gib, 10*time.Minute)
	x.svc.Enqueue(ctx, Scope{FileIDs: []int64{a, b, c}}, nil, "manual", false)
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	due := x.swap(jobs[0].ID, -time.Hour)
	gone := x.swap(jobs[1].ID, -time.Hour)
	later := x.swap(jobs[2].ID, 48*time.Hour)
	// the file row of one is gone: its original must still go
	x.exec(`DELETE FROM files WHERE id=?`, gone.FileID)
	if err := x.svc.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	for _, j := range []Job{due, gone} {
		if exists(j.OrigPath) {
			t.Errorf("original of job %d still there", j.ID)
		}
		got, _ := x.svc.Store.Get(ctx, j.ID)
		if got.State != StateDone || got.OrigPath != j.OrigPath || got.OrigUntil != nil {
			t.Errorf("job %d after the purge: %+v", j.ID, got)
		}
	}
	if !exists(later.OrigPath) || !exists(due.OutPath) {
		t.Error("the purge took more than the due originals")
	}
	if got, _ := x.svc.Store.Get(ctx, later.ID); got.OrigUntil == nil {
		t.Error("an original that is not due lost its date")
	}
	// again: nothing to do, no error even though the file is gone
	if err := x.svc.Purge(ctx); err != nil {
		t.Errorf("second purge: %v", err)
	}
	if tot, _ := x.svc.Store.Totals(ctx); tot.PendingOriginals != gib {
		t.Errorf("pending originals %d: a purged original is not pending", tot.PendingOriginals)
	}
}

func TestPurgeLeavesOtherFiles(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	id, src := x.video("a.mkv", gib, 10*time.Minute)
	x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "manual", false)
	j := x.swap(1, -time.Hour)
	// a job row whose original path is the library file itself must never
	// delete it (the name is not an original's)
	j.OrigPath = j.OutPath
	x.svc.Store.Set(ctx, j)
	if err := x.svc.Purge(ctx); err == nil {
		t.Error("Purge of a path that is not an original succeeded")
	}
	if !exists(j.OutPath) {
		t.Fatal("the library file was deleted")
	}
	_ = src
}

func TestDeleteOriginalsNow(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	a, _ := x.video("a.mkv", gib, 10*time.Minute)
	b, _ := x.video("b.mkv", gib, 10*time.Minute)
	x.svc.Enqueue(ctx, Scope{FileIDs: []int64{a, b}}, nil, "manual", false)
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	one := x.swap(jobs[0].ID, 72*time.Hour)
	two := x.swap(jobs[1].ID, 24*time.Hour)
	freed, err := x.svc.DeleteOriginals(ctx)
	if err != nil || freed != 2*gib {
		t.Fatalf("DeleteOriginals: %d %v, want %d", freed, err, 2*gib)
	}
	for _, j := range []Job{one, two} {
		if exists(j.OrigPath) || !exists(j.OutPath) {
			t.Errorf("job %d: orig %v out %v", j.ID, exists(j.OrigPath), exists(j.OutPath))
		}
	}
	if tot, _ := x.svc.Store.Totals(ctx); tot.PendingOriginals != 0 || tot.NextPurge != nil {
		t.Errorf("totals %+v", tot)
	}
	if freed, err := x.svc.DeleteOriginals(ctx); err != nil || freed != 0 {
		t.Errorf("second call: %d %v", freed, err)
	}
	// a reverted job has no original to delete (and none to restore)
	if err := x.svc.Revert(ctx, one.ID); !errors.Is(err, ErrOriginalGone) {
		t.Errorf("Revert after DeleteOriginals: %v", err)
	}
}

func TestCancelAndRetry(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	a, _ := x.video("a.mkv", gib, 10*time.Minute)
	b, _ := x.video("b.mkv", gib, 10*time.Minute)
	x.svc.Enqueue(ctx, Scope{FileIDs: []int64{a, b}}, nil, "pass", false)
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	q, r := jobs[0], jobs[1]

	if err := x.svc.Cancel(ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := x.svc.Store.Get(ctx, q.ID); got.State != StateCancelled || got.FinishedAt == nil {
		t.Errorf("cancelled job %+v", got)
	}
	if len(x.abort) != 0 {
		t.Errorf("a queued job was aborted: %v", x.abort)
	}
	// a running one is the worker's to stop
	run, _ := x.svc.Store.Get(ctx, r.ID)
	run.State = StateRunning
	x.svc.Store.Set(ctx, run)
	if err := x.svc.Cancel(ctx, r.ID); err != nil {
		t.Fatal(err)
	}
	if len(x.abort) != 1 || x.abort[0] != r.ID {
		t.Errorf("abort calls %v", x.abort)
	}
	if got, _ := x.svc.Store.Get(ctx, r.ID); got.State != StateRunning {
		t.Errorf("the state of a running job is the worker's: %s", got.State)
	}
	if err := x.svc.Cancel(ctx, 99); err == nil {
		t.Error("Cancel of no job succeeded")
	}
	run.State = StateDone
	x.svc.Store.Set(ctx, run)
	if err := x.svc.Cancel(ctx, r.ID); !errors.Is(err, ErrNotCancellable) {
		t.Errorf("Cancel of a done job: %v", err)
	}

	// retry: the cancelled one becomes a new queued manual job; a done one
	// does not
	kicked := x.kicked
	if err := x.svc.Retry(ctx, q.ID); err != nil {
		t.Fatal(err)
	}
	now, _ := x.svc.Store.InState(ctx, StateQueued)
	if len(now) != 1 || now[0].FileID != q.FileID || now[0].Source != "manual" || now[0].ID == q.ID || x.kicked != kicked+1 {
		t.Errorf("after Retry: %+v kicked %d", now, x.kicked)
	}
	// a second Retry finds the file queued already: that is what it asks
	// for, so it succeeds and queues nothing more
	if err := x.svc.Retry(ctx, q.ID); err != nil {
		t.Errorf("a second Retry of a file in the queue: %v", err)
	}
	if again, _ := x.svc.Store.InState(ctx, StateQueued); len(again) != 1 {
		t.Errorf("a second Retry queued another job for a file that has one: %+v", again)
	}
	if err := x.svc.Retry(ctx, r.ID); !errors.Is(err, ErrNotRetryable) {
		t.Errorf("Retry of a done job: %v", err)
	}
}

// A job that failed because the result's name was taken is not retried while
// the name still is: it would fail the same way. Once the name is free it is.
func TestRetryNameTaken(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	a, path := x.video("a.avi", gib, 10*time.Minute)
	x.svc.Enqueue(ctx, Scope{FileIDs: []int64{a}}, nil, "pass", false)
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	j := jobs[0]
	j.State, j.Reason = StateFailed, reasonExists
	x.svc.Store.Set(ctx, j)
	taken := strings.TrimSuffix(path, ".avi") + ".mkv"
	if err := os.WriteFile(taken, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := x.svc.Retry(ctx, j.ID); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("Retry while the name is taken: %v", err)
	}
	if q, _ := x.svc.Store.InState(ctx, StateQueued); len(q) != 0 {
		t.Errorf("queued while the name is taken: %+v", q)
	}
	os.Remove(taken)
	if err := x.svc.Retry(ctx, j.ID); err != nil {
		t.Fatalf("Retry once the name is free: %v", err)
	}
}

// The failed list holds what still asks for a hand: a failure whose file was
// queued again, or ended another way since, is left out of it.
func TestListFailedLeavesSupersededOut(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	ctx := context.Background()
	x.settings(nil)
	a, _ := x.video("a.mkv", gib, 10*time.Minute)
	b, _ := x.video("b.mkv", gib, 10*time.Minute)
	x.svc.Enqueue(ctx, Scope{FileIDs: []int64{a, b}}, nil, "pass", false)
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	for _, j := range jobs {
		j.State, j.Reason = StateFailed, "verify"
		x.svc.Store.Set(ctx, j)
	}
	if err := x.svc.Retry(ctx, jobs[0].ID); err != nil {
		t.Fatal(err)
	}
	failed, err := x.svc.Store.List(ctx, StateFailed, nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0].ID != jobs[1].ID {
		t.Errorf("failed list %+v, want only job %d", failed, jobs[1].ID)
	}
}

// «Сжимать медиатеку автоматически»: the library's suggestions are queued as
// a pass would queue them, at most once a day, and a file that is queued,
// reverted, cancelled or failed is not queued again.
func TestAutoLibraryEnqueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x := newSvcFx(t)
	now := t0
	x.svc.Now = func() time.Time { return now }
	x.svc.Store.Now = func() time.Time { return now }
	a, _ := x.video("a.mkv", 8*gib, 2*time.Hour)
	b, _ := x.video("b.mkv", 6*gib, 2*time.Hour)
	x.video("tiny.mkv", 200<<20, 30*time.Minute) // nothing to win: not queued
	queued := func() []int64 {
		jobs, err := x.svc.Store.InState(ctx, StateQueued, StateRunning)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, j := range jobs {
			ids = append(ids, j.FileID)
		}
		return ids
	}
	run := func() {
		t.Helper()
		if err := x.svc.AutoLibraryEnqueue(ctx, anytime, never); err != nil {
			t.Fatal(err)
		}
	}

	// off, nothing happens, though a rule is on
	x.settings(nil)
	run()
	if got := queued(); len(got) != 0 {
		t.Fatalf("the switch is off: %v", got)
	}

	// on: what the library pass would queue (and nothing else), as jobs of the pass
	x.settings(func(s *Settings) { s.AutoLibrary = true })
	est, err := x.svc.Estimate(ctx, Scope{Library: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	run()
	got := queued()
	if len(got) != est.Files || !slices.Contains(got, a) || !slices.Contains(got, b) || len(got) != 2 {
		t.Fatalf("queued %v, the pass would queue %d files", got, est.Files)
	}
	jobs, _ := x.svc.Store.InState(ctx, StateQueued)
	for _, j := range jobs {
		if j.Source != "pass" || j.Now {
			t.Errorf("job %+v is not a job of the pass", j)
		}
	}

	// once a day: a file that came in the next hour waits for the day to pass
	c, _ := x.video("c.mkv", 9*gib, 2*time.Hour)
	now = t0.Add(time.Hour)
	run()
	if got := queued(); slices.Contains(got, c) {
		t.Fatalf("looked at the library again within the day: %v", got)
	}
	now = t0.Add(25 * time.Hour)
	run()
	if got := queued(); !slices.Contains(got, c) || len(got) != 3 {
		t.Fatalf("a day later: %v", got)
	}

	// what is queued is not queued twice, what was reverted, cancelled or failed is left alone
	all, _ := x.svc.Store.InState(ctx, StateQueued)
	byFile := map[int64]Job{}
	for _, j := range all {
		byFile[j.FileID] = j
	}
	if err := x.svc.Cancel(ctx, byFile[a].ID); err != nil { // cancelled: remembered
		t.Fatal(err)
	}
	failed := byFile[b]
	failed.State, failed.Reason, failed.Error = StateFailed, "ffmpeg", "boom"
	if err := x.svc.Store.Set(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if err := x.svc.Store.Skip(ctx, b, failed.Stamp, "failed"); err != nil {
		t.Fatal(err)
	}
	now = t0.Add(50 * time.Hour)
	run()
	if got := queued(); len(got) != 1 || got[0] != c {
		t.Fatalf("after a cancel and a failure: %v, want only the queued %d once", got, c)
	}
	var n int
	if err := x.db.QueryRow(`SELECT COUNT(*) FROM optimize_jobs WHERE file_id=? AND state='queued'`, c).Scan(&n); err != nil || n != 1 {
		t.Errorf("file %d is queued %d times (%v)", c, n, err)
	}
}

// Switching it off and on again looks at the library at once; with no rule
// there is nothing to look for.
func TestAutoLibraryEnqueueSwitchedOnLooksAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x := newSvcFx(t)
	now := t0
	x.svc.Now = func() time.Time { return now }
	x.svc.Store.Now = func() time.Time { return now }
	x.video("a.mkv", 8*gib, 2*time.Hour)
	count := func() int {
		jobs, _ := x.svc.Store.List(ctx, "", nil, 0, 0)
		return len(jobs)
	}

	// no rule at all: nothing to queue, and the day does not start
	x.settings(func(s *Settings) { s.AutoLibrary = true; s.Video.HEVC = false })
	if err := x.svc.AutoLibraryEnqueue(ctx, anytime, never); err != nil || count() != 0 {
		t.Fatalf("without a rule: %d %v", count(), err)
	}
	x.settings(func(s *Settings) { s.AutoLibrary = true })
	if err := x.svc.AutoLibraryEnqueue(ctx, anytime, never); err != nil || count() != 1 {
		t.Fatalf("with the rule: %d %v", count(), err)
	}
	// off and on within the day: the library is looked at again, a new file is found
	x.video("b.mkv", 7*gib, 2*time.Hour)
	x.settings(func(s *Settings) { s.AutoLibrary = false })
	x.settings(func(s *Settings) { s.AutoLibrary = true })
	now = t0.Add(time.Hour)
	if err := x.svc.AutoLibraryEnqueue(ctx, anytime, never); err != nil || count() != 2 {
		t.Fatalf("switched on again: %d %v", count(), err)
	}
	// a clock set back is no reason to wait
	now = t0.Add(-48 * time.Hour)
	x.video("c.mkv", 7*gib, 2*time.Hour)
	if err := x.svc.AutoLibraryEnqueue(ctx, anytime, never); err != nil || count() != 3 {
		t.Fatalf("clock set back: %d %v", count(), err)
	}
}

// A file somebody has been through (its job reverted, cancelled or failed) is
// never queued by the library pass on its own, whatever choice that job was
// made with and whatever the rule is now; the stamp of the rule's own
// choice would not know it. A hand pick still takes it.
func TestAutoLibraryEnqueueNeverTakesWhatSomebodyUndid(t *testing.T) {
	t.Parallel()
	handPick := Params{Kind: "video", MaxHeight: 720, HEVC: true, Quality: "compact"}
	ruleParams := Params{Kind: "video", HEVC: true, Quality: "balanced"}
	for _, state := range []string{StateReverted, StateCancelled, StateFailed} {
		for name, c := range map[string]struct {
			job     *Params // the choice of the job (nil: the rule's)
			rule    func(*Settings)
			matches bool // the file's stamp is still the rule's: a plain pass leaves it alone too
		}{
			"the rule's own choice":           {job: nil, matches: true},
			"a hand pick with another choice": {job: &handPick},
			"the rule changed afterwards":     {job: &ruleParams, rule: func(s *Settings) { s.Video.Quality = "high" }},
		} {
			t.Run(state+"/"+name, func(t *testing.T) {
				ctx := context.Background()
				x := newSvcFx(t)
				x.settings(func(s *Settings) { s.AutoLibrary = true })
				id, _ := x.video("a.mkv", 8*gib, 2*time.Hour)
				if n, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, c.job, "manual", false); err != nil || n != 1 {
					t.Fatal(n, err)
				}
				queued, _ := x.svc.Store.InState(ctx, StateQueued)
				j := queued[0]
				switch state {
				case StateCancelled:
					if err := x.svc.Cancel(ctx, j.ID); err != nil {
						t.Fatal(err)
					}
				case StateFailed: // as the worker leaves a job it failed
					j.State, j.Reason, j.Error = StateFailed, "ffmpeg", "boom"
					if err := x.svc.Store.Set(ctx, j); err != nil {
						t.Fatal(err)
					}
					if err := x.svc.Store.Skip(ctx, id, j.Stamp, "failed"); err != nil {
						t.Fatal(err)
					}
				case StateReverted:
					done := x.swap(j.ID, time.Hour)
					if err := x.svc.Revert(ctx, done.ID); err != nil {
						t.Fatal(err)
					}
					x.setProbe(id, media.ProbeResult{DurationMs: (2 * time.Hour).Milliseconds(),
						Video: &media.VideoStream{Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8},
						Audio: []media.AudioStream{{Codec: "ac3", Channels: 2}}})
				}
				if c.rule != nil {
					x.settings(func(s *Settings) { s.AutoLibrary = true; c.rule(s) })
				}
				// the premise: with another choice a plain pass would take the file
				est, err := x.svc.Estimate(ctx, Scope{Library: true}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if c.matches == (est.Files == 1) {
					t.Fatalf("a plain pass would take %d files; the stamp matches: %v", est.Files, c.matches)
				}
				if err := x.svc.AutoLibraryEnqueue(ctx, anytime, never); err != nil {
					t.Fatal(err)
				}
				if open, _ := x.svc.Store.InState(ctx, StateQueued, StateRunning); len(open) != 0 {
					t.Fatalf("the library pass queued %+v", open)
				}
				// only a person's «Сжать…» takes it again
				if n, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "manual", false); err != nil || n != 1 {
					t.Errorf("a hand pick: %d %v", n, err)
				}
			})
		}
	}
}

// A file with a job that was reverted long ago is out of the library pass for
// good, while a file whose jobs all went well (done) is not: only the three
// states count.
func TestAutoLibraryEnqueueTakesWhatWasNotUndone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x := newSvcFx(t)
	x.settings(func(s *Settings) { s.AutoLibrary = true })
	a, _ := x.video("a.mkv", 8*gib, 2*time.Hour)
	b, _ := x.video("b.mkv", 7*gib, 2*time.Hour)
	// an earlier job of b ended as "skipped" (not worth it then): that is not undone
	x.exec(`INSERT INTO optimize_jobs(file_id, source, params_json, state, src_path, created_at) VALUES(?, 'pass', '{}', 'skipped', '', ?)`, b, fmtTime(t0))
	if err := x.svc.AutoLibraryEnqueue(ctx, anytime, never); err != nil {
		t.Fatal(err)
	}
	open, _ := x.svc.Store.InState(ctx, StateQueued)
	var got []int64
	for _, j := range open {
		got = append(got, j.FileID)
	}
	slices.Sort(got)
	if want := []int64{a, b}; !slices.Equal(got, want) {
		t.Errorf("queued %v, want %v", got, want)
	}
}

// The scan of the library keeps to the rules of the work: not while someone
// watches, and only while the window of «Когда» is open.
func TestAutoLibraryEnqueueKeepsToWhenAndViewers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	night := schedule.Schedule{Mode: "windows", Windows: []schedule.Window{nightly("01:00", "05:00")}}
	for name, c := range map[string]struct {
		when    When
		shared  schedule.Schedule
		now     time.Time
		watched bool
		scan    bool
	}{
		"the shared window is open":                     {when: When{Mode: WhenInherit}, shared: night, now: at(3, 0), scan: true},
		"the shared window is shut":                     {when: When{Mode: WhenInherit}, shared: night, now: at(12, 0)},
		"watched, in the open window":                   {when: When{Mode: WhenInherit}, shared: night, now: at(3, 0), watched: true},
		"while idle: shut shared window does not count": {when: When{Mode: WhenNow}, shared: night, now: at(12, 0), scan: true},
		"while idle: but not while watched":             {when: When{Mode: WhenNow}, shared: night, now: at(12, 0), watched: true},
		"its own window is open, the shared one shut":   {when: When{Mode: WhenWindows, Windows: []schedule.Window{nightly("14:00", "16:00")}}, shared: night, now: at(15, 0), scan: true},
		"its own window is shut, the shared one open":   {when: When{Mode: WhenWindows, Windows: []schedule.Window{nightly("14:00", "16:00")}}, shared: night, now: at(3, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			x := newSvcFx(t)
			now := c.now
			x.svc.Now = func() time.Time { return now }
			x.svc.Store.Now = x.svc.Now
			x.settings(func(s *Settings) { s.AutoLibrary = true; s.When = c.when })
			x.video("a.mkv", 8*gib, 2*time.Hour)
			if err := x.svc.AutoLibraryEnqueue(ctx, c.shared, func() bool { return c.watched }); err != nil {
				t.Fatal(err)
			}
			jobs, _ := x.svc.Store.List(ctx, "", nil, 0, 0)
			if scanned := len(jobs) == 1; scanned != c.scan {
				t.Fatalf("%d jobs queued, scan expected: %v", len(jobs), c.scan)
			}
			// a scan that did not happen is not the day's: it comes when the way is clear
			var last libraryCheck
			found, _ := db.GetJSON(ctx, x.db, libraryCheckKey, &last)
			if found != c.scan {
				t.Errorf("the day's look is recorded: %v", found)
			}
		})
	}
}

// A scan that fails is tried again after 10 minutes, then 30, then an hour,
// then once a day; one that works starts the day over.
func TestAutoLibraryEnqueueBacksOffAfterAnError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x := newSvcFx(t)
	now := t0
	x.svc.Now = func() time.Time { return now }
	x.svc.Store.Now = x.svc.Now
	x.settings(func(s *Settings) { s.AutoLibrary = true })
	x.video("a.mkv", 8*gib, 2*time.Hour)
	// a database that cannot say what was judged before: the scan fails
	x.exec(`ALTER TABLE optimize_skip RENAME TO optimize_skip_gone`)
	try := func(after time.Duration) error {
		now = t0.Add(after)
		return x.svc.AutoLibraryEnqueue(ctx, anytime, never)
	}
	for _, c := range []struct {
		after  time.Duration
		failed bool // the scan was tried (and failed)
	}{
		{0, true},
		{9 * time.Minute, false},
		{10 * time.Minute, true}, // 30 more
		{39 * time.Minute, false},
		{40 * time.Minute, true}, // an hour more
		{99 * time.Minute, false},
		{100 * time.Minute, true}, // a day more
		{100*time.Minute + 23*time.Hour, false},
		{100*time.Minute + 24*time.Hour, true}, // and a day again
		{100*time.Minute + 47*time.Hour, false},
	} {
		if err := try(c.after); (err != nil) != c.failed {
			t.Fatalf("after %v: error %v, a failed scan expected: %v", c.after, err, c.failed)
		}
	}
	// the way is clear again: the scan comes at the next turn and starts the day over
	x.exec(`ALTER TABLE optimize_skip_gone RENAME TO optimize_skip`)
	if err := try(100*time.Minute + 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	if jobs, _ := x.svc.Store.InState(ctx, StateQueued); len(jobs) != 1 {
		t.Fatalf("jobs %+v", jobs)
	}
	var last libraryCheck
	if _, err := db.GetJSON(ctx, x.db, libraryCheckKey, &last); err != nil || last.Fails != 0 || !last.Retry.IsZero() || !last.At.Equal(now) {
		t.Errorf("the record %+v (%v)", last, err)
	}
}

// After the update that changed the quality rule (migration 0135), a file
// skipped under the old rule is offered again and the daily library pass
// queues it in its next window, with nobody asking: the skip row is gone and
// the pass forgot that it ran less than a day ago.
func TestRuleChangeMigrationOffersSkippedFilesAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x := newSvcFx(t)
	now := t0
	x.svc.Now = func() time.Time { return now }
	x.svc.Store.Now = func() time.Time { return now }
	x.settings(func(s *Settings) { s.AutoLibrary = true })
	id, _ := x.video("grain.mkv", 8*gib, 2*time.Hour)
	queued := func() []int64 {
		t.Helper()
		jobs, err := x.svc.Store.InState(ctx, StateQueued)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, j := range jobs {
			ids = append(ids, j.FileID)
		}
		return ids
	}
	run := func() {
		t.Helper()
		if err := x.svc.AutoLibraryEnqueue(ctx, anytime, never); err != nil {
			t.Fatal(err)
		}
	}
	run()
	jobs, err := x.svc.Store.InState(ctx, StateQueued)
	if err != nil || len(jobs) != 1 || jobs[0].FileID != id {
		t.Fatalf("first pass: %+v, %v", jobs, err)
	}
	// the worker skipped it under the old rule, and remembered so
	x.exec(`UPDATE optimize_jobs SET state=?, reason=? WHERE id=?`, StateSkipped, WhyUnreachable, jobs[0].ID)
	if err := x.svc.Store.Skip(ctx, id, jobs[0].Stamp, WhyUnreachable); err != nil {
		t.Fatal(err)
	}
	x.svc.forgetSkipped()
	now = now.Add(25 * time.Hour)
	run()
	if got := queued(); len(got) != 0 {
		t.Fatalf("a remembered skip was queued again: %v", got)
	}
	if got := x.suggest(); len(got.Files) != 0 || got.Skipped["tried"] != 1 {
		t.Fatalf("before the update: files %v, skipped %v", suggestedIDs(got), got.Skipped)
	}

	// the update runs the migration; an hour later, inside the day
	body, err := os.ReadFile(filepath.Join("..", "db", "migrations", "0135_optimize_window_slack.sql"))
	if err != nil {
		t.Fatal(err)
	}
	x.exec(string(body))
	x.svc.forgetSkipped()
	now = now.Add(time.Hour)
	if got := x.suggest(); len(got.Files) != 1 || got.Files[0].FileID != id {
		t.Fatalf("after the update: files %v, skipped %v", suggestedIDs(got), got.Skipped)
	}
	run()
	if got := queued(); len(got) != 1 || got[0] != id {
		t.Fatalf("the pass after the update queued %v, want [%d]", got, id)
	}
}

// A file whose result would take the name of another file of the library (an
// album kept both lossless and as MP3) is left out with that reason, never
// queued to fail; it is not remembered as judged, so it is offered as soon as
// the name is free.
func TestResultNameTakenIsLeftOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x := newSvcFx(t)
	x.settings(nil)
	id, path := x.video("a.avi", 8*gib, 2*time.Hour)
	beside := strings.TrimSuffix(path, ".avi") + ".mkv"
	if err := os.WriteFile(beside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"pass", "manual"} {
		if n, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, source, false); err != nil || n != 0 {
			t.Fatalf("%s: queued %d %v", source, n, err)
		}
	}
	s, err := x.svc.Suggest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Files) != 0 || s.Skipped[reasonExists] != 1 {
		t.Fatalf("offered %+v, left out %v", s.Files, s.Skipped)
	}
	if err := os.Remove(beside); err != nil {
		t.Fatal(err)
	}
	if n, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{id}}, nil, "pass", false); err != nil || n != 1 {
		t.Fatalf("the name is free: queued %d %v", n, err)
	}
}
