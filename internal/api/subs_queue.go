package api

import (
	"context"
	"slices"
	"sync"
	"time"
)

// subQueueWait bounds how long an extraction waits for its turn; after it
// the next play asks for it again.
const subQueueWait = 6 * time.Hour

// subQueue lets one prefetch of a film's subtitles (prefetchSubs, which
// reads the whole film) run at a time, on the server as a whole: each takes
// minutes of the media disk that playback reads too, and stepping through a
// season started one per episode. When it ends, the one asked for last goes
// next (what is being watched now). A running one is not stopped. A track
// that a client asks for by itself does not queue.
type subQueue struct {
	mu      sync.Mutex
	busy    bool
	waiting []*subTurn // the last goes first
}

// subTurn is one extraction's place in the queue.
type subTurn struct {
	key   string
	start chan struct{} // closed when its turn comes
}

// ask puts key in the queue, or starts its turn at once when nothing runs.
// The caller calls done in the end, whether the turn came or not.
func (q *subQueue) ask(key string) *subTurn {
	q.mu.Lock()
	defer q.mu.Unlock()
	t := &subTurn{key: key, start: make(chan struct{})}
	if q.busy {
		q.waiting = append(q.waiting, t)
	} else {
		q.busy = true
		close(t.start)
	}
	return t
}

// wait waits for the turn, or until ctx ends.
func (t *subTurn) wait(ctx context.Context) error {
	select {
	case <-t.start:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// done leaves the queue, or ends the turn: the next one's comes.
func (q *subQueue) done(t *subTurn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i := slices.Index(q.waiting, t); i >= 0 {
		q.waiting = slices.Delete(q.waiting, i, i+1)
		return
	}
	n := len(q.waiting)
	if n == 0 {
		q.busy = false
		return
	}
	next := q.waiting[n-1]
	q.waiting = slices.Delete(q.waiting, n-1, n)
	close(next.start)
}

// again: key is asked for once more; if it waits, it goes next.
func (q *subQueue) again(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i := q.index(key); i >= 0 {
		t := q.waiting[i]
		q.waiting = append(slices.Delete(q.waiting, i, i+1), t)
	}
}

// waits: key's turn has not come yet.
func (q *subQueue) waits(key string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.index(key) >= 0
}

func (q *subQueue) index(key string) int {
	return slices.IndexFunc(q.waiting, func(t *subTurn) bool { return t.key == key })
}
