package optimize

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/disk"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/releaseprefs"
	"github.com/antresol-app/antresol/internal/schedule"
)

var (
	// ErrOriginalGone: the original of a finished job was already deleted
	// (by the purge or by hand), so there is nothing to restore.
	ErrOriginalGone = errors.New("optimize: original already removed")
	// ErrOffline: the media disk is away, so nothing can be told of the files
	// on it.
	ErrOffline = errors.New("optimize: the media disk is not available")
	// ErrNotLatest: only the newest finished job of a file can be reverted;
	// an older one's original is no longer what the file was made from.
	ErrNotLatest = errors.New("optimize: only the latest finished job of a file can be reverted")
	// ErrNotCancellable: the job is neither queued nor running.
	ErrNotCancellable = errors.New("optimize: job is neither queued nor running")
	// ErrNotRetryable: only a failed, skipped or cancelled job is retried.
	ErrNotRetryable = errors.New("optimize: only a failed, skipped or cancelled job can be retried")
	// ErrNothingToQueue: a retry found the file ineligible now, or already
	// queued.
	ErrNothingToQueue = errors.New("optimize: the file is not eligible or already queued")
	// ErrNameTaken: a retry of a job that failed because the result's name
	// was taken, while it still is: another try would fail the same way.
	ErrNameTaken = errors.New("optimize: the result's name is still taken")
)

// originalMarker is in the name of every original the optimizer keeps aside:
// ".<name>.vault-optimized-<jobID>". The purge deletes only a file that
// carries it, so a job row with a wrong path can never delete a library file.
const originalMarker = ".vault-optimized-"

// skipRuleOff is counted for the files whose kind has no rule switched on:
// the settings say the optimizer leaves them alone, unless somebody picks
// them by hand.
const skipRuleOff = "rule_off"

// Service is what the HTTP API and the worker ask of the optimizer: what a
// request would save, queueing jobs, and the undo and clean-up of finished
// ones. Abort stops a running job (the worker's); Kick wakes the worker
// after jobs were queued or a queued one was cancelled; Running says which
// job is being encoded and how far it is, in percent (0, 0: none). Each may
// be nil.
type Service struct {
	DB      *sql.DB
	Store   Store
	Checker Checker
	Scanner *library.Scanner
	Abort   func(jobID int64)
	Kick    func()
	Running func() (jobID int64, percent int)
	// Phase says which job is being run, the stage it is in (PhaseScan,
	// PhaseProbe, PhaseEncode, PhaseVerify; "" not known) and how far that
	// stage is, in percent; nil: not known.
	Phase func() (jobID int64, phase string, percent int)
	// Runs are all the jobs being run (the worker's Runs), several at the
	// fast pace; nil: the one Running and Phase say (RunStates).
	Runs func() []RunState
	// Order lists the queued jobs in the order the worker takes them (the
	// worker's Order); nil: in the order of a queue without a viewer.
	Order func(ctx context.Context) ([]Job, error)
	// Window is the window the heavy tasks share now; nil: not known.
	Window func() schedule.Schedule
	Log    *slog.Logger
	Now    func() time.Time
	// Volumes are the disks the library's video and music folders lie on,
	// with their use, a folder whose disk is away included as a volume that
	// is Away (nil: read them from the Scanner's folders); tests set it.
	Volumes func() []disk.Volume
	// Release lets go of the files addons keep (ReleaseFiles); nil: nothing
	// can be let go.
	Release Releaser

	// swapMu is held by the worker from its last look at a file until the
	// job is marked done, and by Revert throughout: a revert of a file's
	// previous job and a new job's swap of the same file would otherwise
	// move the same names at once, and the newer encode could be restored
	// over or thrown away. Under it, a revert after the swap finds a newer
	// done job (ErrNotLatest), and a swap after the revert finds the file
	// changed.
	swapMu sync.Mutex

	// skippedMu is held by a pass of Skipped from start to end and guards
	// what it keeps: the result (skippedAll), when it was made (skippedAt)
	// and the skippedGen it was made at. skippedGen counts the changes of
	// the queue; it is read without the lock, so that a change never waits
	// for a pass.
	skippedMu   sync.Mutex
	skippedAll  []SkippedFile
	skippedAt   time.Time
	skippedMade int64
	skippedGen  atomic.Int64
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Estimate is what a request would do: the files it takes, their size, the
// size they would have afterwards, and the files left out by reason.
type Estimate struct {
	Files    int            `json:"files"`
	Bytes    int64          `json:"bytes"`
	EstBytes int64          `json:"estBytes"`
	Skipped  map[string]int `json:"skipped"`
}

// planned is a candidate with what it would be encoded with and what Decide
// made of it.
type planned struct {
	Candidate
	params Params
	stamp  string
	dec    Decision
}

// plan judges the files of the scope. p, when given, is the choice made for
// its kind of file; the settings give the rest. A file whose kind has no
// rule on is left out unless somebody picks it (manual) or p names its
// kind. The skip counts cover both the safety rules and Decide's.
func (s *Service) plan(ctx context.Context, sc Scope, p *Params, manual bool) ([]planned, map[string]int, error) {
	return s.planWith(ctx, sc, p, manual, false)
}

// planWith is plan, which can also look again at the files judged before
// (recheck): they go through Decide like the others and the caller sees
// the stamp they were judged at. A hand pick does so anyway; recheck does
// it without taking the looser rules of one.
func (s *Service) planWith(ctx context.Context, sc Scope, p *Params, manual, recheck bool) ([]planned, map[string]int, error) {
	plans, left, err := s.planLeft(ctx, sc, p, manual, recheck)
	if err != nil {
		return nil, nil, err
	}
	counts := map[string]int{}
	for _, l := range left {
		counts[l.Reason]++
	}
	for _, pl := range plans {
		if !pl.dec.Do {
			counts[pl.dec.Skip]++
		}
	}
	return plans, counts, nil
}

// planLeft is planWith with the files left out themselves: the ones the
// safety rules or a rule that is off kept from Decide (Left), next to the
// ones Decide judged, whose verdict is in the plan. The counts of planWith
// are these two lists counted.
func (s *Service) planLeft(ctx context.Context, sc Scope, p *Params, manual, recheck bool) ([]planned, []Left, error) {
	st, err := Load(ctx, s.DB)
	if err != nil {
		return nil, nil, err
	}
	paramsOf := func(kind string) Params {
		if p != nil && p.Kind == kind {
			return *p
		}
		return ParamsFor(st, kind)
	}
	sc.Manual = manual || recheck
	studios, shares := s.studios(ctx), s.priorShares(ctx)
	cands, left, err := s.Checker.Judged(ctx, sc, paramsOf)
	if err != nil {
		return nil, nil, err
	}
	var out []planned
	for _, c := range cands {
		params := paramsOf(c.Kind)
		chosen := manual || p != nil && p.Kind == c.Kind
		if !chosen && !ruleOn(st, c.Kind) {
			left = append(left, Left{Candidate: c, Reason: skipRuleOff})
			continue
		}
		// a cached probe may lack the Dolby Vision flag or stream index: the
		// estimate is approximate, and the worker probes again before it encodes
		in := c.input(studios)
		in.Shares = shares
		d := Decide(in, params, st.MinSavingPct, manual)
		if d.Do && taken(c.Path, d.OutExt) {
			d = Decision{Skip: reasonExists}
		}
		out = append(out, planned{Candidate: c, params: params, stamp: Stamp(c.Size, c.MTime, params), dec: d})
	}
	return out, left, nil
}

func ruleOn(st Settings, kind string) bool {
	if kind == "audio" {
		return st.Music.Lossless
	}
	return st.Video.MaxHeight > 0 || st.Video.HEVC || st.Audio.Slim
}

// studios are the household's favourite voice-over studios, best first:
// the audio rule's choice of the Russian track a video keeps. None when
// they cannot be read (the stream order decides then).
func (s *Service) studios(ctx context.Context) []string {
	list, err := releaseprefs.Store{DB: s.DB}.Studios(ctx)
	if err != nil && ctx.Err() == nil {
		s.log().Warn("optimize: favourite studios", "err", err)
	}
	return list
}

// priorShares are the prior shares the finished jobs taught (none when they
// cannot be read: the defaults hold then).
func (s *Service) priorShares(ctx context.Context) map[string]float64 {
	m, err := s.Store.PriorShares(ctx)
	if err != nil && ctx.Err() == nil {
		s.log().Warn("optimize: prior shares", "err", err)
	}
	return m
}

// input is what Decide is told of the candidate.
func (c Candidate) input(studios []string) Input {
	return Input{Probe: c.Probe, Path: c.Path, Size: c.Size, CueSplit: c.CueSplit, OrigLang: c.OrigLang, Studios: studios}
}

// Estimate says what a request for the scope would do, without doing it.
// p nil takes the parameters from the settings. Whether the files are
// judged as a hand pick is the scope's Manual.
func (s *Service) Estimate(ctx context.Context, sc Scope, p *Params) (Estimate, error) {
	plans, counts, err := s.plan(ctx, sc, p, sc.Manual)
	if err != nil {
		return Estimate{}, err
	}
	est := Estimate{Skipped: counts}
	for _, pl := range plans {
		if pl.dec.Do {
			est.Files++
			est.Bytes += pl.Size
			est.EstBytes += pl.dec.EstBytes
		}
	}
	return est, nil
}

// Enqueue queues a job for every file of the scope that is worth it, and
// returns how many it queued. source is auto, pass (the full pass, on
// command) or manual (a pick by hand: it is judged by looser rules and the
// files it names are looked at again even if they were judged before). now
// says a person asked to start them now: they are new work for the queue. A
// pass records what each job saves, in MB, as its priority: of jobs the
// queue ranks the same, the greater saving goes first.
func (s *Service) Enqueue(ctx context.Context, sc Scope, p *Params, source string, now bool) (int, error) {
	plans, _, err := s.plan(ctx, sc, p, source == "manual")
	if err != nil {
		return 0, err
	}
	var jobs []Job
	for _, pl := range plans {
		if !pl.dec.Do {
			// Remember the judgement, so the next scan does not look at the
			// file again until it or the rule changes. A file nobody probed
			// yet is not judged: its stamp stays the same when the probe
			// arrives, and it would stay skipped. Nor is one whose result's
			// name is taken, when the name is free again.
			if pl.dec.Skip != "no_probe" && pl.dec.Skip != reasonExists {
				if err := s.Store.Skip(ctx, pl.FileID, pl.stamp, pl.dec.Skip); err != nil {
					return 0, err
				}
			}
			continue
		}
		j := Job{FileID: pl.FileID, Source: source, Params: pl.params, Now: now, Title: pl.Title, SrcPath: pl.Path,
			Stamp: pl.stamp, SizeBefore: pl.Size, EstAfter: pl.dec.EstBytes}
		if source == "pass" {
			j.Priority = int(max(pl.Size-pl.dec.EstBytes, 0) >> 20)
		}
		jobs = append(jobs, j)
	}
	n, err := s.Store.Enqueue(ctx, jobs)
	if err != nil {
		return 0, err
	}
	s.forgetSkipped()
	if n > 0 && s.Kick != nil {
		s.Kick()
	}
	return n, nil
}

// AutoEnqueue queues the files added since the rules were switched on, when
// the auto mode is on: the library that was already there is the full pass's.
func (s *Service) AutoEnqueue(ctx context.Context) error {
	st, err := Load(ctx, s.DB)
	if err != nil {
		return err
	}
	if !st.Auto || !st.AnyRule() {
		return nil
	}
	_, err = s.Enqueue(ctx, Scope{Library: true, Auto: true, AutoSince: st.AutoSince}, nil, "auto", false)
	return err
}

// libraryCheckKey is the settings row that holds when the AutoLibrary pass
// last looked at the library, and libraryEvery how long it leaves it alone.
const (
	libraryCheckKey = "optimize_library_check"
	libraryEvery    = 24 * time.Hour
)

// libraryBackoff is how long the daily pass waits to try again after it
// failed fails times in a row: 10 minutes, 30 minutes, an hour, then it is
// the day's turn again.
func libraryBackoff(fails int) time.Duration {
	switch fails {
	case 1:
		return 10 * time.Minute
	case 2:
		return 30 * time.Minute
	case 3:
		return time.Hour
	}
	return libraryEvery
}

// libraryCheck is what the daily pass remembers: when it last finished, and,
// while it keeps failing, how many times in a row and when it may try again.
type libraryCheck struct {
	At    time.Time `json:"at"`
	Fails int       `json:"fails,omitempty"`
	Retry time.Time `json:"retry,omitempty"`
}

// AutoLibraryEnqueue queues what a full pass («Проверить медиатеку») would
// queue, when AutoLibrary is on and the library was not looked at in the last
// day: the same files by the same rules, as jobs of the pass, which run when
// the settings' window says. A file that is queued, or that has ever had a
// job reverted, cancelled or failed, is not among them, whatever parameters
// that job had: only a hand pick takes it again.
//
// The scan reads every file of the library, so it keeps to the rules of the
// work: it starts only while nobody watches (watched says someone does, and
// is asked only when the scan is due) and while the window of the settings is open (shared is the one the heavy tasks share, which
// «Как у тяжёлых задач» follows). After a failure it waits before it tries
// again (libraryBackoff). Switching AutoLibrary on forgets the last look.
func (s *Service) AutoLibraryEnqueue(ctx context.Context, shared schedule.Schedule, watched func() bool) error {
	st, err := Load(ctx, s.DB)
	if err != nil {
		return err
	}
	if !st.AutoLibrary || !st.AnyRule() {
		return nil
	}
	var last libraryCheck
	if _, err := db.GetJSON(ctx, s.DB, libraryCheckKey, &last); err != nil {
		return err
	}
	now := s.now()
	// a clock that was set back is no reason to wait
	if !last.At.IsZero() && !last.At.After(now) && now.Sub(last.At) < libraryEvery {
		return nil
	}
	if !last.Retry.IsZero() && last.Retry.After(now) && last.Retry.Sub(now) <= libraryEvery {
		return nil
	}
	if !st.When.Window(shared).Open(now) || watched() {
		return nil
	}
	if _, err := s.Enqueue(ctx, Scope{Library: true, Untouched: true}, nil, "pass", false); err != nil {
		if ctx.Err() != nil {
			return err // stopped, not failed
		}
		last.Fails++
		last.Retry = now.Add(libraryBackoff(last.Fails))
		if perr := db.PutJSON(ctx, s.DB, libraryCheckKey, last); perr != nil {
			return errors.Join(err, perr)
		}
		return err
	}
	return db.PutJSON(ctx, s.DB, libraryCheckKey, libraryCheck{At: now})
}

// Active returns a page of the jobs that are not over: the ones being
// encoded or swapped first, then the queued ones in the order the worker
// takes them (Order).
func (s *Service) Active(ctx context.Context, offset, limit int) ([]Job, error) {
	jobs, err := s.Store.InFlight(ctx)
	if err != nil {
		return nil, err
	}
	var queued []Job
	if s.Order != nil {
		queued, err = s.Order(ctx)
	} else {
		var list []Pending
		if list, err = s.Store.Queued(ctx); err == nil {
			rank(heavy.Free(nil), list, nil)
			for _, p := range list {
				queued = append(queued, p.Job)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	jobs = append(jobs, queued...)
	offset = max(offset, 0)
	if offset >= len(jobs) {
		return nil, nil
	}
	jobs = jobs[offset:]
	if limit > 0 && len(jobs) > limit {
		jobs = jobs[:limit]
	}
	return jobs, nil
}

// Revert puts the original back in the place of the optimized file, for the
// newest finished job of its file. The file is then remembered as judged, so
// no pass or auto run takes it again; a hand pick still can.
func (s *Service) Revert(ctx context.Context, jobID int64) error {
	s.swapMu.Lock()
	defer s.swapMu.Unlock()
	j, err := s.Store.Get(ctx, jobID)
	if err != nil {
		return err
	}
	if j.State != StateDone {
		return ErrNotLatest
	}
	latest, ok, err := s.Store.LatestDone(ctx, j.FileID)
	if err != nil {
		return err
	}
	if !ok || latest.ID != j.ID {
		return ErrNotLatest
	}
	if j.OrigPath == "" {
		return ErrOriginalGone
	}
	if _, err := os.Lstat(j.OrigPath); errors.Is(err, os.ErrNotExist) {
		return ErrOriginalGone
	} else if err != nil {
		return err
	}
	if err := s.Scanner.RestoreFile(ctx, s.DB, j.FileID, j.OutPath, j.OrigPath, j.SrcPath); err != nil {
		return fmt.Errorf("optimize job %d: %w", j.ID, err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE optimize_jobs SET state=?, orig_path='', orig_until=NULL WHERE id=?`, StateReverted, j.ID); err != nil {
		return err
	}
	fi, err := os.Stat(j.SrcPath)
	if err != nil {
		return err
	}
	s.forgetSkipped()
	return s.Store.Skip(ctx, j.FileID, Stamp(fi.Size(), fi.ModTime(), j.Params), "reverted")
}

// Cancel drops a queued job, or asks the worker to stop a running one (the
// worker then sets the state it leaves the job in). Either way the file is
// remembered as judged ("cancelled"): the auto mode and a pass do not take
// it again until it or the rule changes, while Retry or a hand pick still
// can.
func (s *Service) Cancel(ctx context.Context, jobID int64) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE optimize_jobs SET state=?, finished_at=? WHERE id=? AND state=?`,
		StateCancelled, fmtTime(s.now()), jobID, StateQueued)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 1 {
		j, err := s.Store.Get(ctx, jobID)
		if err != nil {
			return err
		}
		err = s.Store.Skip(ctx, j.FileID, j.Stamp, reasonCancelled)
		s.forgetSkipped()
		if s.Kick != nil {
			s.Kick() // the worker may be waiting for this job's turn
		}
		return err
	}
	j, err := s.Store.Get(ctx, jobID)
	if err != nil {
		return err
	}
	if j.State != StateRunning {
		return fmt.Errorf("optimize job %d (%s): %w", j.ID, j.State, ErrNotCancellable)
	}
	if s.Abort != nil {
		s.Abort(j.ID)
	}
	return nil
}

// Retry queues a failed, skipped or cancelled job's file again, as a hand
// pick with the job's parameters.
func (s *Service) Retry(ctx context.Context, jobID int64) error {
	j, err := s.Store.Get(ctx, jobID)
	if err != nil {
		return err
	}
	switch j.State {
	case StateFailed, StateSkipped, StateCancelled:
	default:
		return fmt.Errorf("optimize job %d (%s): %w", j.ID, j.State, ErrNotRetryable)
	}
	// a file that is in the queue again (a pass took it, or a retry
	// before this one) is what the retry asks for
	if busy, err := s.Store.Busy(ctx, j.FileID); err != nil || busy {
		return err
	}
	if j.Reason == reasonExists {
		if taken := takenName(j); taken != "" {
			return fmt.Errorf("optimize job %d: %s: %w", j.ID, taken, ErrNameTaken)
		}
	}
	n, err := s.Enqueue(ctx, Scope{FileIDs: []int64{j.FileID}}, &j.Params, "manual", false)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNothingToQueue
	}
	return nil
}

// takenName is the name of the file that took the place of the result of a
// job that failed with reasonExists, when it is still there; "" when the
// name is free now (somebody moved the file away) and a retry may go on. A
// picture's result is Matroska, a lossless track's an MP3, as Decide has
// them; the kept original is named after the job's id, and a new job's
// never clashes with it.
func takenName(j Job) string {
	ext := ".mkv"
	if j.Params.Kind == "audio" {
		ext = ".mp3"
	}
	if taken(j.SrcPath, ext) {
		return filepath.Base(outPath(j.SrcPath, ext))
	}
	return ""
}

// offline reports whether the media disk is away.
func (s *Service) offline() bool {
	return s.Scanner != nil && s.Scanner.StorageOffline != nil && s.Scanner.StorageOffline() != ""
}

// away says whether a file not found at path may be away with its disk
// (library.Scanner.Away).
func (s *Service) away(path string) bool { return s.Scanner != nil && s.Scanner.Away(path) }

// dropOriginal deletes the kept original of a finished job and clears the
// date it was due, and returns the bytes freed. orig_path stays, as a record
// of where the original was; Revert tells the file is gone by looking at the
// disk. An original that is already gone is not an error; one that is away
// with its disk is (ErrOffline), and keeps its date. Only a file named
// as an original of the optimizer is ever deleted, and never the file the
// library has now.
func (s *Service) dropOriginal(ctx context.Context, j Job) (int64, error) {
	if j.OrigPath == "" || j.OrigPath == j.OutPath || j.OrigPath == j.SrcPath || !strings.Contains(filepath.Base(j.OrigPath), originalMarker) {
		return 0, fmt.Errorf("optimize job %d: %q is not a kept original", j.ID, j.OrigPath)
	}
	var freed int64
	fi, err := os.Lstat(j.OrigPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if s.away(j.OrigPath) {
			return 0, fmt.Errorf("optimize job %d: %w", j.ID, ErrOffline)
		}
	case err != nil:
		return 0, err
	case !fi.Mode().IsRegular():
		return 0, fmt.Errorf("optimize job %d: %s is not a regular file", j.ID, filepath.Base(j.OrigPath))
	default:
		if err := os.Remove(j.OrigPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
		freed = fi.Size()
	}
	if _, err = s.DB.ExecContext(ctx, `UPDATE optimize_jobs SET orig_until=NULL WHERE id=?`, j.ID); err != nil {
		return freed, err
	}
	// the languages an admin stated for the original go with it: the file in
	// its place says them itself (a Revert could have brought the original back
	// until now). Those stated since the swap are the new file's, and heard
	// ones stay: they are not written into it, and lie over it where its
	// streams are the same.
	if j.FinishedAt != nil {
		_, err = s.DB.ExecContext(ctx, `DELETE FROM audio_lang WHERE file_id=? AND source=? AND set_at<?`, j.FileID, audiolang.Manual, j.FinishedAt.UTC().Format(time.RFC3339))
	}
	return freed, err
}

// Purge deletes the originals whose time has come, also those of files the
// library no longer has. One that cannot be deleted is logged and left for
// the next run; the others go on. Nothing is done while the media disk is
// away.
func (s *Service) Purge(ctx context.Context) error {
	if s.offline() {
		return nil
	}
	due, err := s.Store.DueOriginals(ctx, s.now())
	if err != nil {
		return err
	}
	var errs []error
	for _, j := range due {
		if _, err := s.dropOriginal(ctx, j); err != nil {
			s.log().Warn("optimize: purge of an original failed", "job", j.ID, "err", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// DeleteOriginals deletes every kept original now, whether its time has come
// or not, and returns the bytes freed. It is an administrator's command: the
// originals are the undo, and this gives it up. ErrOffline while the media
// disk is away.
func (s *Service) DeleteOriginals(ctx context.Context) (int64, error) {
	if s.offline() {
		return 0, ErrOffline
	}
	done, err := s.Store.InState(ctx, StateDone)
	if err != nil {
		return 0, err
	}
	var total int64
	var errs []error
	for _, j := range done {
		if j.OrigPath == "" || j.OrigUntil == nil {
			continue
		}
		freed, err := s.dropOriginal(ctx, j)
		if err != nil {
			s.log().Warn("optimize: delete of an original failed", "job", j.ID, "err", err)
			errs = append(errs, err)
			continue
		}
		total += freed
	}
	return total, errors.Join(errs...)
}

// RunStates are the jobs being run, in the order they started: Runs, else
// the one job Running and Phase name (none when neither is set or names one).
func (s *Service) RunStates() []RunState {
	if s.Runs != nil {
		return s.Runs()
	}
	var st RunState
	if s.Running != nil {
		st.JobID, st.Percent = s.Running()
	}
	if s.Phase != nil {
		if id, ph, pct := s.Phase(); id != 0 && (st.JobID == 0 || id == st.JobID) {
			if st.JobID == 0 {
				st.JobID = id
			}
			st.Phase, st.PhasePct = ph, pct
		}
	}
	if st.JobID == 0 {
		return nil
	}
	return []RunState{st}
}
