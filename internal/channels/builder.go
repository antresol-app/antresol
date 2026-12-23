package channels

import (
	"context"
	"database/sql"
	"errors"
	"math/rand/v2"
	"slices"
	"sort"
	"time"

	"github.com/antresol-app/antresol/internal/db"
)

// Defaults of Builder.
const (
	DefaultHorizon = 48 * time.Hour
	DefaultKeep    = 7 * 24 * time.Hour
)

// Entry is a row of a channel's schedule.
type Entry struct {
	Seq     int64
	Start   time.Time
	End     time.Time
	ItemID  int64
	FileID  int64
	UnitID  int64
	Channel int64
	// ExtraID: a title outside the library (channel_extras); 0: a file.
	ExtraID int64
	// OffsetMs: where in the file the entry starts (an episode's piece
	// after its cut intro; 0: from the start).
	OffsetMs int64
	// FetchID: a programme not on disk yet (channel_fetch, fetch.go); 0
	// otherwise. Such an entry never plays: it is cut before it airs.
	FetchID int64
	// Part: the place of the entry's file among its item's files, in the
	// order a programme plays them (0: the first, or no file).
	Part int
}

// Builder makes and extends channel schedules.
type Builder struct {
	Store   *Store
	Catalog Catalog
	// Horizon: how far ahead schedules are built (default 48 h); Keep: how
	// long a finished programme stays (default 7 days).
	Horizon, Keep time.Duration
	// Extras: titles outside the library for channels with Rules.Extras
	// (nil: none).
	Extras Extras
}

func (b *Builder) horizon() time.Duration {
	if b.Horizon > 0 {
		return b.Horizon
	}
	return DefaultHorizon
}

func (b *Builder) keep() time.Duration {
	if b.Keep > 0 {
		return b.Keep
	}
	return DefaultKeep
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMs(v int64) time.Time { return time.UnixMilli(v) }

// history is what the builder needs to know of a channel's past.
type history struct {
	lastSeq int64
	lastEnd int64 // 0: no rows
	recent  []int64
	cursor  map[int64]int64 // unit → last item (unit 0: last item of all)
}

func (b *Builder) history(ctx context.Context, tx *sql.Tx, id int64) (history, error) {
	h := history{cursor: map[int64]int64{}}
	rows, err := tx.QueryContext(ctx, `SELECT unit_id, item_id FROM channel_cursor WHERE channel_id=?`, id)
	if err != nil {
		return h, err
	}
	for rows.Next() {
		var u, it int64
		if err := rows.Scan(&u, &it); err != nil {
			rows.Close()
			return h, err
		}
		h.cursor[u] = it
	}
	rows.Close()
	rows, err = tx.QueryContext(ctx, `SELECT seq, end_ms, unit_id, item_id FROM channel_playout WHERE channel_id=? ORDER BY seq`, id)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	var lastItem int64 = -1
	for rows.Next() {
		var seq, end, unit, item int64
		if err := rows.Scan(&seq, &end, &unit, &item); err != nil {
			return h, err
		}
		h.lastSeq, h.lastEnd = seq, end
		h.cursor[unit], h.cursor[0] = item, item
		if item != lastItem { // a programme's parts are one pick
			h.recent = append(h.recent, unit)
		}
		lastItem = item
	}
	return h, rows.Err()
}

// Build extends channel c's schedule to now + Horizon and forgets what
// ended more than Keep ago. A channel with nothing to play keeps what it
// has. It reports whether it added programmes.
func (b *Builder) Build(ctx context.Context, c Channel) (bool, error) {
	return b.buildWith(ctx, c, nil)
}

// buildWith is Build with before run in its transaction ahead of the
// extension (Recut drops the rows to make again there, so a viewer never
// sees the schedule with the hole).
func (b *Builder) buildWith(ctx context.Context, c Channel, before func(*sql.Tx, time.Time) error) (bool, error) {
	now := b.Store.now()
	if before == nil {
		// most builds find the schedule as long as it should be: no pool
		// (the whole library read) for them
		if done, err := b.settled(ctx, c.ID, now); done || err != nil {
			return false, err
		}
	}
	var pool Pool
	var err error
	if FetchOn(c.Rules) {
		pool, err = b.fetchPool(ctx, c)
	} else if pool, err = b.Catalog.Pool(ctx, c.Rules); err == nil {
		pool, err = b.withExtras(ctx, c, pool)
	}
	if err != nil {
		return false, err
	}
	return b.build(ctx, c, pool, now, before)
}

// settled: channel id's schedule reaches the horizon and holds nothing old
// enough to forget, so a build would change nothing.
func (b *Builder) settled(ctx context.Context, id int64, now time.Time) (bool, error) {
	var first, last sql.NullInt64
	err := b.Store.DB.QueryRowContext(ctx, `SELECT (SELECT end_ms FROM channel_playout WHERE channel_id=? ORDER BY seq LIMIT 1),
	  (SELECT end_ms FROM channel_playout WHERE channel_id=? ORDER BY seq DESC LIMIT 1)`, id, id).Scan(&first, &last)
	if err != nil || !last.Valid {
		return false, err
	}
	return last.Int64 >= ms(now.Add(b.horizon())) && first.Int64 >= ms(now.Add(-b.keep())), nil
}

func (b *Builder) build(ctx context.Context, c Channel, pool Pool, now time.Time, before func(*sql.Tx, time.Time) error) (bool, error) {
	tx, err := b.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if err := b.trim(ctx, tx, c.ID, now); err != nil {
		return false, err
	}
	if before != nil {
		if err := before(tx, now); err != nil {
			return false, err
		}
	}
	h, err := b.history(ctx, tx, c.ID)
	if err != nil {
		return false, err
	}
	start := h.lastEnd
	if start < ms(now) {
		start = ms(now) // a new channel, or the server was off: from now on
	}
	until := ms(now.Add(b.horizon()))
	if start >= until || pool.Empty() {
		return false, tx.Commit()
	}
	ins, err := tx.PrepareContext(ctx, `INSERT INTO channel_playout (channel_id, seq, start_ms, end_ms, item_id, file_id, unit_id, extra_id, offset_ms, fetch_id) VALUES (?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return false, err
	}
	defer ins.Close()
	p := newPicker(c, pool, h)
	if p.busy, err = b.elsewhere(ctx, tx, c.ID, start, until); err != nil {
		return false, err
	}
	seq := h.lastSeq
	for start < until {
		prog, ok := p.next(seq+1, start)
		if !ok {
			break // nothing can take the slot yet (a channel with fetching): the next build goes on
		}
		if c.Rules.SkipSegments {
			if prog, err = skipCut(ctx, tx, prog); err != nil {
				return false, err
			}
		}
		for _, part := range prog.Parts {
			seq++
			end := start + part.DurationMs
			if _, err := ins.ExecContext(ctx, c.ID, seq, start, end, prog.ItemID, part.FileID, prog.UnitID, nullIf0(prog.ExtraID), part.OffsetMs, nullIf0(prog.FetchID)); err != nil {
				return false, err
			}
			start = end
		}
	}
	return seq > h.lastSeq, tx.Commit()
}

// trim forgets programmes that ended more than Keep ago, keeping each
// unit's last item in channel_cursor.
func (b *Builder) trim(ctx context.Context, tx *sql.Tx, id int64, now time.Time) error {
	cut := ms(now.Add(-b.keep()))
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cursor (channel_id, unit_id, item_id)
	  SELECT channel_id, unit_id, item_id FROM channel_playout p WHERE channel_id=? AND end_ms < ?
	    AND seq = (SELECT max(seq) FROM channel_playout q WHERE q.channel_id=p.channel_id AND q.unit_id=p.unit_id AND q.end_ms < ?)
	  ON CONFLICT (channel_id, unit_id) DO UPDATE SET item_id=excluded.item_id`, id, cut, cut); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_cursor (channel_id, unit_id, item_id)
	  SELECT channel_id, 0, item_id FROM channel_playout WHERE channel_id=? AND end_ms < ? ORDER BY seq DESC LIMIT 1
	  ON CONFLICT (channel_id, unit_id) DO UPDATE SET item_id=excluded.item_id`, id, cut); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM channel_playout WHERE channel_id=? AND end_ms < ?`, id, cut)
	return err
}

// airing is a stretch of a title on another channel's schedule.
type airing struct{ start, end int64 }

// elsewhere is what the other enabled channels air in [from, to), by title:
// a title with several genres must not be on two channels at once.
func (b *Builder) elsewhere(ctx context.Context, tx *sql.Tx, id, from, to int64) (map[int64][]airing, error) {
	// by title (a movie, an episode's series; a title outside the library:
	// its unit), so a channel of picks and a genre channel see each other
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN p.extra_id IS NOT NULL OR i.id IS NULL THEN p.unit_id ELSE `+titleOf+` END, p.start_ms, p.end_ms
	  FROM channel_playout p JOIN channels c ON c.id=p.channel_id
	  LEFT JOIN items i ON i.id=p.item_id
	  LEFT JOIN items se ON se.id=i.parent_id AND i.kind='episode'
	  LEFT JOIN items sr ON sr.id=se.parent_id AND se.kind='season'
	  WHERE p.channel_id<>? AND c.enabled=1 AND p.end_ms > ? AND p.start_ms < ?`, id, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]airing{}
	for rows.Next() {
		var u int64
		var a airing
		if err := rows.Scan(&u, &a.start, &a.end); err != nil {
			return nil, err
		}
		out[u] = append(out[u], a)
	}
	return out, rows.Err()
}

// picker chooses programmes for one build.
type picker struct {
	c      Channel
	pool   Pool
	h      history
	flat   []Prog // ordered: every programme in order
	window int
	busy   map[int64][]airing // titles on air elsewhere
}

// clashes: unit u's programme pr starting at start would overlap its
// title on another channel.
func (p *picker) clashes(u int64, pr Prog, start int64) bool {
	if pr.TitleID != 0 {
		u = pr.TitleID
	}
	var dur int64
	for _, part := range pr.Parts {
		dur += part.DurationMs
	}
	for _, a := range p.busy[u] {
		if a.start < start+dur && start < a.end {
			return true
		}
	}
	return false
}

// nextOf is the programme unit u plays next.
func (p *picker) nextOf(u int64) Prog {
	progs := p.pool.Progs[u]
	return progs[(indexOf(progs, p.h.cursor[u])+1)%len(progs)]
}

func newPicker(c Channel, pool Pool, h history) *picker {
	p := &picker{c: c, pool: pool, h: h}
	if pool.Flat != nil {
		p.flat = pool.Flat // a channel with fetching: its own order
	} else if c.Rules.Order == OrderOrdered {
		us := append([]Unit(nil), pool.Units...)
		sort.SliceStable(us, func(i, j int) bool {
			if len(c.Rules.Picks) > 0 { // picks play in the order they were picked (the pool's)
				return false
			}
			if us[i].Year != us[j].Year {
				return us[i].Year < us[j].Year
			}
			if us[i].Sort != us[j].Sort {
				return us[i].Sort < us[j].Sort
			}
			return us[i].ID < us[j].ID
		})
		for _, u := range us {
			p.flat = append(p.flat, pool.Progs[u.ID]...)
		}
	}
	// no unit comes back before two thirds of the others have played
	p.window = min(len(pool.Units)*2/3, 500)
	return p
}

// next is the programme of the slot starting at start; false: none may
// take it (a channel with fetching whose programmes are not on disk in
// time).
func (p *picker) next(seq, start int64) (Prog, bool) {
	if p.c.Rules.Order == OrderOrdered || p.pool.Flat != nil { // a marathon keeps its order
		var unit int64
		if n := len(p.h.recent); n > 0 {
			unit = p.h.recent[n-1]
		}
		i := positionOf(p.flat, unit, p.h.cursor[0]) + 1
		// a programme that would not be on disk in time gives the slot to
		// the next one that is (it comes again on the next round)
		for k := range len(p.flat) {
			pr := p.flat[(i+k)%len(p.flat)]
			if p.pool.Fits == nil || p.pool.Fits(pr, start) {
				p.played(pr)
				return pr, true
			}
		}
		return Prog{}, false
	}
	recent := map[int64]bool{}
	for i := len(p.h.recent) - 1; i >= 0 && len(recent) < p.window; i-- {
		recent[p.h.recent[i]] = true
	}
	// a title outside the library only after one of the library's: never
	// two in a row, so at most half of the programmes
	units := p.pool.Units
	if n := len(p.h.recent); n == 0 || p.h.recent[n-1] < 0 {
		units = libraryUnits(units)
	}
	// best: not played lately and not on another channel then; else not
	// on another channel; else not played lately; else anything
	var fresh, free, idle []Unit
	for _, u := range units {
		clash := p.clashes(u.ID, p.nextOf(u.ID), start)
		if !clash {
			free = append(free, u)
		}
		if !recent[u.ID] {
			idle = append(idle, u)
			if !clash {
				fresh = append(fresh, u)
			}
		}
	}
	cand := fresh
	for _, c := range [][]Unit{free, idle, units} {
		if len(cand) > 0 {
			break
		}
		cand = c
	}
	rng := rand.New(rand.NewPCG(uint64(p.c.Seed), uint64(seq)))
	u := cand[rng.IntN(len(cand))]
	pr := p.nextOf(u.ID)
	p.played(pr)
	return pr, true
}

// libraryUnits are the library's units of us (not the extras).
func libraryUnits(us []Unit) []Unit {
	out := us[:0:0]
	for _, u := range us {
		if u.ID > 0 {
			out = append(out, u)
		}
	}
	return out
}

func (p *picker) played(pr Prog) {
	p.h.cursor[pr.UnitID], p.h.cursor[0] = pr.ItemID, pr.ItemID
	p.h.recent = append(p.h.recent, pr.UnitID)
}

// positionOf is where the last programme (item of unit) is in an ordered
// channel's programmes: the same item may be in two picks (a folder and
// an episode of it), the unit tells which; -1: not there.
func positionOf(flat []Prog, unit, item int64) int {
	for i, pr := range flat {
		if pr.ItemID == item && pr.UnitID == unit {
			return i
		}
	}
	return indexOf(flat, item)
}

func indexOf(progs []Prog, item int64) int {
	for i, pr := range progs {
		if pr.ItemID == item {
			return i
		}
	}
	return -1
}

// CutMissing drops the schedule from the first programme still to finish
// whose file is gone from the library (missing or deleted); the next Build
// fills it again. Titles outside the library have no file: they are not
// checked here (a failed one is cut when it does not play: ExtraFailed).
func (s *Store) CutMissing(ctx context.Context, id int64) (bool, error) {
	var seq sql.NullInt64
	err := s.DB.QueryRowContext(ctx, `SELECT min(p.seq) FROM channel_playout p LEFT JOIN files f ON f.id=p.file_id AND f.missing_since IS NULL
	  WHERE p.channel_id=? AND p.end_ms > ? AND f.id IS NULL AND p.extra_id IS NULL AND p.fetch_id IS NULL`, id, ms(s.now())).Scan(&seq)
	if err != nil || !seq.Valid {
		return false, err
	}
	err = cutFrom(ctx, s.DB, id, seq.Int64)
	return err == nil, err
}

// ErrNothing: the channel has nothing scheduled at that time.
var ErrNothing = errors.New("channels: nothing scheduled")

const entryCols = `seq, start_ms, end_ms, item_id, file_id, unit_id, channel_id, COALESCE(extra_id, 0), offset_ms, COALESCE(fetch_id, 0),
  (SELECT count(*) FROM files f JOIN files o ON o.item_id=f.item_id AND o.path<f.path WHERE f.id=channel_playout.file_id)`

func scanEntry(r rowScanner) (Entry, error) {
	var e Entry
	var st, en int64
	err := r.Scan(&e.Seq, &st, &en, &e.ItemID, &e.FileID, &e.UnitID, &e.Channel, &e.ExtraID, &e.OffsetMs, &e.FetchID, &e.Part)
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNothing
	}
	e.Start, e.End = fromMs(st), fromMs(en)
	return e, err
}

// At returns the entry on air at t, else the first one after t.
func (s *Store) At(ctx context.Context, id int64, t time.Time) (Entry, error) {
	return entryAt(ctx, s.DB, id, t)
}

func entryAt(ctx context.Context, q dbtx, id int64, t time.Time) (Entry, error) {
	return scanEntry(q.QueryRowContext(ctx, `SELECT `+entryCols+` FROM channel_playout WHERE channel_id=? AND end_ms > ? ORDER BY seq LIMIT 1`, id, ms(t)))
}

// Range returns the entries that overlap [from, to), in order.
func (s *Store) Range(ctx context.Context, id int64, from, to time.Time) ([]Entry, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+entryCols+` FROM channel_playout WHERE channel_id=? AND end_ms > ? AND start_ms < ? ORDER BY seq`, id, ms(from), ms(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// RangeOf is Range of several channels in one read: the entries by channel id.
func (s *Store) RangeOf(ctx context.Context, ids []int64, from, to time.Time) (map[int64][]Entry, error) {
	out := make(map[int64][]Entry, len(ids))
	for part := range slices.Chunk(ids, 500) {
		in, args := db.InList(part)
		rows, err := s.DB.QueryContext(ctx, `SELECT `+entryCols+` FROM channel_playout WHERE channel_id IN `+in+` AND end_ms > ? AND start_ms < ? ORDER BY channel_id, seq`,
			append(args, ms(from), ms(to))...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			e, err := scanEntry(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out[e.Channel] = append(out[e.Channel], e)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
