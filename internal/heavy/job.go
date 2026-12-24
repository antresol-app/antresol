// Package heavy is the server's one queue for the heavy background tasks:
// the workers that read or encode whole media files ask it for a turn before
// each unit of work. It decides which job runs, when a running one stands
// still, and keeps old files to the time window the admin set.
//
// A worker holds one Gate. For every unit it describes the work in a Job,
// takes a Turn right before the work and releases it right after, and wraps
// each full pass in Pass.
//
// The queue has a slot for each Resource, the CPU and the GPU, and runs one
// job on each at once: the optimizer's hardware encode on the GPU beside a
// voice-over cleanup on the CPU. Every job takes the slot of its Job.Uses and
// keeps it to its Release; all but the optimizer's GPU jobs use the CPU. A GPU
// job's work on the CPU (its probes' measurements, its checks of the result)
// takes the CPU's slot as well, for that time (Turn.CPU). One Scheduler with
// a slot per resource, not a Scheduler per resource: playback, a Viewer job,
// the window and «Run Now» are one set of facts for both, and a GPU job's
// claim on the CPU must rank against the CPU's bids as a job under way.
//
// No two jobs wait for each other's slots: a bid holds nothing; a turn holds
// its own slot from the grant and only then takes the CPU beside it (GPU
// before CPU, never the other way); and of two jobs of different classes the
// better one takes any slot it needs, the other standing still meanwhile.
package heavy

import (
	"cmp"
	"context"
	"errors"
	"os/exec"
	"slices"
	"time"

	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/schedule"
)

// Class is how soon a job is wanted: a smaller one goes first.
type Class int

const (
	// Viewer: a viewer needs it now (previews and voice-overs of the playing
	// title or the episode after it). It starts at once and goes on while
	// someone watches, with one thread then (Turn.OneThread).
	Viewer Class = iota + 1
	// Hurried: the task is under «Run Now». Any time, while someone watches
	// too (with one thread then), but one such job at a time, in the order the
	// tasks were pressed, and none beside a Viewer one.
	Hurried
	// Fresh: new files and requests. Any time nobody watches.
	Fresh
	// Backlog: the old library. Only in the window, nobody watching.
	Backlog
	// Rested: a Long job while the queue owes the others time. Any time nobody
	// watches, when no other job may run.
	Rested
)

const (
	// FreshFor: a file added this long ago or less is new.
	FreshFor = 48 * time.Hour
	// LongRest is the longest time a Long job's end puts the next ones last.
	LongRest = 2 * time.Hour
	// PlayingFor: a title is playing this long after its player's last report.
	PlayingFor = 2 * time.Minute
)

// The heavy tasks.
const (
	Trickplay   = "trickplay"
	Segments    = "segments"
	Loudness    = "loudness"
	Voclean     = "voclean"
	Vofit       = "vofit"
	Transcripts = "transcripts"
	Optimize    = "optimize"
)

// Tasks are all of them.
var Tasks = []string{Trickplay, Segments, Loudness, Voclean, Vofit, Transcripts, Optimize}

// Resource is what a job's work runs on; the queue has a slot of each.
type Resource int

const (
	// CPU is the zero value: every job but a GPU one.
	CPU Resource = iota
	// GPU: the optimizer's encodes with a hardware encoder.
	GPU
	resources = 2
)

// Job is one unit of a task's work as it asks for a turn.
type Job struct {
	Task string
	// Uses is the slot the job takes (the zero value CPU). A GPU job takes
	// the CPU's beside it for its work on the CPU (Turn.CPU).
	Uses  Resource
	Item  int64     // library item of the file (0 none)
	Added time.Time // the file's COALESCE(files.added_at, items.added_at)
	// Asked: a person asked for the work (zero: nobody). A request derived
	// from watch progress passes Recent(at, now): it lapses with age.
	Asked time.Time
	Bulk  bool // part of a whole-library request: backlog however new
	// Window, when set, is the window the job waits for as old work, in
	// place of the shared one: a task that has a setting of its own for when
	// its library work runs (mode now: any time nobody watches). The job's
	// class is what it was; only the wait for a window and the window's end
	// follow it.
	Window *schedule.Schedule
	// Yields: the job stands still while someone watches even as class Viewer
	// or Hurried, and goes on from there after (the one video encoder:
	// compression; the speech model of voclean).
	Yields bool
	// Long: the job takes hours (the speech model of voclean). When one ends,
	// the task's Long jobs go last for as long as it ran (LongRest at most):
	// asked for with the whole library they are all new work, and one after
	// another would keep the backlog's short reads out of every window. As
	// class Viewer or Hurried it goes as any other.
	Long bool
	// Need: a backlog job starts only if this much of the window is left
	// (0: any).
	Need time.Duration
	// Changed is polled while the job waits; true ends Acquire with ErrAgain.
	Changed func() bool
	// HoldFor: the job, once its turn has been held this long without a break,
	// is set aside (ErrPreempted) to bid again (0: it stands however long). For
	// short reads: a worker waiting on a held one starts nothing else, not
	// even new work of a better class, and better work of other tasks can hold
	// a backlog job for days.
	HoldFor time.Duration
	// Urgent is asked while the job's turn is held, and also while it runs as
	// Hurried: the task has viewer's work other than this job. True sets this
	// one aside (ErrPreempted). It reports only work the worker would really
	// bid next.
	Urgent func(ctx context.Context) bool
}

var (
	// ErrAgain: the worker's candidates changed while it waited; it reads
	// them again and bids anew.
	ErrAgain = errors.New("heavy: the work changed while it waited")
	// ErrPreempted is the cause of a turn's context when the job is set aside:
	// for the task's own viewer's work, for being held too long (Job.HoldFor),
	// or because it is the viewer's work or
	// under «Run Now», its ffmpeg may run with all threads and it would go on
	// beside playback: it starts again with one. Not a failure: the job is a
	// candidate again.
	ErrPreempted = errors.New("heavy: set aside for the viewer's work")
)

// Place is where a job stands in the queue's order.
type Place struct {
	Class Class
	Stamp time.Time // the later of the job's Added and Asked
}

// compare orders two places: the lower class first, inside a class the newest.
func (p Place) compare(o Place) int {
	return cmp.Or(cmp.Compare(p.Class, o.Class), o.Stamp.Compare(p.Stamp))
}

// Gate hands out turns. *Scheduler is the server's; Free is none.
type Gate interface {
	// Acquire blocks until the job may start.
	Acquire(ctx context.Context, j Job) (Turn, error)
	// Rank is the job's class now and its stamp, the later of Added and Asked.
	Rank(j Job) (Class, time.Time)
	// Ranks is Rank of many jobs, all from one look at the clock and at what
	// plays (Sort).
	Ranks(jobs []Job) []Place
	// Playing are the items playing now and the episodes after them.
	Playing() []int64
	// Window is when the backlog may run.
	Window() schedule.Schedule
	// Pass marks one full pass of a task; done ends the task's «Run Now».
	Pass(task string) (done func())
}

// Turn is one job's right to run.
type Turn interface {
	// Context is for this job only; it is cancelled with cause ErrPreempted
	// when the job is set aside.
	Context() context.Context
	// Class is the job's class now: it may change while held.
	Class() Class
	// OneThread reports that a command started now must use one thread: the
	// job is the viewer's or under «Run Now», and someone is watching. A
	// worker asks it right before it starts a command. After a false the
	// command may use all threads, and such a job that would go on while
	// someone is then playing something is set aside, to start again with one.
	OneThread() bool
	// Hold reports that the work must stand still now.
	Hold() bool
	// Wait blocks while Hold; an error when the context or the turn ended.
	Wait(ctx context.Context) error
	// Expired: a backlog job whose window is closed.
	Expired() bool
	// Release ends the turn. Every granted turn must be released: one that
	// never is holds the slot for every task.
	Release()
	// CPU is work of a GPU job on the CPU: hold is Hold for it, true while
	// the job may not use the CPU now (it takes the CPU's slot when it may,
	// as Hold takes the job's own), and done ends that work; the slot then
	// stays Settle with the task, as a released one does. A command started
	// before hold first says false waits for the CPU. On a CPU job's turn it
	// is the turn's own slot: hold is Hold, done does nothing.
	CPU() (hold func() bool, done func())
}

// uses is the job's slot; anything but GPU is the CPU.
func (j Job) uses() Resource {
	if j.Uses == GPU {
		return GPU
	}
	return CPU
}

// stamp is how new a job is: the later of Added and Asked.
func (j Job) stamp() time.Time {
	if j.Asked.After(j.Added) {
		return j.Asked
	}
	return j.Added
}

// ownClass is the class of a job by its own facts, as of now: it is not of
// what plays and nobody pressed «Run Now».
func (j Job) ownClass(now time.Time) Class {
	switch {
	case j.Bulk:
		return Backlog
	case !j.Asked.IsZero(), !j.Added.IsZero() && now.Sub(j.Added) < FreshFor:
		return Fresh
	}
	return Backlog
}

// Sort puts list in the queue's order, the class ascending and then the newest
// first; equals keep their places. Workers order their candidates with it and
// bid the first one. job is what an element asks the queue: it is asked once
// for each, and all are ranked at once (whole libraries are sorted). The
// places are those of the elements in their new order.
func Sort[T any](g Gate, list []T, job func(T) Job) []Place {
	places, _ := sortByBest(g, list, func(v T) []Job { return []Job{job(v)} })
	return places
}

// SortBest is Sort for elements of several jobs each (at least one): an
// element stands where the best of its jobs does. It returns those jobs, in
// the list's new order.
func SortBest[T any](g Gate, list []T, jobs func(T) []Job) []Job {
	_, best := sortByBest(g, list, jobs)
	return best
}

func sortByBest[T any](g Gate, list []T, jobs func(T) []Job) ([]Place, []Job) {
	var all []Job
	ends := make([]int, len(list)) // where each element's jobs end in all
	for i, v := range list {
		all = append(all, jobs(v)...)
		ends[i] = len(all)
	}
	ranks := g.Ranks(all)
	type ranked struct {
		v    T
		best int // in all
	}
	order := make([]ranked, len(list))
	from := 0
	for i, v := range list {
		best := from
		for k := from + 1; k < ends[i]; k++ {
			if ranks[k].compare(ranks[best]) < 0 {
				best = k
			}
		}
		order[i], from = ranked{v, best}, ends[i]
	}
	slices.SortStableFunc(order, func(a, b ranked) int { return ranks[a.best].compare(ranks[b.best]) })
	places, best := make([]Place, len(order)), make([]Job, len(order))
	for i, r := range order {
		list[i], places[i], best[i] = r.v, ranks[r.best], all[r.best]
	}
	return places, best
}

// Recent is at while it is within FreshFor of now, else zero.
func Recent(at, now time.Time) time.Time {
	if at.IsZero() || now.Sub(at) >= FreshFor {
		return time.Time{}
	}
	return at
}

// Changed is a Job.Changed that is true on a kick, and once each time every
// has passed since this call or since the time last made it true. It serves
// one waiting job at a time.
func Changed(kick <-chan struct{}, every time.Duration) func() bool {
	began := time.Now()
	return func() bool {
		select {
		case <-kick:
			return true
		default:
		}
		if time.Since(began) < every {
			return false
		}
		began = time.Now()
		return true
	}
}

// Run runs an ffmpeg command of the turn's job: held stopped while the turn
// says so, killed once it has run longer than limit (0: no limit), and with
// one thread when the job runs beside someone watching (Turn.OneThread). The
// command is made with turn.Context and is already at low priority
// (media.LowPriority).
func Run(t Turn, cmd *exec.Cmd, every, limit time.Duration) error {
	if t.OneThread() {
		media.SingleThread(cmd)
	}
	return media.RunYieldingLimit(cmd, t.Hold, every, limit)
}

// Free is a Gate without a queue, for a worker that has none: every job
// starts at once and stands still while busy says someone watches (nil:
// never). There is no window.
func Free(busy func() bool) Gate { return free{busy} }

type free struct{ busy func() bool }

func (f free) Acquire(ctx context.Context, j Job) (Turn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	t := &freeTurn{busy: f.busy, class: j.ownClass(time.Now())}
	t.ctx, t.cancel = context.WithCancel(ctx)
	return t, nil
}

func (free) Rank(j Job) (Class, time.Time) { return j.ownClass(time.Now()), j.stamp() }
func (free) Playing() []int64              { return nil }
func (free) Ranks(jobs []Job) []Place {
	now := time.Now()
	out := make([]Place, len(jobs))
	for i, j := range jobs {
		out[i] = Place{j.ownClass(now), j.stamp()}
	}
	return out
}
func (free) Window() schedule.Schedule {
	return schedule.Schedule{Mode: "now", Windows: []schedule.Window{}}
}
func (free) Pass(string) func() { return func() {} }

// freePoll is how often a held turn of a Free gate looks again.
const freePoll = 100 * time.Millisecond

type freeTurn struct {
	busy   func() bool
	class  Class
	ctx    context.Context
	cancel context.CancelFunc
}

func (t *freeTurn) Context() context.Context { return t.ctx }
func (t *freeTurn) Class() Class             { return t.class }
func (t *freeTurn) OneThread() bool          { return false }
func (t *freeTurn) Hold() bool               { return t.busy != nil && t.busy() }
func (t *freeTurn) Expired() bool            { return false }
func (t *freeTurn) Release()                 { t.cancel() }

// CPU implements Turn: there is no slot.
func (t *freeTurn) CPU() (func() bool, func()) { return t.Hold, func() {} }

func (t *freeTurn) Wait(ctx context.Context) error {
	for {
		if err := t.ctx.Err(); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !t.Hold() {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-t.ctx.Done():
		case <-time.After(freePoll):
		}
	}
}
