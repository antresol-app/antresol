package optimize

import (
	"bytes"
	"cmp"
	"context"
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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/bgtask"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/schedule"
)

// Worker runs the queued jobs, one at a time (at the fast pace a few at once,
// group), each in its turn of the queue (Queue): it looks at the file again, probes it, decides once more, encodes
// it with ffmpeg at the lowest priority (held stopped while the turn says so,
// as while someone watches; an old file's encode killed when the window
// ends), checks the result against the source, and swaps it in under the file
// row's id with the original set aside. Nothing it does ever overwrites or
// deletes an original: a result that fails a check is thrown away, and the
// original goes only by the purge.
//
// Busy says that someone watches: the swap waits for it. Command runs ffmpeg
// and ffprobe; FreeSpace measures the media filesystem; Probe is the probe
// the job is decided on (nil: the scanner's, media.ProbeLowPriority). Nil
// fields get the real thing.
type Worker struct {
	Svc             *Service
	Accel           *media.Accel
	FFmpeg, FFprobe string
	Busy            func() bool
	// Queue gives each job its turn (nil: heavy.Free(Busy), no queue).
	Queue     heavy.Gate
	Log       *slog.Logger
	Now       func() time.Time
	Command   func(ctx context.Context, name string, args ...string) *exec.Cmd
	FreeSpace func(dir string) (free, total uint64, err error)
	Probe     func(ctx context.Context, path string) (media.ProbeResult, error)
	Progress  bgtask.Tracker
	// TmpDir holds the measurement logs of the probes, a folder per job
	// ("": os.TempDir()).
	TmpDir string

	// poll is how often playback is looked at, stall how long an ffmpeg may
	// run without progress, or an ffprobe at all, before it is taken for hung
	// (tests shorten them).
	poll, stall time.Duration

	once sync.Once
	kick chan struct{}

	// the optional measuring filters the ffmpeg has, once asked (filters)
	hasMu    sync.Mutex
	has      qFilters
	hasKnown bool

	mu   sync.Mutex
	runs map[int64]*jobRun // the jobs being run, by id
	seq  uint64            // the order they started in
	full bool              // the lack of space was logged

	// unsettled are the swapping jobs the start-up recovery had to leave
	// (recoverSwaps); only Run's goroutine uses it
	unsettled map[int64]bool

	// probeSlots bounds the probe encodes of all the jobs at once
	// (maxProbeEncodes): the one video encoder is shared.
	probeSlots chan struct{}
}

// jobRun is a job being run: what stops it, the stage it is in (Phase*; ""
// none) and how far it is in it, in percent, the encode's progress, and how
// many of its probe windows may run at once (windowPar).
type jobRun struct {
	id       int64
	seq      uint64
	abort    context.CancelCauseFunc
	phase    string
	phasePct int
	encPct   int
	par      int
	// shared: another job ran beside this one at some time (the fast
	// pace): how long it took says nothing of the file's own speed
	shared bool
}

// idleEvery is how often the worker looks for work without a Kick, also
// while a job waits for its turn: the auto mode's new files, the purge.
const idleEvery = 10 * time.Minute

// stallAfter: an ffmpeg of a job that ran this long (held stopped aside)
// without getting anywhere, and an ffprobe of the job that ran this long, are
// hung. Each holds the queue's one slot, so it is killed and the job failed.
const stallAfter = 10 * time.Minute

var (
	errAborted      = errors.New("optimize: job cancelled")
	errWindowClosed = errors.New("optimize: schedule window closed")
	errStalled      = errors.New("the encode made no progress")
	errProbeStalled = errors.New("ran past its time limit")
)

// The reasons the worker sets, besides Decide's and the Checker's.
const (
	reasonChanged         = "changed"           // the file changed since it was queued
	reasonTooShort        = "window_too_short"  // the encode is longer than any window
	reasonHDRLost         = "hdr_lost"          // the result lost the source's HDR
	reasonVerify          = "verify"            // the result is not the source
	reasonQuality         = "quality"           // a probe window of the result is under the tier's floor
	reasonSceneOverSource = "scene_over_source" // a 30 s stretch of the result is bigger than the source's (scenesOver)
	reasonNotWorthProbed  = "not_worth_probed"  // the probes found too little to save (an attempt, unlike Decide's not_worth)
	reasonFFmpeg          = "ffmpeg"            // the encode failed
	reasonProbe           = "probe"             // the source could not be probed
	reasonMeasure         = "measure"           // the probes' measurement is broken (frames misaligned): never a quality verdict
	reasonExists          = "exists"            // the result's or the original's name is taken
	reasonSwap            = "swap"              // the swap failed and was undone
	reasonRecover         = "recover"           // a crash left files Recover cannot tell apart
	reasonInterrupted     = "interrupted"       // a swap failed and could not be undone; Recover looks at it
	reasonCancelled       = "cancelled"         // the skip row of a cancelled job
)

// maxWindowKills: an encode that ran as long as it was thought to need and
// that the window's end killed this often is not tried again; it would take
// every night's window and never finish.
const maxWindowKills = 3

// tempMarker is in the name of every temp file of an encode:
// ".<outbase>.optimize-<jobID>.part". Only a file that carries it is ever
// removed as a temp file.
const tempMarker = ".optimize-"

func (w *Worker) init() {
	w.once.Do(func() {
		w.kick = make(chan struct{}, 1)
		w.probeSlots = make(chan struct{}, maxProbeEncodes)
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
		if w.stall == 0 {
			w.stall = stallAfter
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

func (w *Worker) gate() heavy.Gate {
	if w.Queue != nil {
		return w.Queue
	}
	return heavy.Free(w.Busy)
}

// Kick asks Run to look at the queue now; never blocks.
func (w *Worker) Kick() {
	w.init()
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Abort stops the job if it is running; the job ends cancelled and its
// temp file is removed. A job already swapping is not stopped: the swap is
// short, and stopping it halfway would only leave work for Recover.
func (w *Worker) Abort(jobID int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r := w.runs[jobID]; r != nil && r.abort != nil {
		r.abort(errAborted)
	}
}

// RunState is a job being run as the API shows it: how far its encode is, in
// percent of its duration, the stage it is in (Phase*; "" not known yet) and
// how far that stage is, in percent (the encode's is Percent).
type RunState struct {
	JobID    int64
	Percent  int
	Phase    string
	PhasePct int
}

// Runs are the jobs being run, in the order they started.
func (w *Worker) Runs() []RunState {
	w.mu.Lock()
	defer w.mu.Unlock()
	list := make([]*jobRun, 0, len(w.runs))
	for _, r := range w.runs {
		list = append(list, r)
	}
	slices.SortFunc(list, func(a, b *jobRun) int { return cmp.Compare(a.seq, b.seq) })
	out := make([]RunState, len(list))
	for i, r := range list {
		st := RunState{JobID: r.id, Percent: max(0, min(r.encPct, 100))}
		if r.phase != "" {
			st.Phase, st.PhasePct = r.phase, max(0, min(r.phasePct, 100))
			if r.phase == PhaseEncode {
				st.PhasePct = st.Percent
			}
		}
		out[i] = st
	}
	return out
}

// Running says which job is being encoded now and how far it is, in percent
// of its duration; 0, 0 when none is. Of several (the fast pace) it is the
// one that started first; Runs has them all.
func (w *Worker) Running() (jobID int64, percent int) {
	r := w.Runs()
	if len(r) == 0 {
		return 0, 0
	}
	return r[0].JobID, r[0].Percent
}

// startRun says the job is being run, abort stopping it, its probe windows
// par at a time.
func (w *Worker) startRun(id int64, abort context.CancelCauseFunc, par int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.runs == nil {
		w.runs = map[int64]*jobRun{}
	}
	w.seq++
	r := &jobRun{id: id, seq: w.seq, abort: abort, par: max(par, 1)}
	for _, o := range w.runs {
		o.shared, r.shared = true, true
	}
	w.runs[id] = r
}

// shared says whether another job ran beside this one since it started.
func (w *Worker) shared(id int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.runs[id]
	return r != nil && r.shared
}

// endRun says the job is no longer run.
func (w *Worker) endRun(id int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.runs, id)
}

// The stages of a running job, as the API names them (Phase).
const (
	// PhaseScan reads the whole file to pick the probe windows: its packet
	// sizes, then its keyframes' luma.
	PhaseScan = "scan"
	// PhaseProbe encodes and measures the probe windows, round after round.
	PhaseProbe = "probe"
	// PhaseEncode is the encode itself.
	PhaseEncode = "encode"
	// PhaseVerify checks the result: the header repair, the streams, the
	// stretches, the decodes, the timestamps, the likeness.
	PhaseVerify = "verify"
)

// Phase says which job is being run, the stage it is in (Phase*) and how far
// that stage is, in percent; 0, "", 0 when none is. The encode's percent is
// Running's. Of several it is the one Running names; Runs has them all.
func (w *Worker) Phase() (jobID int64, phase string, percent int) {
	r := w.Runs()
	if len(r) == 0 {
		return 0, "", 0
	}
	return r[0].JobID, r[0].Phase, r[0].PhasePct
}

// setPhase starts the stage phase of the job, at 0 %.
func (w *Worker) setPhase(id int64, phase string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r := w.runs[id]; r != nil {
		r.phase, r.phasePct = phase, 0
	}
}

// setPhasePct says how far the stage phase of the job is, in percent;
// nothing when the job is in another one by now.
func (w *Worker) setPhasePct(id int64, phase string, pct int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r := w.runs[id]; r != nil && r.phase == phase {
		r.phasePct = max(0, min(pct, 100))
	}
}

// setEncodePct says how far the job's encode is, in percent; the task's
// tracker hears it too.
func (w *Worker) setEncodePct(id int64, title string, pct int) {
	w.mu.Lock()
	if r := w.runs[id]; r != nil {
		r.encPct = pct
	}
	w.mu.Unlock()
	w.Progress.SetNow(title, pct)
}

// windowPar is how many probe windows of the job run at once (1: one after
// another).
func (w *Worker) windowPar(id int64) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r := w.runs[id]; r != nil {
		return r.par
	}
	return 1
}

// maxProbeEncodes is the most probe encodes that run at once, of all the
// jobs: the video encoder is one, and more at once only queue in it.
const maxProbeEncodes = 4

// windowsAtOnce is how many probe windows of a job run at once at the pace
// (1: one after another): about half the CPU's cores (each window's
// measurement takes one or more), at least two, at most maxProbeEncodes.
func windowsAtOnce(pace string) int {
	if pace == PaceBackground {
		return 1
	}
	return min(maxProbeEncodes, max(2, runtime.NumCPU()/2))
}

// probeSlot waits for a free probe encode of maxProbeEncodes; release gives
// it back. ctx ending stops the wait.
func (w *Worker) probeSlot(ctx context.Context) (release func(), err error) {
	w.init()
	select {
	case w.probeSlots <- struct{}{}:
		return func() { <-w.probeSlots }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// phaseSteps counts the steps of a stage of a job done of total, as its
// percent. Steps may be counted from several goroutines.
type phaseSteps struct {
	w           *Worker
	job         int64
	phase       string
	mu          sync.Mutex
	done, total int
}

func (s *phaseSteps) step() {
	if s == nil || s.total <= 0 {
		return
	}
	s.mu.Lock()
	s.done = min(s.done+1, s.total)
	pct := s.done * 100 / s.total
	s.mu.Unlock()
	s.w.setPhasePct(s.job, s.phase, pct)
}

// Run recovers from an earlier crash, then works on every Kick and every
// idleEvery until ctx ends: the auto mode's new files are queued, the due
// originals purged, and the queued jobs run as their turns come.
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

// outcome is how a job's turn left it.
type outcome int

const (
	jobEnded    outcome = iota // the job is over
	jobRequeued                // queued again, a candidate again in this pass
	jobDeferred                // queued again after a failure: not before the next pass
)

// upkeep settles the swaps the start-up recovery had to leave, queues the auto
// mode's new files and, once a day, the library's own, and purges the due
// originals. It is called while no job runs. While the media disk is away it
// does nothing: every file on it would look deleted.
func (w *Worker) upkeep(ctx context.Context) {
	if w.Svc.offline() {
		return
	}
	if len(w.unsettled) > 0 {
		if err := w.recoverSwaps(ctx, true); err != nil && ctx.Err() == nil {
			w.Log.Warn("optimize: recovery", "err", err)
		}
	}
	if err := w.Svc.AutoEnqueue(ctx); err != nil && ctx.Err() == nil {
		w.Log.Warn("optimize: auto queue", "err", err)
	}
	if err := w.Svc.AutoLibraryEnqueue(ctx, w.gate().Window(), w.busy); err != nil && ctx.Err() == nil {
		w.Log.Warn("optimize: auto library queue", "err", err)
	}
	if err := w.Svc.Purge(ctx); err != nil && ctx.Err() == nil {
		w.Log.Warn("optimize: purge", "err", err)
	}
}

// cycle is one pass over the work: auto queueing, the purge, then the queued
// jobs, one after the other in their turns, until none is left. A pass may
// wait all night for a turn, so a Kick, and every idleEvery of waiting, look
// at the work again: what is new goes in its place. While the media disk is
// away nothing runs and the jobs stay queued.
func (w *Worker) cycle(ctx context.Context) {
	q := w.gate()
	defer q.Pass(heavy.Optimize)()
	changed := heavy.Changed(w.kick, idleEvery)
	if w.Svc.offline() {
		w.Progress.SetState(bgtask.StateOffline)
		return
	}
	w.upkeep(ctx)
	done, began := 0, false
	defer func() {
		if began {
			w.Progress.End(w.Now())
		}
	}()
	// jobs the database failed on, or whose disk is away: they wait for the
	// next pass
	later := map[int64]bool{}
	for ctx.Err() == nil {
		if changed() { // between jobs that did not have to wait
			w.upkeep(ctx)
		}
		j, bid, ok, err := w.next(ctx, q, later)
		if err != nil {
			if ctx.Err() == nil {
				w.Log.Warn("optimize: queue", "err", err)
			}
			return
		}
		if !ok {
			w.idle(ctx)
			return
		}
		if _, ok := w.room(ctx, j); !ok {
			return
		}
		bid.Uses = w.uses(j)
		began = true
		w.Progress.Begin(done, done+w.queued(ctx))
		bid.Changed = changed
		turn, err := q.Acquire(ctx, bid)
		if errors.Is(err, heavy.ErrAgain) {
			w.upkeep(ctx)
			continue
		}
		if err != nil {
			return
		}
		// the wait may have lasted all night: the disk, the settings and the
		// space are looked at again
		if w.Svc.offline() {
			turn.Release()
			w.Progress.SetState(bgtask.StateOffline)
			return
		}
		st, ok := w.room(ctx, j)
		if !ok {
			turn.Release()
			return
		}
		ended := func(j Job, out outcome) {
			switch out {
			case jobEnded:
				done++
				w.Progress.Add(1)
			case jobDeferred:
				later[j.ID] = true
			}
		}
		if st.Files() <= 1 {
			ended(j, w.run(ctx, turn, j, st))
		} else {
			w.group(ctx, q, turn, j, st, later, ended)
		}
		turn.Release()
	}
}

// joinEvery is how often a group looks for a job to join it while none of
// its jobs ends.
const joinEvery = 30 * time.Second

// group runs the job lead in its turn and, while lead runs, up to
// Settings.Files() jobs at once in that same turn (the fast pace): each the
// next job of the queue's order (next) that may join, which is one of the
// turn's class now, that fits what is left of the window as old work, and
// whose encode leaves the free-space floor with room for the sources of the
// jobs running beside it. A job that comes back (requeued) is not taken
// again in the group. Once lead has ended no job joins; the group ends with
// its last job, and the caller releases the turn. ended hears of each job's
// outcome, in this goroutine.
//
// The heavy queue has a slot for the CPU and one for the GPU, for the tasks
// that are not the viewer's: the group holds the turn's own (the GPU's with
// a GPU encoder) as one job would, and the CPU's while any of its jobs works
// there, so another task's job waits at most for the group (one lead's
// span), as it waits for one job at the background pace; work of a better
// class holds every job of the group, the turn's end or a set-aside stops
// them all, and the window's end each one's encode.
func (w *Worker) group(ctx context.Context, q heavy.Gate, turn heavy.Turn, lead Job, st Settings,
	later map[int64]bool, ended func(Job, outcome)) {
	type result struct {
		j   Job
		out outcome
	}
	results := make(chan result)
	running := map[int64]Job{}
	tried := map[int64]bool{}
	start := func(j Job, st Settings) {
		running[j.ID], tried[j.ID] = j, true
		go func() { results <- result{j, w.run(ctx, turn, j, st)} }()
	}
	start(lead, st)
	leadRuns, files := true, st.Files()
	tick := time.NewTicker(joinEvery)
	defer tick.Stop()
	for len(running) > 0 {
		for leadRuns && len(running) < files && ctx.Err() == nil && turn.Context().Err() == nil && !turn.Expired() {
			skip := maps.Clone(later)
			maps.Copy(skip, tried)
			var reserved int64
			for _, r := range running {
				reserved += max(r.SizeBefore, 0)
			}
			j, jst, ok := w.joiner(ctx, q, turn, skip, reserved)
			if !ok {
				break
			}
			files = jst.Files()
			if len(running) >= files {
				break
			}
			start(j, jst)
		}
		select {
		case r := <-results:
			delete(running, r.j.ID)
			if r.j.ID == lead.ID {
				leadRuns = false
			}
			ended(r.j, r.out)
		case <-tick.C:
		}
	}
}

// joiner is the job that may join the group of turn (group): the next of the
// queue but those of skip, when it is of the turn's class now, fits what is
// left of the window as old work, and leaves the free-space floor with the
// sources of the jobs running (reserved bytes) on top of its own. ok false:
// none may now.
func (w *Worker) joiner(ctx context.Context, q heavy.Gate, turn heavy.Turn, skip map[int64]bool, reserved int64) (Job, Settings, bool) {
	j, bid, ok, err := w.next(ctx, q, skip)
	if err != nil || !ok {
		return Job{}, Settings{}, false
	}
	st, err := Load(ctx, w.Svc.DB)
	if err != nil || st.Files() <= 1 {
		return Job{}, Settings{}, false
	}
	c, _ := q.Rank(bid)
	if c != turn.Class() {
		return Job{}, Settings{}, false
	}
	if c == heavy.Backlog {
		window, now := st.When.Window(q.Window()), w.Now()
		if !window.Open(now) || window.Mode == "windows" && bid.Need > window.Closes(now).Sub(now) {
			return Job{}, Settings{}, false
		}
	}
	if short, _, _, _ := w.spaceShort(j, st, reserved); short {
		return Job{}, Settings{}, false
	}
	return j, st, true
}

// uses is the queue's slot the job bids for: the GPU's when its picture
// would be encoded on a GPU now, else the CPU's. A GPU job takes the CPU's
// beside it for its work there (onCPU); a job that turns out to need no
// encode of the picture encodes on the CPU in that way too.
func (w *Worker) uses(j Job) heavy.Resource {
	if j.Params.Kind != "audio" && gpuEncoder(w.optimizeEncoder()) {
		return heavy.GPU
	}
	return heavy.CPU
}

// gpuEncoder: enc encodes on a GPU (OptimizeEncoder).
func gpuEncoder(enc media.OptimizeEncoder) bool {
	return enc.Mode == media.HWQSV || enc.Mode == media.HWVAAPI
}

// onCPU is work of the job on the CPU (Turn.CPU): hold is what its commands
// stand still by, done ends it. It waits, before it returns, until hold lets
// the work go on or ctx ends.
func (w *Worker) onCPU(ctx context.Context, turn heavy.Turn) (hold func() bool, done func()) {
	hold, done = turn.CPU()
	w.waitGo(ctx, hold)
	return hold, done
}

// waitGo waits until hold lets the work go on or ctx ends: a command started
// before would take the slot's machine for a poll before it is stopped.
func (w *Worker) waitGo(ctx context.Context, hold func() bool) {
	for ctx.Err() == nil && hold() {
		select {
		case <-ctx.Done():
		case <-time.After(w.poll):
		}
	}
}

// room reads the settings and reports whether the encode of j may start: not
// when they cannot be read, or the space is too little.
func (w *Worker) room(ctx context.Context, j Job) (Settings, bool) {
	st, err := Load(ctx, w.Svc.DB)
	if err != nil {
		if ctx.Err() == nil {
			w.Log.Warn("optimize: settings", "err", err)
		}
		return st, false
	}
	return st, !w.lowSpace(j, st)
}

func (w *Worker) queued(ctx context.Context) int {
	var n int
	_ = w.Svc.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM optimize_jobs WHERE state='queued'`).Scan(&n)
	return n
}

// idle says why the worker has nothing to bid: off when there is no rule and
// no queue.
func (w *Worker) idle(ctx context.Context) {
	st, err := Load(ctx, w.Svc.DB)
	if err == nil && !st.AnyRule() && w.queued(ctx) == 0 {
		w.Progress.SetState(bgtask.StateOff)
		return
	}
	w.Progress.SetState("")
}

// lowSpace reports whether the encode of j would eat into the free-space
// floor: it may need as much room as the source, and the floor must stay.
// The job then stays queued and the worker waits for a Kick or the next
// idle look (the purge may have freed space by then); it says so once.
func (w *Worker) lowSpace(j Job, st Settings) bool {
	short, free, need, err := w.spaceShort(j, st, 0)
	if err != nil {
		w.Log.Warn("optimize: free space unknown, waiting", "dir", filepath.Dir(j.SrcPath), "err", err)
		w.Progress.SetState(bgtask.StateFull)
		return true
	}
	if !short {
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

// spaceShort reports whether the encode of j, with reserved bytes more
// held for the encodes running beside it, would eat into the free-space
// floor; an error (short too) when the free space is not known. A folder
// that is gone is not short: the job's check finds the file missing.
func (w *Worker) spaceShort(j Job, st Settings, reserved int64) (short bool, free, need uint64, err error) {
	free, total, err := w.FreeSpace(filepath.Dir(j.SrcPath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, 0, 0, nil
		}
		return true, 0, 0, err
	}
	need = uint64(max(j.SizeBefore, 0)) + uint64(max(reserved, 0)) + total/100*uint64(st.FreeFloorPct)
	return free < need, free, need, nil
}

// ask is the job as it asks the queue for its turn. A hand pick and a job to
// start now are asked for; a pass is the old library however new the file.
// The one video encoder does not run beside a viewer, whatever the class.
//
// window is the optimizer's own window (Settings.When), nil when the shared one
// is: old work waits for it, a job that is new or asked for does not. It is
// taken when the job bids: a window changed while the job's encode runs
// takes effect from the next job, not on that one.
func (p Pending) ask(window *schedule.Schedule) heavy.Job {
	j := heavy.Job{Task: heavy.Optimize, Item: p.Item, Added: p.Added, Bulk: p.Source == "pass" && !p.Now, Yields: true, Window: window}
	if p.Source == "manual" || p.Now {
		j.Asked = p.CreatedAt
	}
	return j
}

// rank puts the queued jobs in the queue's order, which is the order the
// worker takes them in (new work before old, the newest first, then the
// greater saving): list is reordered in place, and the places are those of
// the jobs in their new order. own is the settings' own window, nil when the
// shared one is. The worker bids from it (next) and the API lists by it
// (Order): one function, so that the cards stand as the jobs run.
func rank(q heavy.Gate, list []Pending, own *schedule.Schedule) []heavy.Place {
	return heavy.Sort(q, list, func(p Pending) heavy.Job { return p.ask(own) })
}

// Order lists the queued jobs in the order the worker takes them (rank).
func (w *Worker) Order(ctx context.Context) ([]Job, error) {
	list, err := w.Svc.Store.Queued(ctx)
	if err != nil {
		return nil, err
	}
	st, err := Load(ctx, w.Svc.DB)
	if err != nil {
		return nil, err
	}
	rank(w.gate(), list, st.When.Own())
	out := make([]Job, len(list))
	for i, p := range list {
		out[i] = p.Job
	}
	return out, nil
}

// next picks the queued job to bid for, and its bid: the first of the queue's
// order (new work before old, the newest first, then the greater saving) if
// it is new work; else, of the old work, the first whose encode fits what is
// left of the window, else the first, which waits for a window in the queue.
// While the window is shut the first old job is that one: the others are not
// looked at. An old job longer than any window could never run: it is skipped
// when it is looked at.
func (w *Worker) next(ctx context.Context, q heavy.Gate, later map[int64]bool) (Job, heavy.Job, bool, error) {
	list, err := w.Svc.Store.Queued(ctx)
	if err != nil {
		return Job{}, heavy.Job{}, false, err
	}
	st, err := Load(ctx, w.Svc.DB)
	if err != nil {
		return Job{}, heavy.Job{}, false, err
	}
	list = slices.DeleteFunc(list, func(p Pending) bool { return later[p.ID] })
	own := st.When.Own()
	places := rank(q, list, own)
	window, now := st.When.Window(q.Window()), w.Now()
	longest := window.Longest()
	left := time.Duration(0)
	if window.Open(now) {
		left = window.Closes(now).Sub(now)
	}
	var first *Job // the first old job, when none fits
	var firstBid heavy.Job
	for i, p := range list {
		bid := p.ask(own)
		if places[i].Class != heavy.Backlog {
			return p.Job, bid, true, nil // new work is at the head of the list
		}
		bid.Need = w.need(ctx, p.Job)
		if longest > 0 && bid.Need > longest {
			w.skip(ctx, p.Job, reasonTooShort, true)
			continue
		}
		if window.Mode != "windows" || !window.Open(now) || bid.Need <= left {
			return p.Job, bid, true, nil
		}
		if first == nil {
			first, firstBid = &p.Job, bid
		}
	}
	if first == nil {
		return Job{}, heavy.Job{}, false, nil
	}
	return *first, firstBid, true, nil
}

// need is how much of a window the job's encode takes: what is known of it,
// else the estimate.
func (w *Worker) need(ctx context.Context, j Job) time.Duration {
	if j.EncodeMs > 0 {
		return time.Duration(j.EncodeMs) * time.Millisecond
	}
	return w.estimate(ctx, j)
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
	return Decide(Input{Probe: pr, Path: j.SrcPath, Size: j.SizeBefore, RateMode: w.optimizeEncoder().QualityMode()}, j.Params, 0, true).EncodeTime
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

// fail ends the job as failed; its skip row keeps the reason (verify,
// ffmpeg, probe, …), so the list of left-out files says what went wrong.
// Rows written before that say only "failed" and still keep the file out.
// A broken measurement (reasonMeasure) is a fault of the probes, not a
// judgement of the file: it leaves no skip row, so «Повторить все» or the
// next queueing after a fix takes the file again (a failed job keeps the
// automatic queueing off it all the same, UndoneFiles).
func (w *Worker) fail(ctx context.Context, j Job, reason, detail string) {
	skip := reason
	if reason == reasonMeasure {
		skip = ""
	}
	w.finish(ctx, j, StateFailed, reason, detail, skip)
}

// requeue puts the job back in the queue as it was before it ran, but for
// the choice of its probes (Quality, EstAfter): the next run encodes at it
// when the file did not change (reusedChoice).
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

// outPath is the name of src's result, of extension ext, beside it.
func outPath(src, ext string) string { return strings.TrimSuffix(src, filepath.Ext(src)) + ext }

// taken says that a result of extension ext would find its name in use by
// another file: the library has the track or the film both ways.
func taken(src, ext string) bool {
	out := outPath(src, ext)
	if out == src {
		return false
	}
	has, err := present(out)
	return err == nil && has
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

// run does the job in its turn.
func (w *Worker) run(ctx context.Context, turn heavy.Turn, j Job, st Settings) outcome {
	jobCtx, abort := context.WithCancelCause(turn.Context())
	defer abort(nil)
	w.startRun(j.ID, abort, windowsAtOnce(st.Pace))
	defer w.endRun(j.ID)

	ok, err := w.claim(ctx, j)
	if err != nil {
		w.Log.Warn("optimize: claim job", "job", j.ID, "err", err)
		return jobDeferred
	}
	if !ok {
		return jobEnded // cancelled meanwhile
	}
	now := w.Now()
	j.State, j.StartedAt = StateRunning, &now
	w.Progress.SetNow(j.Title, 0)
	defer w.Progress.SetNow("", 0)
	// a picture is scanned and probed first, unless its choice is kept from a
	// run before; the probe below may still find it needs no encode of the
	// picture
	if _, kept := reusedChoice(j, w.optimizeEncoder()); j.Params.Kind == "audio" || kept {
		w.setPhase(j.ID, PhaseEncode)
	} else {
		w.setPhase(j.ID, PhaseScan)
	}

	// stopped says whether the job was cancelled, or the server is stopping or
	// the queue set the job aside (no failure), and ends or requeues it then
	stopped := func(tmp string) (outcome, bool) {
		switch {
		case errors.Is(context.Cause(jobCtx), errAborted):
			w.removeTemp(tmp)
			w.finish(ctx, j, StateCancelled, "", "", reasonCancelled)
			return jobEnded, true
		case jobCtx.Err() != nil:
			w.removeTemp(tmp)
			w.requeue(ctx, j)
			return jobRequeued, true
		}
		return jobEnded, false
	}

	cand, reason, err := w.Svc.Checker.Check(jobCtx, j.FileID)
	if out, ok := stopped(""); ok {
		return out
	}
	if err != nil {
		w.Log.Warn("optimize: check file", "job", j.ID, "err", err)
		w.requeue(ctx, j)
		return jobDeferred
	}
	if reason == skipMissing && w.Svc.away(j.SrcPath) {
		w.Log.Info("optimize: the file's disk is away, waiting", "job", j.ID, "file", j.SrcPath)
		w.requeue(ctx, j)
		return jobDeferred
	}
	if reason != "" {
		w.skip(ctx, j, reason, false)
		return jobEnded
	}
	if cand.Path != j.SrcPath || Stamp(cand.Size, cand.MTime, j.Params) != j.Stamp {
		w.skip(ctx, j, reasonChanged, false)
		return jobEnded
	}
	src := cand.Path
	pr, err := w.probeSource(jobCtx, src)
	var stated audiolang.Set
	if err == nil {
		// the fresh probe says the file's own tags only
		if stated, err = audiolang.Load(jobCtx, w.Svc.DB, j.FileID); err == nil {
			stated.Apply(&pr)
		}
	}
	if out, ok := stopped(""); ok {
		return out
	}
	if err != nil {
		w.fail(ctx, j, reasonProbe, err.Error())
		return jobEnded
	}
	manual := j.Source == "manual"
	in := cand.input(nil)
	// read once: a settings change between two reads would give Decide's
	// time model one mode and the encode another
	enc := w.optimizeEncoder()
	in.Probe, in.Shares, in.RateMode = pr, w.Svc.priorShares(jobCtx), enc.QualityMode()
	if j.Params.SlimAudio && j.Params.AudioTracks != "" {
		in.Studios = w.Svc.studios(jobCtx)
	}
	d := Decide(in, j.Params, st.MinSavingPct, manual)
	if !d.Do {
		w.skip(ctx, j, d.Skip, true)
		return jobEnded
	}
	picture := j.Params.Kind != "audio" && !d.AudioOnly
	// a job queued again after its probes encodes at the choice they made
	reuse, reused := reusedChoice(j, enc)
	reused = reused && picture
	if !picture || reused {
		// no scan or probe to run: an audio-only decision, or a kept choice
		w.setPhase(j.ID, PhaseEncode)
	}
	// the encode alone, without the probes
	encEst := encodeEstimate(pr)
	// old work: the window's end stops its encode
	backlog := turn.Class() == heavy.Backlog
	var need time.Duration // of a window, for old work
	if backlog {
		// a speed measured on this file beats the estimate; a choice made
		// before needs no probes
		need = d.EncodeTime
		if reused {
			need = encEst
		}
		if j.EncodeMs > 0 {
			need = time.Duration(j.EncodeMs) * time.Millisecond
		}
		window, now := st.When.Window(w.gate().Window()), w.Now()
		if l := window.Longest(); l > 0 && need > l {
			w.skip(ctx, j, reasonTooShort, true)
			return jobEnded
		}
		if window.Mode == "windows" && (!window.Open(now) || need > window.Closes(now).Sub(now)) {
			// the next bid asks for this much of a window
			j.EncodeMs = need.Milliseconds()
			w.requeue(ctx, j)
			return jobRequeued
		}
	}

	id := strconv.FormatInt(j.ID, 10)
	dir := filepath.Dir(src)
	out := outPath(src, d.OutExt)
	tmp := filepath.Join(dir, "."+filepath.Base(out)+tempMarker+id+".part")
	orig := filepath.Join(dir, "."+filepath.Base(src)+originalMarker+id)
	for _, p := range []string{orig, out} {
		if p == src {
			continue
		}
		if has, err := present(p); err != nil || has {
			detail := filepath.Base(p) + " already exists"
			if err != nil {
				detail = err.Error() // not known: taken as a yes
			}
			w.fail(ctx, j, reasonExists, detail)
			return jobEnded
		}
	}
	w.removeTemp(tmp) // a leftover of this very job
	j.TmpPath, j.OutPath = tmp, out
	if err := w.Svc.Store.Set(ctx, j); err != nil {
		w.Log.Warn("optimize: job state", "job", j.ID, "err", err)
		w.requeue(ctx, j)
		return jobDeferred
	}

	var probed time.Duration // how long the probes ran (0: none ran)
	var pc *pictureCheck     // what verify measures an encoded picture by
	if picture {
		q := reuse
		if reused {
			w.Log.Info("optimize: the choice of the probes before is kept", "job", j.ID, "mode", q.Mode, "value", q.Choice.Value)
		} else {
			// the probes choose the quality parameter the picture is encoded at
			var err error
			q, err = w.probeQuality(jobCtx, turn, j, src, cand.Size, pr, d, enc, st.MinSavingPct, manual)
			probed = q.Ran
			if err != nil {
				if out, ok := stopped(""); ok {
					return out
				}
				if errors.Is(err, errWindowClosed) {
					if backlog {
						w.probesKilled(ctx, j, probed, need, encEst, st)
					} else {
						w.requeue(ctx, j)
					}
					return jobRequeued
				}
				reason := reasonFFmpeg
				var jf *jobFailure
				if errors.As(err, &jf) {
					reason = jf.reason
				}
				w.fail(ctx, j, reason, err.Error())
				return jobEnded
			}
		}
		j.Quality, j.EstAfter = &q.Report, q.Est
		why := ""
		switch {
		case !q.Choice.OK:
			why = cmp.Or(q.Choice.Why, WhyUnreachable)
		case !manual && !worth(q.Est, cand.Size, st.MinSavingPct):
			why = reasonNotWorthProbed
		}
		if why != "" {
			// the picture stays as it is; its heavy audio may still be
			// slimmed, as Decide does with a picture it leaves alone
			a, ok := audioOnlyInstead(in, j.Params, st.MinSavingPct, manual)
			if !ok {
				w.skip(ctx, j, why, true)
				return jobEnded
			}
			w.Log.Info("optimize: the picture stays, the audio alone is slimmed", "job", j.ID, "why", why)
			d, j.Quality, j.EstAfter = a, nil, a.EstBytes
		} else {
			d.Rate, d.CropRight, d.CropBottom = q.Rate, q.CropRight, q.CropBottom
			pc = &pictureCheck{jobID: j.ID, tier: j.Params.Quality, all: q.All, windows: q.Windows, report: q.Report}
		}
		if err := w.Svc.Store.Set(ctx, j); err != nil {
			w.Log.Warn("optimize: job state", "job", j.ID, "err", err)
		}
		if backlog && probed > 0 && !d.AudioOnly {
			// the probes took their time: the encode must still fit what is
			// left of the window, else it waits for one, its choice kept
			window, now := st.When.Window(w.gate().Window()), w.Now()
			if window.Mode == "windows" && (!window.Open(now) || encEst > window.Closes(now).Sub(now)) {
				w.Log.Info("optimize: the probes left too little of the window, job queued again", "job", j.ID, "probes", probed.Round(time.Second))
				if j.EncodeMs == 0 {
					j.EncodeMs = encEst.Milliseconds()
				}
				w.requeue(ctx, j)
				return jobRequeued
			}
		}
	}

	w.setPhase(j.ID, PhaseEncode)
	if ran, err := w.encode(jobCtx, turn, j, src, tmp, pr, d, enc); err != nil {
		w.removeTemp(tmp)
		if out, ok := stopped(""); ok {
			return out
		}
		if errors.Is(err, errWindowClosed) {
			if backlog {
				w.windowKilled(ctx, j, pr, ran, need, probed, st)
			} else {
				// «Back to Schedule» outside the window: the window's end
				// did not stop it, so nothing is counted against the file
				w.requeue(ctx, j)
			}
			return jobRequeued
		}
		w.fail(ctx, j, reasonFFmpeg, err.Error())
		return jobEnded
	}
	w.setPhase(j.ID, PhaseVerify)
	steps := w.verifySteps(j.ID, j.Params.Kind, d, pc)
	// the checks of the result are work on the CPU
	cpuHold, cpuDone := w.onCPU(jobCtx, turn)
	defer cpuDone()
	if j.Params.Kind != "audio" && !d.AudioOnly {
		wantW, wantH := intendedSize(pr, d)
		err := w.fixHeaders(jobCtx, cpuHold, j, tmp, encodedIndex(pr, d), wantW, wantH)
		steps.step()
		if err != nil {
			w.removeTemp(tmp)
			if out, ok := stopped(""); ok {
				return out
			}
			reason := reasonFFmpeg
			var jf *jobFailure
			if errors.As(err, &jf) {
				reason = jf.reason
			}
			w.fail(ctx, j, reason, err.Error())
			return jobEnded
		}
	}

	state, reason, detail := w.verify(jobCtx, cpuHold, src, tmp, cand.Size, pr, d, j.Params.Kind, st.MinSavingPct, manual, pc, steps)
	cpuDone()
	if out, ok := stopped(tmp); ok {
		return out
	}
	if pc != nil && pc.result != nil {
		// the report is of the result now, not of its probes
		j.Quality = pc.result
	}
	// a stretch that grew within the tolerance: its detail goes with a
	// later skip or failure; a kept result has it only in its report
	// (MaxSceneOver) and the log, no error text on a done job
	note := ""
	if pc != nil {
		note = pc.sceneNote
	}
	if state != "" {
		w.removeTemp(tmp)
		if note != "" {
			detail = strings.TrimPrefix(detail+"; "+note, "; ")
		}
		if state == StateSkipped {
			// a verdict on the file (not_worth, scene_over_source, quality):
			// remembered, its detail kept in the job's error
			w.finish(ctx, j, StateSkipped, reason, detail, reason)
		} else {
			w.fail(ctx, j, reason, detail)
		}
		return jobEnded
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
			if out, ok := stopped(tmp); ok {
				return out
			}
		}
		w.Svc.swapMu.Lock()
		if !w.busy() {
			break
		}
		w.Svc.swapMu.Unlock()
	}
	defer w.Svc.swapMu.Unlock()
	w.swap(ctx, j, st, pr, src, tmp, out, orig)
	return jobEnded
}

// encodeRun is what an encode did: the media time it encoded
// (reachedUnknown: further than anything says) and the time it ran (not held
// stopped).
type encodeRun struct {
	mediaUs int64
	ran     time.Duration
}

// windowKilled deals with an encode the window's end killed, started when at
// least need of the window was left, probed of which the probes before it ran
// (0 when none ran). One that ran for less than what was left of need after
// the probes was held stopped for part of that time: it says nothing of the
// file and just waits for another window. So does one that got further than
// anything says: a speed or a kill would be held against the file on a
// guess. Any other is recorded: how long the whole encode would take at the
// speed it ran (the probes' choice is kept, the next run does not probe), and
// one more kill (killed).
func (w *Worker) windowKilled(ctx context.Context, j Job, pr media.ProbeResult, ran encodeRun, need, probed time.Duration, st Settings) {
	// what the window held for the encode: what need left after the
	// probes, and at least the encode's estimate (probes that overran left
	// less of need than the window had)
	if need > 0 && ran.ran < max(need-probed, encodeEstimate(pr)) {
		w.Log.Info("optimize: the window closed on a held encode, job queued again", "job", j.ID, "ran", ran.ran.Round(time.Second), "need", need.Round(time.Second))
		w.requeue(ctx, j)
		return
	}
	if w.shared(j.ID) {
		// the machine was shared with other jobs: neither the speed nor the
		// kill is the file's own; it gets another window as it is
		w.Log.Info("optimize: the window closed on an encode that shared the machine, job queued again", "job", j.ID, "ran", ran.ran.Round(time.Second))
		w.requeue(ctx, j)
		return
	}
	if ran.mediaUs == reachedUnknown {
		w.Log.Info("optimize: the window closed on an encode of unknown progress, job queued again", "job", j.ID, "ran", ran.ran.Round(time.Second))
		w.requeue(ctx, j)
		return
	}
	if ran.mediaUs > 0 && ran.ran > 0 && pr.DurationMs > 0 {
		ms := int64(float64(pr.DurationMs) * float64(ran.ran.Microseconds()) / float64(ran.mediaUs))
		j.EncodeMs = max(j.EncodeMs, ms)
	}
	w.killed(ctx, j, st, "the window closed during the encode")
}

// probesKilled deals with probes the window's end killed, started when at
// least need of the window was left, encEst of which is the encode's. Probes
// that ran for less than the rest of need were held stopped for part of it,
// and the job just waits for another window. Any other is recorded as an
// encode is: the job needs at least what the probes ran and the encode
// besides, and one more kill.
func (w *Worker) probesKilled(ctx context.Context, j Job, probed, need, encEst time.Duration, st Settings) {
	if need > 0 && probed < need-encEst {
		w.Log.Info("optimize: the window closed on held probes, job queued again", "job", j.ID, "ran", probed.Round(time.Second))
		w.requeue(ctx, j)
		return
	}
	if w.shared(j.ID) {
		w.Log.Info("optimize: the window closed on probes that shared the machine, job queued again", "job", j.ID, "ran", probed.Round(time.Second))
		w.requeue(ctx, j)
		return
	}
	j.EncodeMs = max(j.EncodeMs, (probed + encEst).Milliseconds())
	w.killed(ctx, j, st, "the window closed during the probes")
}

// killed counts one more kill of the job by a window's end: one that needs
// more than the longest window (EncodeMs), or was killed maxWindowKills
// times, is skipped; any other waits for a window it fits.
func (w *Worker) killed(ctx context.Context, j Job, st Settings, what string) {
	j.Kills++
	longest := st.When.Window(w.gate().Window()).Longest()
	if longest > 0 && time.Duration(j.EncodeMs)*time.Millisecond > longest || j.Kills >= maxWindowKills {
		w.Log.Info("optimize: the encode does not fit any window", "job", j.ID, "encodeMs", j.EncodeMs, "kills", j.Kills)
		w.skip(ctx, j, reasonTooShort, true)
		return
	}
	w.Log.Info("optimize: "+what+", job queued again", "job", j.ID, "encodeMs", j.EncodeMs, "kills", j.Kills)
	w.requeue(ctx, j)
}

// encode runs ffmpeg from src into tmp: at the lowest priority, held
// stopped while the turn says so, killed (errWindowClosed) once the turn's
// window is closed, held or not, and killed (errStalled) once it ran for
// w.stall without getting any further (progressWriter.moves). The progress
// goes to the tracker. A picture encoded on a GPU stands by the turn's own
// slot alone; any other encode is work on the CPU (onCPU), which it waits
// for before it starts.
func (w *Worker) encode(ctx context.Context, turn heavy.Turn, j Job, src, tmp string, pr media.ProbeResult, d Decision,
	enc media.OptimizeEncoder) (encodeRun, error) {
	var args []string
	var err error
	var frameRate float64 // of the video encoded, 0 for music
	hold := turn.Hold
	if j.Params.Kind == "audio" || d.AudioOnly || !gpuEncoder(enc) {
		var done func()
		hold, done = turn.CPU()
		defer done()
	}
	if j.Params.Kind == "audio" {
		a := pr.Audio[0]
		args, err = media.OptimizeAudioArgs(src, tmp, a.SampleRate, a.Channels, j.Params.MP3)
	} else {
		ov := optimizeVideo(pr, d)
		if d.AudioOnly {
			// the picture is copied: the progress is the media time
			args, err = media.OptimizeRemuxArgs(src, tmp, ov)
		} else {
			frameRate = pr.Video.FrameRate
			args, err = media.OptimizeVideoArgs(src, tmp, ov, enc)
		}
	}
	if err != nil {
		return encodeRun{}, err
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	cmd := w.Command(ctx, w.FFmpeg, args...)
	media.LowPriority(cmd)
	if cmd.Cancel != nil {
		// a process held stopped must be let go to die at once
		cmd.Cancel = func() error {
			media.ResumeProcess(cmd.Process)
			return cmd.Process.Kill()
		}
	}
	prog := &progressWriter{durUs: pr.DurationMs * 1000, rate: frameRate,
		set: func(pct int) { w.setEncodePct(j.ID, j.Title, pct) }}
	cmd.Stdout = prog
	var stderr tailBuffer
	cmd.Stderr = &stderr
	w.Log.Info("optimize: encode", "job", j.ID, "file", src, "params", j.Params)
	start := time.Now()
	// the time ffmpeg ran, without the time it was held stopped: the turn is
	// asked on every tick, and what it said holds until the next one
	var run encodeRun
	last, paused := start, false
	// the moves of the encode seen, and after how much running the last one was
	var moves int64
	var movedAt time.Duration
	held := func() bool {
		if turn.Expired() {
			stop(errWindowClosed)
		}
		now := time.Now()
		if !paused {
			run.ran += now.Sub(last)
		}
		if n := prog.moves.Load(); n != moves {
			moves, movedAt = n, run.ran
		} else if run.ran-movedAt >= w.stall {
			stop(errStalled)
		}
		last, paused = now, hold()
		return paused
	}
	w.waitGo(ctx, held)
	if err := context.Cause(ctx); ctx.Err() != nil {
		return run, err
	}
	// not heavy.Run: a job that yields never runs beside a viewer, so it is
	// never cut to one thread
	err = media.RunYielding(cmd, held, w.poll)
	if !paused {
		run.ran += time.Since(last)
	}
	run.mediaUs = prog.reached.Load()
	if cause := context.Cause(ctx); ctx.Err() != nil {
		if errors.Is(cause, errStalled) {
			cause = fmt.Errorf("ffmpeg: %w for %v: %s", cause, w.stall, stderr.String())
		}
		return run, cause
	}
	if err != nil {
		return run, fmt.Errorf("ffmpeg: %v: %s", err, stderr.String())
	}
	w.Log.Info("optimize: encoded", "job", j.ID, "took", time.Since(start).Round(time.Second))
	return run, nil
}

// encodeEstimate is how long the encode of pr takes alone, without the
// probes.
func encodeEstimate(pr media.ProbeResult) time.Duration {
	return time.Duration(pr.DurationMs) * time.Millisecond / encodeSpeed
}

// optimizeVideo is the re-encode of the video of pr as d says: the picture
// at d's height (0: as it is), rate and crop, the mov_text subtitles made
// SubRip, the data streams left out, the audio as d's plan says. The probes
// encode their windows from it too.
func optimizeVideo(pr media.ProbeResult, d Decision) media.OptimizeVideo {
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
	return media.OptimizeVideo{Index: v.Index, OutHeight: outH, Rate: d.Rate, CropRight: d.CropRight, CropBottom: d.CropBottom,
		Src: v, MovTextSubs: movText, DataStreams: pr.DataStreams, Audio: d.audioArgs(), Langs: statedLangs(pr)}
}

// statedLangs are the languages an admin stated for pr's audio tracks, by
// stream index; nil when there are none. A heard one is a guess: it is never
// written into a file, and one that arrives later discards no encode (the new
// file is heard again where the guess does not lie over it).
func statedLangs(pr media.ProbeResult) map[int]string {
	var out map[int]string
	for _, a := range pr.Audio {
		if !a.Stated || a.Detected {
			continue
		}
		if out == nil {
			out = map[int]string{}
		}
		out[a.Index] = a.Lang
	}
	return out
}

// statedSince reports whether the file's stated languages are no longer the
// ones pr, the probe the encode was made from, had.
func (w *Worker) statedSince(ctx context.Context, fileID int64, pr media.ProbeResult) (bool, error) {
	set, err := audiolang.Load(ctx, w.Svc.DB, fileID)
	if err != nil {
		return false, err
	}
	pr.Audio = slices.Clone(pr.Audio)
	before := statedLangs(pr)
	set.Apply(&pr)
	return !maps.Equal(before, statedLangs(pr)), nil
}

// optimizeEncoder is the encoder of a re-encode now (the CPU's without an
// Accel).
func (w *Worker) optimizeEncoder() media.OptimizeEncoder {
	if w.Accel != nil {
		return w.Accel.OptimizeEncoder()
	}
	return media.OptimizeEncoder{}
}

// encodedIndex is the index, in the encode, of the source's main video
// stream: the command leaves the data streams and the dropped audio tracks
// out, so the ones before it do not count.
func encodedIndex(pr media.ProbeResult, d Decision) int {
	dropped := d.dropped()
	n := pr.Video.Index
	for i := 0; i < pr.Video.Index; i++ {
		if dropped[i] || slices.Contains(pr.DataStreams, i) {
			n--
		}
	}
	return n
}

// headerFixName is the temp file the repair of tmp's stored HEVC headers
// writes: a temp file of the same job (removeTemp takes it).
func headerFixName(tmp string) string {
	return strings.TrimSuffix(tmp, ".part") + ".hevc.part"
}

// hevcHeaders looks at the stored and the in-band HEVC parameter sets of
// stream (an index of the file) of path: one ffmpeg that reads one packet,
// at the lowest priority, killed after w.stall.
func (w *Worker) hevcHeaders(ctx context.Context, path string, stream int) (media.HEVCHeaders, error) {
	run := func(ctx context.Context, args []string) ([]byte, error) {
		limited, cancel := context.WithTimeoutCause(ctx, w.stall, errProbeStalled)
		defer cancel()
		cmd := w.Command(limited, w.FFmpeg, args...)
		media.LowPriority(cmd)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err != nil {
			if context.Cause(limited) == errProbeStalled {
				err = fmt.Errorf("%w (%v): %v", errProbeStalled, w.stall, err)
			}
			tail := stderr.Bytes()
			tail = tail[max(0, len(tail)-tailBytes):]
			return nil, fmt.Errorf("ffmpeg: %v: %s", err, tail)
		}
		return stderr.Bytes(), nil
	}
	return media.HEVCParamSetsMatch(ctx, run, path, stream)
}

// jobFailure is an error that fails the job for reason (not reasonFFmpeg).
type jobFailure struct{ reason, detail string }

func (e *jobFailure) Error() string { return e.detail }

// intendedSize is the size the encode was asked for: the source's, or the
// height asked for (even) and the width ffmpeg's scale=-2 gives it.
func intendedSize(pr media.ProbeResult, d Decision) (w, h int) {
	v := pr.Video
	if d.OutHeight >= v.Height || v.Height <= 0 {
		return v.Width, v.Height
	}
	h = d.OutHeight &^ 1
	// av_rescale rounds to the nearest; then to a multiple of 2
	w = int((int64(h)*int64(v.Width)+int64(v.Height))/(2*int64(v.Height))) * 2
	return w, h
}

// videoHeader is what a repair of the stored HEVC headers must keep of the
// main video stream: what the file declares (ffprobe's stream fields) and
// whether the mastering display and content light level metadata are
// there, in the container or in the first frame (an SEI). Width and Height
// are the first frame's, the size a player shows (the stream's when the frame
// does not say): with the encoder's padding cropped (CropBottom) the in-band
// parameter sets say 1080 where Mesa's stored ones, cropped as well, say 1072;
// the repair rebuilds the stored ones from the in-band ones.
type videoHeader struct {
	Width, Height                          int
	Primaries, Transfer, Space, Range, SAR string
	FieldOrder, Disposition                string
	Mastering, LightLevel                  bool
	streams                                int // in the file
}

const (
	sideMastering  = "Mastering display metadata"
	sideLightLevel = "Content light level metadata"
)

// probeVideoHeader probes path's stream idx for videoHeader: two ffprobes,
// the streams and the stream's first frame.
func (w *Worker) probeVideoHeader(ctx context.Context, path string, idx int) (videoHeader, error) {
	opts, in, err := media.InputArgs(path)
	if err != nil {
		return videoHeader{}, err
	}
	type sideData []struct {
		Type string `json:"side_data_type"`
	}
	has := func(l sideData, t string) bool {
		for _, d := range l {
			if d.Type == t {
				return true
			}
		}
		return false
	}
	b, err := w.probeOutput(ctx, append(append([]string{"-v", "error"}, opts...), "-print_format", "json", "-show_streams", in))
	if err != nil {
		return videoHeader{}, fmt.Errorf("ffprobe %s: %w", filepath.Base(path), err)
	}
	var o struct {
		Streams []struct {
			Index       int            `json:"index"`
			Width       int            `json:"width"`
			Height      int            `json:"height"`
			Primaries   string         `json:"color_primaries"`
			Transfer    string         `json:"color_transfer"`
			Space       string         `json:"color_space"`
			Range       string         `json:"color_range"`
			SAR         string         `json:"sample_aspect_ratio"`
			FieldOrder  string         `json:"field_order"`
			Disposition map[string]int `json:"disposition"`
			SideData    sideData       `json:"side_data_list"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return videoHeader{}, fmt.Errorf("ffprobe %s: %w", filepath.Base(path), err)
	}
	if idx < 0 || idx >= len(o.Streams) || o.Streams[idx].Index != idx {
		return videoHeader{}, fmt.Errorf("ffprobe %s: no stream %d", filepath.Base(path), idx)
	}
	s := o.Streams[idx]
	vh := videoHeader{Width: s.Width, Height: s.Height, Primaries: s.Primaries, Transfer: s.Transfer, Space: s.Space,
		Range: s.Range, SAR: s.SAR, FieldOrder: s.FieldOrder, Disposition: media.DispositionArg(s.Disposition),
		Mastering: has(s.SideData, sideMastering), LightLevel: has(s.SideData, sideLightLevel), streams: len(o.Streams)}
	b, err = w.probeOutput(ctx, append(append([]string{"-v", "error"}, opts...), "-select_streams", strconv.Itoa(idx),
		"-read_intervals", "%+#1", "-print_format", "json", "-show_frames", in))
	if err != nil {
		return videoHeader{}, fmt.Errorf("ffprobe %s: %w", filepath.Base(path), err)
	}
	var f struct {
		Frames []struct {
			Width    int      `json:"width"`
			Height   int      `json:"height"`
			SideData sideData `json:"side_data_list"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return videoHeader{}, fmt.Errorf("ffprobe %s: %w", filepath.Base(path), err)
	}
	if len(f.Frames) > 0 && f.Frames[0].Width > 0 && f.Frames[0].Height > 0 {
		vh.Width, vh.Height = f.Frames[0].Width, f.Frames[0].Height
	}
	if len(f.Frames) > 0 {
		vh.Mastering = vh.Mastering || has(f.Frames[0].SideData, sideMastering)
		vh.LightLevel = vh.LightLevel || has(f.Frames[0].SideData, sideLightLevel)
	}
	return vh, nil
}

// changed names the first field of a that b does not keep, "" none. The
// mastering and light level metadata are compared apart (hdrLost).
func (a videoHeader) changed(b videoHeader) string {
	for _, f := range []struct {
		name string
		a, b string
	}{
		{"width", strconv.Itoa(a.Width), strconv.Itoa(b.Width)}, {"height", strconv.Itoa(a.Height), strconv.Itoa(b.Height)},
		{"color_primaries", a.Primaries, b.Primaries}, {"color_transfer", a.Transfer, b.Transfer},
		{"color_space", a.Space, b.Space}, {"color_range", a.Range, b.Range},
		{"sample_aspect_ratio", a.SAR, b.SAR}, {"disposition", a.Disposition, b.Disposition},
		{"streams", strconv.Itoa(a.streams), strconv.Itoa(b.streams)},
	} {
		if f.a != f.b {
			return f.name
		}
	}
	return ""
}

// hdrLost names the HDR metadata a has and b lost, "" none.
func (a videoHeader) hdrLost(b videoHeader) string {
	switch {
	case a.Mastering && !b.Mastering:
		return "mastering display metadata"
	case a.LightLevel && !b.LightLevel:
		return "content light level metadata"
	}
	return ""
}

// fixHeaders makes the HEVC parameter sets the encode tmp stores the ones
// its stream (index idx) carries in-band, when they differ: an AMD VAAPI
// encoder writes its own (media.HEVCRepairArgs), which Apple's players
// refuse. The stream is copied into a sibling temp file with the stored
// sets rebuilt, and that takes tmp's place; nothing is re-encoded. An
// encode with no in-band sets (libx265) or matching ones is left as it is.
//
// The encode must be the size it was asked for (wantW×wantH), which the
// rebuilt sets declare. The colour, the sample aspect ratio and the field
// order it declares are carried into the in-band SPS; afterwards they, the
// size, the disposition and the streams must be what they were (a
// *jobFailure, reasonVerify, otherwise), and HDR mastering and light level
// metadata that was there must still be, in the container or in the
// first frame's SEI (reasonHDRLost otherwise). The copy runs at the lowest
// priority and stands still while hold says so; the temp file goes on
// every path but success.
func (w *Worker) fixHeaders(ctx context.Context, hold func() bool, j Job, tmp string, idx, wantW, wantH int) error {
	h, err := w.hevcHeaders(ctx, tmp, idx)
	if err != nil {
		return fmt.Errorf("stored HEVC headers: %w", err)
	}
	if !h.InBand || h.Match {
		return nil
	}
	before, err := w.probeVideoHeader(ctx, tmp, idx)
	if err != nil {
		return err
	}
	if before.Width != wantW || before.Height != wantH {
		return &jobFailure{reasonVerify, fmt.Sprintf("the encode is %dx%d, want %dx%d", before.Width, before.Height, wantW, wantH)}
	}
	fixed := headerFixName(tmp)
	enc, mux, err := media.HEVCRepairArgs(tmp, fixed, media.HEVCRepair{Index: idx, Width: wantW, Height: wantH,
		Disposition: before.Disposition, Streams: before.streams, AUD: h.AUD,
		Primaries: before.Primaries, Transfer: before.Transfer, Space: before.Space, Range: before.Range, SAR: before.SAR,
		FieldOrder: before.FieldOrder})
	if err != nil {
		return err
	}
	w.Log.Info("optimize: the stored HEVC headers differ from the stream's, rebuilt", "job", j.ID, "size", fmt.Sprintf("%dx%d", wantW, wantH))
	w.removeTemp(fixed)
	from, to := w.Command(ctx, w.FFmpeg, enc...), w.Command(ctx, w.FFmpeg, mux...)
	media.LowPriority(from)
	media.LowPriority(to)
	var e1, e2 tailBuffer
	from.Stderr, to.Stderr = &e1, &e2
	if err := media.RunPipeYielding(from, to, hold, w.poll, scanStalls*w.stall); err != nil {
		w.removeTemp(fixed)
		return fmt.Errorf("repair of the stored HEVC headers: %v: %s %s", err, e1.String(), e2.String())
	}
	after, err := w.probeVideoHeader(ctx, fixed, idx)
	if err != nil {
		w.removeTemp(fixed)
		return err
	}
	if f := before.changed(after); f != "" {
		w.removeTemp(fixed)
		return &jobFailure{reasonVerify, "header repair changed " + f}
	}
	if l := before.hdrLost(after); l != "" {
		w.removeTemp(fixed)
		return &jobFailure{reasonHDRLost, "header repair lost the " + l}
	}
	if err := os.Rename(fixed, tmp); err != nil {
		w.removeTemp(fixed)
		return fmt.Errorf("repair of the stored HEVC headers: %w", err)
	}
	return nil
}

// streamFacts is what the check compares of one stream.
type streamFacts struct {
	Type, Codec, Lang   string
	Width, Height       int
	Transfer, Primaries string
	PixFmt              string
	BitDepth            int // bits_per_raw_sample, 0 when not given
	Mastering           bool
	DolbyVision         bool // a Dolby Vision configuration record
	Channels            int  // of an audio stream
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

// probeSource is Probe of the job's source, with the limit of the check's
// probes. One that took that long has failed even if it answered: its look at
// the HDR metadata, whose failure it passes over, may be what hung.
func (w *Worker) probeSource(ctx context.Context, path string) (media.ProbeResult, error) {
	limited, cancel := context.WithTimeoutCause(ctx, w.stall, errProbeStalled)
	defer cancel()
	pr, err := w.Probe(limited, path)
	if context.Cause(limited) == errProbeStalled {
		err = fmt.Errorf("ffprobe %s: %w (%v)", filepath.Base(path), errProbeStalled, w.stall)
	}
	return pr, err
}

// probeOutput runs one ffprobe of the check at the lowest priority. One that
// runs for w.stall is killed.
func (w *Worker) probeOutput(ctx context.Context, args []string) ([]byte, error) {
	limited, cancel := context.WithTimeoutCause(ctx, w.stall, errProbeStalled)
	defer cancel()
	cmd := w.Command(limited, w.FFprobe, args...)
	media.LowPriority(cmd)
	b, err := cmd.Output()
	if err != nil && context.Cause(limited) == errProbeStalled {
		err = fmt.Errorf("%w (%v): %v", errProbeStalled, w.stall, err)
	}
	return b, err
}

// inspect probes path for the check.
func (w *Worker) inspect(ctx context.Context, path string) (fileFacts, error) {
	opts, in, err := media.InputArgs(path)
	if err != nil {
		return fileFacts{}, err
	}
	args := append(append([]string{"-v", "error"}, opts...), "-print_format", "json", "-show_format", "-show_streams", in)
	b, err := w.probeOutput(ctx, args)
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
			Width     int               `json:"width"`
			Height    int               `json:"height"`
			Transfer  string            `json:"color_transfer"`
			Primaries string            `json:"color_primaries"`
			PixFmt    string            `json:"pix_fmt"`
			RawBits   string            `json:"bits_per_raw_sample"`
			Channels  int               `json:"channels"`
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
		sf := streamFacts{Type: s.Type, Codec: s.Codec, Lang: normLang(lang), Width: s.Width, Height: s.Height, Transfer: s.Transfer,
			Primaries: s.Primaries, PixFmt: s.PixFmt, Channels: s.Channels}
		sf.BitDepth, _ = strconv.Atoi(s.RawBits)
		for _, d := range s.SideData {
			switch d.Type {
			case "Mastering display metadata":
				sf.Mastering = true
			case "DOVI configuration record":
				sf.DolbyVision = true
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
	b, err := w.probeOutput(ctx, args)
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
// a verdict on the file, remembered: not worth it, a stretch bigger than the
// source's by more than sceneTolerancePct, under the floors; failed: not the
// source) for reason. An encoded picture (pc not nil) must also decode at the
// size it declares, have no 30 s stretch bigger than the source's by more
// than sceneTolerancePct (verifyScenes; the saving check above comes first,
// so only a result that saves enough as a whole gets the tolerance) and meet
// the floors on the probe windows (verifyPicture).
// The decodes stand still while hold says so. Each check done is a step of
// steps (verifySteps; nil: none counted).
func (w *Worker) verify(ctx context.Context, hold func() bool, src, tmp string, srcSize int64, pr media.ProbeResult, d Decision,
	kind string, minSavingPct int, manual bool, pc *pictureCheck, steps *phaseSteps) (state, reason, detail string) {
	fi, err := os.Stat(tmp)
	if err != nil {
		return StateFailed, reasonVerify, err.Error()
	}
	// a result that saves nothing is never worth it, not even by hand
	enough := worth(fi.Size(), srcSize, minSavingPct)
	if d.AudioOnly {
		enough = slimWorth(srcSize-fi.Size(), srcSize, minSavingPct)
	}
	if fi.Size() >= srcSize || !manual && !enough {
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
	steps.step()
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
		if pc != nil && !d.AudioOnly {
			if err := w.verifyDecodedSize(ctx, hold, tmp, encodedIndex(pr, d), b, pr, d); err != nil {
				return failed("%v", err)
			}
			// two packet scans: ahead of the decodes and the full-file
			// timestamps, so a stretch bigger than the source's costs little
			if st, r, det := w.verifyScenes(ctx, hold, src, tmp, pr, d, pc, fi.Size(), srcSize); st != "" {
				return st, r, det
			}
			steps.step()
		}
	}
	// the result must decode where a player seeks: the start, the middle
	// and the end
	for _, frac := range [verifyDecodes]float64{.1, .5, .9} {
		if err := w.decodeCheck(ctx, hold, tmp, b.dur*frac); err != nil {
			return failed("decode at %.0f%%: %v", frac*100, err)
		}
		steps.step()
	}
	// the whole file's timestamps, last: it reads the file through; a
	// picture that was copied keeps the source's
	if kind != "audio" && !d.AudioOnly {
		if st, r, det := w.verifyTimestamps(ctx, hold, src, tmp, a, pr, d); st != "" {
			return st, r, det
		}
		steps.step()
	}
	// the likeness last: it decodes the probe windows of both files
	if pc != nil && kind != "audio" && !d.AudioOnly {
		return w.verifyPicture(ctx, hold, src, tmp, pr, d, pc, steps)
	}
	return "", "", ""
}

// verifyDecodes is how many points verify decodes the result at.
const verifyDecodes = 3

// verifySteps are the steps of the verify stage of a job of kind encoded as
// d says, pc its picture check (nil: none), as run and verify take them: the
// header repair, the look at both files' streams, the decoded size with the
// stretches, each decode, the timestamps, each probe window measured.
func (w *Worker) verifySteps(jobID int64, kind string, d Decision, pc *pictureCheck) *phaseSteps {
	total := 1 + verifyDecodes // the streams, the decodes
	if kind != "audio" && !d.AudioOnly {
		total += 2 // the header repair, the timestamps
		if pc != nil {
			wins := len(pc.windows)
			if wins == 0 {
				wins = len(pc.report.ProbeWindows)
			}
			total += 1 + wins // the size and the stretches, the likeness
		}
	}
	return &phaseSteps{w: w, job: jobID, phase: PhaseVerify, total: total}
}

// pictureCheck is what verify holds an encoded picture to: the source's
// 10 s windows (all) and the probe windows (windows) of the choice it was
// encoded at, and the probes' report (report), whose figures the result's
// measurement replaces in result. A choice reused from a run before comes
// with neither list: verifyScenes takes its windows from
// report.ProbeWindows and counts the source's packets again. got is the
// result's 10 s windows, set by verifyScenes.
type pictureCheck struct {
	jobID             int64
	tier              string
	all, windows, got []media.QWindow
	report            QualityReport
	result            *QualityReport
	// sceneOver is how much the stretch that grew the most is bigger than
	// the source's (a fraction; 0: none grew), sceneNote its detail, for a
	// result that passed within sceneTolerancePct; set by verifyScenes.
	sceneOver float64
	sceneNote string
}

// verifyDecodedSize checks that the first decoded frame of the encode's main
// video (stream, an index of tmp) is the size the stream declares (b's facts,
// whose height verifyVideo held to the one asked for) and the size the
// encode was asked for, the encoder's padding cropped. The header repair
// (fixHeaders) looks at it only when it rebuilds the stored headers; an
// encode it leaves alone (libx265, sets that match) is seen here.
func (w *Worker) verifyDecodedSize(ctx context.Context, hold func() bool, tmp string, stream int, b fileFacts, pr media.ProbeResult, d Decision) error {
	wantW, wantH := intendedSize(pr, d)
	cw, ch, err := w.decodedSize(ctx, hold, tmp, strconv.Itoa(stream))
	if err != nil {
		return fmt.Errorf("decoded size: %w", err)
	}
	if stream >= 0 && stream < len(b.streams) {
		if s := b.streams[stream]; s.Width > 0 && s.Height > 0 && (cw != s.Width || ch != s.Height) {
			return fmt.Errorf("the picture decodes at %dx%d, the stream declares %dx%d", cw, ch, s.Width, s.Height)
		}
	}
	if cw != wantW || ch != wantH {
		return fmt.Errorf("the picture decodes at %dx%d, want %dx%d", cw, ch, wantW, wantH)
	}
	return nil
}

// What "no scene of the result is much bigger than the source's" is measured
// by: sceneSpan neighbouring 10 s windows (a stretch sliding by one window),
// the result's bytes in them against the source's, with sizeSlack bytes and
// sceneTolerancePct percent of the source's to spare. A sum over a few
// windows is not moved by a keyframe the encoder put a frame to the other
// side of a window's edge than the source has it. A window whose source bytes
// are under quietWindow (black, a fade, a still) is left out of both sums: an
// encoder spends more than a nearly empty source does there, and its growth
// costs nothing.
//
// sceneTolerancePct: a stretch may grow by this much. The probes sample a
// few windows of the film, not every scene, so a stretch none of them saw
// can come out bigger than the source's at the parameter whose probes all
// met the tier's floor; that floor still holds where it was measured, and
// the whole result has already passed the saving check (verify refuses a
// result that saves too little before it looks at the stretches). Refusing
// such a file after a full encode threw away a result that was smaller as a
// whole (+11.8 % on one stretch); a stretch past the tolerance is still a
// sign the parameter starves the encoder there, and stays a skip. The probe
// windows are held to the same room (windowFits): a value whose probe grows
// past it would be thrown away here after its full encode.
//
// sceneFree: a stretch that grew by less than this is within the tolerance
// whatever the percent. End titles of 100 kbit/s that came out 65 KB bigger
// (+18.8 %) threw away an encode that saved 1.4 GB.
const (
	sceneSpan         = 3
	sceneTolerancePct = 15
	sceneFree         = 1 << 20
	quietWindow       = 64 << 10
)

// sceneCheck is what scenesOver found: over, the stretches bigger than the
// source's beyond what is spared (sizeSlack, sceneTolerancePct, sceneFree); grew,
// those bigger than the source's by more than sizeSlack, within the
// tolerance or not. worst is the index of the stretch that grew the most
// against the source's, of the ones over the tolerance when there are any
// (-1: none grew), span and srcSpan its sums, maxOver its growth as a
// fraction of srcSpan.
type sceneCheck struct {
	over, grew    int
	worst         int
	span, srcSpan int64
	maxOver       float64
}

// scenesOver holds the stretches of sceneSpan windows of got (the result)
// to the same ones of src. The two lists are of the same file length
// (ParseVideoPackets with one duration); with fewer windows than a stretch
// the whole file is one.
func scenesOver(src, got []media.QWindow) sceneCheck {
	c := sceneCheck{worst: -1}
	n := min(len(src), len(got))
	width := min(sceneSpan, n)
	for i := 0; i+width <= n && width > 0; i++ {
		var a, b int64
		for k := i; k < i+width; k++ {
			if src[k].Bytes < quietWindow {
				continue
			}
			a += src[k].Bytes
			b += got[k].Bytes
		}
		if b <= a+sizeSlack {
			continue
		}
		c.grew++
		isOver := b > a+max(sizeSlack+a*sceneTolerancePct/100, sceneFree)
		// a > 0: b grew past the slack, so a window that counts is in it
		f := float64(b-a) / float64(a)
		// once a stretch is over the tolerance, worst is one of those: a
		// small stretch can grow more in percent and still be within it,
		// as the slack is a larger part of it
		switch {
		case isOver && c.over == 0, c.worst < 0, isOver == (c.over > 0) && f > c.maxOver:
			c.worst, c.span, c.srcSpan, c.maxOver = i, b, a, f
		}
		if isOver {
			c.over++
		}
	}
	return c
}

// verifyScenes holds the encoded picture tmp to the source by its 30 s
// stretches (scenesOver): none may be bigger than the source's same one by
// more than sceneTolerancePct. It counts the result's packets (pc.got) and,
// for a choice reused from a run before, the source's (pc.all) and takes its
// probe windows from the report (pc.windows), for verifyPicture. A stretch
// past the tolerance is a verdict on the file, not a breakage: it ends as a
// remembered skip (reasonSceneOverSource). A stretch that grew within it
// passes, its growth kept in pc (sceneOver, sceneNote) for the report and the
// detail of a later skip or failure, and logged. Either detail names the largest growth: the stretch's start and
// bytes against the source's, and the result's size (size, of srcSize) and
// its video bytes, so the tolerance can be judged from the nights' data.
func (w *Worker) verifyScenes(ctx context.Context, hold func() bool, src, tmp string, pr media.ProbeResult, d Decision,
	pc *pictureCheck, size, srcSize int64) (string, string, string) {
	failed := func(format string, args ...any) (string, string, string) {
		return StateFailed, reasonVerify, fmt.Sprintf(format, args...)
	}
	v, dur := *pr.Video, pr.DurationMs
	if len(pc.windows) == 0 {
		// a choice made by a run before: the windows its probes measured
		// (their lift refs are by them), the source's packets counted again
		pc.windows = pc.report.ProbeWindows
		if len(pc.windows) == 0 {
			return failed("the choice of the probes before keeps no windows")
		}
		var err error
		if pc.all, err = w.packetWindows(ctx, hold, src, v.Index, dur, nil); err != nil {
			return failed("the source's windows: %v", err)
		}
	}
	got, err := w.packetWindows(ctx, hold, tmp, encodedIndex(pr, d), dur, nil)
	if err != nil {
		return failed("%v", err)
	}
	pc.got = got
	c := scenesOver(pc.all, got)
	if c.grew == 0 {
		return "", "", ""
	}
	var video int64
	for _, g := range got {
		video += g.Bytes
	}
	pc.sceneOver = c.maxOver
	if c.over > 0 {
		det := fmt.Sprintf("%d stretches of %d s are bigger than the source's by more than %d %%, the largest from %d s: %d bytes, the source's %d (+%.1f %%); the result is %d bytes (video %d), the source %d (%.1f %%)",
			c.over, sceneSpan*10, sceneTolerancePct, pc.all[c.worst].StartMs/1000, c.span, c.srcSpan, c.maxOver*100, size, video, srcSize, float64(size)*100/float64(max(srcSize, 1)))
		w.Log.Info("optimize: a stretch of the result is bigger than the source's", "job", pc.jobID, "detail", det)
		return StateSkipped, reasonSceneOverSource, det
	}
	pc.sceneNote = fmt.Sprintf("%d stretches of %d s are bigger than the source's within the %d %% allowed, the largest from %d s: %d bytes, the source's %d (+%.1f %%); the result is %d bytes (video %d), the source %d (%.1f %%)",
		c.grew, sceneSpan*10, sceneTolerancePct, pc.all[c.worst].StartMs/1000, c.span, c.srcSpan, c.maxOver*100, size, video, srcSize, float64(size)*100/float64(max(srcSize, 1)))
	w.Log.Info("optimize: a stretch of the result grew within the tolerance", "job", pc.jobID, "detail", pc.sceneNote)
	return "", "", ""
}

// verifyPicture holds the encoded picture tmp to the choice it was encoded
// at (pc), after verifyScenes. The probe windows, measured on it
// at their own times against the source (from between the two frames around
// their start, seekMs, as the probes), must each meet the
// floors of the tier, the lift on the dark ones (reasonQuality). The
// measurement's report goes to pc.result, the probes' encoder, crop and
// sizes kept in it. The measurement logs go to a folder of the job in the
// worker's temp folder, removed at the end.
func (w *Worker) verifyPicture(ctx context.Context, hold func() bool, src, tmp string, pr media.ProbeResult, d Decision,
	pc *pictureCheck, steps *phaseSteps) (string, string, string) {
	failed := func(format string, args ...any) (string, string, string) {
		return StateFailed, reasonVerify, fmt.Sprintf(format, args...)
	}
	v := *pr.Video
	stream := encodedIndex(pr, d)
	windows, got := pc.windows, pc.got
	if len(windows) == 0 {
		return failed("no probe windows to measure the result at")
	}

	if err := os.MkdirAll(w.tmpRoot(), 0o755); err != nil {
		return failed("%v", err)
	}
	stats, err := os.MkdirTemp(w.tmpRoot(), statsPrefix+strconv.FormatInt(pc.jobID, 10)+"-")
	if err != nil {
		return failed("%v", err)
	}
	defer os.RemoveAll(stats)
	outW, outH := intendedSize(pr, d)
	has := w.filters(ctx)
	// the windows side by side at the job's pace; the report is in their
	// order, the failure the first window's that failed
	probes := make([]ProbeResult, len(windows))
	err = eachWindow(w.windowPar(pc.jobID), len(windows), func(n int) (ProbeResult, error) {
		win := windows[n]
		// both files from between two frames, as the probes
		at := seekMs(v, win.StartMs)
		score, err := w.measure(ctx, hold, media.MeasureSpec{Ref: src, RefStartMs: at, DurMs: win.DurMs, RefStream: v.Index,
			Dist: tmp, DistStartMs: at, DistStream: stream, OutW: outW, OutH: outH, Downscale: outH < v.Height,
			Lift: win.Kind == media.QKindDark, XPSNR: has.xpsnr, VMAF: has.vmaf, StatsDir: filepath.Join(stats, strconv.Itoa(n))})
		if err != nil {
			return ProbeResult{}, fmt.Errorf("measure the result at %d ms: %v", win.StartMs, err)
		}
		var b int64
		for _, g := range got {
			if g.StartMs == win.StartMs {
				b = g.Bytes
			}
		}
		return ProbeResult{W: win, Bytes: b, Score: score}, nil
	}, func(n int, r ProbeResult) {
		probes[n] = r
		steps.step()
	})
	if err != nil {
		return failed("%v", err)
	}
	r := Report(pc.tier, pc.report.Mode, pc.report.Value, probes)
	r.Encoder, r.CropRight, r.CropBottom, r.MaxRate = pc.report.Encoder, pc.report.CropRight, pc.report.CropBottom, pc.report.MaxRate
	r.SrcVideoBytes, r.RestAfter, r.LiftRefs, r.BestRefs, r.ProbeWindows = pc.report.SrcVideoBytes, pc.report.RestAfter, pc.report.LiftRefs, pc.report.BestRefs, pc.report.ProbeWindows
	r.MaxSceneOver = pc.sceneOver
	pc.result = &r
	w.Log.Info("optimize: the result measured", "job", pc.jobID, "windows", len(probes), "ssim", r.SSIM, "worst", r.WorstSSIM,
		"p5", r.WorstP5, "lift", r.WorstLift)
	// the dark windows are held to the lift refs the probes measured
	// and every window to its best (BestRefs; none in a report made before them)
	if quality, _ := floorFor(pc.tier).withBest(pc.report.BestRefs).judge(probes, pc.report.LiftRefs); !quality {
		f := floorFor(pc.tier)
		// a verdict on the file, as a stretch bigger than the source's:
		// remembered, not offered to «retry all»
		return StateSkipped, reasonQuality, fmt.Sprintf("under the %s floor (mean SSIM %.3f; every window SSIM %.3f, p5 %.3f, lift %.3f or the window's best less %.3f, each less %.3f): mean SSIM %.4f, worst SSIM %.4f at %d s, worst p5 %.4f, worst lift %.4f",
			r.Tier, f.SSIM, f.SSIM, f.SSIMP5, f.Lift, f.LiftDelta, f.Slack, r.SSIM, r.WorstSSIM, r.WorstAtMs/1000, r.WorstP5, r.WorstLift)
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
// the same order but the data ones (which the command leaves out) and the
// audio tracks the audio rule drops, each of the same type and language;
// the main one HEVC at the height asked for, with the source's HDR, or for
// an audio-only job the source's picture as it was (Dolby Vision too); each
// audio track the rule encodes E-AC-3 of at most 5.1, each other one the
// source's codec.
func (w *Worker) verifyVideo(ctx context.Context, tmp string, a, b fileFacts, pr media.ProbeResult, d Decision) (string, string, string) {
	failed := func(format string, args ...any) (string, string, string) {
		return StateFailed, reasonVerify, fmt.Sprintf(format, args...)
	}
	actions := map[int]string{}
	for _, pl := range d.Audio {
		actions[pl.Index] = pl.Action
	}
	var want []streamFacts
	var wantAction []string
	var src []int // the source index of each stream of want
	langs := statedLangs(pr)
	mainOut := -1
	for i, s := range a.streams {
		if s.Type == "data" || actions[i] == media.AudioDrop {
			continue
		}
		if i == pr.Video.Index {
			mainOut = len(want)
		}
		want = append(want, s)
		wantAction = append(wantAction, actions[i])
		src = append(src, i)
	}
	if len(b.streams) != len(want) || mainOut < 0 {
		return failed("%d streams, want %d", len(b.streams), len(want))
	}
	for i, s := range want {
		lang := s.Lang
		if l, ok := langs[src[i]]; ok {
			lang = l // stated: written on the output
		}
		if b.streams[i].Type != s.Type || b.streams[i].Lang != lang {
			return failed("stream %d: %s/%q, source %s/%q", i, b.streams[i].Type, b.streams[i].Lang, s.Type, lang)
		}
		if s.Type != "audio" {
			continue
		}
		got := b.streams[i]
		if wantAction[i] == media.AudioEncode {
			if got.Codec != "eac3" || got.Channels < 1 || got.Channels > slimMaxChannels {
				return failed("audio stream %d: %s %d ch, want eac3 of at most %d", i, got.Codec, got.Channels, slimMaxChannels)
			}
		} else if got.Codec != s.Codec {
			return failed("audio stream %d: %s, source %s copied", i, got.Codec, s.Codec)
		}
	}
	v, sv := b.streams[mainOut], want[mainOut]
	if d.AudioOnly {
		if v.Codec != sv.Codec || v.Height != sv.Height || v.PixFmt != sv.PixFmt {
			return failed("video %s %dp %s, source %s %dp %s copied", v.Codec, v.Height, v.PixFmt, sv.Codec, sv.Height, sv.PixFmt)
		}
		if sv.DolbyVision && !v.DolbyVision {
			return StateFailed, reasonHDRLost, "the Dolby Vision configuration of the copied picture is lost"
		}
		if sv.Mastering && !v.Mastering {
			return StateFailed, reasonHDRLost, "the mastering metadata of the copied picture is lost"
		}
		return "", "", ""
	}
	wantH := pr.Video.Height
	if d.OutHeight < wantH {
		wantH = d.OutHeight &^ 1
	}
	if v.Codec != "hevc" || v.Height != wantH {
		return failed("video %s %dp, want hevc %dp", v.Codec, v.Height, wantH)
	}
	// the stored parameter sets are the stream's own (fixHeaders)
	if h, err := w.hevcHeaders(ctx, tmp, mainOut); err != nil {
		return failed("stored HEVC headers: %v", err)
	} else if h.InBand && !h.Match {
		return failed("stored HEVC headers differ from the stream's")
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

// verifyTimestamps checks that the encode's video frames each have a
// timestamp of their own. A decode shows nothing of it: the frames are all
// there, and a player draws two of them at the same instant or drops one,
// which looks like stutter. It is what an encoder whose time base is coarser
// than the frames' spacing does to a source that runs faster than its
// nominal frame rate in places (a cut of 23.976 and 29.97 parts): the
// frames share a tick. The source is looked at only when the encode has
// such frames, to tell what the encode did from what the source had (a
// damaged file keeps its flaws through a copy of its timestamps).
func (w *Worker) verifyTimestamps(ctx context.Context, hold func() bool, src, tmp string, a fileFacts, pr media.ProbeResult, d Decision) (string, string, string) {
	failed := func(format string, args ...any) (string, string, string) {
		return StateFailed, reasonVerify, fmt.Sprintf(format, args...)
	}
	main := mainOutIndex(a, pr.Video.Index, d.dropped())
	if main < 0 {
		return failed("no main video stream to look at")
	}
	n, frames, err := w.ptsCollisions(ctx, hold, tmp, main)
	if err != nil {
		return failed("timestamps: %v", err)
	}
	if n == 0 {
		return "", "", ""
	}
	had, _, err := w.ptsCollisions(ctx, hold, src, pr.Video.Index)
	if err != nil {
		return failed("timestamps of the source: %v", err)
	}
	if n <= had {
		return "", "", ""
	}
	had0 := "none"
	if had > 0 {
		had0 = strconv.Itoa(had)
	}
	return failed("%d of %d video frames share a timestamp with another one (the source has %s)", n, frames, had0)
}

// mainOutIndex is the index, in the encode, of the stream of the source's
// facts a at index in: the command leaves the data streams and the dropped
// audio tracks (by index) out, so the ones before it do not count. -1 when
// a has no such stream.
func mainOutIndex(a fileFacts, in int, dropped map[int]bool) int {
	n := 0
	for i, s := range a.streams {
		left := s.Type == "data" || dropped[i]
		if i == in {
			if left {
				return -1
			}
			return n
		}
		if !left {
			n++
		}
	}
	return -1
}

// scanStalls is how many times stall the scan of a whole file may run: it
// reads the file through, which a probe of its headers does not.
const scanStalls = 6

// ptsCollisions reads the presentation timestamps of the packets of stream
// (the file's ffprobe index) and returns how many of them have the pts of
// another packet, among frames packets with one. The scan reads the whole
// file at the lowest priority and stands still while hold says so.
func (w *Worker) ptsCollisions(ctx context.Context, hold func() bool, path string, stream int) (collisions, frames int, err error) {
	opts, in, err := media.InputArgs(path)
	if err != nil {
		return 0, 0, err
	}
	args := append([]string{"-v", "error"}, opts...)
	args = append(args, "-select_streams", strconv.Itoa(stream), "-show_entries", "packet=pts", "-of", "csv=p=0", in)
	cmd := w.Command(ctx, w.FFprobe, args...)
	media.LowPriority(cmd)
	var out bytes.Buffer
	var stderr tailBuffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := media.RunYieldingLimit(cmd, hold, w.poll, scanStalls*w.stall); err != nil {
		return 0, 0, fmt.Errorf("ffprobe %s: %v: %s", filepath.Base(path), err, stderr.String())
	}
	collisions, frames = countCollisions(out.Bytes())
	return collisions, frames, nil
}

// countCollisions counts, in ffprobe's one-pts-a-line output (in decode
// order, so a B-frame's pts is out of order and still its own), the lines
// whose pts an earlier line had: a pts that is not a number ("N/A") is no
// frame. frames is the lines that are.
func countCollisions(out []byte) (collisions, frames int) {
	var pts []int64
	for _, line := range strings.Split(string(out), "\n") {
		if n, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64); err == nil {
			pts = append(pts, n)
		}
	}
	slices.Sort(pts)
	for i := 1; i < len(pts); i++ {
		if pts[i] == pts[i-1] {
			collisions++
		}
	}
	return collisions, len(pts)
}

// nullMuxerDTS is the one stderr line a sound file may give the decode
// check: the null muxer's complaint that frame timestamps repeat. It comes
// when frames are closer together than the stream's declared rate (a file
// whose rate changes midway, a variable-rate web release), whose
// timestamps then round to the same tick of the muxer's time base. The
// muxer only counts; the frames decoded (TestDecodeCheckIgnoresNullMuxerDTS).
var nullMuxerDTS = regexp.MustCompile(`^\[null @ 0x[0-9a-f]+\] Application provided invalid, non monotonically increasing dts to muxer in stream \d+: -?\d+ >= -?\d+$`)

// decodeCheck decodes two seconds of path from at (seconds): an error
// message is a broken file (the null muxer's dts lines aside:
// nullMuxerDTS), and so is a decode that runs for w.stall.
func (w *Worker) decodeCheck(ctx context.Context, hold func() bool, path string, at float64) error {
	opts, in, err := media.InputArgs(path)
	if err != nil {
		return err
	}
	// repeat: every line as it is. Without it a run of the same dts line comes
	// as "Last message repeated N times", which the filter cannot tell from a
	// repeated decode error
	args := append([]string{"-hide_banner", "-v", "repeat+error", "-nostdin", "-ss", strconv.FormatFloat(at, 'f', 3, 64), "-t", "2"}, opts...)
	args = append(args, "-i", in, "-f", "null", "-")
	cmd := w.Command(ctx, w.FFmpeg, args...)
	media.LowPriority(cmd)
	// the dts lines are dropped as they come: a run of them must not push
	// a real error out of the tail kept
	var stderr tailBuffer
	lines := &lineFilter{keep: func(l string) bool { return !nullMuxerDTS.MatchString(strings.TrimSpace(l)) }, dst: &stderr}
	cmd.Stderr = lines
	err = media.RunYieldingLimit(cmd, hold, w.poll, w.stall)
	lines.Flush()
	if err != nil {
		return fmt.Errorf("%v: %s", err, stderr.String())
	}
	if s := stderr.String(); s != "" {
		return errors.New(s)
	}
	return nil
}

// lineFilter passes to dst the whole lines keep accepts; Flush passes the
// last one when it has no newline.
type lineFilter struct {
	keep    func(line string) bool
	dst     io.Writer
	partial []byte
}

func (f *lineFilter) Write(b []byte) (int, error) {
	f.partial = append(f.partial, b...)
	for {
		i := bytes.IndexByte(f.partial, '\n')
		if i < 0 {
			break
		}
		if line := f.partial[:i+1]; f.keep(string(line)) {
			f.dst.Write(line)
		}
		f.partial = f.partial[i+1:]
	}
	return len(b), nil
}

func (f *lineFilter) Flush() {
	if len(f.partial) > 0 && f.keep(string(f.partial)) {
		f.dst.Write(f.partial)
	}
	f.partial = nil
}

// swap puts the encode in the source's place. Under the service's swap
// lock (no Revert of the file meanwhile) the file is looked at once more,
// the job is marked swapping with every name it uses (Recover's map after
// a crash), and ReplaceFile moves the original aside and the encode in.
// The caller holds svc.swapMu.
func (w *Worker) swap(ctx context.Context, j Job, st Settings, pr media.ProbeResult, src, tmp, out, orig string) {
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
	// a language stated while the encode ran is not in it, and the original
	// it would replace is where it was stated: the job runs again. Looked at
	// once the job is marked swapping, from when no statement is taken
	// (voclean.ErrBusy)
	if changed, err := w.statedSince(ctx, j.FileID, pr); err != nil || changed {
		if err != nil {
			w.Log.Warn("optimize: stated languages", "job", j.ID, "err", err)
		}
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
