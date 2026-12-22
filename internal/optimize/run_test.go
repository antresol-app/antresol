package optimize

import (
	"context"
	"testing"
	"time"
)

// job stores a job row as it is: created at c, finished at f (zero: no
// finish time), of size bytes before.
func (x *fx) job(state string, c, f time.Time, size int64) {
	x.t.Helper()
	var fin any
	if !f.IsZero() {
		fin = fmtTime(f)
	}
	x.exec(`INSERT INTO optimize_jobs(file_id, source, params_json, state, src_path, size_before, created_at, finished_at)
		VALUES(1, 'pass', '{}', ?, '/m/a.mkv', ?, ?, ?)`, state, size, fmtTime(c), fin)
}

func TestRunNoneWhenQueueEmpty(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	st := Store{DB: x.db}
	if _, ok, err := st.Run(context.Background()); err != nil || ok {
		t.Fatalf("no jobs: ok=%v err=%v", ok, err)
	}
	x.job(StateDone, t0, t0.Add(time.Hour), 100)
	if _, ok, err := st.Run(context.Background()); err != nil || ok {
		t.Fatalf("all over: ok=%v err=%v", ok, err)
	}
}

func TestRunSinceQueueWasLastEmpty(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	h := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Hour) }
	// an earlier run: over before the next was queued
	x.job(StateDone, h(0), h(1), 1000)
	x.job(StateFailed, h(0), h(2), 1000)
	// this run: queued into an empty queue at h(3), more queued while it ran
	x.job(StateDone, h(3), h(4), 100)
	x.job(StateSkipped, h(3), h(5), 200)
	x.job(StateReverted, h(3), h(6), 300)
	x.job(StateCancelled, h(3), h(6), 5000) // neither done nor to do
	x.job(StateFailed, h(5), h(7), 400)     // queued while the first ones ran
	x.job(StateRunning, h(6), time.Time{}, 500)
	x.job(StateQueued, h(8), time.Time{}, 600) // queued after the others were over, but one still runs
	got, ok, err := Store{DB: x.db}.Run(context.Background())
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	want := Run{Since: h(3), Total: 6, Done: 2, Skipped: 1, Failed: 1, Left: 2, Bytes: 2100, LeftBytes: 1100}
	if !got.Since.Equal(want.Since) {
		t.Errorf("since %v, want %v", got.Since, want.Since)
	}
	got.Since = want.Since
	if got != want {
		t.Errorf("run %+v, want %+v", got, want)
	}
}

// A job queued after the last one finished starts a new run; one queued in
// the second it finished (a batch whose first job was skipped at once) is
// part of the old run.
func TestRunStartsAtAnEmptyQueue(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	x.job(StateDone, t0, t0.Add(time.Hour), 100)
	x.job(StateQueued, t0.Add(time.Hour+time.Second), time.Time{}, 200)
	got, ok, err := Store{DB: x.db}.Run(context.Background())
	if err != nil || !ok || got.Total != 1 || got.Left != 1 || got.LeftBytes != 200 {
		t.Fatalf("new run: %+v ok=%v err=%v", got, ok, err)
	}
	x.exec(`DELETE FROM optimize_jobs`)
	x.job(StateSkipped, t0, t0, 100)
	x.job(StateQueued, t0, time.Time{}, 200)
	if got, _, _ := (Store{DB: x.db}).Run(context.Background()); got.Total != 2 || got.Skipped != 1 {
		t.Fatalf("same run: %+v", got)
	}
}

func TestDaySavings(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t)
	x.done("/m/a.mkv", 100, 40, t0.Add(-time.Hour), nil) // today, original gone
	until := t0.Add(48 * time.Hour)
	x.done("/m/b.mkv", 50, 30, t0.Add(-2*time.Hour), &until)  // today, original kept
	x.done("/m/c.mkv", 70, 60, t0.Add(-29*24*time.Hour), nil) // the first day of the 30
	x.done("/m/d.mkv", 70, 60, t0.Add(-30*24*time.Hour), nil) // a day before them
	x.done("/m/e.mkv", 10, 20, t0.Add(-3*24*time.Hour), nil)  // grew: nothing saved
	x.exec(`INSERT INTO optimize_jobs(file_id, source, params_json, state, src_path, size_before, size_after, created_at, finished_at)
		VALUES(1, 'auto', '{}', 'reverted', '/m/r.mkv', 900, 100, ?, ?)`, fmtTime(t0), fmtTime(t0)) // gave it back
	days, err := x.svc.Store.DaySavings(context.Background(), t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 30 || days[0].Day != "2026-10-30" || days[29].Day != "2026-11-28" {
		t.Fatalf("the days: %d, %s … %s", len(days), days[0].Day, days[len(days)-1].Day)
	}
	if days[29] != (DaySaving{Day: "2026-11-28", Saved: 60, Kept: 20}) || days[0] != (DaySaving{Day: "2026-10-30", Saved: 10}) {
		t.Errorf("today %+v, the first day %+v", days[29], days[0])
	}
	var sum int64
	for _, d := range days {
		sum += d.Saved + d.Kept
	}
	if sum != 90 {
		t.Errorf("sum %d, want 90", sum)
	}
	sv, err := x.svc.Savings(context.Background())
	if err != nil || len(sv.Days) != 30 || sv.Days[29].Saved != 60 {
		t.Errorf("Savings carries the days: %v %+v", err, sv.Days)
	}
}

// The days are the server zone's: a job that finished at 23:30 UTC is the
// next day's two zones east.
func TestDaySavingsZone(t *testing.T) {
	t.Parallel()
	x := newSavingsFx(t)
	x.done("/m/a.mkv", 100, 40, time.Date(2026, 11, 27, 23, 30, 0, 0, time.UTC), nil)
	east := time.FixedZone("UTC+2", 2*3600)
	days, err := x.svc.Store.DaySavings(context.Background(), t0.In(east))
	if err != nil {
		t.Fatal(err)
	}
	if days[29].Saved != 60 || days[28].Saved != 0 {
		t.Errorf("in UTC+2 it is the 28th's: %+v %+v", days[28], days[29])
	}
}
