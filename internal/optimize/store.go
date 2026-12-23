package optimize

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Job states.
const (
	StateQueued    = "queued"
	StateRunning   = "running"
	StateSwapping  = "swapping"
	StateDone      = "done"
	StateFailed    = "failed"
	StateSkipped   = "skipped"
	StateReverted  = "reverted"
	StateCancelled = "cancelled"
)

// Job is one re-encode of a library file, a row of optimize_jobs.
type Job struct {
	ID, FileID int64
	Source     string // auto|pass|manual
	Params     Params
	Now        bool // a person asked to start it now: new work, however it was queued
	Priority   int
	State      string
	Reason     string
	Title      string
	// SrcPath is the file as it was queued; TmpPath the encode in progress;
	// OutPath where the result lives (a video's extension becomes .mkv);
	// OrigPath where the original was moved aside to, until the purge.
	SrcPath, TmpPath, OutPath, OrigPath string
	// Stamp is what Stamp returned for the source file and Params.
	Stamp                           string
	SizeBefore, SizeAfter, EstAfter int64
	CreatedAt                       time.Time
	StartedAt, FinishedAt           *time.Time
	// OrigUntil: from this time on the kept original may be deleted.
	OrigUntil *time.Time
	Error     string
	// EncodeMs is how much of a window the encode is known to need (0:
	// nothing known beyond the estimate): measured when a window's end killed
	// it, or the fresh probe's estimate when that did not fit what was left.
	// Kills counts those kills.
	EncodeMs int64
	Kills    int
	// Quality is what the probes measured the picture at, the quality
	// parameter they chose (nil: not measured).
	Quality *QualityReport
}

// Totals sum up the store for the settings page.
type Totals struct {
	// Freed: the space saved by the finished jobs whose original is gone
	// (the original's size minus the result's). While the original is kept
	// the disk holds both files, so nothing is freed yet. PendingSaving: the
	// same saving for the jobs whose original is still kept; it becomes
	// freed when the purge takes the original. PendingOriginals: the size
	// of those kept originals, which is what deleting them gives back.
	Freed, PendingOriginals, PendingSaving int64
	// NextPurge: when the first kept original may go; nil when none is kept.
	// LastPurge: when the last one may.
	NextPurge, LastPurge *time.Time
	Queued               int
	// Files is how many files have a finished job (a file compressed twice
	// counts once).
	Files int
}

// Store keeps the jobs and the skipped files in the database. Now is the
// clock (nil: time.Now); tests set it.
type Store struct {
	DB  *sql.DB
	Now func() time.Time
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

const jobColumns = `id, file_id, source, params_json, now, priority, state, reason, title, src_path, tmp_path,
	out_path, orig_path, stamp, size_before, size_after, est_after, created_at, started_at, finished_at, orig_until, error, encode_ms, kills, quality_json`

const timeLayout = time.RFC3339

func fmtTime(t time.Time) string { return t.UTC().Format(timeLayout) }

func fmtTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return fmtTime(*t)
}

// Enqueue stores jobs as queued and returns how many it stored: a file that
// already has a queued, running or swapping job is left out, so two ways of
// asking for the same file (the auto scan and a click) make one job. The
// jobs' CreatedAt and State are set here.
func (s Store) Enqueue(ctx context.Context, jobs []Job) (int, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	created := fmtTime(s.now())
	n := 0
	for _, j := range jobs {
		var busy bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM optimize_jobs
			WHERE file_id=? AND state IN ('queued', 'running', 'swapping'))`, j.FileID).Scan(&busy); err != nil {
			return 0, err
		}
		if busy {
			continue
		}
		params, err := json.Marshal(j.Params)
		if err != nil {
			return 0, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO optimize_jobs(file_id, source, params_json, now, priority, state, reason, title,
			src_path, tmp_path, out_path, orig_path, stamp, size_before, size_after, est_after, created_at, error)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			j.FileID, j.Source, string(params), j.Now, j.Priority, StateQueued, j.Reason, j.Title,
			j.SrcPath, j.TmpPath, j.OutPath, j.OrigPath, j.Stamp, j.SizeBefore, j.SizeAfter, j.EstAfter, created, j.Error)
		if err != nil {
			return 0, err
		}
		n++
	}
	return n, tx.Commit()
}

type scanner interface{ Scan(dest ...any) error }

// scanJob reads a row of jobColumns, and into extra the columns after them.
func scanJob(r scanner, extra ...any) (Job, error) {
	var j Job
	var params, created, quality string
	var started, finished sql.NullString
	var until sql.NullInt64
	dest := []any{&j.ID, &j.FileID, &j.Source, &params, &j.Now, &j.Priority, &j.State, &j.Reason, &j.Title, &j.SrcPath,
		&j.TmpPath, &j.OutPath, &j.OrigPath, &j.Stamp, &j.SizeBefore, &j.SizeAfter, &j.EstAfter, &created, &started, &finished,
		&until, &j.Error, &j.EncodeMs, &j.Kills, &quality}
	if err := r.Scan(append(dest, extra...)...); err != nil {
		return Job{}, err
	}
	if err := json.Unmarshal([]byte(params), &j.Params); err != nil {
		return Job{}, fmt.Errorf("optimize job %d: params: %w", j.ID, err)
	}
	if quality != "" {
		j.Quality = new(QualityReport)
		if err := json.Unmarshal([]byte(quality), j.Quality); err != nil {
			return Job{}, fmt.Errorf("optimize job %d: quality: %w", j.ID, err)
		}
	}
	var err error
	if j.CreatedAt, err = time.Parse(timeLayout, created); err != nil {
		return Job{}, fmt.Errorf("optimize job %d: created_at: %w", j.ID, err)
	}
	for _, f := range []struct {
		from sql.NullString
		to   **time.Time
	}{{started, &j.StartedAt}, {finished, &j.FinishedAt}} {
		if f.from.Valid {
			t, err := time.Parse(timeLayout, f.from.String)
			if err != nil {
				return Job{}, fmt.Errorf("optimize job %d: %w", j.ID, err)
			}
			*f.to = &t
		}
	}
	if until.Valid {
		t := time.Unix(until.Int64, 0)
		j.OrigUntil = &t
	}
	return j, nil
}

func (s Store) query(ctx context.Context, where string, args ...any) ([]Job, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+jobColumns+` FROM optimize_jobs `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// Get returns a job; sql.ErrNoRows (wrapped) when there is none.
func (s Store) Get(ctx context.Context, id int64) (Job, error) {
	j, err := scanJob(s.DB.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM optimize_jobs WHERE id=?`, id))
	if err != nil {
		return Job{}, fmt.Errorf("optimize job %d: %w", id, err)
	}
	return j, nil
}

// Pending is a queued job with what the queue ranks it by: its file's item
// (0: the file is gone) and when the file came into the library (zero: not
// known).
type Pending struct {
	Job
	Item  int64
	Added time.Time
}

// Queued returns every queued job, the greater priority first, then the one
// queued earlier: the order of jobs the queue ranks the same.
func (s Store) Queued(ctx context.Context) ([]Pending, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT q.*, COALESCE(f.item_id, 0), COALESCE(f.added_at, i.added_at, '')
		FROM (SELECT `+jobColumns+` FROM optimize_jobs WHERE state='queued') q
		LEFT JOIN files f ON f.id=q.file_id
		LEFT JOIN items i ON i.id=f.item_id
		ORDER BY q.priority DESC, q.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Pending
	for rows.Next() {
		var p Pending
		var added string
		if p.Job, err = scanJob(rows, &p.Item, &added); err != nil {
			return nil, err
		}
		p.Added, _ = time.Parse(timeLayout, added) // none: old
		out = append(out, p)
	}
	return out, rows.Err()
}

// Set writes every field of j (but its ID and creation time) to the job with
// j.ID.
func (s Store) Set(ctx context.Context, j Job) error {
	params, err := json.Marshal(j.Params)
	if err != nil {
		return err
	}
	quality, err := qualityJSON(j.Quality)
	if err != nil {
		return err
	}
	var until any
	if j.OrigUntil != nil {
		until = j.OrigUntil.Unix()
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE optimize_jobs SET file_id=?, source=?, params_json=?, now=?, priority=?, state=?,
		reason=?, title=?, src_path=?, tmp_path=?, out_path=?, orig_path=?, stamp=?, size_before=?, size_after=?, est_after=?,
		started_at=?, finished_at=?, orig_until=?, error=?, encode_ms=?, kills=?, quality_json=? WHERE id=?`,
		j.FileID, j.Source, string(params), j.Now, j.Priority, j.State, j.Reason, j.Title, j.SrcPath, j.TmpPath, j.OutPath,
		j.OrigPath, j.Stamp, j.SizeBefore, j.SizeAfter, j.EstAfter, fmtTimePtr(j.StartedAt), fmtTimePtr(j.FinishedAt), until, j.Error, j.EncodeMs, j.Kills,
		quality, j.ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("optimize job %d: %w", j.ID, sql.ErrNoRows)
	}
	return err
}

// priorJobs is how many of the newest finished jobs of a tier PriorShares
// learns from.
const priorJobs = 50

// PriorShares is the share of its video a picture kept, by tier: the mean
// over the newest priorJobs finished jobs of that tier whose quality report
// says what their source's video and the result's rest were. A tier with no
// such job is not in the map (the default share holds then).
func (s Store) PriorShares(ctx context.Context) (map[string]float64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT size_after, quality_json FROM optimize_jobs
		WHERE state='done' AND quality_json<>'' ORDER BY id DESC LIMIT ?`, priorJobs*len(floors)*4)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sum, n := map[string]float64{}, map[string]int{}
	for rows.Next() {
		var after int64
		var raw string
		if err := rows.Scan(&after, &raw); err != nil {
			return nil, err
		}
		var q QualityReport
		if json.Unmarshal([]byte(raw), &q) != nil || q.SrcVideoBytes <= 0 || after <= 0 || n[q.Tier] >= priorJobs {
			continue
		}
		video := after - q.RestAfter
		if video <= 0 {
			continue
		}
		sum[q.Tier] += min(float64(video)/float64(q.SrcVideoBytes), 1)
		n[q.Tier]++
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for t, k := range n {
		out[t] = sum[t] / float64(k)
	}
	return out, nil
}

// qualityJSON is the quality_json column of a report, empty for none.
func qualityJSON(q *QualityReport) (string, error) {
	if q == nil {
		return "", nil
	}
	b, err := json.Marshal(q)
	return string(b), err
}

func placeholders(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// InState returns the jobs in any of the states, oldest first.
func (s Store) InState(ctx context.Context, states ...string) ([]Job, error) {
	if len(states) == 0 {
		return nil, nil
	}
	args := make([]any, len(states))
	for i, st := range states {
		args[i] = st
	}
	return s.query(ctx, `WHERE state IN (`+placeholders(len(states))+`) ORDER BY id`, args...)
}

// StateOver asks List for the jobs that are over, whatever way they ended
// (done, failed, skipped, reverted, cancelled): the history.
const StateOver = "over"

// overStates are the states StateOver stands for.
var overStates = []string{StateDone, StateFailed, StateSkipped, StateReverted, StateCancelled}

// List returns jobs newest first, a page of them. state "" is any state;
// StateOver every job that is over, the one that ended last first; fileIDs
// nil is any file (an empty, non-nil list matches none); limit 0 is no
// limit. The failed state lists only the newest job of a file: a failure
// followed by another job of the same file is left out.
func (s Store) List(ctx context.Context, state string, fileIDs []int64, offset, limit int) ([]Job, error) {
	var conds []string
	var args []any
	order := "id DESC"
	switch state {
	case "":
	case StateOver:
		conds = append(conds, "state IN ("+placeholders(len(overStates))+")")
		for _, st := range overStates {
			args = append(args, st)
		}
		// the history is in the order the jobs ended: a job queued long ago
		// that finished a minute ago is the newest line
		order = "COALESCE(finished_at, created_at) DESC, id DESC"
	default:
		conds = append(conds, "state=?")
		args = append(args, state)
	}
	if state == StateFailed {
		// a failure the file has moved on from (it was queued again, or
		// a later job of it ended) is history: the failed list is what
		// still asks for a hand
		conds = append(conds, "NOT EXISTS(SELECT 1 FROM optimize_jobs n WHERE n.file_id = optimize_jobs.file_id AND n.id > optimize_jobs.id)")
	}
	if fileIDs != nil {
		if len(fileIDs) == 0 {
			return nil, nil
		}
		conds = append(conds, "file_id IN ("+placeholders(len(fileIDs))+")")
		for _, id := range fileIDs {
			args = append(args, id)
		}
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}
	if limit <= 0 {
		limit = -1
	}
	args = append(args, limit, max(offset, 0))
	return s.query(ctx, where+` ORDER BY `+order+` LIMIT ? OFFSET ?`, args...)
}

// OverCounts counts the jobs that are over by the way they ended, as List
// would list each state: a failure the file has moved on from is not counted.
func (s Store) OverCounts(ctx context.Context) (map[string]int, error) {
	args := make([]any, len(overStates))
	for i, st := range overStates {
		args[i] = st
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT state, COUNT(*) FROM optimize_jobs
		WHERE state IN (`+placeholders(len(overStates))+`)
		AND NOT (state='failed' AND EXISTS(SELECT 1 FROM optimize_jobs n WHERE n.file_id = optimize_jobs.file_id AND n.id > optimize_jobs.id))
		GROUP BY state`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for _, st := range overStates {
		out[st] = 0
	}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// NewestJob returns the id of the newest job of each of the files, whatever
// its state, by file id; a file with none is left out.
func (s Store) NewestJob(ctx context.Context, fileIDs []int64) (map[int64]int64, error) {
	out := map[int64]int64{}
	if len(fileIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(fileIDs))
	for i, id := range fileIDs {
		args[i] = id
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT file_id, MAX(id) FROM optimize_jobs
		WHERE file_id IN (`+placeholders(len(fileIDs))+`) GROUP BY file_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f, id int64
		if err := rows.Scan(&f, &id); err != nil {
			return nil, err
		}
		out[f] = id
	}
	return out, rows.Err()
}

// Busy says whether the file has a job that is not over: queued, running
// or being swapped in.
func (s Store) Busy(ctx context.Context, fileID int64) (bool, error) {
	var busy bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM optimize_jobs
		WHERE file_id=? AND state IN ('queued', 'running', 'swapping'))`, fileID).Scan(&busy)
	return busy, err
}

// InFlight returns the jobs being encoded or swapped, the older first.
func (s Store) InFlight(ctx context.Context) ([]Job, error) {
	return s.query(ctx, `WHERE state IN ('running', 'swapping') ORDER BY id`)
}

// UndoneFiles returns the files that have, or ever had, a job that was
// reverted, cancelled or failed, whatever parameters the job had: somebody
// has been through them, and only a person's hand pick takes them again.
func (s Store) UndoneFiles(ctx context.Context) (map[int64]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT file_id FROM optimize_jobs WHERE state IN (?, ?, ?)`,
		StateReverted, StateCancelled, StateFailed)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// LatestDone returns the newest finished job of the file.
func (s Store) LatestDone(ctx context.Context, fileID int64) (Job, bool, error) {
	jobs, err := s.query(ctx, `WHERE file_id=? AND state='done' ORDER BY id DESC LIMIT 1`, fileID)
	if err != nil || len(jobs) == 0 {
		return Job{}, false, err
	}
	return jobs[0], true, nil
}

// NewestDone returns the id of the newest finished job of each of the files,
// by file id; a file with none is left out.
func (s Store) NewestDone(ctx context.Context, fileIDs []int64) (map[int64]int64, error) {
	out := map[int64]int64{}
	if len(fileIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(fileIDs))
	for i, id := range fileIDs {
		args[i] = id
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT file_id, MAX(id) FROM optimize_jobs
		WHERE state='done' AND file_id IN (`+placeholders(len(fileIDs))+`) GROUP BY file_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var file, job int64
		if err := rows.Scan(&file, &job); err != nil {
			return nil, err
		}
		out[file] = job
	}
	return out, rows.Err()
}

// queryer is what a database and a transaction both do: the reads of a
// summary may run on either.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Totals sums up the finished jobs and the queue.
func (s Store) Totals(ctx context.Context) (Totals, error) { return totals(ctx, s.DB) }

func totals(ctx context.Context, q queryer) (Totals, error) {
	var t Totals
	var next, last sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN state='done' AND NOT (orig_path<>'' AND orig_until IS NOT NULL) THEN size_before - size_after END), 0),
		COALESCE(SUM(CASE WHEN state='done' AND orig_path<>'' AND orig_until IS NOT NULL THEN size_before END), 0),
		COALESCE(SUM(CASE WHEN state='done' AND orig_path<>'' AND orig_until IS NOT NULL THEN size_before - size_after END), 0),
		MIN(CASE WHEN state='done' AND orig_path<>'' AND orig_until IS NOT NULL THEN orig_until END),
		MAX(CASE WHEN state='done' AND orig_path<>'' AND orig_until IS NOT NULL THEN orig_until END),
		COALESCE(SUM(state='queued'), 0),
		COUNT(DISTINCT CASE WHEN state='done' THEN file_id END)
		FROM optimize_jobs`).Scan(&t.Freed, &t.PendingOriginals, &t.PendingSaving, &next, &last, &t.Queued, &t.Files)
	if err != nil {
		return Totals{}, err
	}
	if next.Valid {
		u := time.Unix(next.Int64, 0)
		t.NextPurge = &u
	}
	if last.Valid {
		u := time.Unix(last.Int64, 0)
		t.LastPurge = &u
	}
	return t, nil
}

// Freed is what one finished job gave back for good: its original is gone.
// Present says the job's file is still in the library (by its id, or by the
// path of the result); Path is then where the file is now, which is not where
// the job put it when the file was moved. A file that was deleted is not
// Present: the saving is history, there is nothing on any disk for it.
type Freed struct {
	FileID  int64
	Path    string
	Present bool
	Bytes   int64
	At      time.Time // when the job finished; zero when it did not say
}

// FreedJobs returns the finished jobs whose original is gone, the same ones
// Totals.Freed sums.
func (s Store) FreedJobs(ctx context.Context) ([]Freed, error) { return freedJobs(ctx, s.DB) }

func freedJobs(ctx context.Context, q queryer) ([]Freed, error) {
	rows, err := q.QueryContext(ctx, `SELECT j.file_id, COALESCE(f.path, g.path), j.size_before - j.size_after, j.finished_at
		FROM optimize_jobs j
		LEFT JOIN files f ON f.id=j.file_id AND f.missing_since IS NULL
		LEFT JOIN files g ON j.out_path<>'' AND g.path=j.out_path AND g.missing_since IS NULL
		WHERE j.state='done' AND NOT (j.orig_path<>'' AND j.orig_until IS NOT NULL) ORDER BY j.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Freed
	for rows.Next() {
		var f Freed
		var path, at sql.NullString
		if err := rows.Scan(&f.FileID, &path, &f.Bytes, &at); err != nil {
			return nil, err
		}
		f.Path, f.Present = path.String, path.Valid
		if at.Valid {
			f.At, _ = time.Parse(timeLayout, at.String) // none: old
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// CompressedFiles returns the library files that are the result of a
// finished job, by id (a result that took another name is found by it).
func (s Store) CompressedFiles(ctx context.Context) (map[int64]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT COALESCE(f.id, g.id)
		FROM optimize_jobs j
		LEFT JOIN files f ON f.id=j.file_id AND f.missing_since IS NULL
		LEFT JOIN files g ON j.out_path<>'' AND g.path=j.out_path AND g.missing_since IS NULL
		WHERE j.state='done' AND COALESCE(f.id, g.id) IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// LibraryBytes is the size of every file of the library that is on the
// disk now (the compressed ones at their new size; a kept original is no
// file of the library).
func (s Store) LibraryBytes(ctx context.Context) (int64, error) {
	var n int64
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(SUM(size), 0) FROM files WHERE missing_since IS NULL`).Scan(&n)
	return n, err
}

// Snapshot is Totals and FreedJobs read in one read transaction: the two see
// the same jobs, even when a job finishes or an original is purged between
// the reads.
func (s Store) Snapshot(ctx context.Context) (Totals, []Freed, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Totals{}, nil, err
	}
	defer tx.Rollback()
	t, err := totals(ctx, tx)
	if err != nil {
		return Totals{}, nil, err
	}
	f, err := freedJobs(ctx, tx)
	return t, f, err
}

// DueOriginals returns the finished jobs whose kept original may be deleted
// by now.
func (s Store) DueOriginals(ctx context.Context, now time.Time) ([]Job, error) {
	return s.query(ctx, `WHERE state='done' AND orig_path<>'' AND orig_until IS NOT NULL AND orig_until<=? ORDER BY id`, now.Unix())
}

// Skip remembers that the file was judged at stamp and left alone, and why;
// a later Skip of the same file replaces it.
func (s Store) Skip(ctx context.Context, fileID int64, stamp, reason string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO optimize_skip(file_id, stamp, reason) VALUES(?,?,?)
		ON CONFLICT(file_id) DO UPDATE SET stamp=excluded.stamp, reason=excluded.reason`, fileID, stamp, reason)
	return err
}

// Skipped returns the stamp every skipped file was judged at, by file id: a
// caller compares it to Stamp of the file as it is now, and looks at the
// file again only when they differ.
func (s Store) Skipped(ctx context.Context) (map[int64]string, error) {
	return s.skipColumn(ctx, "stamp")
}

// SkipReasons returns why every skipped file was skipped, by file id.
func (s Store) SkipReasons(ctx context.Context) (map[int64]string, error) {
	return s.skipColumn(ctx, "reason")
}

func (s Store) skipColumn(ctx context.Context, col string) (map[int64]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT file_id, `+col+` FROM optimize_skip`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var v string
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// Stamp identifies a file as it was judged: "size:mtimeNano:hash", where
// the hash is the first 8 hex digits of the SHA-256 of the parameters' JSON.
// A file that changed on disk, or a rule that changed, gets another stamp.
func Stamp(size int64, mtime time.Time, p Params) string {
	raw, _ := json.Marshal(p)
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("%d:%d:%s", size, mtime.UnixNano(), hex.EncodeToString(sum[:])[:8])
}
