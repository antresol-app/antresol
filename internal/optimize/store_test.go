package optimize

import (
	"context"
	"slices"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func newStore(t *testing.T) Store {
	t.Helper()
	return Store{DB: openDB(t), Now: func() time.Time { return t0 }}
}

func job(file int64, src string) Job {
	return Job{FileID: file, Source: src, Params: Params{Kind: "video", MaxHeight: 1080, HEVC: true, Quality: "balanced"},
		Title: "T", SrcPath: "/m/a.mkv", SizeBefore: 1000, EstAfter: 400}
}

func TestEnqueueDedup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	f := addFile(t, s.DB, "/m/a.mkv")
	g := addFile(t, s.DB, "/m/b.mkv")
	n, err := s.Enqueue(ctx, []Job{job(f, "auto"), job(f, "pass"), job(g, "pass")})
	if err != nil || n != 2 {
		t.Fatalf("first: %d %v", n, err)
	}
	if n, _ := s.Enqueue(ctx, []Job{job(f, "manual")}); n != 0 {
		t.Errorf("a queued file was queued again: %d", n)
	}
	// running and swapping count as active; a finished one does not.
	for _, st := range []string{"running", "swapping"} {
		jobs, _ := s.InState(ctx, "queued", "running", "swapping")
		j := jobs[0]
		j.State = st
		if err := s.Set(ctx, j); err != nil {
			t.Fatal(err)
		}
		if n, _ := s.Enqueue(ctx, []Job{job(j.FileID, "manual")}); n != 0 {
			t.Errorf("%s: queued again", st)
		}
	}
	j, _ := s.Get(ctx, 1)
	j.State = "done"
	s.Set(ctx, j)
	if n, _ := s.Enqueue(ctx, []Job{job(j.FileID, "manual")}); n != 1 {
		t.Errorf("after done: %d", n)
	}
}

func TestEnqueueRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	f := addFile(t, s.DB, "/m/a.mkv")
	in := job(f, "manual")
	in.Now, in.Priority = true, 3
	if _, err := s.Enqueue(ctx, []Job{in}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "queued" || got.FileID != f || got.Source != "manual" || got.Params != in.Params || !got.Now ||
		got.Priority != 3 || got.SizeBefore != 1000 || got.EstAfter != 400 || !got.CreatedAt.Equal(t0) ||
		got.StartedAt != nil || got.FinishedAt != nil || got.OrigUntil != nil {
		t.Errorf("round trip: %+v", got)
	}
	st, until := t0.Add(time.Minute), t0.Add(48*time.Hour)
	got.State, got.StartedAt, got.OrigUntil, got.OrigPath, got.Error = "done", &st, &until, "/m/.a.vault-optimized-1", "e"
	if err := s.Set(ctx, got); err != nil {
		t.Fatal(err)
	}
	again, _ := s.Get(ctx, 1)
	if again.StartedAt == nil || !again.StartedAt.Equal(st) || again.OrigUntil == nil || !again.OrigUntil.Equal(until) ||
		again.OrigPath != got.OrigPath || again.Error != "e" || again.State != "done" {
		t.Errorf("after Set: %+v", again)
	}
	if _, err := s.Get(ctx, 99); err == nil {
		t.Error("Get of a missing job")
	}
}

// Queued gives every queued job with its file's item and age, the greater
// priority first, then the older job.
func TestQueued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	var ids [5]int64
	for i := range ids {
		ids[i] = addFile(t, s.DB, "/m/"+string(rune('a'+i))+".mkv")
	}
	a, b, c, d, e := job(ids[0], "auto"), job(ids[1], "manual"), job(ids[2], "pass"), job(ids[3], "auto"), job(ids[4], "pass")
	c.Priority, e.Priority = 5, 9
	if _, err := s.Enqueue(ctx, []Job{a, b, c, d, e}); err != nil {
		t.Fatal(err)
	}
	must := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	must(`UPDATE files SET added_at='2026-11-01T10:00:00Z' WHERE id=?`, ids[0])
	// a row from before files had an age counts with its item's
	must(`UPDATE files SET added_at=NULL WHERE id=?`, ids[1])
	must(`UPDATE items SET added_at='2026-10-01T10:00:00Z' WHERE id=(SELECT item_id FROM files WHERE id=?)`, ids[1])
	var item int64
	if err := s.DB.QueryRow(`SELECT item_id FROM files WHERE id=?`, ids[0]).Scan(&item); err != nil {
		t.Fatal(err)
	}
	must(`DELETE FROM files WHERE id=?`, ids[3]) // gone since it was queued
	must(`UPDATE optimize_jobs SET state='failed' WHERE file_id=?`, ids[4])
	got, err := s.Queued(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var order []int64
	for _, p := range got {
		order = append(order, p.FileID)
	}
	if want := []int64{ids[2], ids[0], ids[1], ids[3]}; !slices.Equal(order, want) {
		t.Fatalf("order %v, want %v", order, want)
	}
	if p := got[1]; p.Item != item || !p.Added.Equal(time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)) ||
		p.State != StateQueued || p.Source != "auto" || p.SrcPath != "/m/a.mkv" || !p.CreatedAt.Equal(t0) {
		t.Errorf("%+v", p)
	}
	if p := got[2]; !p.Added.Equal(time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("item age: %v", p.Added)
	}
	if p := got[3]; p.Item != 0 || !p.Added.IsZero() {
		t.Errorf("a gone file: %+v", p)
	}
}

func TestInStateAndList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	var ids []int64
	for i := 0; i < 5; i++ {
		ids = append(ids, addFile(t, s.DB, "/m/"+string(rune('a'+i))+".mkv"))
		s.Enqueue(ctx, []Job{job(ids[i], "auto")})
	}
	j, _ := s.Get(ctx, 2)
	j.State = "failed"
	s.Set(ctx, j)
	if got, _ := s.InState(ctx, "failed", "running"); len(got) != 1 || got[0].ID != 2 {
		t.Errorf("InState: %+v", got)
	}
	if got, _ := s.InState(ctx); len(got) != 0 {
		t.Errorf("InState with no states: %+v", got)
	}
	all, _ := s.List(ctx, "", nil, 0, 0)
	if len(all) != 5 || all[0].ID != 5 {
		t.Errorf("List all, newest first: %+v", all)
	}
	if page, _ := s.List(ctx, "queued", nil, 1, 2); len(page) != 2 || page[0].ID != 4 || page[1].ID != 3 {
		t.Errorf("List page: %+v", page)
	}
	if got, _ := s.List(ctx, "", []int64{ids[0], ids[4]}, 0, 10); len(got) != 2 {
		t.Errorf("List by file: %+v", got)
	}
	if got, _ := s.List(ctx, "failed", []int64{ids[0]}, 0, 10); len(got) != 0 {
		t.Errorf("List state and file: %+v", got)
	}
	if got, _ := s.List(ctx, "", []int64{}, 0, 10); len(got) != 0 {
		t.Errorf("List with an empty file list: %+v", got)
	}
}

// The history (StateOver) lists the jobs that ended, whatever way, in the
// order they ended; OverCounts counts them by state as List lists them.
func TestListOverAndCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	var ids []int64
	for i := 0; i < 6; i++ {
		ids = append(ids, addFile(t, s.DB, "/m/"+string(rune('a'+i))+".mkv"))
		s.Enqueue(ctx, []Job{job(ids[i], "auto")})
	}
	end := func(id int64, state string, mins int) {
		j, _ := s.Get(ctx, id)
		at := t0.Add(time.Duration(mins) * time.Minute)
		j.State, j.FinishedAt = state, &at
		s.Set(ctx, j)
	}
	// job 1 ended last though it was queued first; job 6 stays queued
	end(1, "done", 50)
	end(2, "skipped", 10)
	end(3, "failed", 20)
	end(4, "failed", 30)
	end(5, "cancelled", 40)
	// file 4 was queued again: its failure is history, not counted or listed as failed
	s.Enqueue(ctx, []Job{job(ids[3], "manual")})
	got, err := s.List(ctx, StateOver, nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var order []int64
	for _, j := range got {
		order = append(order, j.ID)
	}
	if !slices.Equal(order, []int64{1, 5, 4, 3, 2}) {
		t.Errorf("List over: %v, want the order they ended", order)
	}
	if page, _ := s.List(ctx, StateOver, nil, 1, 2); len(page) != 2 || page[0].ID != 5 || page[1].ID != 4 {
		t.Errorf("List over, a page: %+v", page)
	}
	counts, err := s.OverCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counts["done"] != 1 || counts["skipped"] != 1 || counts["failed"] != 1 || counts["cancelled"] != 1 || counts["reverted"] != 0 {
		t.Errorf("OverCounts: %v", counts)
	}
}

// LibraryBytes sums the library's files that are on the disk.
func TestLibraryBytes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	addFile(t, s.DB, "/m/a.mkv")
	b := addFile(t, s.DB, "/m/b.mkv")
	addFile(t, s.DB, "/m/c.mkv")
	if _, err := s.DB.Exec(`UPDATE files SET missing_since=1 WHERE id=?`, b); err != nil {
		t.Fatal(err)
	}
	if n, err := s.LibraryBytes(ctx); err != nil || n != 2000 {
		t.Errorf("LibraryBytes: %d, %v", n, err)
	}
}

func TestLatestDoneAndDueOriginals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	f := addFile(t, s.DB, "/m/a.mkv")
	if _, ok, _ := s.LatestDone(ctx, f); ok {
		t.Fatal("LatestDone without jobs")
	}
	for i, until := range []time.Duration{-time.Hour, time.Hour} {
		s.Enqueue(ctx, []Job{job(f, "manual")})
		j, _ := s.Get(ctx, int64(i+1))
		u := t0.Add(until)
		j.State, j.OrigUntil, j.OrigPath = "done", &u, "/m/.a"
		s.Set(ctx, j)
	}
	last, ok, err := s.LatestDone(ctx, f)
	if err != nil || !ok || last.ID != 2 {
		t.Fatalf("LatestDone: %+v %v %v", last, ok, err)
	}
	due, err := s.DueOriginals(ctx, t0)
	if err != nil || len(due) != 1 || due[0].ID != 1 {
		t.Fatalf("DueOriginals: %+v %v", due, err)
	}
	j, _ := s.Get(ctx, 1)
	j.OrigPath = ""
	s.Set(ctx, j)
	if due, _ := s.DueOriginals(ctx, t0); len(due) != 0 {
		t.Errorf("a purged original is due: %+v", due)
	}
}

func TestTotals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	if tot, err := s.Totals(ctx); err != nil || tot.Freed != 0 || tot.NextPurge != nil || tot.Queued != 0 {
		t.Fatalf("empty: %+v %v", tot, err)
	}
	var ids []int64
	for i := 0; i < 4; i++ {
		ids = append(ids, addFile(t, s.DB, "/m/"+string(rune('a'+i))+".mkv"))
		s.Enqueue(ctx, []Job{job(ids[i], "auto")})
	}
	u1, u2 := t0.Add(72*time.Hour), t0.Add(24*time.Hour)
	// job 1: done, original kept; job 2: done, original purged; job 3: failed.
	j, _ := s.Get(ctx, 1)
	j.State, j.SizeBefore, j.SizeAfter, j.OrigPath, j.OrigUntil = "done", 1000, 400, "/m/.a", &u1
	s.Set(ctx, j)
	j, _ = s.Get(ctx, 2)
	j.State, j.SizeBefore, j.SizeAfter, j.OrigUntil = "done", 500, 300, &u2
	s.Set(ctx, j)
	j, _ = s.Get(ctx, 3)
	j.State, j.SizeBefore, j.SizeAfter = "failed", 700, 100
	s.Set(ctx, j)
	tot, err := s.Totals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tot.Freed != 200 || tot.PendingOriginals != 1000 || tot.PendingSaving != 600 || tot.Queued != 1 || tot.NextPurge == nil || !tot.NextPurge.Equal(u1) {
		t.Errorf("Totals: %+v", tot)
	}
	if tot.LastPurge == nil || !tot.LastPurge.Equal(u1) {
		t.Errorf("one kept original: the first purge is the last: %+v", tot)
	}
	// the purge keeps orig_path and clears orig_until: nothing is kept then
	j, _ = s.Get(ctx, 1)
	j.OrigUntil = nil
	s.Set(ctx, j)
	if tot, _ := s.Totals(ctx); tot.PendingOriginals != 0 || tot.PendingSaving != 0 || tot.Freed != 800 || tot.NextPurge != nil || tot.LastPurge != nil {
		t.Errorf("Totals after a purge: %+v", tot)
	}
}

// A 10 GB file squeezed to 5 GB frees nothing while the original is kept (the
// disk holds 15 GB), and frees 5 GB once the original is gone.
func TestTotalsOriginalKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	const gb = int64(1) << 30
	s.Enqueue(ctx, []Job{job(addFile(t, s.DB, "/m/a.mkv"), "auto")})
	until := time.Now().Add(24 * time.Hour)
	j, _ := s.Get(ctx, 1)
	j.State, j.SizeBefore, j.SizeAfter, j.OrigPath, j.OrigUntil = "done", 10*gb, 5*gb, "/m/.a", &until
	s.Set(ctx, j)
	tot, err := s.Totals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tot.Freed != 0 || tot.PendingSaving != 5*gb || tot.PendingOriginals != 10*gb {
		t.Errorf("original kept: %+v", tot)
	}
	j.OrigUntil = nil
	s.Set(ctx, j)
	if tot, _ := s.Totals(ctx); tot.Freed != 5*gb || tot.PendingSaving != 0 || tot.PendingOriginals != 0 {
		t.Errorf("original gone: %+v", tot)
	}
}

func TestJobSurvivesFileDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	f := addFile(t, s.DB, "/m/a.mkv")
	s.Enqueue(ctx, []Job{job(f, "auto")})
	j, _ := s.Get(ctx, 1)
	j.State, j.OrigPath = "done", "/m/.a.vault-optimized-1"
	s.Set(ctx, j)
	if _, err := s.DB.Exec(`DELETE FROM files WHERE id=?`, f); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ctx, 1)
	if err != nil || got.OrigPath != "/m/.a.vault-optimized-1" {
		t.Fatalf("job lost with its file: %+v %v", got, err)
	}
	if due, _ := s.InState(ctx, "done"); len(due) != 1 {
		t.Errorf("InState: %+v", due)
	}
}

func TestSkip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	f := addFile(t, s.DB, "/m/a.mkv")
	if err := s.Skip(ctx, f, "1:2:abc", "already small"); err != nil {
		t.Fatal(err)
	}
	if err := s.Skip(ctx, f, "1:3:abc", "dolby vision"); err != nil {
		t.Fatal(err)
	}
	m, err := s.Skipped(ctx)
	if err != nil || len(m) != 1 || m[f] != "1:3:abc" {
		t.Errorf("Skipped: %v %v", m, err)
	}
	r, err := s.SkipReasons(ctx)
	if err != nil || len(r) != 1 || r[f] != "dolby vision" {
		t.Errorf("SkipReasons: %v %v", r, err)
	}
}

func TestStampChangesWithParams(t *testing.T) {
	t.Parallel()
	mt := time.Unix(1700000000, 5)
	p := Params{Kind: "video", MaxHeight: 1080, HEVC: true, Quality: "balanced"}
	base := Stamp(100, mt, p)
	if base != Stamp(100, mt, p) {
		t.Error("not deterministic")
	}
	q := p
	q.MaxHeight = 720
	for name, other := range map[string]string{
		"params": Stamp(100, mt, q),
		"size":   Stamp(101, mt, p),
		"mtime":  Stamp(100, mt.Add(1), p),
	} {
		if other == base {
			t.Errorf("stamp does not change with %s", name)
		}
	}
	// size:mtimeNano:8 hex digits
	if want := "100:1700000000000000005:"; len(base) != len(want)+8 || base[:len(want)] != want {
		t.Errorf("format: %s", base)
	}
}

// InFlight is what is being encoded or swapped, the older first.
func TestInFlight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	for i := 0; i < 5; i++ {
		s.Enqueue(ctx, []Job{job(addFile(t, s.DB, "/m/"+string(rune('a'+i))+".mkv"), "pass")})
	}
	for id, state := range map[int64]string{1: "running", 2: "done", 5: "swapping"} {
		j, _ := s.Get(ctx, id)
		j.State = state
		s.Set(ctx, j)
	}
	got, err := s.InFlight(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, j := range got {
		ids = append(ids, j.ID)
	}
	if want := []int64{1, 5}; !slices.Equal(ids, want) {
		t.Errorf("in flight %v, want %v", ids, want)
	}
}

// UndoneFiles are the files with a job that was reverted, cancelled or failed,
// whatever the job's parameters.
func TestUndoneFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	want := map[int64]bool{}
	for _, state := range []string{"reverted", "cancelled", "failed", "done", "skipped", "queued"} {
		id := addFile(t, s.DB, "/m/"+state+".mkv")
		j := job(id, "pass")
		j.Params.Quality = state // another choice for each
		s.Enqueue(ctx, []Job{j})
		got, _ := s.InState(ctx, StateQueued)
		for _, g := range got {
			if g.FileID == id {
				g.State = state
				s.Set(ctx, g)
			}
		}
		want[id] = state == "reverted" || state == "cancelled" || state == "failed"
	}
	got, err := s.UndoneFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for id, undone := range want {
		if got[id] != undone {
			t.Errorf("file %d: undone %v, want %v", id, got[id], undone)
		}
	}
}

// The summary is read in one transaction: Snapshot gives what Totals and
// FreedJobs do, with the files as they are now.
func TestSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStore(t)
	a, b := addFile(t, s.DB, "/m/a.mkv"), addFile(t, s.DB, "/m/b.mkv")
	s.Enqueue(ctx, []Job{job(a, "auto"), job(b, "auto")})
	until := t0.Add(time.Hour)
	j, _ := s.Get(ctx, 1)
	j.State, j.SizeBefore, j.SizeAfter, j.OutPath = "done", 1000, 400, "/m/a.mkv"
	s.Set(ctx, j)
	j, _ = s.Get(ctx, 2)
	j.State, j.SizeBefore, j.SizeAfter, j.OrigPath, j.OrigUntil = "done", 500, 300, "/m/.b", &until
	s.Set(ctx, j)
	if _, err := s.DB.Exec(`UPDATE files SET path='/n/a.mkv' WHERE id=?`, a); err != nil {
		t.Fatal(err)
	}
	tot, freed, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := s.Totals(ctx); tot.Freed != want.Freed || tot.PendingSaving != want.PendingSaving || tot.Files != 2 || tot.Freed != 600 || tot.PendingSaving != 200 {
		t.Errorf("totals: %+v", tot)
	}
	// only the job whose original is gone, at the path its file has now
	if len(freed) != 1 || freed[0].Bytes != 600 || !freed[0].Present || freed[0].Path != "/n/a.mkv" || freed[0].FileID != a {
		t.Errorf("freed: %+v", freed)
	}
	if _, err := s.DB.Exec(`DELETE FROM files WHERE id=?`, a); err != nil {
		t.Fatal(err)
	}
	if _, freed, _ = s.Snapshot(ctx); len(freed) != 1 || freed[0].Present || freed[0].Path != "" {
		t.Errorf("a deleted file is not present: %+v", freed)
	}
}
