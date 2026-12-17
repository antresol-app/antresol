package heavy

import (
	"cmp"
	"slices"
	"time"
)

// Running is a job that has its turn and works now: its task, the library
// item of its file (0: none) and since when it has the turn.
type Running struct {
	Task  string
	Item  int64
	Since time.Time
}

// Running lists the jobs working now, the longest running first: a turn
// held still (someone watches, another task goes first) is not listed.
func (s *Scheduler) Running() []Running {
	v := s.look()
	v.busy = v.watching
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Running
	for _, t := range s.turns {
		if t.ctx.Err() != nil || t.released || s.standsLocked(t, v) {
			continue
		}
		out = append(out, Running{Task: t.job.Task, Item: t.job.Item, Since: t.granted})
	}
	slices.SortFunc(out, func(a, b Running) int {
		return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.Task, b.Task), cmp.Compare(a.Item, b.Item))
	})
	return out
}
