package vofit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/bgtask"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/subtitles"
)

const (
	retryBase = time.Hour
	retryMax  = 7 * 24 * time.Hour
	// maxFails: a track that failed this many times is left unfitted.
	maxFails = 5
	// pendingKeep: a pending row whose track never appeared is dropped
	// after this (the placement failed).
	pendingKeep = time.Hour
	startDelay  = 3 * time.Minute
	// rebid: a pass that waits for a turn reads its rows again this often
	rebid = 10 * time.Minute
)

// soonRetry: a track not placed yet (or its video not probed) is looked at
// again after this. (A variable: tests shorten it.)
var soonRetry = time.Minute

// Worker fits the tracks «Найти озвучку…» placed beside their videos (the
// rows Queue made; a release's own tracks, stage A, are never measured):
// one at a time, each in a turn of the queue (Queue). The playing title's
// first, with one ffmpeg thread beside the viewer; then the pending and
// stale ones and those of new files; a failed fit of an old file waits with
// the old library. The ffmpeg runs at the lowest priority and is held
// stopped while the turn says so. It runs in every build that has ffmpeg;
// addons queue the tracks they place through the core API (/voiceover/fit).
type Worker struct {
	DB     *sql.DB
	FFmpeg string
	// Busy: someone watches (nil: never). Only a worker without a Queue asks.
	Busy func() bool
	// Queue gives each track its turn (nil: heavy.Free(Busy), no queue).
	Queue heavy.Gate
	Log   *slog.Logger
	Now   func() time.Time
	// Idle: how often a pass runs unprompted (6 h when 0); StartDelay: the
	// first pass after Run (startDelay when 0).
	Idle, StartDelay time.Duration
	// Fit overrides the measurement (tests).
	Fit func(ctx context.Context, in Input) (Result, error)
	// OrigLang (optional) looks up the original language (ISO 639-1) of
	// the title of a library file, for a row stored without one; "" when
	// still unknown.
	OrigLang func(ctx context.Context, fileID int64) string
	// Fitted (optional) hears of each track fitted (the cleaned voice-overs
	// are made of fitted ones).
	Fitted func()

	// Progress: the tracks fitted or failed of those due in the current or
	// last pass («Задачи»).
	Progress bgtask.Tracker

	once sync.Once
	kick chan struct{}
	// again: the last pass left a track for soon (soonRetry)
	again bool
}

func (w *Worker) init() {
	w.once.Do(func() { w.kick = make(chan struct{}, 1) })
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Worker) log() *slog.Logger {
	if w.Log != nil {
		return w.Log
	}
	return slog.Default()
}

func (w *Worker) gate() heavy.Gate {
	if w.Queue != nil {
		return w.Queue
	}
	return heavy.Free(w.Busy)
}

// Kick asks for a pass soon (tracks were placed, a scan added files);
// never blocks.
func (w *Worker) Kick() {
	if w == nil {
		return
	}
	w.init()
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Run passes until ctx is done: StartDelay after the start, after each
// Kick, every Idle (soonRetry while work waits).
func (w *Worker) Run(ctx context.Context) {
	w.init()
	idle := w.Idle
	if idle <= 0 {
		idle = 6 * time.Hour
	}
	wait := w.StartDelay
	if wait <= 0 {
		wait = startDelay
	}
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-w.kick:
			t.Stop()
		case <-t.C:
		}
		if err := w.Pass(ctx); err != nil && ctx.Err() == nil {
			w.log().Warn("vofit: pass", "err", err)
		}
		wait = idle
		if w.again {
			wait = soonRetry
		}
	}
}

// job is a track to fit.
type job struct {
	path       string // the track
	fileID     int64
	item       int64 // the video's item
	video      string
	size       int64
	mtime      int64
	durationMs int64
	probe      string
	lang       string // the title's original language ("" unknown)
	// pending: not fitted yet, or made of other files than now
	pending bool
	// queued is the time of a row not fitted since it was asked for ("":
	// the row has been fitted or has failed)
	queued string
	// added is when the video came into the library, asked when the fit of
	// a pending or stale row was asked for (zero: a retry, nobody's)
	added, asked time.Time
}

// job is what the track's fit asks the queue.
func (j job) job() heavy.Job {
	return heavy.Job{Task: heavy.Vofit, Item: j.item, Added: j.added, Asked: j.asked}
}

// key names the work, so a pass does it once: a track asked for again, or
// one whose video was replaced, is new work.
func (j job) key() string {
	return fmt.Sprintf("%s|%d|%d|%s", j.path, j.size, j.mtime, j.queued)
}

// ready: the track is there and its video probed.
func (j job) ready() bool {
	_, err := os.Stat(j.path)
	return err == nil && j.probe != ""
}

// list is the rows due in the queue's order (q).
func (w *Worker) list(ctx context.Context, q heavy.Gate) ([]job, error) {
	if err := w.collect(ctx); err != nil {
		return nil, err
	}
	jobs, err := w.due(ctx)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(jobs, func(a, b int) bool { return heavy.Before(q, jobs[a].job(), jobs[b].job()) })
	return jobs, nil
}

// Pass fits every track due, one at a time and in its turn of the queue. A
// Kick, and every rebid of waiting, read the rows again: what is new goes in
// its place. A track not placed yet takes no turn; it is looked at again
// after soonRetry.
func (w *Worker) Pass(ctx context.Context) error {
	w.init()
	w.again = false
	if w.DB == nil {
		return nil
	}
	q := w.gate()
	defer q.Pass(heavy.Vofit)()
	defer func() { w.Progress.End(w.now()) }()
	tried := map[string]bool{}
	done := 0
	var jobs []job
	var changed func() bool
	for stale := true; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if stale {
			var err error
			w.again = false
			if jobs, err = w.list(ctx, q); err != nil {
				return err
			}
			stale = false
			left := 0
			for _, j := range jobs {
				if !tried[j.key()] {
					left++
				}
			}
			w.Progress.Begin(done, done+left)
			every := rebid
			if w.again || slices.ContainsFunc(jobs, func(j job) bool { return j.pending && !j.ready() }) {
				every = soonRetry
			}
			changed = heavy.Changed(w.kick, every)
		}
		var next *job
		for i := range jobs {
			j := &jobs[i]
			if tried[j.key()] {
				continue
			}
			if !j.ready() {
				w.again = w.again || j.pending // not linked or not probed yet
				continue
			}
			next = j
			break
		}
		if next == nil {
			return nil
		}
		if changed() {
			stale = true
			continue
		}
		bid := next.job()
		bid.Changed = changed
		bid.Urgent = w.urgent(q, next.path, tried)
		turn, err := q.Acquire(ctx, bid)
		if errors.Is(err, heavy.ErrAgain) {
			stale = true
			continue
		}
		if err != nil {
			return err
		}
		// the wait may have lasted all night: the track is looked at again
		if !next.ready() {
			turn.Release()
			stale = true
			continue
		}
		err = w.run(turn, *next)
		setAside := errors.Is(context.Cause(turn.Context()), heavy.ErrPreempted)
		turn.Release()
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && setAside {
			// no failure: the track is a candidate again, behind the work it
			// was set aside for
			stale = true
			continue
		}
		if err != nil {
			return err
		}
		tried[next.key()] = true
		done++
		w.Progress.Add(1)
	}
}

// urgent is the job's Urgent while the track current is fitted: another
// track of a title that plays waits for the worker, one the pass would bid
// next (due, there and probed, not tried).
func (w *Worker) urgent(q heavy.Gate, current string, tried map[string]bool) func(context.Context) bool {
	return func(ctx context.Context) bool {
		playing := q.Playing()
		if len(playing) == 0 {
			return false
		}
		jobs, err := w.due(ctx, playing...)
		if err != nil {
			return false
		}
		return slices.ContainsFunc(jobs, func(j job) bool { return j.path != current && !tried[j.key()] && j.ready() })
	}
}

// collect drops the rows of tracks gone (a pending one once pendingKeep
// passed without its track).
func (w *Worker) collect(ctx context.Context) error {
	rows, err := w.DB.QueryContext(ctx, `SELECT path, state, updated_at FROM external_audio_fit`)
	if err != nil {
		return err
	}
	var gone []string
	for rows.Next() {
		var p, st, at string
		if err := rows.Scan(&p, &st, &at); err != nil {
			rows.Close()
			return err
		}
		if _, err := os.Stat(p); err == nil {
			continue
		}
		if st == StatePending {
			if t, err := time.Parse(time.RFC3339, at); err == nil && w.now().Sub(t) < pendingKeep {
				w.again = true // its link is being made
				continue
			}
		}
		gone = append(gone, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range gone {
		if _, err := w.DB.ExecContext(ctx, `DELETE FROM external_audio_fit WHERE path=?`, p); err != nil {
			return err
		}
	}
	return nil
}

// due lists the rows to fit, of the files of items only when any are
// given: the pending ones and those made of another track or video than now
// (the track is hidden until then), and the failed ones due again.
func (w *Worker) due(ctx context.Context, items ...int64) ([]job, error) {
	only, args := "", []any{}
	if len(items) > 0 {
		only = ` AND f.item_id IN ` + db.In(len(items))
		args = db.Args(items)
	}
	rows, err := w.DB.QueryContext(ctx, `SELECT x.path, x.file_id, f.item_id, f.path, f.size, f.mtime, COALESCE(f.duration_ms,0), COALESCE(f.probe_json,''), x.state,
		  x.track_size, x.track_mtime, x.file_size, x.file_mtime, x.retry_at, x.orig_lang, x.updated_at, COALESCE(f.added_at, i.added_at, '')
		FROM external_audio_fit x JOIN files f ON f.id=x.file_id JOIN items i ON i.id=f.item_id
		WHERE f.missing_since IS NULL`+only+` ORDER BY x.path`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := w.now().UTC().Format(time.RFC3339)
	var out []job
	for rows.Next() {
		var j job
		var st, updated, added string
		var ts, tm, fs, fm int64
		var retry sql.NullString
		if err := rows.Scan(&j.path, &j.fileID, &j.item, &j.video, &j.size, &j.mtime, &j.durationMs, &j.probe, &st, &ts, &tm, &fs, &fm, &retry, &j.lang,
			&updated, &added); err != nil {
			return nil, err
		}
		j.added = rowTime(added)
		// a stale row hides its track like a pending one: fitted again at once
		stale := st != StatePending && st != StateFailed && !current(st, ts, tm, fs, fm, j.size, j.mtime, j.path)
		j.pending = st == StatePending || stale
		switch {
		case j.pending:
			j.asked = rowTime(updated)
			if st == StatePending {
				j.queued = updated
			}
		case st != StateFailed || !retry.Valid || retry.String > now:
			continue
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// original picks the track a fit measures against: one in the title's
// original language (lang, ISO 639-1; "" unknown: the first that is not
// Russian, English first). None (only a dub, untagged tracks): false —
// a dub shares too little with a voice-over to measure it.
func original(probe, lang string) (media.AudioStream, bool) {
	var p media.ProbeResult
	if json.Unmarshal([]byte(probe), &p) != nil {
		return media.AudioStream{}, false
	}
	code := func(l string) string {
		if c := subtitles.NormLang(l); c != "" {
			return c
		}
		return strings.ToLower(strings.TrimSpace(l))
	}
	if want := code(lang); want != "" {
		for _, a := range p.Audio {
			if code(a.Lang) == want {
				return a, true
			}
		}
		return media.AudioStream{}, false
	}
	for _, a := range p.Audio {
		if code(a.Lang) == "en" {
			return a, true
		}
	}
	for _, a := range p.Audio {
		if c := code(a.Lang); c != "" && c != "und" && c != "ru" {
			return a, true
		}
	}
	return media.AudioStream{}, false
}

// run fits one track in its turn and stores the result.
func (w *Worker) run(turn heavy.Turn, j job) error {
	ctx := turn.Context()
	if err := turn.Wait(ctx); err != nil {
		return err
	}
	st, err := os.Stat(j.path)
	if err != nil {
		return nil // gone since: collect sees to its row
	}
	// a language stored empty (no TMDB answer at download) is asked again
	if j.lang == "" && w.OrigLang != nil {
		if l := w.OrigLang(ctx, j.fileID); l != "" {
			j.lang = l
			if _, err := w.DB.ExecContext(ctx, `UPDATE external_audio_fit SET orig_lang=? WHERE path=?`, l, j.path); err != nil {
				return err
			}
		}
	}
	orig, ok := original(j.probe, j.lang)
	var res Result
	if !ok {
		res = Result{State: StateUnmeasured, Tempo: 1, Why: "the video has no track in the title's original language to measure against"}
	} else {
		in := Input{Video: j.video, OrigIndex: orig.Index, DurationMs: j.durationMs, Track: j.path,
			Busy: turn.Hold, OneThread: turn.Class() == heavy.Viewer}
		res, err = w.fit(ctx, in)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return w.failed(ctx, j, st, err)
		}
		// measured against a stand-in for the original (its language
		// unknown: perhaps a dub): no match says nothing of the cut
		if j.lang == "" && res.State == StateMisfit {
			res.State = StateUnmeasured
			res.Why = "the title's original language is unknown, the " + orig.Lang + " track did not match: " + res.Why
		}
	}
	m, _ := json.Marshal(res)
	w.log().Info("vofit: fitted", "track", j.path, "state", res.State, "offset_ms", res.OffsetMs, "tempo", res.Tempo, "why", res.Why)
	if _, err = w.DB.ExecContext(ctx, `INSERT INTO external_audio_fit(path, file_id, state, offset_ms, tempo, measure_json, track_size, track_mtime, file_size, file_mtime, fails, retry_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,0,NULL,?)
		ON CONFLICT(path) DO UPDATE SET file_id=excluded.file_id, state=excluded.state, offset_ms=excluded.offset_ms, tempo=excluded.tempo,
		  measure_json=excluded.measure_json, track_size=excluded.track_size, track_mtime=excluded.track_mtime, file_size=excluded.file_size,
		  file_mtime=excluded.file_mtime, fails=0, retry_at=NULL, updated_at=excluded.updated_at`,
		j.path, j.fileID, res.State, res.OffsetMs, res.Tempo, string(m), st.Size(), st.ModTime().UnixNano(), j.size, j.mtime, w.stamp()); err != nil {
		return err
	}
	// at once: the pass may wait long for its next track
	if res.State == StateOK && w.Fitted != nil {
		w.Fitted()
	}
	return nil
}

// failed counts a failure: retried after an hour, doubling to a week;
// after maxFails left failed for good. A missing ffmpeg ends the pass.
func (w *Worker) failed(ctx context.Context, j job, st os.FileInfo, cause error) error {
	if errors.Is(cause, exec.ErrNotFound) {
		return cause
	}
	var fails int
	_ = w.DB.QueryRowContext(ctx, `SELECT fails FROM external_audio_fit WHERE path=?`, j.path).Scan(&fails)
	fails++
	var retry any
	if fails < maxFails {
		d := min(retryBase<<min(fails-1, 20), retryMax)
		retry = w.now().Add(d).UTC().Format(time.RFC3339)
	}
	w.log().Warn("vofit: fit failed", "track", j.path, "fails", fails, "err", cause)
	m, _ := json.Marshal(Result{State: StateFailed, Why: cause.Error()})
	_, err := w.DB.ExecContext(ctx, `INSERT INTO external_audio_fit(path, file_id, state, measure_json, track_size, track_mtime, file_size, file_mtime, fails, retry_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET state=excluded.state, measure_json=excluded.measure_json, track_size=excluded.track_size,
		  track_mtime=excluded.track_mtime, file_size=excluded.file_size, file_mtime=excluded.file_mtime, fails=excluded.fails,
		  retry_at=excluded.retry_at, updated_at=excluded.updated_at`,
		j.path, j.fileID, StateFailed, string(m), st.Size(), st.ModTime().UnixNano(), j.size, j.mtime, fails, retry, w.stamp())
	return err
}

func (w *Worker) fit(ctx context.Context, in Input) (Result, error) {
	if w.Fit != nil {
		return w.Fit(ctx, in)
	}
	ff := w.FFmpeg
	if ff == "" {
		ff = "ffmpeg"
	}
	return Fit(ctx, ff, in)
}

func (w *Worker) stamp() string { return w.now().UTC().Format(time.RFC3339) }
