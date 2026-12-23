// Telling open pages that a run of Jobs changed the library (Jobs.OnChanged).
// What counts is what the rows hold, not who wrote them: a scan that reads
// everything again and writes the same is no change.
package library

import (
	"context"
	"database/sql"
	"encoding/binary"
	"hash"
	"hash/fnv"
	"sync"
	"time"
)

// changeEvery is the default of Jobs.ChangeEvery.
const changeEvery = 10 * time.Second

// changeShare: during a run the library is read for changes at most this
// part of the time (reading a very large one takes a while).
const changeShare = 20

// changes is what Jobs remembers to tell a change once. The scan's run and
// the slow enrichers' pass may look at the same time.
type changes struct {
	mu    sync.Mutex
	known bool
	stamp uint64    // of the library as last told
	told  time.Time // when OnChanged was last called
	next  time.Time // not read again before this while a run goes on
}

// watchChanges calls OnChanged while a run changes the library, at most once
// per ChangeEvery, and once more from stop for what came after.
func (j *Jobs) watchChanges(ctx context.Context) (stop func()) {
	if j.OnChanged == nil {
		return func() {}
	}
	every := j.ChangeEvery
	if every <= 0 {
		every = changeEvery
	}
	j.tellChanges(ctx, every) // the first call only takes the starting point
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				j.tellChanges(ctx, every)
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
		j.tellChanges(ctx, 0)
	}
}

// tellChanges calls OnChanged when the library differs from what was last
// told and that was at least `apart` ago.
func (j *Jobs) tellChanges(ctx context.Context, apart time.Duration) {
	c := &j.changes
	c.mu.Lock()
	defer c.mu.Unlock()
	start := time.Now()
	if ctx.Err() != nil || start.Sub(c.told) < apart || apart > 0 && start.Before(c.next) {
		return
	}
	stamp, err := j.Scanner.Repo.contentStamp(ctx)
	c.next = time.Now().Add(changeShare * time.Since(start))
	if err != nil {
		if ctx.Err() == nil {
			j.Log.Warn("library: changes", "err", err)
		}
		return
	}
	changed := c.known && stamp != c.stamp
	c.stamp, c.known = stamp, true
	if changed {
		c.told = time.Now()
		j.OnChanged()
	}
}

// contentStamp is a hash of what pages show of the items and their files.
// Columns a rewrite touches without changing anything (updated_at, the scan's
// own bookkeeping) are left out.
func (r *Repo) contentStamp(ctx context.Context) (uint64, error) {
	h := fnv.New64a()
	for _, q := range []string{
		`SELECT id, kind, parent_id, title, original_title, year, overview, rating, tmdb_id, season_no, episode_no,
			poster, backdrop, meta_json, adult, unlisted, missing_since FROM items ORDER BY id`,
		`SELECT id, item_id, path, size, mtime, duration_ms, missing_since FROM files ORDER BY id`,
	} {
		if err := r.hashRows(ctx, h, q); err != nil {
			return 0, err
		}
	}
	return h.Sum64(), nil
}

func (r *Repo) hashRows(ctx context.Context, h hash.Hash, query string) error {
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	vals := make([]sql.RawBytes, len(cols))
	dest := make([]any, len(cols))
	for i := range vals {
		dest[i] = &vals[i]
	}
	var n [8]byte
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		for _, v := range vals {
			// the length goes first, so values never run together; NULL is not ""
			l := uint64(len(v))
			if v == nil {
				l = ^uint64(0)
			}
			binary.LittleEndian.PutUint64(n[:], l)
			h.Write(n[:])
			h.Write(v)
		}
	}
	return rows.Err()
}
