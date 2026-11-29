package heavy

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

// nextTimeout bounds the look-up of the episode after a playing one.
const nextTimeout = 5 * time.Second

// Players is what plays now: a play start or a player's progress report
// touches an item, which then counts as playing for PlayingFor. The zero
// value works. Close it before what Next reads goes away.
type Players struct {
	// Next is the episode after an item (nil: none is looked up). It is asked
	// in the background.
	Next func(context.Context, int64) (int64, bool, error)
	// OnChange, when set, is called when an item newly starts playing, once
	// the episode after it was looked up.
	OnChange func()
	Now      func() time.Time // nil: time.Now

	mu    sync.Mutex
	plays map[int64]play
	// the look-ups under way, and their context, which Close ends
	looks  sync.WaitGroup
	ctx    context.Context
	stop   context.CancelFunc
	closed bool
}

type play struct {
	at   time.Time // the last touch
	next int64     // the episode after it (0: none)
}

func (p *Players) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Touch records that the item plays now. It does not wait: it is called in
// play and progress requests.
func (p *Players) Touch(itemID int64) {
	if itemID <= 0 {
		return
	}
	now := p.now()
	p.mu.Lock()
	if p.plays == nil {
		p.plays = map[int64]play{}
	}
	cur, known := p.plays[itemID]
	started := !known || now.Sub(cur.at) >= PlayingFor
	if started {
		cur = play{}
	}
	cur.at = now
	p.plays[itemID] = cur
	if p.closed {
		p.mu.Unlock()
		return
	}
	look := p.Next != nil
	if look {
		if p.ctx == nil {
			p.ctx, p.stop = context.WithCancel(context.Background())
		}
		p.looks.Add(1) // under the lock: never once Close waits
	}
	ctx := p.ctx
	p.mu.Unlock()

	if !look {
		p.tell(started)
		return
	}
	go func() {
		defer p.looks.Done()
		p.lookUp(ctx, itemID)
		p.tell(started)
	}()
}

// lookUp notes the episode after a playing item.
func (p *Players) lookUp(ctx context.Context, itemID int64) {
	ctx, cancel := context.WithTimeout(ctx, nextTimeout)
	defer cancel()
	next, ok, err := p.Next(ctx, itemID)
	if err != nil {
		return // a failed look-up keeps what is known
	}
	if !ok {
		next = 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if cur, known := p.plays[itemID]; known {
		cur.next = next
		p.plays[itemID] = cur
	}
}

// tell calls OnChange for an item that newly started playing.
func (p *Players) tell(started bool) {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if started && !closed && p.OnChange != nil {
		p.OnChange()
	}
}

// Close ends the look-ups under way and waits for them. Nothing is looked up
// or told from then on.
func (p *Players) Close() {
	p.mu.Lock()
	p.closed = true
	if p.stop != nil {
		p.stop()
	}
	p.mu.Unlock()
	p.looks.Wait()
}

// Items are the items playing now, the latest touched first, each followed by
// the episode after it.
func (p *Players) Items() []int64 {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.plays, func(_ int64, v play) bool { return now.Sub(v.at) >= PlayingFor })
	ids := slices.SortedFunc(maps.Keys(p.plays), func(a, b int64) int {
		return cmp.Or(p.plays[b].at.Compare(p.plays[a].at), cmp.Compare(a, b))
	})
	var out []int64
	add := func(id int64) {
		if id != 0 && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, id := range ids {
		add(id)
		add(p.plays[id].next)
	}
	return out
}
