package iptv

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/channels"
)

// The view of the external channels is kept per profile and set: with a
// big playlist, building it reads and sorts every entry, and every channel
// request asks for it. It is dropped at once by a change (Store.Changed:
// the writes of this package call it, the API after its own), and after
// viewTTL whatever changed (a write nobody told of). Stream addresses are
// kept sealed and opened for each answer.

const (
	viewTTL  = 10 * time.Second
	maxViews = 256
)

type viewKey struct{ user, set int64 }

type view struct {
	gen uint64
	at  time.Time
	// chans: without the stream URLs; sealed: those, by channel id.
	chans  map[int64]ExtChannel
	sealed map[int64][][]byte
}

type viewCache struct {
	mu sync.Mutex
	m  map[viewKey]view
}

// Changed says what a viewer sees of the external channels may have
// changed: the kept views are built again.
func (s *Store) Changed() { s.gen.Add(1) }

// Visible returns the external channels viewer v sees in set setID (0:
// every source the profile may see), by channel id. The answer is the
// caller's.
func (s *Service) Visible(ctx context.Context, v channels.Viewer, setID int64) (map[int64]ExtChannel, error) {
	if s.Limited(ctx, v) { // asked every time: a limit set now counts now
		return map[int64]ExtChannel{}, nil
	}
	c := &s.views
	k := viewKey{v.ID, setID}
	gen, now := s.Store.gen.Load(), s.now()
	fresh := func(x view) bool {
		age := now.Sub(x.at)
		return x.gen == gen && age >= 0 && age < viewTTL
	}
	c.mu.Lock()
	x, ok := c.m[k]
	c.mu.Unlock()
	if !ok || !fresh(x) {
		chans, sealed, err := s.assemble(ctx, v, setID)
		if err != nil {
			return nil, err
		}
		// gen is of before the reads: a change during them drops this one
		x = view{gen: gen, at: now, chans: chans, sealed: sealed}
		c.mu.Lock()
		maps.DeleteFunc(c.m, func(_ viewKey, old view) bool { return !fresh(old) })
		if c.m == nil || len(c.m) >= maxViews {
			c.m = map[viewKey]view{}
		}
		c.m[k] = x
		c.mu.Unlock()
	}
	out := make(map[int64]ExtChannel, len(x.chans))
	for id, ch := range x.chans {
		ch.Streams = slices.Clone(ch.Streams)
		for i, enc := range x.sealed[id] {
			u, err := s.Seal.Open(enc)
			if err != nil {
				return nil, err
			}
			ch.Streams[i].URL = u
		}
		ch.Groups, ch.SourceIDs = slices.Clone(ch.Groups), slices.Clone(ch.SourceIDs)
		ch.EPGKeys, ch.AI.Cats = slices.Clone(ch.EPGKeys), slices.Clone(ch.AI.Cats)
		out[id] = ch
	}
	return out, nil
}
