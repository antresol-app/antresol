package segments

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/bgtask"
	"github.com/antresol-app/antresol/internal/fsutil"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/media"
)

const (
	// PlaybackIdle: the analysis reads the disk only after this long
	// without playback (main wires Busy with it).
	PlaybackIdle = 2 * time.Minute

	limitPauseBase = time.Hour      // a 429 (or the daily cap) pauses the lookups
	limitPauseMax  = 24 * time.Hour //
	failPauseBase  = 10 * time.Minute
	failPauseMax   = 6 * time.Hour
	failRun        = 3 // unreachable services in a row pause the lookups
	// retryBase / retryMax: one file's failed step (a chapter read, an
	// online answer not understood, a fingerprint) is retried after
	// retryBase, doubling to retryMax.
	retryBase = time.Hour
	retryMax  = 7 * 24 * time.Hour
	// cmdRunLimit: an ffmpeg run is killed after this much RUNNING time
	// (time held stopped for playback does not count).
	cmdRunLimit   = 10 * time.Minute
	chaptersLimit = time.Minute
	yieldEvery    = 250 * time.Millisecond
	// rebid: a read that waits for its turn starts the pass again this often
	rebid = 10 * time.Minute
	// holdEvery: how often a held read looks whether it may go on
	holdEvery = 500 * time.Millisecond
	// probeRetry: how soon a pass comes back for files still unprobed
	probeRetry = 2 * time.Minute
	// wantEvery: a play asks for a file never looked at at most this often
	wantEvery = time.Hour
	// FingerprintVersion names the cached fingerprints (bump when the
	// windows or the chromaprint call change).
	FingerprintVersion = 1
)

// Worker finds the segments of the library's films and episodes in the
// background, one season (or film) at a time. A pass does the cheap steps
// first for everything due (chapters, then the online databases), then, in
// full passes only (after a scan, the first one, every Idle), the analysis
// for what those leave unknown, the season or film with the best file due
// first. Chapters wait until playback has been quiet for PlaybackIdle
// (Busy); each ffmpeg read of the analysis has its own turn of the queue
// (Queue), and its ffmpeg is held stopped while the turn says so. Only files
// on disk are read. A play of a file never looked at asks only for the cheap
// steps. What is done is stored with versions, failures with a retry time
// (segment_status), so a pass redoes only what is due. Fingerprints are
// cached on disk (CacheDir): a season re-analysed for a new episode
// fingerprints only that episode, and a cached read takes no turn.
type Worker struct {
	Store  Store
	FFmpeg string
	// FFprobe reads the chapters.
	FFprobe string
	// Online is nil (or has no URLs) when the databases are not asked.
	Online *Online
	// Busy: something plays (an HLS session, a stream read or a progress
	// save in the last PlaybackIdle); nil never. The chapter reads wait for
	// it, and a worker without a Queue.
	Busy func() bool
	// Queue gives each read of the analysis its turn (nil: heavy.Free(Busy),
	// no queue).
	Queue heavy.Gate
	Log   *slog.Logger
	Now   func() time.Time
	// Idle: how often a pass runs unprompted (6 h when 0).
	Idle time.Duration
	// CacheDir keeps the fingerprints ("" none).
	CacheDir string
	// Changed is told, after each season or film, the files whose
	// segments for the player (Pick) are not what they were: found,
	// moved or dropped (nil: nobody listens). The channels' schedules,
	// built ahead with the episodes as they were cut then, follow it.
	Changed func(fileIDs []int64)

	// Overrides of the media reads (tests).
	Chapters    func(ctx context.Context, path string) ([]media.Chapter, error)
	Fingerprint func(ctx context.Context, path string, audioIdx int, fromSec, durSec float64) ([]uint32, error)
	Black       func(ctx context.Context, path string, fromSec, durSec, minSec float64, keyframesOnly bool) ([]media.BlackRun, error)
	// Chromaprint says whether ffmpeg can fingerprint (nil: asked once).
	Chromaprint *bool

	// Progress: the files with nothing left to do of the library's
	// («Задачи»), updated by full passes.
	Progress bgtask.Tracker

	once     sync.Once
	kick     chan struct{} // a full pass
	light    chan struct{} // the files a play asked for: chapters and online only
	mu       sync.Mutex
	want     map[int64]bool      // files asked for by a play
	asked    map[int64]time.Time // when a play last asked for a file
	cpOnce   sync.Once
	cp       bool
	fails    int
	inLight  bool // a light pass runs inside a full pass' wait
	pause    time.Duration
	resumeAt time.Time
}

func (w *Worker) init() {
	w.once.Do(func() {
		w.kick, w.light = make(chan struct{}, 1), make(chan struct{}, 1)
		w.want, w.asked = map[int64]bool{}, map[int64]time.Time{}
	})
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

func (w *Worker) busy() bool { return w.Busy != nil && w.Busy() }

func (w *Worker) queue() heavy.Gate {
	if w.Queue != nil {
		return w.Queue
	}
	return heavy.Free(w.Busy)
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Kick asks for a full pass soon (a scan added files); never blocks.
func (w *Worker) Kick() {
	if w == nil {
		return
	}
	w.init()
	signal(w.kick)
}

// ForPlay is what POST /api/play returns for a file: the stored segments
// (Pick), never waiting for a lookup. A file never looked at is asked for
// (chapters and online only, at most once per wantEvery: a file that never
// gets a status does not start a pass on every play or seek).
func (w *Worker) ForPlay(ctx context.Context, fileID, durationMs int64, movie bool) []Play {
	if w == nil {
		return []Play{}
	}
	segs, err := w.Store.Of(ctx, fileID)
	if err != nil {
		w.log().Warn("segments: read", "file", fileID, "err", err)
		return []Play{}
	}
	var seen int
	if err := w.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM segment_status WHERE file_id=?`, fileID).Scan(&seen); err == nil && seen == 0 {
		w.init()
		now := w.now()
		w.mu.Lock()
		fresh := w.asked[fileID].IsZero() || now.Sub(w.asked[fileID]) >= wantEvery
		if fresh {
			w.asked[fileID], w.want[fileID] = now, true
		}
		w.mu.Unlock()
		if fresh {
			signal(w.light)
		}
	}
	return Pick(segs, durationMs, movie)
}

// Run passes over the library until ctx is done: a full pass soon after
// the start (the existing library), after each Kick and every Idle; a
// light pass when a play asks for a file.
func (w *Worker) Run(ctx context.Context) {
	w.init()
	idle := w.Idle
	if idle <= 0 {
		idle = 6 * time.Hour
	}
	wait := time.Minute // the first scan usually kicks before this
	unprobed := 0
	for {
		t := time.NewTimer(wait)
		full := true
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-w.kick:
			t.Stop()
		case <-w.light:
			t.Stop()
			full = false
		case <-t.C:
		}
		if err := w.pass(ctx, full); err != nil && ctx.Err() == nil {
			w.log().Warn("segments: pass", "err", err)
		}
		if !full {
			continue // the full pass keeps its schedule (restarted: a little later)
		}
		wait = idle
		// files a scan just added are probed after it kicked: back for them
		// soon, while their number moves (a file ffprobe fails on stays)
		if n, err := w.Store.unprobed(ctx); err == nil && n > 0 && n != unprobed {
			wait = probeRetry
			unprobed = n
		} else if err == nil && n == 0 {
			unprobed = 0
		}
	}
}

// CanFingerprint says whether ffmpeg has the chromaprint muxer the
// analysis of episodes needs (asked once; the official image's ffmpeg,
// Debian's, has it). Without it the intros and credits of episodes come
// only from chapters and the online databases: said once in the log and
// on «Перекодирование» (GET /api/settings/transcoding), never silently.
func (w *Worker) CanFingerprint() bool {
	if w == nil {
		return false
	}
	if w.Chromaprint != nil {
		return *w.Chromaprint
	}
	w.cpOnce.Do(func() {
		// its own deadline: the answer is kept, a caller's cancelled
		// request must not make it false for good
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		w.cp = media.HasMuxer(ctx, w.ffmpeg(), "chromaprint")
		if !w.cp {
			w.log().Warn("segments: ffmpeg has no chromaprint muxer (built without --enable-chromaprint): "+
				"the intros and credits of episodes are not analysed, only chapters and the online databases give them",
				"ffmpeg", w.ffmpeg())
		}
	})
	return w.cp
}

func (w *Worker) ffmpeg() string {
	if w.FFmpeg != "" {
		return w.FFmpeg
	}
	return "ffmpeg"
}

func (w *Worker) ffprobe() string {
	if w.FFprobe != "" {
		return w.FFprobe
	}
	return "ffprobe"
}

// runner runs an analysis' ffmpeg in its turn: held stopped while the turn
// says so, killed after cmdRunLimit of running time.
func runner(turn heavy.Turn) media.Runner {
	return func(cmd *exec.Cmd) error { return heavy.Run(turn, cmd, yieldEvery, cmdRunLimit) }
}

func (w *Worker) chapters(ctx context.Context, path string) ([]media.Chapter, error) {
	ctx, cancel := context.WithTimeout(ctx, chaptersLimit)
	defer cancel()
	if w.Chapters != nil {
		return w.Chapters(ctx, path)
	}
	return media.Chapters(ctx, w.ffprobe(), path)
}

func (w *Worker) fingerprint(turn heavy.Turn, path string, idx int, from, dur float64) ([]uint32, error) {
	if w.Fingerprint != nil {
		return w.Fingerprint(turn.Context(), path, idx, from, dur)
	}
	return media.Fingerprint(turn.Context(), w.ffmpeg(), path, idx, from, dur, runner(turn))
}

func (w *Worker) black(turn heavy.Turn, path string, from, dur, minSec float64, keyOnly bool) ([]Span, error) {
	var runs []media.BlackRun
	var err error
	if w.Black != nil {
		runs, err = w.Black(turn.Context(), path, from, dur, minSec, keyOnly)
	} else {
		runs, err = media.BlackRuns(turn.Context(), w.ffmpeg(), path, from, dur, minSec, keyOnly, runner(turn))
	}
	out := make([]Span, len(runs))
	for i, r := range runs {
		out[i] = Span{r.Start, r.End}
	}
	return out, err
}

// idle waits until nothing plays; a play's request meanwhile gets its
// light pass (online lookups only: the disk stays untouched while busy).
func (w *Worker) idle(ctx context.Context) error {
	for w.busy() {
		t := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-w.light:
			t.Stop()
			w.lightPass(ctx)
		case <-t.C:
		}
	}
	return ctx.Err()
}

// lightPass serves a play's request in the middle of a full pass' wait.
func (w *Worker) lightPass(ctx context.Context) {
	if w.inLight {
		return
	}
	w.inLight = true
	defer func() { w.inLight = false }()
	if err := w.pass(ctx, false); err != nil && ctx.Err() == nil {
		w.log().Warn("segments: light pass", "err", err)
	}
}

// serveLight runs the light pass if a play asked for one.
func (w *Worker) serveLight(ctx context.Context) {
	select {
	case <-w.light:
		w.lightPass(ctx)
	default:
	}
}

// changed is a waiting read's heavy.Job.Changed: a play's request gets its
// light pass meanwhile; new files (Kick), and every rebid, start the pass
// again.
func (w *Worker) changed(ctx context.Context) func() bool {
	again := heavy.Changed(w.kick, rebid)
	return func() bool {
		w.serveLight(ctx)
		return again()
	}
}

// read makes one ffmpeg read of f in a turn of the queue; a read set aside is
// bid again. heavy.ErrAgain: the work changed while it waited (new files came,
// or this one went), nothing was read.
func (w *Worker) read(ctx context.Context, f file, do func(heavy.Turn) error) error {
	for {
		w.serveLight(ctx)
		job := f.bid
		job.Item = f.Item
		job.Changed = w.changed(ctx)
		job.HoldFor = rebid // a read is a minute; held longer, it only keeps new files waiting
		turn, err := w.queue().Acquire(ctx, job)
		if err != nil {
			return err
		}
		if err = w.hold(ctx, turn); err == nil {
			// the wait may have lasted all night: a file gone meanwhile (an
			// unmounted drive) is left for later, not noted as unreadable
			if _, gone := os.Stat(f.Path); gone != nil {
				err = heavy.ErrAgain
			} else {
				err = do(turn)
			}
		}
		setAside := errors.Is(context.Cause(turn.Context()), heavy.ErrPreempted)
		turn.Release()
		if err == nil || !setAside || ctx.Err() != nil {
			return err
		}
	}
}

// hold waits while the turn is held; a play's request meanwhile gets its light
// pass.
func (w *Worker) hold(ctx context.Context, turn heavy.Turn) error {
	for turn.Hold() {
		t := time.NewTimer(holdEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-w.light:
			t.Stop()
			w.lightPass(ctx)
		case <-t.C:
		}
	}
	return turn.Wait(ctx)
}

// retryAfter is when a step that failed n times in a row is due again.
func retryAfter(now time.Time, n int) int64 {
	d := retryBase << min(max(n-1, 0), 20)
	if d > retryMax || d <= 0 {
		d = retryMax
	}
	return now.Add(d).Unix()
}

// onlineKey is what the lookups of f would ask ("" nothing to ask).
func (w *Worker) onlineKey(f file) string {
	var parts []string
	for _, s := range []string{SourceTheIntroDB, SourceIntroDB} {
		if w.Online.Enabled(s) {
			if k := f.lookup().key(s); k != "" {
				parts = append(parts, s+"="+k)
			}
		}
	}
	return strings.Join(parts, "|")
}

// due says what f still needs.
type due struct{ changed, chapters, online, analysis bool }

func (d due) cheap() bool { return d.changed || d.chapters || d.online }

func (w *Worker) dueOf(f file, chromaprint bool) due {
	var d due
	now := w.now().Unix()
	d.changed = f.HasStatus && (f.St.Size != f.Size || f.St.Mtime != f.Mtime)
	fresh := !f.HasStatus || d.changed
	d.chapters = fresh || (f.St.ChaptersV < ChaptersVersion && now >= f.St.ChaptersRetry)
	key := w.onlineKey(f)
	stale := key != "" && now-f.St.OnlineAt >= int64(OnlineTTL/time.Second)
	d.online = fresh || ((key != f.St.OnlineKey || stale) && now >= f.St.OnlineRetry)
	d.analysis = (fresh || (f.St.AnalysisV < AnalysisVersion && now >= f.St.AnalysisRetry)) && (f.Movie || chromaprint)
	return d
}

// Pass works through every season and film with something due (a full
// pass: the analysis too), the cheap steps of those of files just played
// first, then of the newest.
func (w *Worker) Pass(ctx context.Context) error { return w.pass(ctx, true) }

// pass is a light pass (the cheap steps of what a play asked for) or a full
// one, which starts again from the top whenever the work changed during a wait
// of its analysis.
func (w *Worker) pass(ctx context.Context, full bool) error {
	w.init()
	if !full {
		return w.round(ctx, false)
	}
	defer w.queue().Pass(heavy.Segments)()
	defer func() {
		if w.Progress.Snapshot().Running {
			w.Progress.End(w.now())
		}
	}()
	for {
		if err := w.round(ctx, true); !errors.Is(err, heavy.ErrAgain) {
			return err
		}
	}
}

// toAnalyse is a season or film whose analysis is to run.
type toAnalyse struct {
	all     []file // its files, for Changed
	present []file // those on disk
	jobs    []heavy.Job
	bid     heavy.Job // what its reads ask the queue: the best of jobs
	pending int       // its files with something due, for Progress
}

// round walks once over what is due: the cheap steps of every season and film,
// then, in a full pass, the analysis of those that need it in the queue's
// order. heavy.ErrAgain: new files came or the work changed during a wait, and
// the list is to be read again.
func (w *Worker) round(ctx context.Context, full bool) error {
	files, err := w.Store.files(ctx)
	if err != nil {
		return err
	}
	cp := w.CanFingerprint()
	units := map[int64][]file{}
	dues := map[int64]due{}
	for _, f := range files {
		dues[f.ID] = w.dueOf(f, cp)
		units[f.unit()] = append(units[f.unit()], f)
	}
	type todo struct {
		key    int64
		wanted bool
		newest int64
	}
	var list []todo
	w.mu.Lock()
	for k, fs := range units {
		t := todo{key: k}
		any := false
		for _, f := range fs {
			d := dues[f.ID]
			any = any || d.cheap() || (full && d.analysis)
			t.wanted = t.wanted || w.want[f.ID]
			t.newest = max(t.newest, f.ID)
		}
		if any && (full || t.wanted) {
			list = append(list, t)
		}
	}
	w.mu.Unlock()
	pending := func(fs []file) (n int) {
		for _, f := range fs {
			if d := dues[f.ID]; d.cheap() || d.analysis {
				n++
			}
		}
		return n
	}
	if full {
		w.Progress.Begin(len(files)-pending(files), len(files))
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].wanted != list[j].wanted {
			return list[i].wanted
		}
		return list[i].newest > list[j].newest
	})
	var waiting []toAnalyse
	for _, t := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		fs := units[t.key]
		var present []file
		run := func() (err error) {
			present, err = w.cheap(ctx, fs, dues, full)
			return err
		}
		// a unit that only waits for its analysis changes nothing here (a pass
		// that waits for its turn comes by again and again)
		if slices.ContainsFunc(fs, func(f file) bool { return dues[f.ID].cheap() }) {
			err = w.step(ctx, fs, run)
		} else {
			err = run()
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			w.log().Warn("segments: unit", "show", fs[0].Show, "err", err)
		}
		w.mu.Lock()
		for _, f := range fs {
			delete(w.want, f.ID)
		}
		w.mu.Unlock()
		if !full {
			continue
		}
		// counted now, unless its analysis is still to come
		if jobs := w.analyses(present, dues); len(jobs) > 0 && err == nil {
			waiting = append(waiting, toAnalyse{all: fs, present: present, jobs: jobs, pending: pending(fs)})
		} else {
			w.Progress.Add(pending(fs))
		}
	}
	if !full {
		return nil
	}
	for i, bid := range heavy.SortBest(w.queue(), waiting, func(t toAnalyse) []heavy.Job { return t.jobs }) {
		waiting[i].bid = bid
	}
	for i, s := range waiting {
		if i > 0 {
			select {
			case <-w.kick: // new files go in their place, not after the old ones
				return heavy.ErrAgain
			default:
			}
		}
		for k := range s.present {
			s.present[k].bid = s.bid
		}
		err := w.step(ctx, s.all, func() error { return w.analyseAll(ctx, s.present) })
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, heavy.ErrAgain) {
			return err
		}
		if err != nil {
			w.log().Warn("segments: unit", "show", s.all[0].Show, "err", err)
		}
		w.Progress.Add(s.pending)
	}
	w.pruneCache(files)
	return nil
}

// analyses are the jobs of the files of a season or film whose analysis is
// due. The season is bid as the best of them, so that a new episode takes the
// reads of its whole season along.
func (w *Worker) analyses(present []file, dues map[int64]due) (jobs []heavy.Job) {
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, f := range present {
		if dues[f.ID].analysis {
			jobs = append(jobs, heavy.Job{Task: heavy.Segments, Item: f.Item, Added: f.Added, Asked: heavy.Recent(w.asked[f.ID], now)})
		}
	}
	return jobs
}

// step runs one phase of a season or film and tells Changed of the files
// whose segments for the player it changed.
func (w *Worker) step(ctx context.Context, fs []file, run func() error) error {
	before := w.picks(ctx, fs)
	err := run()
	if w.Changed != nil {
		// what got stored before a failure counts too
		if ids := w.changedSince(context.WithoutCancel(ctx), fs, before); len(ids) > 0 {
			w.Changed(ids)
		}
	}
	return err
}

// picks are what the player gets of each of fs now (nil without Changed).
func (w *Worker) picks(ctx context.Context, fs []file) map[int64]string {
	if w.Changed == nil {
		return nil
	}
	out := make(map[int64]string, len(fs))
	for _, f := range fs {
		segs, err := w.Store.Of(ctx, f.ID)
		if err != nil {
			continue // unknown: counted as changed after
		}
		b, _ := json.Marshal(Pick(segs, f.DurationMs, f.Movie))
		out[f.ID] = string(b)
	}
	return out
}

// changedSince lists the files of fs whose picks are not before's.
func (w *Worker) changedSince(ctx context.Context, fs []file, before map[int64]string) []int64 {
	after := w.picks(ctx, fs)
	var out []int64
	for _, f := range fs {
		if b, ok := before[f.ID]; !ok || b != after[f.ID] {
			out = append(out, f.ID)
		}
	}
	return out
}

// cheap does what is due of the steps that read next to nothing for one season
// or film, its chapters and the online lookups, and returns its files on disk.
func (w *Worker) cheap(ctx context.Context, fs []file, dues map[int64]due, full bool) ([]file, error) {
	var present []file
	for _, f := range fs {
		if _, err := os.Stat(f.Path); err != nil {
			continue // not on disk (an unmounted drive): left for later
		}
		d := dues[f.ID]
		if d.changed {
			if err := w.Store.forget(ctx, f.ID); err != nil {
				return nil, err
			}
			f.St, f.HasStatus = status{}, false
		}
		f.St.Size, f.St.Mtime = f.Size, f.Mtime
		// chapters read the file's header: a full pass waits for quiet, a
		// play's light pass leaves them to it while something plays
		if d.chapters && (full || !w.busy()) {
			if full {
				if err := w.idle(ctx); err != nil {
					return nil, err
				}
			}
			if err := w.chaptersStep(ctx, &f); err != nil {
				return nil, err
			}
		}
		if d.online && !w.now().Before(w.resumeAt) {
			if err := w.online(ctx, &f); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				w.onlineFailed(&f, err)
			}
		}
		if d.cheap() {
			f.HasStatus = true
			if err := w.Store.saveStatus(ctx, f.ID, f.St); err != nil {
				return nil, err
			}
		}
		present = append(present, f)
	}
	// a pending or failed lookup does not hold the analysis: a database
	// answer found later wins by priority
	return present, nil
}

// analyseAll analyses a season or film (its files on disk) and records how it
// went for each of them.
func (w *Worker) analyseAll(ctx context.Context, present []file) error {
	failed, err := w.analyse(ctx, present)
	if err != nil {
		return err
	}
	for _, f := range present {
		if failed[f.ID] {
			f.St.AnalysisFails++
			f.St.AnalysisRetry = retryAfter(w.now(), f.St.AnalysisFails)
		} else {
			f.St.AnalysisV, f.St.AnalysisFails, f.St.AnalysisRetry = AnalysisVersion, 0, 0
		}
		if err := w.Store.saveAnalysis(ctx, f.ID, f.St); err != nil {
			return err
		}
	}
	return nil
}

// chaptersStep reads f's chapters; a failure is retried later (the chapter
// rows of an earlier read stay).
func (w *Worker) chaptersStep(ctx context.Context, f *file) error {
	chs, err := w.chapters(ctx, f.Path)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		w.log().Warn("segments: chapters", "file", f.Path, "err", err)
		f.St.ChaptersFails++
		f.St.ChaptersRetry = retryAfter(w.now(), f.St.ChaptersFails)
		return nil
	}
	if err := w.Store.replace(ctx, f.ID, SourceChapters, FromChapters(chs, f.DurationMs)); err != nil {
		return err
	}
	f.St.ChaptersV, f.St.ChaptersFails, f.St.ChaptersRetry = ChaptersVersion, 0, 0
	return nil
}

// onlineFailed: a 429 or an unreachable service pauses the lookups (the
// file is asked again when they resume); a bad answer about this file is
// retried for it alone, with its own backoff.
func (w *Worker) onlineFailed(f *file, err error) {
	now := w.now()
	switch {
	case errors.Is(err, ErrLimited):
		if w.pause < limitPauseBase {
			w.pause = limitPauseBase
		} else if w.pause *= 2; w.pause > limitPauseMax {
			w.pause = limitPauseMax
		}
		w.resumeAt = now.Add(w.pause)
		w.log().Warn("segments: online lookups paused (limit)", "for", w.pause, "err", err)
	case errors.Is(err, ErrNetwork):
		w.fails++
		if w.fails >= failRun {
			if w.pause < failPauseBase {
				w.pause = failPauseBase
			} else if w.pause *= 2; w.pause > failPauseMax {
				w.pause = failPauseMax
			}
			w.resumeAt = now.Add(w.pause)
			w.fails = 0
			w.log().Warn("segments: online databases are not answering, lookups paused", "for", w.pause, "err", err)
		}
	default:
		w.fails = 0
		f.St.OnlineFails++
		f.St.OnlineRetry = retryAfter(now, f.St.OnlineFails)
		w.log().Warn("segments: online lookup", "file", f.Path, "retry", time.Unix(f.St.OnlineRetry, 0), "err", err)
	}
}

// online asks the databases about f (TheIntroDB, then IntroDB for what is
// still missing), from the stored answers when fresh. Nothing is asked
// when the chapters already give everything (an episode's recap included).
func (w *Worker) online(ctx context.Context, f *file) error {
	key := w.onlineKey(*f)
	have, err := w.Store.Of(ctx, f.ID)
	if err != nil {
		return err
	}
	var got []Segment // the chapters' (the other sources are redone here)
	for _, s := range have {
		if s.Source == SourceChapters {
			got = append(got, s)
		}
	}
	for _, service := range []string{SourceTheIntroDB, SourceIntroDB} {
		k := f.lookup().key(service)
		// IntroDB is not asked just for a recap once intro and credits are known
		if !w.Online.Enabled(service) || k == "" || covered(got, f.Movie) || (service == SourceIntroDB && basicCovered(got)) {
			if err := w.Store.replace(ctx, f.ID, service, nil); err != nil {
				return err
			}
			continue
		}
		a, ok, err := w.Store.cached(ctx, service, k, w.now())
		if err != nil {
			return err
		}
		if !ok {
			if service == SourceTheIntroDB {
				a, err = w.Online.AskTheIntroDB(ctx, f.lookup(), f.DurationMs)
			} else {
				a, err = w.Online.AskIntroDB(ctx, f.lookup())
			}
			if err != nil {
				return err
			}
			w.fails, w.pause = 0, 0
			if err := w.Store.cache(ctx, service, k, a, w.now()); err != nil {
				return err
			}
		}
		segs := a.ForFile(f.DurationMs)
		if f.Movie {
			segs = credits(segs)
		}
		if err := w.Store.replace(ctx, f.ID, service, segs); err != nil {
			return err
		}
		got = append(got, segs...)
	}
	f.St.OnlineKey, f.St.OnlineAt, f.St.OnlineFails, f.St.OnlineRetry = key, w.now().Unix(), 0, 0
	return nil
}

func credits(segs []Segment) []Segment {
	var out []Segment
	for _, s := range segs {
		if s.Kind == Credits {
			out = append(out, s)
		}
	}
	return out
}

// audioTrack is the ffprobe index of the track to fingerprint: the
// original language (a dub talks over the theme: 11 s matched on the
// English track of a sitcom, 5 s on its Russian dub), taken to be the
// first track that is neither Russian nor Ukrainian nor a commentary;
// else the first that is not a commentary; -1 none.
func audioTrack(p media.ProbeResult) int {
	dub := map[string]bool{"rus": true, "ru": true, "ukr": true, "uk": true}
	commentary := func(a media.AudioStream) bool {
		t := strings.ToLower(a.Title)
		return strings.Contains(t, "comment") || strings.Contains(t, "коммент")
	}
	for _, a := range p.Audio {
		if !dub[strings.ToLower(a.Lang)] && !commentary(a) {
			return a.Index
		}
	}
	for _, a := range p.Audio {
		if !commentary(a) {
			return a.Index
		}
	}
	if len(p.Audio) > 0 {
		return p.Audio[0].Index
	}
	return -1
}

// analyse runs the analysis over a season (or a film) and stores what it
// finds; failed lists the files that could not be read (retried later).
func (w *Worker) analyse(ctx context.Context, fs []file) (failed map[int64]bool, err error) {
	failed = map[int64]bool{}
	all, basic := true, true
	known := map[int64][]Segment{}
	for _, f := range fs {
		segs, err := w.Store.Of(ctx, f.ID)
		if err != nil {
			return nil, err
		}
		known[f.ID] = segs
		all = all && covered(segs, f.Movie)
		basic = basic && basicCovered(segs)
	}
	if all {
		return failed, nil // chapters and databases gave everything
	}
	if fs[0].Movie {
		for _, f := range fs {
			segs, err := w.Store.Of(ctx, f.ID)
			if err != nil {
				return nil, err
			}
			var out []Segment
			if !covered(segs, true) {
				dur := float64(f.DurationMs) / 1000
				tail := TailSec(dur, true)
				bl, err := w.cachedBlack(ctx, f, dur-tail, tail)
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if errors.Is(err, heavy.ErrAgain) {
					return nil, err
				}
				if err != nil {
					w.log().Warn("segments: black frames", "file", f.Path, "err", err)
					failed[f.ID] = true
					continue
				}
				if s, ok := BlackCredits(bl, dur-tail, dur); ok {
					out = append(out, Segment{Kind: Credits, Source: SourceAnalysis, StartMs: ms(s.Start), EndMs: ms(s.End)})
				}
			}
			if err := w.Store.replace(ctx, f.ID, SourceAnalysis, out); err != nil {
				return nil, err
			}
		}
		return failed, nil
	}
	began := w.now()
	items := map[int64]bool{}
	for _, f := range fs {
		items[f.Item] = true
	}
	if basic && !fs[0].Movie {
		// intro and credits known for every episode: only a recap is
		// missing, worth the heads of a season of three or more
		if len(items) < 3 {
			return failed, nil
		}
		return w.recapsOnly(ctx, fs, known, began)
	}
	var eps []Episode
	if len(items) >= 2 { // a single-episode season gets nothing from analysis
		for _, f := range fs {
			e, err := w.episode(ctx, f)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, heavy.ErrAgain) {
				return nil, err
			}
			if err != nil {
				w.log().Warn("segments: fingerprint", "file", f.Path, "err", err)
				failed[f.ID] = true
				continue
			}
			eps = append(eps, e)
		}
	}
	intros := FindIntros(eps)
	creds := FindCredits(eps)
	stings := FindStings(eps, intros)
	intoTitles := RecapsIntoTitles(chapterRecaps(known), intros)
	nRecap := 0
	for _, f := range fs {
		if failed[f.ID] {
			continue // its earlier rows stay until it is read
		}
		var segs []Segment
		if s, ok := intros[f.ID]; ok {
			segs = append(segs, Segment{Kind: Intro, Source: SourceAnalysis, StartMs: ms(s.Start), EndMs: ms(s.End)})
			if end, ok := stings[f.ID]; ok {
				r, ok, err := w.recap(ctx, eps, f, end, s, intoTitles)
				if err != nil {
					return nil, err
				}
				if ok {
					segs = append(segs, Segment{Kind: Recap, Source: SourceAnalysis, StartMs: ms(r.Start), EndMs: ms(r.End)})
					nRecap++
				}
			}
		}
		if s, ok := creds[f.ID]; ok {
			segs = append(segs, Segment{Kind: Credits, Source: SourceAnalysis, StartMs: ms(s.Start), EndMs: ms(s.End)})
		}
		if err := w.Store.replace(ctx, f.ID, SourceAnalysis, segs); err != nil {
			return nil, err
		}
	}
	w.log().Info("segments: season analysed", "show", fs[0].Show, "season", fs[0].SeasonNo, "files", len(fs),
		"intro", len(intros), "credits", len(creds), "recap", nRecap, "failed", len(failed), "took", w.now().Sub(began).Round(time.Second))
	return failed, nil
}

func ms(sec float64) int64 { return int64(sec*1000 + 0.5) }

// recapsOnly looks for recaps in a season whose intros and credits are
// known (chapters, databases): the heads alone, the known intros.
func (w *Worker) recapsOnly(ctx context.Context, fs []file, known map[int64][]Segment, began time.Time) (map[int64]bool, error) {
	failed := map[int64]bool{}
	intros := map[int64]Span{}
	var eps []Episode
	for _, f := range fs {
		e, err := w.head(ctx, f)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, heavy.ErrAgain) {
			return nil, err
		}
		if err != nil {
			w.log().Warn("segments: fingerprint", "file", f.Path, "err", err)
			failed[f.ID] = true
			continue
		}
		eps = append(eps, e)
		for _, p := range Pick(known[f.ID], f.DurationMs, false) {
			if p.Kind == Intro {
				intros[f.ID] = Span{p.StartSec, p.EndSec}
			}
		}
	}
	stings := FindStings(eps, intros)
	intoTitles := RecapsIntoTitles(chapterRecaps(known), intros)
	n := 0
	for _, f := range fs {
		if failed[f.ID] {
			continue
		}
		var segs []Segment
		if end, ok := stings[f.ID]; ok {
			r, ok, err := w.recap(ctx, eps, f, end, intros[f.ID], intoTitles)
			if err != nil {
				return nil, err
			}
			if ok {
				segs = append(segs, Segment{Kind: Recap, Source: SourceAnalysis, StartMs: ms(r.Start), EndMs: ms(r.End)})
				n++
			}
		}
		if err := w.Store.replace(ctx, f.ID, SourceAnalysis, segs); err != nil {
			return nil, err
		}
	}
	w.log().Info("segments: season analysed (recaps only)", "show", fs[0].Show, "season", fs[0].SeasonNo, "files", len(fs),
		"recap", n, "failed", len(failed), "took", w.now().Sub(began).Round(time.Second))
	return failed, nil
}

// head reads one file's head fingerprint (from the cache when there).
func (w *Worker) head(ctx context.Context, f file) (Episode, error) {
	e := Episode{File: f.ID, Item: f.Item, Number: f.EpisodeNo, DurSec: float64(f.DurationMs) / 1000}
	idx, err := w.audioIndex(ctx, f)
	if err != nil {
		return e, err
	}
	e.Head, err = w.cachedFingerprint(ctx, f, fmt.Sprintf("head-%d", idx), idx, 0, HeadSec(e.DurSec))
	return e, err
}

// audioIndex is the track to fingerprint (audioTrack of f's cached probe).
func (w *Worker) audioIndex(ctx context.Context, f file) (int, error) {
	js, err := w.Store.probeOf(ctx, f.ID)
	if err != nil {
		return -1, err
	}
	var p media.ProbeResult
	if err := json.Unmarshal([]byte(js), &p); err != nil {
		return -1, err
	}
	idx := audioTrack(p)
	if idx < 0 {
		return -1, errors.New("no audio track")
	}
	return idx, nil
}

// episode reads what the analysis needs of one file (from the cache when
// there): the fingerprints of its head and tail, and the black runs of the
// tail (keyframes only).
func (w *Worker) episode(ctx context.Context, f file) (Episode, error) {
	e := Episode{File: f.ID, Item: f.Item, Number: f.EpisodeNo, DurSec: float64(f.DurationMs) / 1000}
	idx, err := w.audioIndex(ctx, f)
	if err != nil {
		return e, err
	}
	if e.Head, err = w.cachedFingerprint(ctx, f, fmt.Sprintf("head-%d", idx), idx, 0, HeadSec(e.DurSec)); err != nil {
		return e, err
	}
	tail := TailSec(e.DurSec, false)
	e.TailAt = e.DurSec - tail
	if e.Tail, err = w.cachedFingerprint(ctx, f, fmt.Sprintf("tail-%d", idx), idx, e.TailAt, tail); err != nil {
		return e, err
	}
	if e.Black, err = w.cachedBlack(ctx, f, e.TailAt, tail); err != nil {
		if ctx.Err() != nil {
			return e, ctx.Err()
		}
		if errors.Is(err, heavy.ErrAgain) {
			return e, err
		}
		w.log().Warn("segments: black frames", "file", f.Path, "err", err)
		e.Black = nil // the credits then come from the audio alone
	}
	return e, nil
}

// chapterRecaps are the recaps the files' chapters mark, by file.
func chapterRecaps(known map[int64][]Segment) map[int64]Span {
	out := map[int64]Span{}
	for f, segs := range known {
		for _, s := range segs {
			if s.Kind == Recap && s.Source == SourceChapters {
				out[f] = Span{float64(s.StartMs) / 1000, float64(s.EndMs) / 1000}
			}
		}
	}
	return out
}

// firstOf reports whether f is the season's lowest-numbered episode.
func firstOf(eps []Episode, f int64) bool {
	n, mine := -1, -1
	for _, e := range eps {
		if n < 0 || e.Number < n {
			n = e.Number
		}
		if e.File == f {
			mine = e.Number
		}
	}
	return mine == n
}

// recap decodes the picture between the sting and the intro for the black
// run that ends a recap (every frame: a 2 s run falls between keyframes),
// and keeps it only when it holds audio of an earlier episode (a cold open
// is new material). In a season whose chapter recaps run into the titles
// (intoTitles) the recap ends at the intro instead, without that audio
// check (the heads and tails it compares miss clips from mid-episode),
// except in the season's first episode, where a cold open is likeliest.
// An error only when the read did not happen: ctx ended, or heavy.ErrAgain.
func (w *Worker) recap(ctx context.Context, eps []Episode, f file, stingEnd float64, intro Span, intoTitles bool) (Span, bool, error) {
	lent := intoTitles && !firstOf(eps, f.ID)
	if intro.Start-stingEnd < recapBlackSec || (!lent && !EarlierClip(eps, f.ID, stingEnd, intro.Start)) {
		return Span{}, false, nil
	}
	var bl []Span
	err := w.read(ctx, f, func(turn heavy.Turn) (err error) {
		bl, err = w.black(turn, f.Path, stingEnd, intro.Start-stingEnd+1, recapBlackSec, false)
		return err
	})
	if ctx.Err() != nil {
		return Span{}, false, ctx.Err()
	}
	if errors.Is(err, heavy.ErrAgain) {
		return Span{}, false, err
	}
	if err != nil {
		w.log().Warn("segments: recap black frames", "file", f.Path, "err", err)
		return Span{}, false, nil
	}
	if lent {
		r, ok := RecapIntoTitles(stingEnd, intro, bl)
		return r, ok, nil
	}
	r, ok := RecapAfter(stingEnd, intro, bl)
	if !ok || !EarlierClip(eps, f.ID, stingEnd, r.End) {
		return Span{}, false, nil
	}
	return r, true, nil
}

// ---------- the fingerprint cache ----------

// cacheBase is the name stem of f's cached reads: its path, size and
// mtime (a replaced file is read again) and FingerprintVersion.
func (w *Worker) cacheBase(f file) string {
	if w.CacheDir == "" {
		return ""
	}
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|v%d", f.Path, f.Size, f.Mtime, FingerprintVersion)))
	return hex.EncodeToString(h[:16])
}

// cacheWrite stores b in the cache at p: the cache is only a shortcut, so a
// failure is logged and the work goes on.
func (w *Worker) cacheWrite(p string, b []byte) {
	if err := fsutil.WriteFileAtomic(p, b, 0o644); err != nil {
		w.log().Warn("segments: cache write", "file", filepath.Base(p), "err", err)
	}
}

func (w *Worker) cachePath(f file, part string) string {
	b := w.cacheBase(f)
	if b == "" {
		return ""
	}
	return filepath.Join(w.CacheDir, b+"."+part)
}

func (w *Worker) cachedFingerprint(ctx context.Context, f file, part string, idx int, from, dur float64) ([]uint32, error) {
	p := w.cachePath(f, part)
	if p != "" {
		if b, err := os.ReadFile(p); err == nil && len(b)%4 == 0 {
			out := make([]uint32, len(b)/4)
			for i := range out {
				out[i] = binary.LittleEndian.Uint32(b[i*4:])
			}
			return out, nil
		}
	}
	var fp []uint32
	if err := w.read(ctx, f, func(turn heavy.Turn) (err error) {
		fp, err = w.fingerprint(turn, f.Path, idx, from, dur)
		return err
	}); err != nil {
		return nil, err
	}
	if p != "" {
		b := make([]byte, 4*len(fp))
		for i, x := range fp {
			binary.LittleEndian.PutUint32(b[i*4:], x)
		}
		w.cacheWrite(p, b)
	}
	return fp, nil
}

func (w *Worker) cachedBlack(ctx context.Context, f file, from, dur float64) ([]Span, error) {
	p := w.cachePath(f, fmt.Sprintf("black-%d", int(dur)))
	if p != "" {
		if b, err := os.ReadFile(p); err == nil {
			var out []Span
			if json.Unmarshal(b, &out) == nil {
				return out, nil
			}
		}
	}
	var bl []Span
	if err := w.read(ctx, f, func(turn heavy.Turn) (err error) {
		bl, err = w.black(turn, f.Path, from, dur, 1, true)
		return err
	}); err != nil {
		return nil, err
	}
	if p != "" {
		if b, err := json.Marshal(bl); err == nil {
			w.cacheWrite(p, b)
		}
	}
	return bl, nil
}

// pruneCache deletes the cached reads of files no longer in the library
// (or since replaced).
func (w *Worker) pruneCache(files []file) {
	if w.CacheDir == "" {
		return
	}
	keep := map[string]bool{}
	for _, f := range files {
		keep[w.cacheBase(f)] = true
	}
	ents, err := os.ReadDir(w.CacheDir)
	if err != nil {
		return
	}
	for _, e := range ents {
		base, _, _ := strings.Cut(e.Name(), ".")
		if !keep[base] {
			os.Remove(filepath.Join(w.CacheDir, e.Name()))
		}
	}
}
