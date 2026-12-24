package heavy

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/schedule"
)

// Scheduler is the server's queue. Its rules are of each slot, the CPU's and
// the GPU's, on its own (a job of one does not wait for a job of the other),
// but for playback and a Viewer job, which hold both:
//
//   - A Viewer job starts at once, beside whatever runs.
//   - Of the others one runs at a time, the slot's owner: «Run Now» before
//     new work before old, new and old work the newest first. None runs while
//     a Viewer job runs; new and old work stands while someone watches, and
//     old work starts only in the window. «Run Now» goes on while someone
//     watches, unless the job yields, and knows no window.
//   - Tasks under «Run Now» go one at a time, in the order they were pressed:
//     an earlier one keeps the later ones waiting while it has a job here, and
//     for Settle after the last one left. A task that is away longer (it waits
//     for a service, say) lets the next one run, and takes the turn back with
//     its next job. The end of its pass, or Return, gives the turn up at once.
//   - A job under way is not interrupted by another of its class. A better
//     class does take the slot: the job is held where it is and goes on,
//     before any other of its class, once nothing better wants the slot. So
//     does an earlier pressed «Run Now» from a later one.
//   - A released slot stays Settle with its task, for the task's next job,
//     unless a job that ranks before the released one wants it.
//   - After a job of hours (Job.Long) the others have as much time: until then
//     the next such job goes last, behind the old work too, and runs only when
//     nothing else may.
//   - A GPU job's work on the CPU (Turn.CPU) wants the CPU's slot as a job
//     under way: it takes it by these rules, and gives it back, Settle with
//     its task, when that work ends.
//   - A Viewer or «Run Now» job that may have started ffmpeg with all threads
//     (it was neither then, or nobody was watching) is set aside rather than
//     go on while someone is playing something, to start again with one (a job
//     that yields stands still instead).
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
	line   []string       // tasks under «Run Now», the first pressed first
	passes map[string]int // passes under way, by task
	bids   []*bid         // jobs waiting in Acquire
	turns  []*turn        // jobs granted and not released
	// slots are, by resource, the one job under way on it that is not the
	// viewer's
	slots [resources]*turn
	kept  [resources]reservation
	// left is until when a task whose job has just left a slot (released,
	// or to be read again) keeps its place in that slot's line
	left map[claim]time.Time
	seq  uint64 // the order of the bids, between jobs that rank the same
	// rest is until when Long jobs go last
	rest time.Time
}

// claim is a task's on a slot.
type claim struct {
	task string
	res  Resource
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
	res     Resource // its own slot
	seq     uint64
	granted time.Time // whether the file is new is judged as of then
	ctx     context.Context
	cancel  context.CancelCauseFunc
	// guarded by s.mu
	released bool
	cpu      int       // the works of a GPU job on the CPU under way (CPU)
	asked    time.Time // the last Urgent
	heldFrom time.Time // since when it is held (zero: it goes on)
	// allThreads: the turn was granted as new or old work, or has answered
	// OneThread with false, so an ffmpeg it started may use all threads
	allThreads bool
}

// wants: the turn works on the slot of r: its own, and the CPU's while a GPU
// job has work there.
func (t *turn) wants(r Resource) bool { return t.res == r || r == CPU && t.cpu > 0 }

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

// windowOf is the window the job's backlog waits for: its own when it has
// one, else the shared. The caller holds s.mu.
func (s *Scheduler) windowOf(j Job) schedule.Schedule {
	if j.Window != nil {
		return *j.Window
	}
	return s.window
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

// RunNow makes the task's jobs Hurried ones until Return or the end of its
// pass, and puts the task last in that line (a task already in it keeps its
// place). A task with no pass under way has no job to hurry and the call is
// ignored: kept, it would send the next pass, whenever it comes, past the
// window and beside playback.
func (s *Scheduler) RunNow(task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.passes[task] == 0 || slices.Contains(s.line, task) {
		return
	}
	s.line = append(s.line, task)
}

// Return ends the task's «Run Now». A job of it under way gives up the slot:
// it goes on when it is its turn by the schedule.
func (s *Scheduler) Return(task string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.line, task) {
		return
	}
	s.leaveLineLocked(task)
	for r, t := range s.slots {
		if t != nil && t.job.Task == task {
			s.slots[r] = nil
		}
	}
}

func (s *Scheduler) leaveLineLocked(task string) {
	s.line = slices.DeleteFunc(s.line, func(t string) bool { return t == task })
}

// Pass implements Gate: done ends the task's «Run Now» and its claims on the
// slot and on its place in line.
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
		s.leaveLineLocked(task)
		for r := range Resource(resources) {
			delete(s.left, claim{task, r})
			s.forgetLocked(task, r)
		}
	})
}

func (s *Scheduler) forgetLocked(task string, r Resource) {
	if s.kept[r].job.Task == task {
		s.kept[r] = reservation{}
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

// classLocked is the job's class, the first rule that matches: previews and
// voice-overs of what plays; «Run Now» of its task; else the job's own facts,
// its file's age judged as of asOf.
func (s *Scheduler) classLocked(j Job, v view, asOf time.Time) Class {
	switch {
	case plays(j, v):
		return Viewer
	case slices.Contains(s.line, j.Task):
		return Hurried
	case j.Long && v.now.Before(s.rest):
		return Rested
	}
	return j.ownClass(asOf)
}

func (s *Scheduler) classOf(t *turn, v view) Class { return s.classLocked(t.job, v, t.granted) }

// pressedBeforeLocked: of two tasks in line, a was pressed first.
func (s *Scheduler) pressedBeforeLocked(a, b string) bool {
	return slices.Index(s.line, a) < slices.Index(s.line, b)
}

// compareLocked ranks job a, of class ac, against job b of class bc (negative:
// a goes first): the lower class; two tasks under «Run Now» in the order they
// were pressed; else the newest.
func (s *Scheduler) compareLocked(ac Class, a Job, bc Class, b Job) int {
	if ac == Hurried && bc == Hurried && a.Task != b.Task {
		if s.pressedBeforeLocked(a.Task, b.Task) {
			return -1
		}
		return 1
	}
	return Place{ac, a.stamp()}.compare(Place{bc, b.stamp()})
}

// goesFirstLocked orders two jobs that want the slot: by rank, then the
// earlier bid.
func (s *Scheduler) goesFirstLocked(ac Class, a Job, aSeq uint64, bc Class, b Job, bSeq uint64) bool {
	order := s.compareLocked(ac, a, bc, b)
	return order < 0 || order == 0 && aSeq < bSeq
}

// claimsLocked: the task has a job here on the slot of r, waiting or under
// way, or one has just left it.
func (s *Scheduler) claimsLocked(task string, r Resource, v view) bool {
	return v.now.Before(s.left[claim{task, r}]) ||
		slices.ContainsFunc(s.turns, func(t *turn) bool { return t.job.Task == task && t.wants(r) }) ||
		slices.ContainsFunc(s.bids, func(b *bid) bool { return b.job.Task == task && b.job.uses() == r })
}

// aheadLocked: a task pressed before this one, which is in line, claims the
// turn of «Run Now» on the slot of r.
func (s *Scheduler) aheadLocked(task string, r Resource, v view) bool {
	for _, other := range s.line {
		if other == task {
			break
		}
		if s.claimsLocked(other, r, v) {
			return true
		}
	}
	return false
}

// leftLocked starts the time a task whose job has just left the slot of r
// keeps its place there.
func (s *Scheduler) leftLocked(task string, r Resource) {
	if s.left == nil {
		s.left = map[claim]time.Time{}
	}
	s.left[claim{task, r}] = s.now().Add(orDefault(s.Settle, 10*time.Second))
}

// viewerRunsLocked: a Viewer job is under way, so no other goes on. One that
// stands while someone watches keeps nobody waiting.
func (s *Scheduler) viewerRunsLocked(v view) bool {
	for _, t := range s.turns {
		if t.ctx.Err() == nil && s.classOf(t, v) == Viewer && !(t.job.Yields && v.busy) {
			return true
		}
	}
	return false
}

// keptFromLocked: the slot of r is reserved for another task and the job,
// of class c, does not rank before the one that released it.
func (s *Scheduler) keptFromLocked(j Job, c Class, r Resource, v view) bool {
	k := s.kept[r]
	return v.now.Before(k.until) && k.job.Task != j.Task &&
		s.compareLocked(c, j, s.classLocked(k.job, v, v.now), k.job) >= 0
}

// slotOpenLocked: a job of class c may have the slot of r: it is free, or a
// job of a worse class holds it. Between two «Run Now» jobs the line decides
// (aheadLocked, which the caller asks): the one that is ahead may take it.
func (s *Scheduler) slotOpenLocked(c Class, r Resource, v view) bool {
	if s.slots[r] == nil {
		return true
	}
	owner := s.classOf(s.slots[r], v)
	return c < owner || c == Hurried && owner == Hurried
}

// waitingLocked are the jobs under way that want the slot of r and stand
// without it (better work took it, they started as the viewer's and are no
// longer, or a GPU job's work on the CPU waits for it). A set-aside one is on
// its way out and is not among them.
func (s *Scheduler) waitingLocked(r Resource, v view) []*turn {
	var out []*turn
	for _, t := range s.turns {
		if t != s.slots[r] && t.wants(r) && t.ctx.Err() == nil && s.classOf(t, v) != Viewer {
			out = append(out, t)
		}
	}
	return out
}

// grantableLocked: nothing but a job ahead of it keeps the bid waiting.
func (s *Scheduler) grantableLocked(b *bid, v view) bool {
	c, r := s.classLocked(b.job, v, v.now), b.job.uses()
	if c == Viewer {
		return !b.job.Yields || !v.busy
	}
	if v.busy && (c != Hurried || b.job.Yields) || s.viewerRunsLocked(v) {
		return false
	}
	if c == Hurried && s.aheadLocked(b.job.Task, r, v) || !s.slotOpenLocked(c, r, v) || s.keptFromLocked(b.job, c, r, v) {
		return false
	}
	if c == Backlog && !fits(s.windowOf(b.job), v.now, b.job.Need) {
		return false
	}
	// a job under way goes on before another of its class starts, a «Run
	// Now» one pressed later aside
	for _, t := range s.waitingLocked(r, v) {
		under := s.classOf(t, v)
		if under < c || under == c && (c != Hurried || !s.pressedBeforeLocked(b.job.Task, t.job.Task)) {
			return false
		}
	}
	return true
}

// nextLocked: the bid may be granted now. Viewer jobs do not wait for each
// other, nor bids for the other slot.
func (s *Scheduler) nextLocked(b *bid, v view) bool {
	if !s.grantableLocked(b, v) {
		return false
	}
	c := s.classLocked(b.job, v, v.now)
	if c == Viewer {
		return true
	}
	for _, o := range s.bids {
		if o != b && o.job.uses() == b.job.uses() && s.grantableLocked(o, v) &&
			s.goesFirstLocked(s.classLocked(o.job, v, v.now), o.job, o.seq, c, b.job, b.seq) {
			return false
		}
	}
	return true
}

// mayTakeLocked: the job under way t, which does not own the slot of r, may
// take it now (playback does not hold it and no Viewer job runs).
func (s *Scheduler) mayTakeLocked(t *turn, r Resource, v view) bool {
	c := s.classOf(t, v)
	if c == Hurried && s.aheadLocked(t.job.Task, r, v) || !s.slotOpenLocked(c, r, v) || s.keptFromLocked(t.job, c, r, v) {
		return false
	}
	for _, o := range s.waitingLocked(r, v) {
		if o != t && s.goesFirstLocked(s.classOf(o, v), o.job, o.seq, c, t.job, t.seq) {
			return false
		}
	}
	for _, b := range s.bids {
		bc := s.classLocked(b.job, v, v.now)
		if bc == Backlog && !fits(s.windowOf(b.job), v.now, b.job.Need) {
			continue // it waits for the window, not for this one
		}
		if b.job.uses() == r && bc < c {
			return false
		}
	}
	return true
}

// betterWaitsLocked: work of a better class than the owner's of the slot of
// r, c, is ready to take it. (Viewer's work does not use it.)
func (s *Scheduler) betterWaitsLocked(c Class, r Resource, v view) bool {
	better := func(o Class) bool { return o != Viewer && o < c }
	for _, b := range s.bids {
		if b.job.uses() == r && better(s.classLocked(b.job, v, v.now)) && s.grantableLocked(b, v) {
			return true
		}
	}
	for _, t := range s.waitingLocked(r, v) {
		if better(s.classOf(t, v)) && s.mayTakeLocked(t, r, v) {
			return true
		}
	}
	return false
}

// heldLocked: the job under way must stand still on the slot of r. The
// window never holds one.
func (s *Scheduler) heldLocked(t *turn, r Resource, v view) bool {
	c := s.classOf(t, v)
	switch {
	case c == Viewer:
		return t.job.Yields && v.busy
	case v.busy && (c != Hurried || t.job.Yields), s.viewerRunsLocked(v):
		return true
	case c == Hurried && s.aheadLocked(t.job.Task, r, v):
		return true
	case s.slots[r] == t:
		return s.betterWaitsLocked(c, r, v)
	}
	return !s.mayTakeLocked(t, r, v)
}

// standsLocked: the job under way does not go on: its own slot holds it, or
// its work on the CPU waits.
func (s *Scheduler) standsLocked(t *turn, v view) bool {
	return s.heldLocked(t, t.res, v) || t.res != CPU && t.cpu > 0 && s.heldLocked(t, CPU, v)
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
	s.forgetLocked(j.Task, j.uses()) // the task's next job: the claim has done its work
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
				// it will be back: its task keeps its place meanwhile
				s.mu.Lock()
				s.leftLocked(j.Task, j.uses())
				s.mu.Unlock()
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
	t := &turn{s: s, job: b.job, res: b.job.uses(), seq: b.seq, granted: v.now}
	t.ctx, t.cancel = context.WithCancelCause(ctx)
	s.bids = slices.DeleteFunc(s.bids, func(o *bid) bool { return o == b })
	s.turns = append(s.turns, t)
	c := s.classOf(t, v)
	if c != Viewer {
		s.slots[t.res] = t
	}
	t.allThreads = c > Hurried
	return t
}

// State is what the task does now. It changes nothing. A page load's short
// pause is not told: «Tasks» is itself such a page.
func (s *Scheduler) State(task string) State {
	v := s.look()
	v.busy = v.watching
	s.mu.Lock()
	defer s.mu.Unlock()
	st := State{Urgent: slices.Contains(s.line, task)}
	// why a job of class c stands: «Run Now» that does not yield, and one
	// behind another task's, waits for its turn however many watch
	standing := func(j Job, c Class) string {
		if v.busy && (c != Hurried || j.Yields && !s.aheadLocked(j.Task, j.uses(), v)) {
			return "playback"
		}
		return "queued"
	}
	for _, t := range s.turns {
		if t.job.Task != task || t.ctx.Err() != nil {
			continue
		}
		if !s.standsLocked(t, v) {
			st.State = "running"
			return st
		}
		st.State = standing(t.job, s.classOf(t, v))
	}
	if st.State != "" {
		return st
	}
	var first *bid
	for _, b := range s.bids {
		if b.job.Task == task && (first == nil || s.goesFirstLocked(s.classLocked(b.job, v, v.now), b.job, b.seq,
			s.classLocked(first.job, v, v.now), first.job, first.seq)) {
			first = b
		}
	}
	switch {
	case first == nil:
	case s.classLocked(first.job, v, v.now) == Backlog && !fits(s.windowOf(first.job), v.now, first.job.Need):
		st.State = "window"
		if next := s.windowOf(first.job).NextOpen(v.now); !next.IsZero() {
			st.StartsAt = next.Format("15:04")
			if next.Sub(v.now) > 24*time.Hour {
				day := int(next.Weekday())
				st.StartsDay = &day
			}
		}
	default:
		st.State = standing(first.job, s.classLocked(first.job, v, v.now))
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
// only be set aside a moment later. A job that yields never runs beside a
// viewer: it has all threads.
func (t *turn) OneThread() bool {
	v := t.s.look()
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	one := !t.job.Yields && t.s.classOf(t, v) <= Hurried && (v.watching || plays(t.job, v))
	if !one {
		t.allThreads = true
	}
	return one
}

func (t *turn) Expired() bool {
	v := t.s.look()
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	return t.s.classOf(t, v) == Backlog && !t.s.windowOf(t.job).Open(v.now)
}

// Hold implements Turn. A job that may go on without its slot takes it here.
// While a job that is not the viewer's is held, and while a «Run Now» one
// runs, its Urgent is asked now and then, and true sets the job aside. So is,
// at once, a viewer's or «Run Now» job that may run with all threads and would
// go on while someone is playing something: it does not go on beside playback,
// and a viewer's file does not wait for it. A turn that ended is not held: its
// process must run to die.
func (t *turn) Hold() bool { return t.hold(t.res) }

// hold is Hold on the slot of r.
func (t *turn) hold(r Resource) bool {
	s := t.s
	v := s.look()
	s.mu.Lock()
	if t.released || t.ctx.Err() != nil {
		s.mu.Unlock()
		return false
	}
	c := s.classOf(t, v)
	held := s.heldLocked(t, r, v)
	if !held && c <= Hurried && v.watching && t.allThreads && !t.job.Yields {
		s.mu.Unlock()
		t.cancel(ErrPreempted)
		return false
	}
	if !held && c != Viewer {
		s.slots[r] = t
	}
	switch {
	case !held:
		t.heldFrom = time.Time{}
	case t.heldFrom.IsZero():
		t.heldFrom = v.now
	case t.job.HoldFor > 0 && v.now.Sub(t.heldFrom) >= t.job.HoldFor:
		s.mu.Unlock()
		t.cancel(ErrPreempted)
		return false
	}
	ask := c != Viewer && (held || c == Hurried) && t.job.Urgent != nil &&
		v.now.Sub(t.asked) >= orDefault(s.UrgentEvery, 10*time.Second)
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
	v := s.look()
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.released {
		return
	}
	if t.job.Long && s.classOf(t, v) > Hurried {
		s.rest = v.now.Add(min(v.now.Sub(t.granted), LongRest))
	}
	t.released = true
	s.turns = slices.DeleteFunc(s.turns, func(o *turn) bool { return o == t })
	s.leaveLocked(t, t.res)
	if t.res != CPU && t.cpu > 0 {
		s.leaveLocked(t, CPU)
	}
	t.cancel(nil)
}

// leaveLocked: the turn's work on the slot of r has ended. The task keeps its
// place in that slot's line for Settle, and the slot, if the turn had it.
func (s *Scheduler) leaveLocked(t *turn, r Resource) {
	s.leftLocked(t.job.Task, r)
	if s.slots[r] == t {
		s.slots[r] = nil
		s.kept[r] = reservation{job: t.job, until: s.left[claim{t.job.Task, r}]}
	}
}

// CPU implements Turn.
func (t *turn) CPU() (hold func() bool, done func()) {
	if t.res == CPU {
		return t.Hold, func() {}
	}
	s := t.s
	s.mu.Lock()
	t.cpu++
	s.mu.Unlock()
	return func() bool { return t.hold(CPU) }, sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		t.cpu--
		if t.cpu == 0 && !t.released {
			s.leaveLocked(t, CPU)
		}
	})
}
