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
// value works.
type Players struct {
	// Next is the episode after an item (nil: none is looked up).
	Next func(context.Context, int64) (int64, bool, error)
	// OnChange, when set, is called when an item newly starts playing.
	OnChange func()
	Now      func() time.Time // nil: time.Now

	mu    sync.Mutex
	plays map[int64]play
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

// Touch records that the item plays now.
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
	p.mu.Unlock()

	if p.Next != nil {
		ctx, cancel := context.WithTimeout(context.Background(), nextTimeout)
		next, ok, err := p.Next(ctx, itemID)
		cancel()
		if err == nil { // a failed look-up keeps what is known
			if !ok {
				next = 0
			}
			p.mu.Lock()
			if cur, known := p.plays[itemID]; known {
				cur.next = next
				p.plays[itemID] = cur
			}
			p.mu.Unlock()
		}
	}
	if started && p.OnChange != nil {
		p.OnChange()
	}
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
