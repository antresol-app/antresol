package heavy

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/schedule"
)

// Scheduler is the server's queue. Its rules:
//
//   - A Viewer job starts at once, beside whatever runs.
//   - Of the others one runs at a time, the slot's owner: new work before
//     old, inside a class the newest first. None runs while someone watches
//     or while a job of what plays runs, and old work starts only in the
//     window. A job that is the viewer's by «Run Now» alone holds none of
//     them back while nobody watches, and a slot it holds is free for them.
//   - A job under way is not interrupted by another of its class. New work
//     does take the slot from old work: the old job is held where it is and
//     goes on, before any other old job, once no new work wants the slot.
//   - A released slot stays Settle with its task, for the task's next job,
//     unless a job that ranks before the released one wants it.
//   - A Viewer job that may have started ffmpeg with all threads (it was not
//     the viewer's then, or nobody was watching) is set aside once someone is
//     playing something, to start again with one (a job that yields stands
//     still instead).
//
// The zero value with no Busy and no Players is ready to use.
type Scheduler struct {
	// Busy: the work stands still, someone watches or browses (nil: never).
	Busy func() bool
	// Watching: someone is playing something, page loads aside (nil: Busy).
	// Only playback sets a job aside or reads as «playback»: «Run Now» is
	// pressed on a page whose own loading is Busy, and a job it promotes
	// must not lose what it has done to that.
	Watching func() bool
	Players  *Players         // what plays now (nil: nothing)
	Now      func() time.Time // nil: time.Now
	// Poll is how often a waiting or held job looks again (0: 500 ms),
	// Settle how long a released slot stays with its task (0: 10 s),
	// UrgentEvery how often a held job's Urgent is asked at most (0: 10 s).
	Poll, Settle, UrgentEvery time.Duration

	mu     sync.Mutex
	window schedule.Schedule
	runNow map[string]bool // tasks under «Run Now»
	passes map[string]int  // passes under way, by task
	bids   []*bid          // jobs waiting in Acquire
	turns  []*turn         // jobs granted and not released
	slot   *turn           // the one job under way that is not the viewer's
	kept   reservation
	seq    uint64 // the order of the bids, between jobs that rank the same
}

// State is what a task does now, as «Tasks» shows it.
type State struct {
	// State: running, queued, window (waits for it), playback (stands while
	// someone watches), or empty: the task has no job here.
	State string `json:"state,omitempty"`
	// StartsAt is when the window opens next ("HH:MM", server time);
	// StartsDay its weekday (0 is Sunday) when that is over a day away.
	StartsAt  string `json:"startsAt,omitempty"`
	StartsDay *int   `json:"startsDay,omitempty"`
	Urgent    bool   `json:"urgent,omitempty"` // under «Run Now»
}

type bid struct {
	job Job
	seq uint64
}

type turn struct {
	s       *Scheduler
	job     Job
	seq     uint64
	granted time.Time // whether the file is new is judged as of then
	ctx     context.Context
	cancel  context.CancelCauseFunc
	// guarded by s.mu
	released bool
	asked    time.Time // the last Urgent
	// allThreads: the turn was granted as not the viewer's, or has answered
	// OneThread with false, so an ffmpeg it started may use all threads
	allThreads bool
}

// reservation keeps a released slot for the released job's task.
type reservation struct {
	job   Job
	until time.Time
}

// view is the world outside the queue at one moment. It is taken without the
// lock, so that Busy, Watching and Players are never called under it.
type view struct {
	now      time.Time
	busy     bool
	watching bool
	playing  []int64
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Scheduler) look() view {
	v := view{now: s.now(), busy: s.Busy != nil && s.Busy(), playing: s.Playing()}
	v.watching = v.busy
	if s.Watching != nil {
		v.watching = s.Watching()
	}
	return v
}

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// SetWindow sets when the backlog may run.
func (s *Scheduler) SetWindow(w schedule.Schedule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Windows = slices.Clone(w.Windows)
	s.window = w
}

// Window implements Gate; mode now until a window is set.
func (s *Scheduler) Window() schedule.Schedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.window
	if w.Mode == "" {
		w.Mode = "now"
	}
	w.Windows = append([]schedule.Window{}, w.Windows...)
	return w
}

// RunNow makes the task's jobs Viewer ones until Return or the end of its
// pass. A task with no pass under way has no job to hurry and the call is
// ignored: kept, it would send the next pass, whenever it comes, past the
// window and beside playback.
func (s *Scheduler) RunNow(task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.passes[task] == 0 {
		return
	}
	if s.runNow == nil {
		s.runNow = map[string]bool{}
	}
	s.runNow[task] = true
}

// Return ends the task's «Run Now».
func (s *Scheduler) Return(task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.runNow, task)
}

// Pass implements Gate: done ends the task's «Run Now» and its claim on the
// slot.
func (s *Scheduler) Pass(task string) (done func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.passes == nil {
		s.passes = map[string]int{}
	}
	s.passes[task]++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.passes[task]--
		delete(s.runNow, task)
		s.forgetLocked(task)
	})
}

func (s *Scheduler) forgetLocked(task string) {
	if s.kept.job.Task == task {
		s.kept = reservation{}
	}
}

// Playing implements Gate.
func (s *Scheduler) Playing() []int64 {
	if s.Players == nil {
		return nil
	}
	return s.Players.Items()
}

// Rank implements Gate.
func (s *Scheduler) Rank(j Job) (Class, time.Time) {
	p := s.Ranks([]Job{j})[0]
	return p.Class, p.Stamp
}

// Ranks implements Gate. It does not ask Busy: workers sort whole libraries
// with it.
func (s *Scheduler) Ranks(jobs []Job) []Place {
	v := view{now: s.now(), playing: s.Playing()}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Place, len(jobs))
	for i, j := range jobs {
		out[i] = Place{s.classLocked(j, v, v.now), j.stamp()}
	}
	return out
}

// plays: the job makes previews or voice-overs of what plays now, or of the
// episode after it.
func plays(j Job, v view) bool {
	switch j.Task {
	case Trickplay, Voclean, Vofit:
		return j.Item != 0 && slices.Contains(v.playing, j.Item)
	}
	return false
}

// classLocked is the job's class, the first rule that matches: «Run Now» of
// its task; previews and voice-overs of what plays; else the job's own facts,
// its file's age judged as of asOf.
func (s *Scheduler) classLocked(j Job, v view, asOf time.Time) Class {
	if s.runNow[j.Task] || plays(j, v) {
		return Viewer
	}
	return j.ownClass(asOf)
}

func (s *Scheduler) classOf(t *turn, v view) Class { return s.classLocked(t.job, v, t.granted) }

// goesFirst orders two jobs that want the slot: by rank, then the earlier
// bid.
func goesFirst(a Class, aj Job, aSeq uint64, b Class, bj Job, bSeq uint64) bool {
	as, bs := aj.stamp(), bj.stamp()
	if a == b && as.Equal(bs) {
		return aSeq < bSeq
	}
	return ranksBefore(a, as, b, bs)
}

// playingRunsLocked: a job of what plays is under way, so no other goes on.
// One that is the viewer's by «Run Now» alone holds none back: while someone
// watches the others stand anyway, and while nobody does they go on as ever.
func (s *Scheduler) playingRunsLocked(v view) bool {
	return slices.ContainsFunc(s.turns, func(t *turn) bool { return t.ctx.Err() == nil && plays(t.job, v) })
}

// keptFromLocked: the slot is reserved for another task and the job, of
// class c, does not rank before the one that released it.
func (s *Scheduler) keptFromLocked(j Job, c Class, v view) bool {
	k := s.kept
	return v.now.Before(k.until) && k.job.Task != j.Task &&
		!ranksBefore(c, j.stamp(), s.classLocked(k.job, v, v.now), k.job.stamp())
}

// slotOpenLocked: a job of class c may have the slot: it is free, its job is
// the viewer's by now (which needs none), or an old job holds it and this one
// is new.
func (s *Scheduler) slotOpenLocked(c Class, v view) bool {
	if s.slot == nil {
		return true
	}
	owner := s.classOf(s.slot, v)
	return owner == Viewer || c == Fresh && owner == Backlog
}

// waitingLocked are the jobs under way that stand without the slot (new work
// took it, or they started as the viewer's and are no longer). A set-aside
// one is on its way out and is not among them.
func (s *Scheduler) waitingLocked(v view) []*turn {
	var out []*turn
	for _, t := range s.turns {
		if t != s.slot && t.ctx.Err() == nil && s.classOf(t, v) != Viewer {
			out = append(out, t)
		}
	}
	return out
}

// grantableLocked: nothing but a job ahead of it keeps the bid waiting.
func (s *Scheduler) grantableLocked(b *bid, v view) bool {
	c := s.classLocked(b.job, v, v.now)
	if c == Viewer {
		return !b.job.Yields || !v.busy
	}
	if v.busy || s.playingRunsLocked(v) || !s.slotOpenLocked(c, v) || s.keptFromLocked(b.job, c, v) {
		return false
	}
	if c == Backlog && !fits(s.window, v.now, b.job.Need) {
		return false
	}
	// a job under way goes on before another of its class starts
	for _, t := range s.waitingLocked(v) {
		if s.classOf(t, v) <= c {
			return false
		}
	}
	return true
}

// nextLocked: the bid may be granted now. Viewer jobs do not wait for each
// other.
func (s *Scheduler) nextLocked(b *bid, v view) bool {
	if !s.grantableLocked(b, v) {
		return false
	}
	c := s.classLocked(b.job, v, v.now)
	if c == Viewer {
		return true
	}
	for _, o := range s.bids {
		if o != b && s.grantableLocked(o, v) &&
			goesFirst(s.classLocked(o.job, v, v.now), o.job, o.seq, c, b.job, b.seq) {
			return false
		}
	}
	return true
}

// mayTakeLocked: the job under way t, which does not own the slot, may take
// it now (nobody watches and no job of what plays runs).
func (s *Scheduler) mayTakeLocked(t *turn, v view) bool {
	c := s.classOf(t, v)
	if !s.slotOpenLocked(c, v) || s.keptFromLocked(t.job, c, v) {
		return false
	}
	for _, o := range s.waitingLocked(v) {
		if o != t && goesFirst(s.classOf(o, v), o.job, o.seq, c, t.job, t.seq) {
			return false
		}
	}
	for _, b := range s.bids {
		if s.classLocked(b.job, v, v.now) < c {
			return false
		}
	}
	return true
}

// newWorkWaitsLocked: new work is ready to take the slot from an old job.
func (s *Scheduler) newWorkWaitsLocked(v view) bool {
	for _, b := range s.bids {
		if s.classLocked(b.job, v, v.now) == Fresh && s.grantableLocked(b, v) {
			return true
		}
	}
	for _, t := range s.waitingLocked(v) {
		if s.classOf(t, v) == Fresh && s.mayTakeLocked(t, v) {
			return true
		}
	}
	return false
}

// heldLocked: the job under way must stand still. The window never holds one.
func (s *Scheduler) heldLocked(t *turn, v view) bool {
	c := s.classOf(t, v)
	switch {
	case c == Viewer:
		return t.job.Yields && v.busy
	case v.busy || s.playingRunsLocked(v):
		return true
	case s.slot == t:
		return c == Backlog && s.newWorkWaitsLocked(v)
	}
	return !s.mayTakeLocked(t, v)
}

// fits: old work that needs this much may start now.
func fits(w schedule.Schedule, now time.Time, need time.Duration) bool {
	if w.Mode != "windows" {
		return true
	}
	return w.Open(now) && w.Closes(now).Sub(now) >= need
}

// Acquire implements Gate: it blocks until the job may start, ctx ends, or
// the job's Changed says to look again (ErrAgain).
func (s *Scheduler) Acquire(ctx context.Context, j Job) (Turn, error) {
	s.mu.Lock()
	s.forgetLocked(j.Task) // the task's next job: the claim has done its work
	s.seq++
	b := &bid{job: j, seq: s.seq}
	s.bids = append(s.bids, b)
	s.mu.Unlock()
	defer s.drop(b)

	tick := time.NewTicker(orDefault(s.Poll, 500*time.Millisecond))
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if t := s.grant(ctx, b); t != nil {
			return t, nil
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
			if j.Changed != nil && j.Changed() {
				return nil, ErrAgain
			}
		}
	}
}

func (s *Scheduler) drop(b *bid) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bids = slices.DeleteFunc(s.bids, func(o *bid) bool { return o == b })
}

// grant starts the bid's job if it is its turn.
func (s *Scheduler) grant(ctx context.Context, b *bid) *turn {
	v := s.look()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.nextLocked(b, v) {
		return nil
	}
	t := &turn{s: s, job: b.job, seq: b.seq, granted: v.now}
	t.ctx, t.cancel = context.WithCancelCause(ctx)
	s.bids = slices.DeleteFunc(s.bids, func(o *bid) bool { return o == b })
	s.turns = append(s.turns, t)
	if s.classOf(t, v) != Viewer {
		s.slot = t
		t.allThreads = true
	}
	return t
}

// State is what the task does now. It changes nothing. A page load's short
// pause is not told: «Tasks» is itself such a page.
func (s *Scheduler) State(task string) State {
	v := s.look()
	v.busy = v.watching
	s.mu.Lock()
	defer s.mu.Unlock()
	st := State{Urgent: s.runNow[task]}
	standing := func() string {
		if v.busy {
			return "playback"
		}
		return "queued"
	}
	for _, t := range s.turns {
		if t.job.Task != task || t.ctx.Err() != nil {
			continue
		}
		if !s.heldLocked(t, v) {
			st.State = "running"
			return st
		}
		st.State = standing()
	}
	if st.State != "" {
		return st
	}
	var first *bid
	for _, b := range s.bids {
		if b.job.Task == task && (first == nil || goesFirst(s.classLocked(b.job, v, v.now), b.job, b.seq,
			s.classLocked(first.job, v, v.now), first.job, first.seq)) {
			first = b
		}
	}
	switch {
	case first == nil:
	case s.classLocked(first.job, v, v.now) == Backlog && !fits(s.window, v.now, first.job.Need):
		st.State = "window"
		if next := s.window.NextOpen(v.now); !next.IsZero() {
			st.StartsAt = next.Format("15:04")
			if next.Sub(v.now) > 24*time.Hour {
				day := int(next.Weekday())
				st.StartsDay = &day
			}
		}
	default:
		st.State = standing()
	}
	return st
}

func (t *turn) Context() context.Context { return t.ctx }

// Class implements Turn.
func (t *turn) Class() Class {
	v := t.s.look()
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	return t.s.classOf(t, v)
}

// OneThread implements Turn. A job of what plays is watched from the play's
// start, before the first media read: started with all threads then, it would
// only be set aside a moment later.
func (t *turn) OneThread() bool {
	v := t.s.look()
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	one := t.s.classOf(t, v) == Viewer && (v.watching || plays(t.job, v))
	if !one {
		t.allThreads = true
	}
	return one
}

func (t *turn) Expired() bool {
	v := t.s.look()
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	return t.s.classOf(t, v) == Backlog && !t.s.window.Open(v.now)
}

// Hold implements Turn. A job that may go on without the slot takes it here.
// While a job that is not the viewer's is held, its Urgent is asked now and
// then, and true sets the job aside. So is, at once, a viewer's job that may
// run with all threads while someone is playing something: it does not go on
// beside playback, and a viewer's file does not wait for it. A turn that ended
// is not held: its process must run to die.
func (t *turn) Hold() bool {
	s := t.s
	v := s.look()
	s.mu.Lock()
	if t.released || t.ctx.Err() != nil {
		s.mu.Unlock()
		return false
	}
	viewer := s.classOf(t, v) == Viewer
	if viewer && v.watching && t.allThreads && !t.job.Yields {
		s.mu.Unlock()
		t.cancel(ErrPreempted)
		return false
	}
	held := s.heldLocked(t, v)
	if !held && !viewer {
		s.slot = t
	}
	ask := held && !viewer && t.job.Urgent != nil && v.now.Sub(t.asked) >= orDefault(s.UrgentEvery, 10*time.Second)
	if ask {
		t.asked = v.now
	}
	s.mu.Unlock()
	if ask && t.job.Urgent(t.ctx) {
		t.cancel(ErrPreempted)
		return false
	}
	return held
}

// Wait implements Turn.
func (t *turn) Wait(ctx context.Context) error {
	for {
		held := t.Hold()
		if err := context.Cause(t.ctx); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !held {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-t.ctx.Done():
		case <-time.After(orDefault(t.s.Poll, 500*time.Millisecond)):
		}
	}
}

// Release implements Turn; more than once is allowed.
func (t *turn) Release() {
	s := t.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.released {
		return
	}
	t.released = true
	s.turns = slices.DeleteFunc(s.turns, func(o *turn) bool { return o == t })
	if s.slot == t {
		s.slot = nil
		s.kept = reservation{job: t.job, until: s.now().Add(orDefault(s.Settle, 10*time.Second))}
	}
	t.cancel(nil)
}
