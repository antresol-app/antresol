package voclean

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/audioml"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/extaudio"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/progress"
	"github.com/antresol-app/antresol/internal/release"
	"github.com/antresol-app/antresol/internal/vofit"
)

const (
	retryBase = time.Hour
	retryMax  = 7 * 24 * time.Hour
	// maxFails: a track that failed this many times is given up on.
	maxFails = 5
	// missingKeep: the cleaned tracks of a file missing this long (an
	// unmounted disk comes back sooner) are removed.
	missingKeep = 7 * 24 * time.Hour
	// jobLimit: ffmpeg's running time (not held for playback) for one
	// read of a file (a 2-hour film takes minutes at the lowest priority).
	jobLimit   = 3 * time.Hour
	startDelay = 5 * time.Minute
	// rebid: a file that waits for its turn reads the queue again this often
	rebid = 10 * time.Minute
	// recordLimit: the time to record a file's cleaned tracks, which goes on
	// when the turn ends.
	recordLimit = time.Minute
	// maxKills: a track whose model was killed this many times (the kernel's
	// OOM killer) is given up on.
	maxKills = 2
	// mlMemory: the memory that must be free before the speech model runs
	// (it peaks near 1.4 GB, beside two ffmpeg).
	mlMemory = 1800 << 20
	// mlStall: the model's pace decides the read's, so it may stand still
	// this long on a slow machine.
	mlStall = 15 * time.Minute
)

// mlLimit is the running time for one model run over a file (not held): the
// model is slower than real time on a small machine with one thread.
func mlLimit(durationMs int64) time.Duration {
	return 2*jobLimit + 12*time.Duration(durationMs)*time.Millisecond
}

// backoff is the wait after the fails'th failure.
func backoff(fails int) time.Duration {
	d := retryBase << min(fails-1, 20)
	if d > retryMax || d <= 0 {
		return retryMax
	}
	return d
}

// ErrNoMemory: too little memory is free for the speech model now; the track
// waits and no failure is counted.
var ErrNoMemory = errors.New("voclean: not enough free memory for the speech model")

// AudioModels are the local audio models (internal/localmodels).
type AudioModels interface {
	// Ready: switched on, downloaded and runnable.
	Ready() bool
	// Use takes the models for a piece of work: the context ends when they
	// are switched off, done gives them back. false: not Ready.
	Use(ctx context.Context) (use context.Context, done func(), ok bool)
	// Speech is audioml.Helper.Speech with the speech model.
	Speech(ctx context.Context, in io.Reader, out io.Writer, o audioml.Options) error
	// Languages is audioml.Helper.Languages with the language model.
	Languages(ctx context.Context, excerpts [][]float32, o audioml.Options) ([]audioml.Guess, error)
}

// fileName: DataDir/audio/<file id>-<voice-over stream index>.mka (and its
// temp file while written).
// An external voice-over's (ExternalIndex, negative) is <file id>-e<−index>.mka.
var fileName = regexp.MustCompile(`^(\d+)-(e?\d+)\.mka(\.tmp)?$`)

// outName is the cleaned track's file name of a file's voice-over idx.
func outName(fileID int64, idx int) string {
	if idx < 0 {
		return fmt.Sprintf("%d-e%d.mka", fileID, -idx)
	}
	return fmt.Sprintf("%d-%d.mka", fileID, idx)
}

// errDiskFull ends a pass whose job failed while the disk was full: not
// the tracks' fault, nothing counted.
var errDiskFull = errors.New("voclean: disk full")

// errUnprobed: an external voice-over the last queue read could not probe.
var errUnprobed = errors.New("voclean: not probed")

// prober reads an external voice-over's audio stream.
type prober func(ctx context.Context, path string) (media.AudioStream, error)

// Worker makes the cleaned voice-overs of the library in the background,
// a file at a time, each in a turn of the queue (Queue; the list looked at
// again after each, so a new download goes ahead of the old library): the
// files of what plays first, then what was asked for (a title a profile is
// watching, its «Продолжить» entry and the episode after it, or a voice-over
// just found) and the new files, then the old library, the newest first.
// Every Russian voice-over (or a track named after a known
// studio) laid over the file's original (English first, else another
// language; of its layout, or a stereo one over a 5.1 or 7.1 original) is cleaned,
// the household's favourite studios first, all of a file's from one read.
// The ffmpeg children run at the lowest CPU and I/O priority and are held
// stopped while the turn says so; only the playing title's go on while
// someone watches, with one thread, and never the speech model's (job). With Backfill, «Обработать всю
// медиатеку», on the old files count as asked for: they run whenever nobody
// watches, not only in the queue's window. A failure is retried after an hour, doubling to a week, and given up on
// after maxFails; a track that is not eligible is never measured again
// while its file stays the same.
type Worker struct {
	DB      *sql.DB
	FFmpeg  string
	FFprobe string
	DataDir string
	// Dir holds the cleaned tracks ("": DataDir/audio). Tracks made before it
	// was set elsewhere are brought over (move).
	Dir string
	// Studios: «Любимые озвучки», best first (nil: none — stream order).
	Studios func(ctx context.Context) ([]string, error)
	// Disk: false while the disk is full or the media disk is away (nil:
	// always fine); a pass then does nothing.
	Disk func() bool
	// OutDuration overrides the probe of a cleaned track's length (tests).
	OutDuration func(ctx context.Context, path string) (int64, error)
	// MaxDecoderRSS: a decoding ffmpeg is killed past this many bytes of
	// resident memory (Input.MaxRSS, ErrDecoderMemory); 0: no limit.
	MaxDecoderRSS int64
	// Busy: someone watches (nil: never). Only a worker without a Queue asks.
	Busy func() bool
	// Queue gives each file its turn (nil: heavy.Free(Busy), no queue).
	Queue heavy.Gate
	// Backfill is «Обработать всю медиатеку»: the old files are asked for;
	// nil or false: they are the old library.
	Backfill func(ctx context.Context) bool
	Log      *slog.Logger
	Now      func() time.Time
	// Idle: how often a pass runs unprompted (6 h when 0); StartDelay: the
	// first pass after Run starts (startDelay when 0).
	Idle, StartDelay time.Duration
	// Eligible, Clean and StartOf override the ffmpeg work (tests).
	Eligible func(ctx context.Context, in Input, pairs []Pair) ([]Measure, error)
	Clean    func(ctx context.Context, in Input, jobs []Job) []error
	StartOf  func(ctx context.Context, path string) (float64, error)
	// ProbeTrack overrides the probe of an external voice-over (tests).
	ProbeTrack func(ctx context.Context, path string) (media.AudioStream, error)
	// Models are the local audio models (nil: none): the speech model cleans
	// stereo voice-overs over stereo originals, the language model names the
	// tracks that say no language.
	Models AudioModels
	// Memory is what the process may still take (media.MemoryAvailable); nil
	// or an error: not checked.
	Memory func() (int64, error)

	once   sync.Once
	kick   chan struct{}
	queues int // queue reads (tests)
	// unprobed: the external voice-overs the last queue read could not
	// probe (Urgent, which probes nothing, leaves them out)
	unprobed sync.Map
	// due: the tracks the last queue read found due (Status)
	due atomic.Int64
	// dueKnown: due was read at least once
	dueKnown atomic.Bool
	// checked: when the last pass had read the library (Unix ms; 0: none yet)
	checked atomic.Int64

	// the line as Line shows it
	lineMu sync.Mutex
	cur    *working
	next   []Queued
}

func (w *Worker) init() { w.once.Do(func() { w.kick = make(chan struct{}, 1) }) }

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

func (w *Worker) diskOK() bool { return w.Disk == nil || w.Disk() }

func (w *Worker) gate() heavy.Gate {
	if w.Queue != nil {
		return w.Queue
	}
	return heavy.Free(w.Busy)
}

func (w *Worker) dir() string {
	if w.Dir != "" {
		return w.Dir
	}
	return w.oldDir()
}

// oldDir is where the tracks are when no other folder is set.
func (w *Worker) oldDir() string { return filepath.Join(w.DataDir, "audio") }

// Kick asks for a pass soon (a scan added files); never blocks.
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

// Run passes over the library until ctx is done: StartDelay after the
// start (a Kick before then waits for it too), after each Kick and every
// Idle.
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
	first := true
	for {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-w.kick:
			if first { // the boot's scan: still after the delay
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			}
			t.Stop()
		case <-t.C:
		}
		first = false
		if err := w.Pass(ctx); err != nil && ctx.Err() == nil {
			w.log().Warn("voclean: pass", "err", err)
		}
		wait = idle
	}
}

// track is a voice-over of a file to clean.
type track struct {
	Pair
	studio string
	rank   int // favourite-studio rank (len(Studios): unlisted)
	// extPath: an external voice-over (stage B, fitted by vofit) and the
	// offset of its fit; "" for a stream of the file
	extPath   string
	extOffset float64
}

// job is a file with tracks to clean.
type job struct {
	fileID, itemID int64
	path           string
	size, mtime    int64
	durationMs     int64
	// added is when the file came into the library; asked when its
	// voice-overs were asked for: its title watched or its voice-over found
	// in the last two days, or «Обработать всю медиатеку» (zero: nobody)
	added, asked time.Time
	tracks       []track
	order        int // the queue's order as the rows came
	// detect: listen for the languages of its tracks (hear); ml: a track of
	// it needs the speech model, which is far slower than subtraction (its
	// original is stereo: subtraction cleans none of the file's others)
	detect, ml bool
	// dialogue: isolate a track's speech (dialogue.go)
	dialogue *dialogueJob
}

// job is what the file's cleaning asks the queue. The speech model never runs
// beside a viewer: with one thread it would not be ready before the title
// ends, so it stands still and goes on, with all threads, when nobody watches.
func (j job) job() heavy.Job {
	return heavy.Job{Task: heavy.Voclean, Item: j.itemID, Added: j.added, Asked: j.asked, Yields: j.ml, Long: j.ml}
}

// key names the work, so a pass does it once: the file and its tracks due
// with their originals, in whatever order (Urgent does not ask for the favourite studios). A file with
// other work since (a voice-over found, a new download) is tried again.
func (j job) key() string {
	tracks := make([][2]int, len(j.tracks))
	for i, t := range j.tracks {
		tracks[i] = [2]int{t.Vo.Index, t.Orig.Index}
	}
	slices.SortFunc(tracks, func(a, b [2]int) int { return a[0] - b[0] })
	if j.dialogue != nil {
		return fmt.Sprint(j.fileID, j.size, j.mtime, "dialogue", j.dialogue.idx)
	}
	if j.detect {
		return fmt.Sprint(j.fileID, j.size, j.mtime, "hear")
	}
	return fmt.Sprint(j.fileID, j.size, j.mtime, tracks)
}

// Pass removes what is stale (files gone, replaced or missing for a week)
// and cleans every track due, a file at a time and in its turn of the queue,
// looking at the queue again after each file and when the work changed
// during a wait (a Kick, every rebid).
func (w *Worker) Pass(ctx context.Context) error {
	w.init()
	if w.DB == nil {
		return nil
	}
	q := w.gate()
	defer q.Pass(heavy.Voclean)()
	if !w.diskOK() {
		return nil
	}
	if err := os.MkdirAll(w.dir(), 0o755); err != nil {
		return err
	}
	if err := w.move(ctx); err != nil {
		return err
	}
	if err := w.collect(ctx); err != nil {
		return err
	}
	// tracks cleaned before the gain bound followed the voice-over's level
	// (no frontGain in their measure) are made again: a voice-over mixed
	// louder than its original kept a third of the English
	if _, err := w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET state='queued', retry_at=NULL
		WHERE state='done' AND json_extract(measure_json, '$.frontGain') IS NULL`); err != nil {
		return err
	}
	if err := w.checkTails(ctx); err != nil {
		return err
	}
	tried := map[string]bool{}
	defer w.setLine(nil, nil)
	done := 0
	defer func() {
		if done > 0 {
			w.log().Info("voclean: voice-overs cleaned", "tracks", done)
		}
	}()
	// the queue is walked from pos; files not on disk move pos on without
	// reading it again
	var jobs []job
	pos, stale := 0, true
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !w.diskOK() {
			return nil
		}
		if stale {
			var err error
			if jobs, err = w.queue(ctx, q); err != nil {
				return err
			}
			w.checked.Store(w.now().UnixMilli())
			pos, stale = 0, false
		}
		var next *job
		for ; pos < len(jobs) && next == nil; pos++ {
			if !tried[jobs[pos].key()] {
				next = &jobs[pos]
			}
		}
		if next == nil {
			return nil
		}
		if _, err := os.Stat(next.path); err != nil {
			tried[next.key()] = true
			continue // not on disk (an unmounted drive): left for later
		}
		w.setLine(jobs[pos-1:], tried)
		bid := next.job()
		bid.Changed = heavy.Changed(w.kick, rebid)
		// a copy: Urgent is asked from the decoder's goroutine too
		bid.Urgent = w.urgent(q, next.fileID, maps.Clone(tried))
		turn, err := q.Acquire(ctx, bid)
		if errors.Is(err, heavy.ErrAgain) {
			// a wait may last days: what went stale meanwhile goes too
			if err := w.collect(ctx); err != nil {
				return err
			}
			stale = true
			continue
		}
		if err != nil {
			return err
		}
		stale = true
		// the wait may have lasted all night: the disk and the file are
		// looked at again
		if _, gone := os.Stat(next.path); gone != nil || !w.diskOK() {
			turn.Release()
			continue
		}
		w.startWork(*next)
		n, err := w.runFile(turn, *next)
		w.endWork()
		setAside := errors.Is(context.Cause(turn.Context()), heavy.ErrPreempted)
		turn.Release()
		done += n
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && setAside {
			// no failure: what it half made goes (but the model's speech),
			// and the file is a candidate again
			if err := w.collect(ctx); err != nil {
				return err
			}
			continue
		}
		tried[next.key()] = true
		if errors.Is(err, errDiskFull) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// begin writes the rows of the job's tracks, in one transaction with a look at
// the file's probe: false when a language stated since the queue was read
// pairs them otherwise (the next read of the queue has the new pairs). From
// here on a statement finds the rows and puts them right (repair).
func (w *Worker) begin(ctx context.Context, j job) (bool, error) {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var js string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(probe_json,'') FROM files WHERE id=?`, j.fileID).Scan(&js)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var p media.ProbeResult
	if json.Unmarshal([]byte(js), &p) != nil {
		return false, nil // being probed again
	}
	now := map[int]track{}
	for _, t := range voiceOvers(p.Audio, nil) {
		now[t.Vo.Index] = t
	}
	for _, t := range j.tracks {
		if t.extPath != "" {
			if orig, ok := OriginalOf(p.Audio, t.Vo); !ok || orig.Index != t.Orig.Index {
				return false, nil
			}
		} else if n, ok := now[t.Vo.Index]; !ok || n.Orig.Index != t.Orig.Index || n.Vo.Lang != t.Vo.Lang {
			return false, nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO cleaned_audio(file_id, vo_index, orig_index, studio, lang, title, state, file_size, file_mtime, vo_path, updated_at)
			VALUES(?,?,?,?,?,?,'queued',?,?,?,?)
			ON CONFLICT(file_id, vo_index) DO UPDATE SET orig_index=excluded.orig_index, studio=excluded.studio, lang=excluded.lang,
			  title=excluded.title, file_size=excluded.file_size, file_mtime=excluded.file_mtime, vo_path=excluded.vo_path, updated_at=excluded.updated_at`,
			j.fileID, t.Vo.Index, t.Orig.Index, t.studio, t.Vo.Lang, t.Vo.Title, j.size, j.mtime, t.extPath, w.stamp()); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// urgent is the job's Urgent while the file current is cleaned: a file of a
// title that plays waits for the worker, one the pass would bid next (a
// track due, on disk, not tried). It is asked while the read is held, from
// the decoder's goroutine too: it reads the database and the disk, starts no
// process and writes nothing of the Worker's.
func (w *Worker) urgent(q heavy.Gate, current int64, tried map[string]bool) func(context.Context) bool {
	return func(ctx context.Context) bool {
		playing := q.Playing()
		if len(playing) == 0 || !w.diskOK() {
			return false
		}
		// a voice-over's streams do not decide whether it is cleaned: only
		// that it can be probed
		probed := func(_ context.Context, path string) (media.AudioStream, error) {
			if _, bad := w.unprobed.Load(path); bad {
				return media.AudioStream{}, errUnprobed
			}
			return media.AudioStream{}, nil
		}
		jobs, err := w.jobs(ctx, playing, nil, probed)
		if err != nil {
			return false
		}
		return slices.ContainsFunc(jobs, func(j job) bool {
			// the model's work waits for the end of the watching itself
			if j.fileID == current || j.ml || tried[j.key()] {
				return false
			}
			if _, err := os.Stat(j.path); err != nil {
				return false
			}
			w.log().Info("voclean: set aside for a title that plays", "file_id", current, "for", j.path)
			return true
		})
	}
}

// runFile measures and cleans a file's tracks due, from one read each, in
// its turn: the number of cleaned tracks made.
func (w *Worker) runFile(turn heavy.Turn, j job) (int, error) {
	ctx := turn.Context()
	if err := turn.Wait(ctx); err != nil {
		return 0, err
	}
	if j.detect {
		return 0, w.hear(turn, j)
	}
	if j.dialogue != nil {
		return w.makeDialogue(turn, j)
	}
	// the external voice-overs are the read's further inputs
	var ext []ExternalTrack
	inputs := map[string]int{}
	for i := range j.tracks {
		t := &j.tracks[i]
		if t.extPath == "" {
			continue
		}
		k, ok := inputs[t.extPath]
		if !ok {
			ext = append(ext, ExternalTrack{Path: t.extPath, OffsetMs: t.extOffset})
			k = len(ext)
			inputs[t.extPath] = k
		}
		t.VoInput = k
	}
	if ok, err := w.begin(ctx, j); err != nil || !ok {
		return 0, err
	}
	// without memory for the model its tracks are not even measured
	ready := slices.ContainsFunc(j.tracks, func(t track) bool { return stereoPair(t.Pair) }) && w.Models != nil && w.Models.Ready()
	if ready {
		if err := w.lackOfMemory(); err != nil {
			var stereo, others []track
			for _, t := range j.tracks {
				if stereoPair(t.Pair) {
					stereo = append(stereo, t)
				} else {
					others = append(others, t)
				}
			}
			if err := w.failed(ctx, j, stereo, nil, err); err != nil || len(others) == 0 {
				return 0, err
			}
			j.tracks, ready = others, false
		}
	}
	in := Input{Path: j.path, DurationMs: j.durationMs, Limit: jobLimit, External: ext, Busy: turn.Hold, MaxRSS: w.MaxDecoderRSS}
	pairs := make([]Pair, len(j.tracks))
	for i, t := range j.tracks {
		pairs[i] = t.Pair
	}
	in.OneThread = turn.OneThread()
	// stereo pairs are judged for the speech model when it is there; it is
	// taken only to run it (cleanJobs)
	if ready {
		in.Speech = w.Models.Speech
	}
	ms, err := w.eligible(ctx, in, pairs)
	if err == nil && len(ms) != len(pairs) {
		err = fmt.Errorf("voclean: %d measures for %d tracks", len(ms), len(pairs))
	}
	if errors.Is(err, ErrBadlyInterleaved) {
		return 0, w.notEligible(ctx, j, j.tracks, err)
	}
	if err != nil {
		return 0, w.failed(ctx, j, j.tracks, nil, err)
	}
	var cleanTracks []track
	var cleanMs []Measure
	var jobs []Job
	for i, t := range j.tracks {
		m := ms[i]
		if !m.Eligible {
			w.log().Info("voclean: not eligible", "file", j.path, "track", t.Vo.Index, "why", m.Why)
			if _, err := w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET state='not_eligible', measure_json=?, path='', retry_at=NULL, updated_at=?
				WHERE file_id=? AND vo_index=? AND orig_index=?`, measureJSON(m), w.stamp(), j.fileID, t.Vo.Index, t.Orig.Index); err != nil {
				return 0, err
			}
			continue
		}
		cleanTracks = append(cleanTracks, t)
		cleanMs = append(cleanMs, m)
		jobs = append(jobs, Job{Pair: t.Pair, LagMs: m.LagMs, GainCap: GainCap(m.FrontGain), Inverted: m.Inverted, Out: filepath.Join(w.dir(), outName(j.fileID, t.Vo.Index))})
	}
	if len(jobs) == 0 {
		return 0, nil
	}
	start := time.Now()
	in.OneThread, in.Progress = turn.OneThread(), w.cleaned(j.durationMs)
	in.SpeechKept, in.Resumed = filepath.Join(w.dir(), keptPrefix(j.fileID, j.size, j.mtime)), func() {
		w.log().Info("voclean: the speech model goes on where it was", "file", j.path, "percent", w.resumed())
	}
	errs := w.cleanJobs(turn, in, jobs)
	for i := range errs {
		if errs[i] == nil { // done means the file is there
			if _, err := os.Stat(jobs[i].Out); err != nil {
				errs[i] = fmt.Errorf("voclean: no cleaned track was written: %w", err)
			}
		}
	}
	var badTracks, failTracks []track
	var badErr error
	var failMs []Measure
	var failCause error
	for i, err := range errs {
		if err == nil {
			continue
		}
		_ = os.Remove(jobs[i].Out + ".tmp")
		_ = os.Remove(jobs[i].Out)
		if errors.Is(err, errSwitchedOff) {
			continue // the row stays queued
		}
		if errors.Is(err, ErrBadlyInterleaved) {
			badTracks, badErr = append(badTracks, cleanTracks[i]), err
			continue
		}
		failTracks, failMs = append(failTracks, cleanTracks[i]), append(failMs, cleanMs[i])
		if failCause == nil {
			failCause = err
		}
	}
	// what is finished is recorded even when the turn has just ended (the
	// server stops, the file is set aside): else its file is thrown away
	var offset float64
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordLimit)
	defer cancel()
	if slices.Contains(errs, nil) {
		if offset, err = w.startOf(record, j.path); err != nil {
			w.log().Warn("voclean: start of the file's timeline", "file", j.path, "err", err)
		}
	}
	made := 0
	for i, t := range cleanTracks {
		if errs[i] != nil {
			continue
		}
		made++
		w.log().Info("voclean: cleaned", "file", j.path, "track", t.Vo.Index, "studio", t.studio,
			"lag_ms", cleanMs[i].LagMs, "took", time.Since(start).Round(time.Second))
		if _, err := w.DB.ExecContext(record, `UPDATE cleaned_audio SET state='done', path=?, method=?, measure_json=json_set(?, '$.tailOK', 1), start_ms=?, fails=0, retry_at=NULL, error='', updated_at=?
			WHERE file_id=? AND vo_index=? AND orig_index=?`, jobs[i].Out, methodOf(t.Pair), measureJSON(cleanMs[i]), offset, w.stamp(),
			j.fileID, t.Vo.Index, t.Orig.Index); err != nil {
			return made, err
		}
	}
	if len(badTracks) > 0 {
		if err := w.notEligible(ctx, j, badTracks, badErr); err != nil {
			return made, err
		}
	}
	if len(failTracks) > 0 {
		return made, w.failed(ctx, j, failTracks, failMs, failCause)
	}
	return made, nil
}

// methodOf is how an eligible pair is cleaned.
func methodOf(p Pair) string {
	if stereoPair(p) {
		return MethodML
	}
	return MethodSubtraction
}

// errSwitchedOff: the models were switched off while a track was cleaned.
var errSwitchedOff = errors.New("voclean: the local audio models were switched off")

// cleanJobs cleans a file's eligible tracks: by subtraction in the turn's
// context, then with the speech model, taken for that run (its context ends
// when the models are switched off) and only with memory for it. The error of
// each.
func (w *Worker) cleanJobs(turn heavy.Turn, in Input, jobs []Job) []error {
	errs := make([]error, len(jobs))
	run := func(ctx context.Context, in Input, stereo bool) {
		var part []Job
		var at []int
		for i, job := range jobs {
			if stereoPair(job.Pair) == stereo {
				part, at = append(part, job), append(at, i)
			}
		}
		if len(part) == 0 {
			return
		}
		if stereo {
			if err := w.lackOfMemory(); err != nil { // gone while it was measured
				for _, i := range at {
					errs[i] = err
				}
				return
			}
			use, done, ok := w.useModels(ctx)
			if !ok {
				for _, i := range at {
					errs[i] = errSwitchedOff
				}
				return
			}
			defer done()
			ctx = use
			in.Limit, in.StallAfter = mlLimit(in.DurationMs), mlStall
			in.OneThread = turn.OneThread()
		}
		got := w.clean(ctx, in, part)
		for k, i := range at {
			switch {
			case len(got) != len(part):
				errs[i] = fmt.Errorf("voclean: %d results for %d tracks", len(got), len(part))
			case got[k] != nil && ctx.Err() != nil && turn.Context().Err() == nil:
				errs[i] = errSwitchedOff
			default:
				errs[i] = got[k]
			}
		}
	}
	run(turn.Context(), in, false)
	run(turn.Context(), in, true)
	return errs
}

// useModels takes the models for one run.
func (w *Worker) useModels(ctx context.Context) (context.Context, func(), bool) {
	if w.Models == nil {
		return ctx, nil, false
	}
	return w.Models.Use(ctx)
}

// lackOfMemory is ErrNoMemory when too little is free for the speech model,
// nil when there is enough or it cannot be told.
func (w *Worker) lackOfMemory() error {
	if w.Memory == nil {
		return nil
	}
	free, err := w.Memory()
	if err != nil || free >= mlMemory {
		return nil
	}
	return fmt.Errorf("%w: %d MB needed, %d MB free", ErrNoMemory, int64(mlMemory)>>20, max(free, 0)>>20)
}

// notEligible stores tracks as not eligible for a reason found while
// reading (ErrBadlyInterleaved): not a failure, not retried while the file
// stays the same.
func (w *Worker) notEligible(ctx context.Context, j job, tracks []track, cause error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	m := Measure{Why: cause.Error()}
	for _, t := range tracks {
		w.log().Info("voclean: not eligible", "file", j.path, "track", t.Vo.Index, "why", m.Why)
		if _, err := w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET state='not_eligible', measure_json=?, path='', retry_at=NULL, updated_at=?
			WHERE file_id=? AND vo_index=? AND orig_index=?`, measureJSON(m), w.stamp(), j.fileID, t.Vo.Index, t.Orig.Index); err != nil {
			return err
		}
	}
	return nil
}

// tailSlackMs: a cleaned track may run this much past its video.
const tailSlackMs = 2000

// checkTails looks once at each track cleaned before tailOK was stored:
// before v0.8.82 a stream whose last frame changed format (many DTS tracks)
// got its whole length of silence padded at its end (see timeline), so
// its cleaned track runs on silent for up to the film's length again. One
// longer than its video by more than tailSlackMs is made again; the
// others are marked tailOK. A track whose file or video length cannot be
// read is left for the next pass.
func (w *Worker) checkTails(ctx context.Context) error {
	rows, err := w.DB.QueryContext(ctx, `SELECT c.file_id, c.vo_index, c.path,
		  COALESCE(NULLIF(f.duration_ms, 0), json_extract(f.probe_json, '$.DurationMs'), 0)
		FROM cleaned_audio c JOIN files f ON f.id=c.file_id
		WHERE c.state='done' AND c.path<>'' AND json_extract(c.measure_json, '$.tailOK') IS NULL`)
	if err != nil {
		return err
	}
	type row struct {
		file, vo int64
		path     string
		srcMs    int64
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.file, &r.vo, &r.path, &r.srcMs); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, r := range todo {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.srcMs <= 0 {
			continue
		}
		outMs, err := w.outDuration(ctx, r.path)
		if err != nil || outMs <= 0 {
			continue
		}
		if outMs > r.srcMs+tailSlackMs {
			w.log().Info("voclean: silent tail, cleaned again", "file_id", r.file, "track", r.vo, "track_ms", outMs, "video_ms", r.srcMs)
			_, err = w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET state='queued', fails=0, retry_at=NULL, updated_at=?
				WHERE file_id=? AND vo_index=? AND state='done'`, w.stamp(), r.file, r.vo)
		} else {
			_, err = w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET measure_json=json_set(CASE WHEN json_valid(measure_json) THEN measure_json ELSE '{}' END, '$.tailOK', 1)
				WHERE file_id=? AND vo_index=?`, r.file, r.vo)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// outDuration is a cleaned track's length (ms).
func (w *Worker) outDuration(ctx context.Context, path string) (int64, error) {
	if w.OutDuration != nil {
		return w.OutDuration(ctx, path)
	}
	p, err := media.ProbeAudioFile(ctx, w.FFprobe, path)
	return p.DurationMs, err
}

// failed counts a failure of tracks: retried after an hour doubling to a
// week, given up on (retry_at NULL) after maxFails — at once for a decoder
// over its memory (ErrDecoderMemory: the same read would end the same
// way, or take the container's memory with it). The pass's own end
// (ctx), a missing ffmpeg and a full disk (errDiskFull: the pass ends)
// are not failures of the tracks.
func (w *Worker) failed(ctx context.Context, j job, tracks []track, ms []Measure, cause error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(cause, exec.ErrNotFound) {
		w.log().Warn("voclean: no ffmpeg, nothing cleaned", "err", cause)
		return cause
	}
	if !w.diskOK() {
		w.log().Warn("voclean: disk full, held", "file", j.path, "err", cause)
		return errDiskFull
	}
	for i, t := range tracks {
		var m Measure
		if i < len(ms) {
			m = ms[i]
		}
		var fails int
		err := w.DB.QueryRowContext(ctx, `SELECT fails FROM cleaned_audio WHERE file_id=? AND vo_index=? AND orig_index=?`, j.fileID, t.Vo.Index, t.Orig.Index).Scan(&fails)
		if errors.Is(err, sql.ErrNoRows) {
			continue // no voice-over any more (a language stated meanwhile)
		}
		if err != nil {
			return err
		}
		switch {
		case errors.Is(cause, ErrNoMemory): // not the track's fault
		case errors.Is(cause, ErrDecoderMemory), errors.Is(cause, audioml.ErrTimeLimit):
			fails = max(fails+1, maxFails)
		case errors.Is(cause, audioml.ErrKilled) && fails+1 >= maxKills:
			fails = max(fails+1, maxFails)
		default:
			fails++
		}
		var retry any
		switch {
		case errors.Is(cause, ErrNoMemory):
			retry = w.now().Add(retryBase).UTC().Format(time.RFC3339)
		case fails < maxFails:
			d := backoff(fails)
			if errors.Is(cause, audioml.ErrKilled) {
				d = max(d, 24*time.Hour)
			}
			retry = w.now().Add(d).UTC().Format(time.RFC3339)
		}
		w.log().Warn("voclean: track failed", "file", j.path, "track", t.Vo.Index, "fails", fails, "err", cause)
		if _, err := w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET state='failed', fails=?, retry_at=?, path='', measure_json=?, error=?, updated_at=?
			WHERE file_id=? AND vo_index=?`, fails, retry, measureJSON(m), cause.Error(), w.stamp(), j.fileID, t.Vo.Index); err != nil {
			return err
		}
	}
	return nil
}

func (w *Worker) stamp() string { return w.now().UTC().Format(time.RFC3339) }

func measureJSON(m Measure) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func (w *Worker) eligible(ctx context.Context, in Input, pairs []Pair) ([]Measure, error) {
	if w.Eligible != nil {
		return w.Eligible(ctx, in, pairs)
	}
	return Eligible(ctx, w.ffmpeg(), in, pairs)
}

func (w *Worker) clean(ctx context.Context, in Input, jobs []Job) []error {
	if w.Clean != nil {
		return w.Clean(ctx, in, jobs)
	}
	return Clean(ctx, w.ffmpeg(), in, jobs)
}

func (w *Worker) startOf(ctx context.Context, path string) (float64, error) {
	if w.StartOf != nil {
		return w.StartOf(ctx, path)
	}
	return StartOffsetMs(ctx, w.FFprobe, path)
}

func (w *Worker) ffmpeg() string {
	if w.FFmpeg == "" {
		return "ffmpeg"
	}
	return w.FFmpeg
}

// collect removes the rows and cleaned tracks of files missing for a week
// or replaced (size or mtime changed: measured again), and every file in
// DataDir/audio no done row names (deleted files' tracks, temp files of an
// interrupted job) but the speech kept for the next run (speechStale).
func (w *Worker) collect(ctx context.Context) error {
	cutoff := w.now().Add(-missingKeep).UTC().Format(time.RFC3339)
	rows, err := w.DB.QueryContext(ctx, `SELECT c.file_id, c.vo_index, c.path FROM cleaned_audio c
		JOIN files f ON f.id=c.file_id JOIN items i ON i.id=f.item_id
		WHERE c.file_size<>f.size OR c.file_mtime<>f.mtime
		   OR (f.missing_since IS NOT NULL AND f.missing_since<=?)
		   OR (i.missing_since IS NOT NULL AND i.missing_since<=?)`, cutoff, cutoff)
	if err != nil {
		return err
	}
	type stale struct {
		file int64
		vo   int
		path string
	}
	var list []stale
	for rows.Next() {
		var s stale
		if err := rows.Scan(&s.file, &s.vo, &s.path); err != nil {
			rows.Close()
			return err
		}
		list = append(list, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range list {
		if s.path != "" {
			if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
				w.log().Warn("voclean: remove", "path", s.path, "err", err)
			}
		}
		if _, err := w.DB.ExecContext(ctx, `DELETE FROM cleaned_audio WHERE file_id=? AND vo_index=?`, s.file, s.vo); err != nil {
			return err
		}
	}
	keep := map[string]bool{}
	prow, err := w.DB.QueryContext(ctx, `SELECT path FROM cleaned_audio WHERE state='done' AND path<>''`)
	if err != nil {
		return err
	}
	for prow.Next() {
		var p string
		if err := prow.Scan(&p); err != nil {
			prow.Close()
			return err
		}
		keep[filepath.Clean(p)] = true
	}
	prow.Close()
	if err := prow.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(w.dir())
	if err != nil {
		return err
	}
	var remove, speech, dialogues []string
	for _, e := range entries {
		switch {
		case e.IsDir(): // not ours
		case keptName.MatchString(e.Name()):
			speech = append(speech, e.Name())
		case fileName.MatchString(e.Name()) && !keep[filepath.Join(w.dir(), e.Name())]:
			remove = append(remove, e.Name())
		case dialogueName.MatchString(e.Name()):
			dialogues = append(dialogues, e.Name())
		}
	}
	if dialogues, err = w.collectDialogue(ctx, dialogues); err != nil {
		return err
	}
	remove = append(remove, dialogues...)
	if speech, err = w.speechStale(ctx, speech); err != nil {
		return err
	}
	for _, name := range append(remove, speech...) {
		p := filepath.Join(w.dir(), name)
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			w.log().Warn("voclean: remove", "path", p, "err", err)
		}
	}
	return nil
}

// queue lists the files with tracks due, in the order they are cleaned: the
// queue's (q), cheap work before the speech model's in a class, and between
// equals what is being watched, then the newest.
func (w *Worker) queue(ctx context.Context, q heavy.Gate) ([]job, error) {
	w.queues++
	var studios []string
	if w.Studios != nil {
		s, err := w.Studios(ctx)
		if err != nil {
			w.log().Warn("voclean: favourite studios", "err", err)
		}
		studios = s
	}
	if w.Models != nil && w.Models.Ready() {
		if err := w.requeueStereo(ctx); err != nil {
			return nil, err
		}
		if err := w.judge(ctx); err != nil {
			return nil, err
		}
	}
	jobs, err := w.jobs(ctx, nil, studios, func(ctx context.Context, path string) (media.AudioStream, error) {
		a, err := w.probeTrack(ctx, path)
		if err != nil {
			w.unprobed.Store(path, true)
			w.log().Warn("voclean: probe external voice-over", "track", path, "err", err)
		} else {
			w.unprobed.Delete(path)
		}
		return a, err
	})
	if err != nil {
		return nil, err
	}
	watched, err := w.watching(ctx)
	if err != nil {
		return nil, err
	}
	if w.Models != nil && w.Models.Ready() {
		if err := w.askNextDialogues(ctx, watched); err != nil {
			return nil, err
		}
		more, err := w.dialogueJobs(ctx)
		if err != nil {
			return nil, err
		}
		jobs = append(more, jobs...)
	}
	now := w.now()
	backfill := w.Backfill != nil && w.Backfill(ctx)
	dueTracks := 0
	for i := range jobs {
		j := &jobs[i]
		// asked is the later of the two requests, each while it is recent
		if at := heavy.Recent(watched[j.itemID].at, now); at.After(j.asked) {
			j.asked = at
		}
		if backfill && j.asked.IsZero() {
			// asked for with the whole library: dated as the file, it keeps
			// its place by age among the new work
			j.asked = j.added
			if j.asked.IsZero() {
				j.asked = time.Unix(0, 0)
			}
		}
		dueTracks += len(j.tracks)
	}
	w.due.Store(int64(dueTracks))
	w.dueKnown.Store(true)
	rank := func(item int64) int {
		if r, ok := watched[item]; ok {
			return r.rank
		}
		return len(watched)
	}
	sort.SliceStable(jobs, func(a, b int) bool { return rank(jobs[a].itemID) < rank(jobs[b].itemID) })
	places := heavy.Sort(q, jobs, job.job)
	order := make([]int, len(jobs))
	for i := range order {
		order[i] = i
	}
	// the model's work goes after the cheap one, by what is watched next
	soon, err := w.soon(ctx, jobs, watched)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Or(cmp.Compare(places[a].Class, places[b].Class), cmp.Compare(soon(jobs[a]), soon(jobs[b])))
	})
	out := make([]job, len(jobs))
	for k, i := range order {
		out[k] = jobs[i]
	}
	return out, nil
}

// requeueStereo measures again the stereo voice-overs found not eligible for
// want of the speech model (ReasonStereo), now that it is there.
func (w *Worker) requeueStereo(ctx context.Context) error {
	_, err := w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET state='queued', measure_json='', retry_at=NULL, updated_at=?
		WHERE state='not_eligible' AND json_extract(CASE WHEN json_valid(measure_json) THEN measure_json ELSE '{}' END, '$.why') LIKE 'stereo:%'`, w.stamp())
	return err
}

// jobs lists the files with tracks due, the newest first, of the files of
// items only when any are given; a job is asked for when one of its external
// voice-overs was fitted recently. probe reads an external voice-over's
// stream. It changes nothing of the Worker's.
func (w *Worker) jobs(ctx context.Context, items []int64, studios []string, probe prober) ([]job, error) {
	only, args := "", []any{}
	if len(items) > 0 {
		only = ` AND f.item_id IN ` + db.In(len(items))
		args = db.Args(items)
	}
	type rowState struct {
		state string
		retry sql.NullString
	}
	states := map[[2]int64]rowState{}
	q := `SELECT file_id, vo_index, state, retry_at FROM cleaned_audio`
	if only != "" {
		q += ` WHERE file_id IN (SELECT f.id FROM files f WHERE 1=1` + only + `)`
	}
	srows, err := w.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	for srows.Next() {
		var f, v int64
		var s rowState
		if err := srows.Scan(&f, &v, &s.state, &s.retry); err != nil {
			srows.Close()
			return nil, err
		}
		states[[2]int64{f, v}] = s
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return nil, err
	}
	now := w.now().UTC().Format(time.RFC3339)
	due := func(file int64, vo int) bool {
		s, ok := states[[2]int64{file, int64(vo)}]
		switch {
		case !ok || s.state == "queued":
			return true
		case s.state == "failed":
			return s.retry.Valid && s.retry.String <= now
		}
		return false // done, not eligible
	}

	// when a language was last stated for a file by hand: a person asking
	// (a detected one is nobody's asking)
	stated := map[int64]time.Time{}
	lrows, err := w.DB.QueryContext(ctx, `SELECT file_id, MAX(set_at) FROM audio_lang WHERE source=? GROUP BY file_id`, audiolang.Manual)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var f int64
		var at string
		if err := lrows.Scan(&f, &at); err != nil {
			lrows.Close()
			return nil, err
		}
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			stated[f] = heavy.Recent(t, w.now())
		}
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}

	// the external voice-overs fitted to their videos (stage B)
	fits, err := vofit.Fitted(ctx, w.DB, items...)
	if err != nil {
		return nil, err
	}
	rows, err := w.DB.QueryContext(ctx, `SELECT f.id, f.item_id, f.path, f.size, f.mtime, COALESCE(f.duration_ms,0), f.probe_json, COALESCE(f.added_at, i.added_at, '')
		FROM files f JOIN items i ON i.id=f.item_id
		WHERE i.kind IN ('movie','episode') AND f.probe_json IS NOT NULL AND f.probe_json<>''
		  AND f.missing_since IS NULL AND i.missing_since IS NULL`+only+`
		ORDER BY i.added_at DESC, f.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type fileProbe struct {
		j job
		p media.ProbeResult
	}
	var withExt []fileProbe
	var jobs []job
	for rows.Next() {
		var j job
		j.order = len(jobs) + len(withExt)
		var probeJSON, added string
		if err := rows.Scan(&j.fileID, &j.itemID, &j.path, &j.size, &j.mtime, &j.durationMs, &probeJSON, &added); err != nil {
			return nil, err
		}
		j.added, _ = time.Parse(time.RFC3339, added) // none: old
		var p media.ProbeResult
		if json.Unmarshal([]byte(probeJSON), &p) != nil || p.Video == nil {
			continue
		}
		if j.durationMs <= 0 {
			j.durationMs = p.DurationMs
		}
		// a statement made for another file that had this place does not count
		if slices.ContainsFunc(p.Audio, func(a media.AudioStream) bool { return a.Stated }) {
			j.asked = stated[j.fileID]
		}
		if len(fits[j.fileID]) > 0 {
			withExt = append(withExt, fileProbe{j, p})
			continue // after the rows: its external tracks are probed
		}
		for _, t := range voiceOvers(p.Audio, studios) {
			if due(j.fileID, t.Vo.Index) {
				j.tracks = append(j.tracks, t)
			}
		}
		if len(j.tracks) > 0 {
			jobs = append(jobs, j)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, fp := range withExt {
		j := fp.j
		audio, ext := w.externalStreams(ctx, j, fp.p.Audio, fits[j.fileID], due, probe)
		for _, t := range voiceOvers(audio, studios) {
			if t.Vo.Index < 0 {
				fit := ext[t.Vo.Index]
				t.extPath, t.extOffset = fit.Path, fit.OffsetMs
				if at := heavy.Recent(fit.UpdatedAt, w.now()); at.After(j.asked) {
					j.asked = at
				}
			} else if !due(j.fileID, t.Vo.Index) {
				continue
			}
			j.tracks = append(j.tracks, t)
		}
		if len(j.tracks) > 0 {
			jobs = append(jobs, j)
		}
	}
	// the newest first, as the rows came
	sort.SliceStable(jobs, func(a, b int) bool { return jobs[a].order < jobs[b].order })
	if w.Models != nil && w.Models.Ready() {
		for i := range jobs {
			jobs[i].ml = slices.ContainsFunc(jobs[i].tracks, func(t track) bool { return stereoPair(t.Pair) })
		}
		hear, err := w.hearJobs(ctx, items)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, hear...)
	}
	return jobs, nil
}

// soon ranks jobs of one class (jobs: those there are) by how soon the speech
// model's work is of use, the lowest first: any other work; a title about to
// be watched (the next episode, a film begun); the later episodes of a series
// being watched, in their order; other titles; and last the episodes begun or
// before those, which are not likely to be watched again.
func (w *Worker) soon(ctx context.Context, jobs []job, watched map[int64]watch) (func(job) int, error) {
	const cheap, next, later, other, seen = 0, 1, 2, 1 << 30, 1<<30 + 1
	ranks := map[int64]int{}
	if slices.ContainsFunc(jobs, func(j job) bool { return j.ml }) {
		// the latest watched episode of each series
		from := map[int64]int64{}
		for id, e := range watched {
			if cur, ok := from[e.series]; e.series != 0 && e.begun && (!ok || e.rank < watched[cur].rank) {
				from[e.series] = id
			}
		}
		for series, id := range from {
			rows, err := w.DB.QueryContext(ctx, `SELECT e.id FROM items e JOIN items s ON s.id=e.parent_id
				WHERE s.parent_id=? AND e.kind='episode' ORDER BY COALESCE(e.season_no,0), COALESCE(e.episode_no,0), e.id`, series)
			if err != nil {
				return nil, err
			}
			rank := seen
			for rows.Next() {
				var ep int64
				if err := rows.Scan(&ep); err != nil {
					rows.Close()
					return nil, err
				}
				ranks[ep] = rank
				if ep == id {
					rank = later
				} else if rank != seen {
					rank++
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
		for id, e := range watched {
			if e.series == 0 || !e.begun {
				ranks[id] = next
			}
		}
	}
	return func(j job) int {
		if !j.ml {
			return cheap
		}
		if r, ok := ranks[j.itemID]; ok {
			return r
		}
		return other
	}, nil
}

// watch is an item someone is about to watch: its place in the order, and
// when they watched; its series (0: a film), and whether it was begun itself
// (an episode; else it is the one after).
type watch struct {
	rank   int
	at     time.Time
	series int64
	begun  bool
}

// watching are the items being watched: every profile's «Продолжить» entries
// (latest first), each followed by the episode after it.
func (w *Worker) watching(ctx context.Context) (map[int64]watch, error) {
	urows, err := w.DB.QueryContext(ctx, `SELECT id FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var users []int64
	for urows.Next() {
		var id int64
		if err := urows.Scan(&id); err != nil {
			urows.Close()
			return nil, err
		}
		users = append(users, id)
	}
	urows.Close()
	if err := urows.Err(); err != nil {
		return nil, err
	}
	store := progress.New(w.DB)
	var entries []progress.Entry
	for _, u := range users {
		e, err := store.ContinueWatching(ctx, u, 0, false)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e...)
	}
	sort.SliceStable(entries, func(a, b int) bool { return entries[a].UpdatedAt.After(entries[b].UpdatedAt) })
	out := map[int64]watch{}
	add := func(id int64, e progress.Entry, begun bool) {
		if _, ok := out[id]; !ok {
			out[id] = watch{len(out), e.UpdatedAt, e.SeriesID, begun}
		}
	}
	for _, e := range entries {
		add(e.ItemID, e, e.PositionMs > 0)
		if e.SeriesID == 0 {
			continue
		}
		next, ok, err := store.EpisodeAfter(ctx, e.ItemID)
		if err != nil {
			return nil, err
		}
		if ok {
			add(next, e, false)
		}
	}
	return out, nil
}

// externalStreams adds to a file's streams its fitted external
// voice-overs due (vofit rows of state ok and no tempo — a PAL track is
// not sample-aligned to the original once slowed, so never cleaned by
// subtraction): each as a stream of index ExternalIndex of its path, with
// the language and studio its name gives (extaudio) and its probe's
// codec and layout; only Russian ones or untagged ones named after a studio. ext
// maps those indexes to their fits. One probe cannot read is left out.
func (w *Worker) externalStreams(ctx context.Context, j job, audio []media.AudioStream, fits []vofit.Stored, due func(int64, int) bool, probe prober) ([]media.AudioStream, map[int]vofit.Stored) {
	out := slices.Clone(audio)
	ext := map[int]vofit.Stored{}
	var found []extaudio.Track
	for _, f := range fits {
		if f.Tempo != 0 && math.Abs(f.Tempo-1) > 1e-9 {
			continue
		}
		idx := ExternalIndex(f.Path)
		if !due(j.fileID, idx) {
			continue
		}
		if found == nil {
			found = extaudio.Find(j.path)
		}
		k := slices.IndexFunc(found, func(t extaudio.Track) bool { return t.Path == f.Path })
		if k < 0 {
			continue
		}
		t := found[k]
		// a Russian one, or an untagged one named after a studio: an English
		// track beside the video (even titled after a studio) is no
		// voice-over and must not become an original (input 0 has no such
		// stream)
		if !langIs(t.Lang, "ru", "rus") && !(langIs(t.Lang, "", "und") && t.Studio != "") {
			continue
		}
		a, err := probe(ctx, f.Path)
		if err != nil {
			continue
		}
		a.Index, a.Lang, a.Title, a.Default = idx, t.Lang, t.Title, false
		if a.Title == "" {
			a.Title = t.Studio
		}
		out = append(out, a)
		ext[idx] = f
	}
	return out, ext
}

func (w *Worker) probeTrack(ctx context.Context, path string) (media.AudioStream, error) {
	if w.ProbeTrack != nil {
		return w.ProbeTrack(ctx, path)
	}
	p, err := media.ProbeAudioFile(ctx, w.FFprobe, path)
	if err != nil {
		return media.AudioStream{}, err
	}
	if len(p.Audio) == 0 {
		return media.AudioStream{}, fmt.Errorf("no audio stream")
	}
	return p.Audio[0], nil
}

// voiceOvers picks a file's voice-overs to clean, each with its original:
// each Russian track (or an untagged one titled after a known studio), the
// favourite studios first, then by stream. Its original is OriginalOf's.
func voiceOvers(audio []media.AudioStream, studios []string) []track {
	var out []track
	for _, a := range audio {
		named := release.Studios(a.Title)
		ru := langIs(a.Lang, "rus", "ru", "russian")
		if !ru && !(langIs(a.Lang, "", "und") && len(named) > 0) {
			continue
		}
		orig, ok := OriginalOf(audio, a)
		if !ok {
			return nil
		}
		t := track{Pair: Pair{Vo: a, Orig: orig}, studio: strings.TrimSpace(a.Title), rank: StudioRank(a.Title, studios)}
		if len(named) > 0 {
			t.studio = named[0]
		}
		out = append(out, t)
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].rank < out[b].rank })
	return out
}

// OriginalOf is the track of audio a voice-over vo is cleaned against: a
// track of another known language, English first (a film made in another
// language has its own): of its layout, or for a stereo voice-over a 5.1 or
// 7.1 one (stereoOver: cleaned from its centre), else the first (measured:
// not eligible, the layouts differ). false: audio has no such track. The
// optimizer keeps it when it drops tracks.
func OriginalOf(audio []media.AudioStream, vo media.AudioStream) (media.AudioStream, bool) {
	var english, other []media.AudioStream
	for _, a := range audio {
		switch {
		case langIs(a.Lang, "eng", "en", "english"):
			english = append(english, a)
		case !langIs(a.Lang, "rus", "ru", "russian") && !langIs(a.Lang, "", "und", "mul", "zxx"):
			other = append(other, a)
		}
	}
	foreign := append(english, other...)
	if len(foreign) == 0 {
		return media.AudioStream{}, false
	}
	if vo.Channels == 2 {
		for _, e := range foreign {
			if hasCentre(e.Channels) {
				return e, true
			}
		}
	}
	for _, e := range foreign {
		if e.Channels == vo.Channels {
			return e, true
		}
	}
	return foreign[0], true
}

// StudioRank is the place of the voice-over titled title among the
// favourite studios (best first): len(studios) when it names none of them.
func StudioRank(title string, studios []string) int {
	rank := len(studios)
	named := release.Studios(title)
	for _, n := range append(named, title) {
		for r, s := range studios {
			if r < rank && (release.StudioKey(n) == release.StudioKey(s) || release.NamesStudio(title, s)) {
				rank = r
			}
		}
	}
	return rank
}

func langIs(l string, codes ...string) bool {
	l = strings.ToLower(strings.TrimSpace(l))
	for _, c := range codes {
		if l == c {
			return true
		}
	}
	return false
}
