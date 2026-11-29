package optimize

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/antresol-app/antresol/internal/bgtask"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
)

// Worker runs the queued jobs, one at a time: it looks at the file again,
// probes it, decides once more, encodes it with ffmpeg at the lowest
// priority (held stopped while someone plays, killed when the schedule
// window ends), checks the result against the source, and swaps it in under
// the file row's id with the original set aside. Nothing it does ever
// overwrites or deletes an original: a result that fails a check is thrown
// away, and the original goes only by the purge.
//
// Busy says that playback needs the media disk; Command runs ffmpeg and
// ffprobe; FreeSpace measures the media filesystem; Probe is the probe the
// job is decided on (nil: the scanner's, media.ProbeLowPriority). Nil
// fields get the real thing.
type Worker struct {
	Svc             *Service
	Accel           *media.Accel
	FFmpeg, FFprobe string
	Busy            func() bool
	Log             *slog.Logger
	Now             func() time.Time
	Command         func(ctx context.Context, name string, args ...string) *exec.Cmd
	FreeSpace       func(dir string) (free, total uint64, err error)
	Probe           func(ctx context.Context, path string) (media.ProbeResult, error)
	Progress        bgtask.Tracker

	// poll is how often playback is looked at (tests shorten it).
	poll time.Duration

	once sync.Once
	kick chan struct{}

	mu      sync.Mutex
	current int64                   // the job being run, 0 none
	abort   context.CancelCauseFunc // stops it
	full    bool                    // the lack of space was logged
}

// idleEvery is how often the worker looks for work without a Kick: the
// auto mode's new files, the purge, a window that opened.
const idleEvery = 10 * time.Minute

var (
	errAborted      = errors.New("optimize: job cancelled")
	errWindowClosed = errors.New("optimize: schedule window closed")
)

// The reasons the worker sets, besides Decide's and the Checker's.
const (
	reasonChanged     = "changed"          // the file changed since it was queued
	reasonTooShort    = "window_too_short" // the encode is longer than any window
	reasonFailed      = "failed"           // the skip row of a failed job
	reasonHDRLost     = "hdr_lost"         // the result lost the source's HDR
	reasonVerify      = "verify"           // the result is not the source
	reasonFFmpeg      = "ffmpeg"           // the encode failed
	reasonProbe       = "probe"            // the source could not be probed
	reasonExists      = "exists"           // the result's or the original's name is taken
	reasonSwap        = "swap"             // the swap failed and was undone
	reasonRecover     = "recover"          // a crash left files Recover cannot tell apart
	reasonInterrupted = "interrupted"      // a swap failed and could not be undone; Recover looks at it
	reasonCancelled   = "cancelled"        // the skip row of a cancelled job
)

// maxWindowKills: an encode the window's end killed this often is not
// tried again; it would take every night's window and never finish.
const maxWindowKills = 3

// tempMarker is in the name of every temp file of an encode:
// ".<outbase>.optimize-<jobID>.part". Only a file that carries it is ever
// removed as a temp file.
const tempMarker = ".optimize-"

func (w *Worker) init() {
	w.once.Do(func() {
		w.kick = make(chan struct{}, 1)
		if w.Log == nil {
			w.Log = slog.Default()
		}
		if w.Now == nil {
			w.Now = time.Now
		}
		if w.Command == nil {
			w.Command = exec.CommandContext
		}
		if w.FreeSpace == nil {
			w.FreeSpace = statFree
		}
		if w.Probe == nil {
			w.Probe = func(ctx context.Context, path string) (media.ProbeResult, error) {
				return media.ProbeLowPriority(ctx, w.FFprobe, path)
			}
		}
		if w.poll == 0 {
			w.poll = time.Second
		}
	})
}

func statFree(dir string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize)
	return uint64(st.Bavail) * bs, uint64(st.Blocks) * bs, nil
}

func (w *Worker) busy() bool { return w.Busy != nil && w.Busy() }

// Kick asks Run to look at the queue now; never blocks.
func (w *Worker) Kick() {
	w.init()
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Abort stops the job if it is the one running; the job ends cancelled and
// its temp file is removed. A job already swapping is not stopped: the swap
// is short, and stopping it halfway would only leave work for Recover.
func (w *Worker) Abort(jobID int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current == jobID && w.abort != nil {
		w.abort(errAborted)
	}
}

func (w *Worker) setCurrent(id int64, abort context.CancelCauseFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.current, w.abort = id, abort
}

// Run recovers from an earlier crash, then works on every Kick and every
// idleEvery until ctx ends: the auto mode's new files are queued, the due
// originals purged, and the queued jobs run while the schedule lets them.
func (w *Worker) Run(ctx context.Context) {
	w.init()
	if err := w.Recover(ctx); err != nil && ctx.Err() == nil {
		w.Log.Warn("optimize: start-up recovery", "err", err)
	}
	tick := time.NewTicker(idleEvery)
	defer tick.Stop()
	for {
		w.cycle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-w.kick:
		case <-tick.C:
		}
	}
}

// cycle is one look at the work: auto queueing, the purge, then the jobs
// that may run now, one after the other, until none may.
func (w *Worker) cycle(ctx context.Context) {
	svc := w.Svc
	if err := svc.AutoEnqueue(ctx); err != nil && ctx.Err() == nil {
		w.Log.Warn("optimize: auto queue", "err", err)
	}
	if err := svc.Purge(ctx); err != nil && ctx.Err() == nil {
		w.Log.Warn("optimize: purge", "err", err)
	}
	began := false
	defer func() {
		if began {
			w.Progress.End(w.Now())
		}
	}()
	// jobs that must wait for a later cycle (a fresh probe showed they do
	// not fit the window after all, or the database failed on them)
	deferred := map[int64]bool{}
	for ctx.Err() == nil {
		st, err := Load(ctx, svc.DB)
		if err != nil {
			w.Log.Warn("optimize: settings", "err", err)
			return
		}
		j, ok, err := w.next(ctx, st, deferred)
		if err != nil {
			if ctx.Err() == nil {
				w.Log.Warn("optimize: queue", "err", err)
			}
			return
		}
		if !ok {
			w.idle(ctx, st)
			return
		}
		if w.lowSpace(j, st) {
			return
		}
		if !began {
			began = true
			w.Progress.Begin(0, w.queued(ctx))
		}
		w.Progress.SetState("")
		if w.run(ctx, j, st) {
			deferred[j.ID] = true
		} else {
			w.Progress.Add(1)
		}
	}
}

func (w *Worker) queued(ctx context.Context) int {
	var n int
	_ = w.Svc.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM optimize_jobs WHERE state='queued'`).Scan(&n)
	return n
}

// idle says why the worker stands still: off when there is no rule and no
// queue, window when jobs wait for the schedule.
func (w *Worker) idle(ctx context.Context, st Settings) {
	switch n := w.queued(ctx); {
	case n == 0 && !st.AnyRule():
		w.Progress.SetState(bgtask.StateOff)
	case n > 0:
		w.Progress.SetState(bgtask.StateWindow)
	default:
		w.Progress.SetState("")
	}
}

// lowSpace reports whether the encode of j would eat into the free-space
// floor: it may need as much room as the source, and the floor must stay.
// The job then stays queued and the worker waits for a Kick or the next
// idle look (the purge may have freed space by then); it says so once.
func (w *Worker) lowSpace(j Job, st Settings) bool {
	free, total, err := w.FreeSpace(filepath.Dir(j.SrcPath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false // the folder is gone: the job's check finds the file missing
		}
		w.Log.Warn("optimize: free space unknown, waiting", "dir", filepath.Dir(j.SrcPath), "err", err)
		w.Progress.SetState(bgtask.StateFull)
		return true
	}
	need := uint64(max(j.SizeBefore, 0)) + total/100*uint64(st.FreeFloorPct)
	if free >= need {
		w.full = false
		return false
	}
	w.Progress.SetState(bgtask.StateFull)
	if !w.full {
		w.full = true
		w.Log.Info("optimize: not enough free space, waiting", "job", j.ID, "free", free, "need", need)
	}
	return true
}

// next picks the queued job to run now. In mode now every job may run; with
// windows, a job started by hand for its file always may, and any other
// only while a window is open and its encode fits into what is left of it.
// A job whose encode is longer than the longest window could never run: it
// is skipped.
func (w *Worker) next(ctx context.Context, st Settings, deferred map[int64]bool) (Job, bool, error) {
	sch := st.Schedule
	now := w.Now()
	open := sch.Open(now)
	left := time.Duration(0)
	if open {
		left = sch.Closes(now).Sub(now)
	}
	longest := sch.Longest()
	var tooShort []Job
	j, ok, err := w.Svc.Store.Next(ctx, func(j Job) bool {
		if deferred[j.ID] {
			return false
		}
		if j.Now || sch.Mode != "windows" {
			return true
		}
		est := time.Duration(j.EncodeMs) * time.Millisecond
		if est == 0 {
			est = w.estimate(ctx, j)
		}
		if longest > 0 && est > longest {
			tooShort = append(tooShort, j)
			return false
		}
		return open && est <= left
	})
	for _, t := range tooShort {
		w.skip(ctx, t, reasonTooShort, true)
	}
	return j, ok, err
}

// estimate is how long the job's encode takes, from the cached probe; 0
// when it is not known (the fresh probe of the job tells then).
func (w *Worker) estimate(ctx context.Context, j Job) time.Duration {
	var raw string
	if err := w.Svc.DB.QueryRowContext(ctx, `SELECT COALESCE(probe_json, '') FROM files WHERE id=?`, j.FileID).Scan(&raw); err != nil || raw == "" {
		return 0
	}
	var pr media.ProbeResult
	if json.Unmarshal([]byte(raw), &pr) != nil {
		return 0
	}
	return Decide(Input{Probe: pr, Path: j.SrcPath, Size: j.SizeBefore}, j.Params, 0, true).EncodeTime
}

// finish ends the job in state for reason; a skip row (skip) makes the
// auto mode and the full pass leave the file alone until it or the rule
// changes.
func (w *Worker) finish(ctx context.Context, j Job, state, reason, detail string, skip string) {
	now := w.Now()
	j.State, j.Reason, j.Error, j.FinishedAt = state, reason, detail, &now
	// the end of a job is written even when the server is stopping
	ctx = context.WithoutCancel(ctx)
	if err := w.Svc.Store.Set(ctx, j); err != nil {
		w.Log.Warn("optimize: job state", "job", j.ID, "state", state, "err", err)
	}
	if skip != "" {
		if err := w.Svc.Store.Skip(ctx, j.FileID, j.Stamp, skip); err != nil {
			w.Log.Warn("optimize: skip row", "job", j.ID, "err", err)
		}
	}
	lvl := slog.LevelInfo
	if state == StateFailed {
		lvl = slog.LevelWarn
	}
	w.Log.Log(ctx, lvl, "optimize: job ended", "job", j.ID, "file", j.SrcPath, "state", state, "reason", reason, "detail", detail)
}

func (w *Worker) skip(ctx context.Context, j Job, reason string, remember bool) {
	skip := ""
	if remember {
		skip = reason
	}
	w.finish(ctx, j, StateSkipped, reason, "", skip)
}

func (w *Worker) fail(ctx context.Context, j Job, reason, detail string) {
	w.finish(ctx, j, StateFailed, reason, detail, reasonFailed)
}

// requeue puts the job back in the queue as it was before it ran.
func (w *Worker) requeue(ctx context.Context, j Job) {
	j.State, j.TmpPath, j.OutPath, j.OrigPath, j.StartedAt, j.Reason, j.Error = StateQueued, "", "", "", nil, "", ""
	if err := w.Svc.Store.Set(context.WithoutCancel(ctx), j); err != nil {
		w.Log.Warn("optimize: requeue", "job", j.ID, "err", err)
	}
}

// removeTemp removes an encode's temp file; a path that is not named like
// one is never removed.
func (w *Worker) removeTemp(p string) {
	if p == "" {
		return
	}
	if b := filepath.Base(p); !strings.HasPrefix(b, ".") || !strings.Contains(b, tempMarker) || !strings.HasSuffix(b, ".part") {
		w.Log.Warn("optimize: not a temp file, kept", "path", p)
		return
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		w.Log.Warn("optimize: remove temp file", "path", p, "err", err)
	}
}

// present reports whether a name exists (a dangling link counts).
func present(p string) (bool, error) {
	_, err := os.Lstat(p)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// claim moves the job from queued to running, unless somebody cancelled it
// since Next read it.
func (w *Worker) claim(ctx context.Context, j Job) (bool, error) {
	res, err := w.Svc.DB.ExecContext(ctx, `UPDATE optimize_jobs SET state=? WHERE id=? AND state=?`, StateRunning, j.ID, StateQueued)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// run does the job and reports whether it went back to the queue for a
// later cycle.
func (w *Worker) run(ctx context.Context, j Job, st Settings) (deferred bool) {
	jobCtx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	w.setCurrent(j.ID, abort)
	defer w.setCurrent(0, nil)

	ok, err := w.claim(ctx, j)
	if err != nil {
		w.Log.Warn("optimize: claim job", "job", j.ID, "err", err)
		return true
	}
	if !ok {
		return false // cancelled meanwhile
	}
	now := w.Now()
	j.State, j.StartedAt = StateRunning, &now
	w.Progress.SetNow(j.Title, 0)
	defer w.Progress.SetNow("", 0)

	// stopped says whether the job was cancelled or the server is stopping,
	// and ends or requeues it then
	stopped := func(tmp string) bool {
		switch {
		case errors.Is(context.Cause(jobCtx), errAborted):
			w.removeTemp(tmp)
			w.finish(ctx, j, StateCancelled, "", "", reasonCancelled)
			return true
		case ctx.Err() != nil:
			w.removeTemp(tmp)
			w.requeue(ctx, j)
			return true
		}
		return false
	}

	cand, reason, err := w.Svc.Checker.Check(jobCtx, j.FileID)
	if stopped("") {
		return false
	}
	if err != nil {
		w.Log.Warn("optimize: check file", "job", j.ID, "err", err)
		w.requeue(ctx, j)
		return true
	}
	if reason != "" {
		w.skip(ctx, j, reason, false)
		return false
	}
	if cand.Path != j.SrcPath || Stamp(cand.Size, cand.MTime, j.Params) != j.Stamp {
		w.skip(ctx, j, reasonChanged, false)
		return false
	}
	src := cand.Path
	pr, err := w.Probe(jobCtx, src)
	if stopped("") {
		return false
	}
	if err != nil {
		w.fail(ctx, j, reasonProbe, err.Error())
		return false
	}
	manual := j.Source == "manual"
	d := Decide(Input{Probe: pr, Path: src, Size: cand.Size, CueSplit: cand.CueSplit}, j.Params, st.MinSavingPct, manual)
	if !d.Do {
		w.skip(ctx, j, d.Skip, true)
		return false
	}
	var limit time.Duration // 0: the encode may take as long as it needs
	if !j.Now && st.Schedule.Mode == "windows" {
		// a speed measured on this file beats the estimate
		need := d.EncodeTime
		if j.EncodeMs > 0 {
			need = time.Duration(j.EncodeMs) * time.Millisecond
		}
		if l := st.Schedule.Longest(); l > 0 && need > l {
			w.skip(ctx, j, reasonTooShort, true)
			return false
		}
		now := w.Now()
		if !st.Schedule.Open(now) {
			w.requeue(ctx, j)
			return true
		}
		limit = st.Schedule.Closes(now).Sub(now)
		if need > limit {
			w.requeue(ctx, j)
			return true
		}
	}

	id := strconv.FormatInt(j.ID, 10)
	dir := filepath.Dir(src)
	out := strings.TrimSuffix(src, filepath.Ext(src)) + d.OutExt
	tmp := filepath.Join(dir, "."+filepath.Base(out)+tempMarker+id+".part")
	orig := filepath.Join(dir, "."+filepath.Base(src)+originalMarker+id)
	for _, p := range []string{orig, out} {
		if p == src {
			continue
		}
		if has, err := present(p); err != nil || has {
			w.fail(ctx, j, reasonExists, fmt.Sprintf("%s already exists (%v)", filepath.Base(p), err))
			return false
		}
	}
	w.removeTemp(tmp) // a leftover of this very job
	j.TmpPath, j.OutPath = tmp, out
	if err := w.Svc.Store.Set(ctx, j); err != nil {
		w.Log.Warn("optimize: job state", "job", j.ID, "err", err)
		w.requeue(ctx, j)
		return true
	}

	if ran, err := w.encode(jobCtx, j, src, tmp, pr, d, limit); err != nil {
		w.removeTemp(tmp)
		if stopped("") {
			return false
		}
		if errors.Is(err, errWindowClosed) {
			w.windowKilled(ctx, j, pr, ran, st)
			return true
		}
		w.fail(ctx, j, reasonFFmpeg, err.Error())
		return false
	}

	state, reason, detail := w.verify(jobCtx, src, tmp, cand.Size, pr, d, j.Params.Kind, st.MinSavingPct, manual)
	if stopped(tmp) {
		return false
	}
	if state != "" {
		w.removeTemp(tmp)
		if state == StateSkipped {
			w.skip(ctx, j, reason, true)
		} else {
			w.fail(ctx, j, reason, detail)
		}
		return false
	}

	// Nobody may be watching the film while its file changes names. The
	// swap lock may be held by a Revert for a while: playback is looked at
	// again once it is taken.
	for {
		for w.busy() {
			select {
			case <-jobCtx.Done():
			case <-time.After(w.poll):
			}
			if stopped(tmp) {
				return false
			}
		}
		w.Svc.swapMu.Lock()
		if !w.busy() {
			break
		}
		w.Svc.swapMu.Unlock()
	}
	defer w.Svc.swapMu.Unlock()
	w.swap(ctx, j, st, src, tmp, out, orig)
	return false
}

// encodeRun is what an encode did: the media time it encoded and the time
// it ran (not held stopped).
type encodeRun struct {
	mediaUs int64
	ran     time.Duration
}

// windowKilled records an encode the window's end killed: how long the whole
// encode would take at the speed it ran, and one more kill. An encode that
// would be longer than the longest window, or that was killed
// maxWindowKills times, is skipped; any other waits for a window it fits.
func (w *Worker) windowKilled(ctx context.Context, j Job, pr media.ProbeResult, ran encodeRun, st Settings) {
	j.Kills++
	if ran.mediaUs > 0 && ran.ran > 0 && pr.DurationMs > 0 {
		ms := int64(float64(pr.DurationMs) * float64(ran.ran.Microseconds()) / float64(ran.mediaUs))
		j.EncodeMs = max(j.EncodeMs, ms)
	}
	longest := st.Schedule.Longest()
	if longest > 0 && time.Duration(j.EncodeMs)*time.Millisecond > longest || j.Kills >= maxWindowKills {
		w.Log.Info("optimize: the encode does not fit any window", "job", j.ID, "encodeMs", j.EncodeMs, "kills", j.Kills)
		w.skip(ctx, j, reasonTooShort, true)
		return
	}
	w.Log.Info("optimize: the window closed during the encode, job queued again", "job", j.ID, "encodeMs", j.EncodeMs, "kills", j.Kills)
	w.requeue(ctx, j)
}

// encode runs ffmpeg from src into tmp: at the lowest priority, held
// stopped while playback needs the disk, killed after limit (the window's
// end; 0 none). The progress goes to the tracker.
func (w *Worker) encode(ctx context.Context, j Job, src, tmp string, pr media.ProbeResult, d Decision, limit time.Duration) (encodeRun, error) {
	var args []string
	var err error
	if j.Params.Kind == "audio" {
		a := pr.Audio[0]
		args, err = media.OptimizeAudioArgs(src, tmp, a.SampleRate, a.Channels, j.Params.MP3)
	} else {
		v := *pr.Video
		outH := 0 // the size stays
		if d.OutHeight < v.Height {
			outH = d.OutHeight
		}
		var movText []int
		for _, s := range pr.Subs {
			if s.Codec == "mov_text" {
				movText = append(movText, s.Index)
			}
		}
		var enc media.OptimizeEncoder
		if w.Accel != nil {
			enc = w.Accel.OptimizeEncoder()
		}
		args, err = media.OptimizeVideoArgs(src, tmp, media.OptimizeVideo{Index: v.Index, OutHeight: outH, Bitrate: d.VideoBitrate,
			Src: v, MovTextSubs: movText, DataStreams: pr.DataStreams}, enc)
	}
	if err != nil {
		return encodeRun{}, err
	}
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, limit, errWindowClosed)
		defer cancel()
	}
	cmd := w.Command(ctx, w.FFmpeg, args...)
	media.LowPriority(cmd)
	if cmd.Cancel != nil {
		// a process held stopped for playback must be let go to die at once
		cmd.Cancel = func() error {
			media.ResumeProcess(cmd.Process)
			return cmd.Process.Kill()
		}
	}
	prog := &progressWriter{durUs: pr.DurationMs * 1000, set: func(pct int) { w.Progress.SetNow(j.Title, pct) }}
	cmd.Stdout = prog
	var stderr tailBuffer
	cmd.Stderr = &stderr
	w.Log.Info("optimize: encode", "job", j.ID, "file", src, "params", j.Params)
	start := time.Now()
	// the time ffmpeg ran, without the time playback held it stopped: busy
	// is asked on every tick, and what it said holds until the next one
	var run encodeRun
	last, paused := start, false
	busy := func() bool {
		now := time.Now()
		if !paused {
			run.ran += now.Sub(last)
		}
		last, paused = now, w.busy()
		return paused
	}
	err = media.RunYielding(cmd, busy, w.poll)
	if !paused {
		run.ran += time.Since(last)
	}
	run.mediaUs = prog.doneUs.Load()
	if cause := context.Cause(ctx); ctx.Err() != nil {
		return run, cause
	}
	if err != nil {
		return run, fmt.Errorf("ffmpeg: %v: %s", err, stderr.String())
	}
	w.Log.Info("optimize: encoded", "job", j.ID, "took", time.Since(start).Round(time.Second))
	return run, nil
}

// streamFacts is what the check compares of one stream.
type streamFacts struct {
	Type, Codec, Lang   string
	Height              int
	Transfer, Primaries string
	PixFmt              string
	BitDepth            int // bits_per_raw_sample, 0 when not given
	Mastering           bool
}

// tenBit reports whether the picture has more than 8 bits per sample.
func (s streamFacts) tenBit() bool {
	return s.BitDepth >= 10 || strings.Contains(s.PixFmt, "p10") || strings.Contains(s.PixFmt, "p12") ||
		strings.HasPrefix(s.PixFmt, "p01")
}

type fileFacts struct {
	dur     float64
	streams []streamFacts // by ffprobe index
}

// inspect probes path for the check.
func (w *Worker) inspect(ctx context.Context, path string) (fileFacts, error) {
	opts, in, err := media.InputArgs(path)
	if err != nil {
		return fileFacts{}, err
	}
	args := append(append([]string{"-v", "error"}, opts...), "-print_format", "json", "-show_format", "-show_streams", in)
	cmd := w.Command(ctx, w.FFprobe, args...)
	media.LowPriority(cmd)
	b, err := cmd.Output()
	if err != nil {
		return fileFacts{}, fmt.Errorf("ffprobe %s: %w", filepath.Base(path), err)
	}
	var o struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			Index     int               `json:"index"`
			Type      string            `json:"codec_type"`
			Codec     string            `json:"codec_name"`
			Height    int               `json:"height"`
			Transfer  string            `json:"color_transfer"`
			Primaries string            `json:"color_primaries"`
			PixFmt    string            `json:"pix_fmt"`
			RawBits   string            `json:"bits_per_raw_sample"`
			Tags      map[string]string `json:"tags"`
			SideData  []struct {
				Type string `json:"side_data_type"`
			} `json:"side_data_list"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return fileFacts{}, fmt.Errorf("ffprobe %s: %w", filepath.Base(path), err)
	}
	f := fileFacts{}
	f.dur, err = strconv.ParseFloat(o.Format.Duration, 64)
	if err != nil {
		return fileFacts{}, fmt.Errorf("ffprobe %s: no duration", filepath.Base(path))
	}
	for i, s := range o.Streams {
		if s.Index != i {
			return fileFacts{}, fmt.Errorf("ffprobe %s: stream %d listed as %d", filepath.Base(path), s.Index, i)
		}
		lang := s.Tags["language"]
		if lang == "" {
			lang = s.Tags["LANGUAGE"]
		}
		sf := streamFacts{Type: s.Type, Codec: s.Codec, Lang: normLang(lang), Height: s.Height, Transfer: s.Transfer,
			Primaries: s.Primaries, PixFmt: s.PixFmt}
		sf.BitDepth, _ = strconv.Atoi(s.RawBits)
		for _, d := range s.SideData {
			if d.Type == "Mastering display metadata" {
				sf.Mastering = true
			}
		}
		f.streams = append(f.streams, sf)
	}
	return f, nil
}

// normLang: no language and "und" (Matroska's word for none) are the same.
func normLang(l string) string {
	l = strings.ToLower(strings.TrimSpace(l))
	if l == "und" {
		return ""
	}
	return l
}

// frameMastering looks for HDR10 mastering metadata in the first video
// frame of path: an encoder puts it in the bitstream, not the container.
func (w *Worker) frameMastering(ctx context.Context, path string) (bool, error) {
	opts, in, err := media.InputArgs(path)
	if err != nil {
		return false, err
	}
	args := append(append([]string{"-v", "error"}, opts...), "-select_streams", "V:0", "-read_intervals", "%+#1",
		"-print_format", "json", "-show_streams", "-show_frames", in)
	cmd := w.Command(ctx, w.FFprobe, args...)
	media.LowPriority(cmd)
	b, err := cmd.Output()
	if err != nil {
		return false, err
	}
	var o struct {
		Streams []struct {
			SideData []struct {
				Type string `json:"side_data_type"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Frames []struct {
			SideData []struct {
				Type string `json:"side_data_type"`
			} `json:"side_data_list"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return false, err
	}
	for _, s := range o.Streams {
		for _, d := range s.SideData {
			if d.Type == "Mastering display metadata" {
				return true, nil
			}
		}
	}
	for _, f := range o.Frames[:min(len(o.Frames), 1)] {
		for _, d := range f.SideData {
			if d.Type == "Mastering display metadata" {
				return true, nil
			}
		}
	}
	return false, nil
}

// verify checks the encode tmp against the source src. state "" says it
// may take the source's place; otherwise the job ends in state (skipped:
// not worth it; failed: not the source) for reason.
func (w *Worker) verify(ctx context.Context, src, tmp string, srcSize int64, pr media.ProbeResult, d Decision, kind string,
	minSavingPct int, manual bool) (state, reason, detail string) {
	fi, err := os.Stat(tmp)
	if err != nil {
		return StateFailed, reasonVerify, err.Error()
	}
	// a result that saves nothing is never worth it, not even by hand
	if fi.Size() >= srcSize || !manual && !worth(fi.Size(), srcSize, minSavingPct) {
		return StateSkipped, "not_worth", ""
	}
	failed := func(format string, a ...any) (string, string, string) {
		return StateFailed, reasonVerify, fmt.Sprintf(format, a...)
	}
	a, err := w.inspect(ctx, src)
	if err != nil {
		return failed("%v", err)
	}
	b, err := w.inspect(ctx, tmp)
	if err != nil {
		return failed("%v", err)
	}
	if math.Abs(a.dur-b.dur) > 1 {
		return failed("duration %.1f s, source %.1f s", b.dur, a.dur)
	}
	if kind == "audio" {
		if st, r, det := verifyAudio(a, b); st != "" {
			return st, r, det
		}
	} else {
		if st, r, det := w.verifyVideo(ctx, tmp, a, b, pr, d); st != "" {
			return st, r, det
		}
	}
	// the result must decode where a player seeks: the start, the middle
	// and the end
	for _, frac := range []float64{.1, .5, .9} {
		if err := w.decodeCheck(ctx, tmp, b.dur*frac); err != nil {
			return failed("decode at %.0f%%: %v", frac*100, err)
		}
	}
	return "", "", ""
}

// verifyAudio checks the streams of a music file's encode: the command
// takes the first audio stream and every video stream (the cover), in that
// order, so the result is the MP3 audio, then the covers as they were.
func verifyAudio(a, b fileFacts) (string, string, string) {
	failed := func(format string, args ...any) (string, string, string) {
		return StateFailed, reasonVerify, fmt.Sprintf(format, args...)
	}
	var want []streamFacts
	for _, s := range a.streams {
		if s.Type == "audio" {
			want = append(want, s)
			break
		}
	}
	if len(want) == 0 {
		return failed("the source has no audio stream")
	}
	for _, s := range a.streams {
		if s.Type == "video" {
			want = append(want, s)
		}
	}
	if len(b.streams) != len(want) {
		return failed("%d streams, want %d", len(b.streams), len(want))
	}
	// MP3 has no per-stream language: a source's stream tag is not looked for
	if b.streams[0].Type != "audio" || b.streams[0].Codec != "mp3" {
		return failed("stream 0: %s %s, want mp3 audio", b.streams[0].Type, b.streams[0].Codec)
	}
	for i := 1; i < len(want); i++ {
		if b.streams[i].Type != want[i].Type || b.streams[i].Codec != want[i].Codec {
			return failed("stream %d: %s %s, source %s %s", i, b.streams[i].Type, b.streams[i].Codec, want[i].Type, want[i].Codec)
		}
	}
	return "", "", ""
}

// verifyVideo checks the streams of a video's encode: the same streams in
// the same order but the data ones (which the command leaves out), each of
// the same type and language; the main one HEVC at the height asked for,
// with the source's HDR.
func (w *Worker) verifyVideo(ctx context.Context, tmp string, a, b fileFacts, pr media.ProbeResult, d Decision) (string, string, string) {
	failed := func(format string, args ...any) (string, string, string) {
		return StateFailed, reasonVerify, fmt.Sprintf(format, args...)
	}
	var want []streamFacts
	mainOut := -1
	for i, s := range a.streams {
		if s.Type == "data" {
			continue
		}
		if i == pr.Video.Index {
			mainOut = len(want)
		}
		want = append(want, s)
	}
	if len(b.streams) != len(want) || mainOut < 0 {
		return failed("%d streams, want %d", len(b.streams), len(want))
	}
	for i, s := range want {
		if b.streams[i].Type != s.Type || b.streams[i].Lang != s.Lang {
			return failed("stream %d: %s/%q, source %s/%q", i, b.streams[i].Type, b.streams[i].Lang, s.Type, s.Lang)
		}
	}
	v, sv := b.streams[mainOut], want[mainOut]
	wantH := pr.Video.Height
	if d.OutHeight < wantH {
		wantH = d.OutHeight &^ 1
	}
	if v.Codec != "hevc" || v.Height != wantH {
		return failed("video %s %dp, want hevc %dp", v.Codec, v.Height, wantH)
	}
	hdr := pr.Video.HDR || sv.Transfer == "smpte2084" || sv.Transfer == "arib-std-b67"
	lost := StateFailed
	lostReason := reasonVerify
	if hdr {
		lostReason = reasonHDRLost
	}
	// a 10-bit source comes out 10-bit (Main10), SDR or HDR
	if (sv.tenBit() || pr.Video.BitDepth >= 10) && !v.tenBit() {
		return lost, lostReason, fmt.Sprintf("%s (%d bit) from a 10-bit source", v.PixFmt, v.BitDepth)
	}
	if hdr {
		// Fail closed: the transfer is the one the fresh probe saw (never
		// empty), and the primaries are BT.2020, which the command sets.
		want := pr.Video.HDRTransfer()
		if sv.Transfer != "" {
			want = sv.Transfer
		}
		if v.Transfer == "" || v.Transfer != want || v.Primaries != "bt2020" || sv.Primaries != "" && v.Primaries != sv.Primaries {
			return StateFailed, reasonHDRLost, fmt.Sprintf("transfer %q/%q, source %q/%q", v.Transfer, v.Primaries, want, sv.Primaries)
		}
		hadMastering := sv.Mastering || pr.Video.HDRMastering != nil && *pr.Video.HDRMastering
		if hadMastering && !v.Mastering {
			has, err := w.frameMastering(ctx, tmp)
			if err != nil || !has {
				return StateFailed, reasonHDRLost, fmt.Sprintf("mastering metadata lost (%v)", err)
			}
		}
	}
	return "", "", ""
}

// decodeCheck decodes two seconds of path from at (seconds): an error
// message is a broken file.
func (w *Worker) decodeCheck(ctx context.Context, path string, at float64) error {
	opts, in, err := media.InputArgs(path)
	if err != nil {
		return err
	}
	args := append([]string{"-hide_banner", "-v", "error", "-nostdin", "-ss", strconv.FormatFloat(at, 'f', 3, 64), "-t", "2"}, opts...)
	args = append(args, "-i", in, "-f", "null", "-")
	cmd := w.Command(ctx, w.FFmpeg, args...)
	media.LowPriority(cmd)
	var stderr tailBuffer
	cmd.Stderr = &stderr
	if err := media.RunYielding(cmd, w.busy, w.poll); err != nil {
		return fmt.Errorf("%v: %s", err, stderr.String())
	}
	if s := stderr.String(); s != "" {
		return errors.New(s)
	}
	return nil
}

// swap puts the encode in the source's place. Under the service's swap
// lock (no Revert of the file meanwhile) the file is looked at once more,
// the job is marked swapping with every name it uses (Recover's map after
// a crash), and ReplaceFile moves the original aside and the encode in.
// The caller holds svc.swapMu.
func (w *Worker) swap(ctx context.Context, j Job, st Settings, src, tmp, out, orig string) {
	svc := w.Svc
	// a swap that started is finished even when the server is stopping
	ctx = context.WithoutCancel(ctx)

	cand, reason, err := svc.Checker.Check(ctx, j.FileID)
	if err != nil {
		w.Log.Warn("optimize: check file", "job", j.ID, "err", err)
		w.removeTemp(tmp)
		w.requeue(ctx, j)
		return
	}
	if reason != "" {
		w.removeTemp(tmp)
		w.skip(ctx, j, reason, false)
		return
	}
	if cand.Path != src || Stamp(cand.Size, cand.MTime, j.Params) != j.Stamp {
		w.removeTemp(tmp)
		w.skip(ctx, j, reasonChanged, false)
		return
	}
	j.State, j.OrigPath = StateSwapping, orig
	if err := svc.Store.Set(ctx, j); err != nil {
		w.Log.Warn("optimize: job state", "job", j.ID, "err", err)
		w.removeTemp(tmp)
		w.requeue(ctx, j)
		return
	}
	enc, err := os.Stat(tmp)
	if err != nil {
		w.removeTemp(tmp)
		w.fail(ctx, j, reasonSwap, err.Error())
		return
	}
	err = svc.Scanner.ReplaceFile(ctx, svc.DB, j.FileID, src, tmp, out, orig)
	if err != nil {
		// ReplaceFile undoes its renames; only when the original is back
		// in its place is the encode thrown away and the job ended
		srcBack, e1 := present(src)
		origAside, e2 := present(orig)
		if e1 != nil || e2 != nil || !srcBack || origAside {
			j.Error = err.Error()
			if serr := svc.Store.Set(ctx, j); serr != nil {
				w.Log.Warn("optimize: job state", "job", j.ID, "err", serr)
			}
			w.Log.Error("optimize: swap failed and was not undone; start-up recovery looks at it", "job", j.ID,
				"file", src, "reason", reasonInterrupted, "err", err)
			return
		}
		w.removeTemp(tmp)
		j.OrigPath = ""
		detail := err.Error()
		// The undo may have put the original back but failed to move the
		// encode back to its temp name: it would stay in the library beside
		// the original as a second file. Only the very file that was the
		// encode is removed.
		if out != src {
			if fi, serr := os.Stat(out); serr == nil && os.SameFile(fi, enc) && fi.Size() == enc.Size() {
				if rerr := os.Remove(out); rerr != nil {
					detail += "; the encode left at " + filepath.Base(out) + " could not be removed: " + rerr.Error()
				} else {
					detail += "; the encode left at " + filepath.Base(out) + " was removed"
				}
			}
		}
		if errors.Is(err, library.ErrFileMoved) {
			w.finish(ctx, j, StateSkipped, reasonChanged, detail, "")
			return
		}
		w.fail(ctx, j, reasonSwap, detail)
		return
	}
	w.done(ctx, j, st.KeepDays, out)
}

// done marks a swapped job finished. The original is kept KeepDays; with 0
// it goes now, but only once the job row says done: until then it is the
// way back. The row then says the original is due this moment, not that
// there is none: if the delete fails or the process dies before it, the
// purge and the totals still see the original, and only dropOriginal clears
// the date once the file is really gone.
func (w *Worker) done(ctx context.Context, j Job, keepDays int, out string) {
	now := w.Now()
	if fi, err := os.Stat(out); err == nil {
		j.SizeAfter = fi.Size()
	}
	j.State, j.Reason, j.Error, j.FinishedAt, j.TmpPath = StateDone, "", "", &now, ""
	until := now.AddDate(0, 0, keepDays)
	j.OrigUntil = &until
	if err := w.Svc.Store.Set(ctx, j); err != nil {
		// the row stays swapping, and Recover finds the swap done
		w.Log.Error("optimize: job done but not recorded", "job", j.ID, "err", err)
		return
	}
	w.Log.Info("optimize: job done", "job", j.ID, "file", out, "before", j.SizeBefore, "after", j.SizeAfter)
	if keepDays == 0 {
		if _, err := w.Svc.dropOriginal(ctx, j); err != nil {
			w.Log.Warn("optimize: remove original", "job", j.ID, "err", err)
		}
	}
}
