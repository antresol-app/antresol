package optimize

import (
	"context"
	"database/sql"
	"time"
)

// Run is the queue's work since it was last empty: the jobs that were queued
// while it held jobs, back to the first one queued into an empty queue. It is
// what «Готово 12 из 235» counts. A cancelled job is neither done nor to do:
// it is left out of the counts. Done counts the jobs that finished with a
// result (a reverted one too: it was compressed), Skipped the ones the
// optimizer left as they were, Failed the ones that went wrong, Left the ones
// still queued or being worked on. Bytes is the size of the run's files
// before (cancelled ones aside), LeftBytes that of the files still to do.
type Run struct {
	Since                        time.Time
	Total, Done, Skipped, Failed int
	Left                         int
	Bytes, LeftBytes             int64
}

// notOver says a job in state st is not over.
func notOver(st string) bool { return st == StateQueued || st == StateRunning || st == StateSwapping }

// Run returns the queue's current run; false when nothing is queued or being
// worked on (the last run is over). The queue was empty at the moment a job
// was queued when every job queued before it had finished before then: that
// job starts a run. The times are whole seconds, so a job queued in the
// second the last one finished is still the old run's: one batch is queued
// in one second, and its first job may be skipped within it. A job that is over without a finish time (an old row) is
// taken as over at once.
func (s Store) Run(ctx context.Context) (Run, bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT state, created_at, finished_at, size_before FROM optimize_jobs ORDER BY id`)
	if err != nil {
		return Run{}, false, err
	}
	defer rows.Close()
	type row struct {
		state string
		size  int64
	}
	var run []row
	var since, busyUntil time.Time
	forever := false // a job that is not over keeps the queue busy from its creation on
	for rows.Next() {
		var st, created string
		var finished sql.NullString
		var size int64
		if err := rows.Scan(&st, &created, &finished, &size); err != nil {
			return Run{}, false, err
		}
		c, err := time.Parse(timeLayout, created)
		if err != nil {
			continue // a row this store did not write
		}
		if len(run) == 0 || (!forever && c.After(busyUntil)) {
			run, since, busyUntil = run[:0], c, c
		}
		run = append(run, row{st, size})
		switch {
		case notOver(st):
			forever = true
		case finished.Valid:
			if f, err := time.Parse(timeLayout, finished.String); err == nil && f.After(busyUntil) {
				busyUntil = f
			}
		}
	}
	if err := rows.Err(); err != nil {
		return Run{}, false, err
	}
	if !forever {
		return Run{}, false, nil
	}
	out := Run{Since: since}
	for _, r := range run {
		if r.state == StateCancelled {
			continue
		}
		out.Total++
		out.Bytes += r.size
		switch {
		case notOver(r.state):
			out.Left++
			out.LeftBytes += r.size
		case r.state == StateDone || r.state == StateReverted:
			out.Done++
		case r.state == StateSkipped:
			out.Skipped++
		default:
			out.Failed++
		}
	}
	return out, true, nil
}

// DaySaving is what the jobs that finished on one day saved: Saved the part
// whose originals are gone, Kept the part whose originals are still kept
// (freed when the purge takes them).
type DaySaving struct {
	Day   string `json:"day"` // YYYY-MM-DD, in the server's zone
	Saved int64  `json:"saved"`
	Kept  int64  `json:"kept"`
}

// savingDays is how many days back DaySavings reaches, today included.
const savingDays = 30

// DaySavings returns the last savingDays days up to now's, the oldest first,
// each with what the jobs that finished on it saved, in now's zone. Only
// finished jobs count (a reverted one gave its saving back); a job whose file
// grew counts nothing, and a day is never below zero.
func (s Store) DaySavings(ctx context.Context, now time.Time) ([]DaySaving, error) {
	loc := now.Location()
	y, m, d := now.Date()
	first := time.Date(y, m, d-(savingDays-1), 0, 0, 0, 0, loc)
	days := make([]DaySaving, savingDays)
	index := map[string]int{}
	for i := range days {
		days[i].Day = first.AddDate(0, 0, i).Format(time.DateOnly)
		index[days[i].Day] = i
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT finished_at, size_before - size_after, orig_path<>'' AND orig_until IS NOT NULL
		FROM optimize_jobs WHERE state='done' AND finished_at IS NOT NULL AND finished_at >= ?`, fmtTime(first.Add(-24*time.Hour)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var at string
		var saved int64
		var kept bool
		if err := rows.Scan(&at, &saved, &kept); err != nil {
			return nil, err
		}
		t, err := time.Parse(timeLayout, at)
		if err != nil || saved <= 0 {
			continue
		}
		i, ok := index[t.In(loc).Format(time.DateOnly)]
		if !ok {
			continue
		}
		if kept {
			days[i].Kept += saved
		} else {
			days[i].Saved += saved
		}
	}
	return days, rows.Err()
}
