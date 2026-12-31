// Package progress stores per-user watch progress and the watchlist, and
// derives "continue watching" and "next episode" from them.
package progress

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/heavy"
)

// finishedPercent is the share of the duration after which an item counts as watched.
const finishedPercent = 92

// An audiobook counts as heard from this share of it, or this close to its end.
const (
	listenFinishedPercent = 98
	listenFinishedTailMs  = 30_000
)

// Played time. Players report a position every 10 s while playing (web
// useProgress.ts and the audio engine, the app's ProgressReporter), so the
// time played between two reports of an item is their position delta, as
// long as it is no more than the real time between them at the fastest
// speed: a longer jump is a seek and counts only that real time. A
// backward delta (a seek back, a rewatch) counts nothing; the reports after
// it count again. Reports more than sessionGapMs apart belong to two
// sittings (stopped at 0:10 last week, sought to 2:50 today): the jump
// between them counts one report interval at most, like a first report.
// That includes an offline queue's replay (one position per item, so one
// long delta), which reports cannot tell apart from a new sitting: a
// player that measures its played time sends Spans instead (see Span). What
// position-only reports cannot tell apart either: a pause followed by a
// seek forward no longer than the pause counts as played.
const (
	reportEveryMs = 10_000
	videoMaxRate  = 2     // the app's speed menu (the web has none)
	listenMaxRate = 3     // audiobook.ts RATES
	creditSlackMs = 5_000 // a late tick, rounding, clocks of two devices
	sessionGapMs  = 3 * reportEveryMs
)

// Measured played time. A player that measures what it played itself (the
// iOS app: player time advancing while playing, seeks and pauses left out)
// sends it with its report as Spans: what one sitting has played so far,
// from its start to the report, under a key of the client's. A report that
// carries them (even none) is not inferred from at all: an hour watched
// offline and replayed later counts the hour, on the days it was watched.
// The server keeps how much of each key it credited (played_spans), so a
// report sent twice, or the sitting's later report with more in it, credits
// only what is new; the new part is spread over the UTC days of the time it
// covers. A span counts at most rate × its own length (plus slack), at most
// spanMaxPlays × the item's duration, and only within spanMaxAge.
const (
	spanMaxPlays = 2
	spanMaxAge   = 31 * 24 * time.Hour // the app's queue keeps a write 30 days
	spanKeyMax   = 64
	// SpansMax is the most spans one report may carry.
	SpansMax = 200
)

// Span is time a player measured as played in one sitting: Ms of play
// between From and To (server time), named by the client's Key.
type Span struct {
	Key      string
	From, To time.Time
	Ms       int64
}

// report is a stored or incoming position with its time.
type report struct {
	posMs int64
	at    time.Time
}

// playedMs is the time played from prev (nil: the item's first report,
// when playback began is unknown: one report interval) to cur.
func playedMs(prev *report, cur report, rate float64) int64 {
	from, elapsed := int64(0), int64(reportEveryMs)
	if prev != nil {
		from, elapsed = prev.posMs, cur.at.Sub(prev.at).Milliseconds()
		if elapsed > sessionGapMs {
			elapsed = reportEveryMs // a new sitting: as a first report
		}
	}
	delta := cur.posMs - from
	if delta <= 0 || elapsed <= 0 {
		return 0
	}
	return min(delta, int64(float64(elapsed)*rate)+creditSlackMs)
}

// ErrNotFound is returned by Get when the user has no progress for the item.
var ErrNotFound = errors.New("progress: not found")

// ErrMoved is returned by SaveLocatorIf when the stored place is no longer
// the one the writer saw.
var ErrMoved = errors.New("progress: moved since seen")

// Entry is one progress row, enriched for rendering a card. SeriesID is set
// for episodes (0 for movies). Synthetic entries (the next unwatched episode)
// have PositionMs 0 unless that episode was partially watched before.
type Entry struct {
	UserID     int64     `json:"user_id"`
	ItemID     int64     `json:"item_id"`
	SeriesID   int64     `json:"series_id,omitempty"`
	PositionMs int64     `json:"position_ms"`
	DurationMs int64     `json:"duration_ms"`
	Finished   bool      `json:"finished"`
	UpdatedAt  time.Time `json:"updated_at"`
	// Locator is the reading position of a book or comic volume (CFI for
	// EPUB/FB2, "page:N" for PDF and comics); PositionMs/DurationMs then
	// hold the read fraction scaled to FractionScale.
	Locator string `json:"locator,omitempty"`
	// ViaFamily is the Family profile whose watching wrote the row (0: the
	// profile's own).
	ViaFamily int64 `json:"viaFamily,omitempty"`
}

// FractionScale is duration_ms of a reading position: position_ms is the
// read fraction times this.
const FractionScale = 1_000_000

// readFinished is the read fraction from which a book counts as read.
const readFinished = 0.98

// Store is the progress/watchlist repository.
type Store struct {
	db  *sql.DB
	Now func() time.Time // overridable in tests
	// OnWatchedChange, when set, is called after a write that may have
	// changed whether an item counts as watched: a position reaching the
	// watched mark for the first time, and every «watched» / «unwatched»
	// mark (once per series for a mark of many, MarkManyWatchedAt). Any
	// caller, any client.
	OnWatchedChange func(ctx context.Context, userID, itemID int64)
	// OnPlayed, when set, is called after a player's report (PlayedAt,
	// ListenedAt) that is under heavy.PlayingFor old: the item is playing
	// now. A replayed offline queue, an import and a «watched» mark are not.
	OnPlayed func(itemID int64)
	// OnTouched, when set, is called after a position was written by any
	// report (a player's, an import's, a stale one too: PlayedAt,
	// ListenedAt, Save, SaveAt, SaveListenAt, SaveLocator), once per report
	// and not for one that failed: the profile has the item in its hands
	// (what it was told about it is seen). Not for a «watched» mark.
	OnTouched func(ctx context.Context, userID, itemID int64)
}

// finishedBefore: the item already counts as watched for the user.
func (s *Store) finishedBefore(ctx context.Context, userID, itemID int64) bool {
	var fin int
	err := s.db.QueryRowContext(ctx, `SELECT finished FROM progress WHERE user_id=? AND item_id=?`, userID, itemID).Scan(&fin)
	return err == nil && fin != 0
}

func New(d *sql.DB) *Store { return &Store{db: d, Now: time.Now} }

// Fixed-width so lexicographic order equals chronological order.
const tsLayout = "2006-01-02T15:04:05.000000000Z"

func (s *Store) ts() string { return s.Now().UTC().Format(tsLayout) }

func parseTS(v string) (time.Time, error) {
	t, err := time.Parse(tsLayout, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("progress: bad timestamp %q: %w", v, err)
	}
	return t, nil
}

const selectEntry = `SELECT p.user_id, p.item_id, COALESCE(CASE WHEN i.kind='episode' THEN se.parent_id END, 0),
  p.position_ms, p.duration_ms, p.finished, p.updated_at, p.locator, p.via_family
  FROM progress p JOIN items i ON i.id=p.item_id LEFT JOIN items se ON se.id=i.parent_id `

type scanner interface{ Scan(...any) error }

func scanEntry(r scanner) (Entry, error) {
	var e Entry
	var fin int
	var ts string
	err := r.Scan(&e.UserID, &e.ItemID, &e.SeriesID, &e.PositionMs, &e.DurationMs, &fin, &ts, &e.Locator, &e.ViaFamily)
	if err != nil {
		return e, err
	}
	e.Finished = fin != 0
	e.UpdatedAt, err = parseTS(ts)
	return e, err
}

// Save records the playback position now; finished is set once position
// reaches 92% of duration.
func (s *Store) Save(ctx context.Context, userID, itemID, posMs, durMs int64) error {
	return s.SaveAt(ctx, userID, itemID, posMs, durMs, time.Time{})
}

// SaveAt records the playback position as of at (zero: now). The write is
// ignored when the stored position is newer than at: an offline queue
// replayed later does not overwrite fresher progress from another device.
// at is clamped to now, so a client clock running ahead cannot block
// later writes. It adds nothing to the played time (imports, sharing):
// a player's report goes through PlayedAt.
func (s *Store) SaveAt(ctx context.Context, userID, itemID, posMs, durMs int64, at time.Time) error {
	return s.saveVideo(ctx, userID, itemID, posMs, durMs, at, 0, nil)
}

// PlayedAt is SaveAt for a position a player reported: it also adds the
// time played since the previous report to watch_time (see playedMs).
func (s *Store) PlayedAt(ctx context.Context, userID, itemID, posMs, durMs int64, at time.Time) error {
	return s.saveVideo(ctx, userID, itemID, posMs, durMs, at, videoMaxRate, nil)
}

// PlayedSpansAt is PlayedAt for a player that measured its played time:
// spans (non-nil, empty too) are credited instead of the time inferred from
// the positions, a stale report's too (see Span).
func (s *Store) PlayedSpansAt(ctx context.Context, userID, itemID, posMs, durMs int64, at time.Time, spans []Span) error {
	return s.saveVideo(ctx, userID, itemID, posMs, durMs, at, videoMaxRate, measured(spans))
}

// measured makes a nil list of spans an empty one: measured, nothing played.
func measured(spans []Span) *[]Span {
	if spans == nil {
		spans = []Span{}
	}
	return &spans
}

func (s *Store) saveVideo(ctx context.Context, userID, itemID, posMs, durMs int64, at time.Time, rate float64, spans *[]Span) error {
	posMs, durMs = max(posMs, 0), max(durMs, 0)
	fin := 0
	if Watched(posMs, durMs) {
		fin = 1
	}
	return s.write(ctx, userID, itemID, posMs, durMs, fin, "", at, rate, spans, true, nil)
}

// Watched is the video rule of Save: a position counts as watched from
// 92% of a known duration.
func Watched(posMs, durMs int64) bool { return durMs > 0 && posMs*100 >= durMs*finishedPercent }

// SaveListenAt records an audiobook position with the stale-write rule of
// SaveAt. A book of many hours counts as heard only at its real end: from
// 98% of it or within its last 30 seconds (92% would leave an hour unheard).
// Like SaveAt it adds no played time: a player's report goes through
// ListenedAt.
func (s *Store) SaveListenAt(ctx context.Context, userID, itemID, posMs, durMs int64, at time.Time) error {
	return s.saveListen(ctx, userID, itemID, posMs, durMs, at, 0, nil)
}

// ListenedAt is SaveListenAt for a position a player reported, adding the
// time played to watch_time (book time: an hour of the book heard at 2×
// counts an hour, as the position always did).
func (s *Store) ListenedAt(ctx context.Context, userID, itemID, posMs, durMs int64, at time.Time) error {
	return s.saveListen(ctx, userID, itemID, posMs, durMs, at, listenMaxRate, nil)
}

// ListenedSpansAt is ListenedAt with measured played time, as PlayedSpansAt.
func (s *Store) ListenedSpansAt(ctx context.Context, userID, itemID, posMs, durMs int64, at time.Time, spans []Span) error {
	return s.saveListen(ctx, userID, itemID, posMs, durMs, at, listenMaxRate, measured(spans))
}

func (s *Store) saveListen(ctx context.Context, userID, itemID, posMs, durMs int64, at time.Time, rate float64, spans *[]Span) error {
	posMs, durMs = max(posMs, 0), max(durMs, 0)
	fin := 0
	if durMs > 0 && (posMs*100 >= durMs*listenFinishedPercent || durMs-posMs <= listenFinishedTailMs) {
		fin = 1
	}
	return s.write(ctx, userID, itemID, posMs, durMs, fin, "", at, rate, spans, true, nil)
}

// SaveLocator records a reading position (locator) with its read fraction
// (0..1) as of at (zero: now), with the stale-write rule of SaveAt; the
// book counts as read from a fraction of 0.98.
func (s *Store) SaveLocator(ctx context.Context, userID, itemID int64, locator string, fraction float64, at time.Time) error {
	return s.saveLocator(ctx, userID, itemID, locator, fraction, at, nil)
}

// SaveLocatorIf is SaveLocator for a writer that saw the place as of seen
// (to the millisecond; zero: saw nothing stored): when the stored place is
// of another time, nothing is written and the answer is ErrMoved. The time of
// a place is its row's, else that of its «unwatched» mark.
func (s *Store) SaveLocatorIf(ctx context.Context, userID, itemID int64, locator string, fraction float64, at, seen time.Time) error {
	return s.saveLocator(ctx, userID, itemID, locator, fraction, at, &seen)
}

func (s *Store) saveLocator(ctx context.Context, userID, itemID int64, locator string, fraction float64, at time.Time, seen *time.Time) error {
	if !(fraction > 0) { // NaN too
		fraction = 0
	}
	fraction = min(fraction, 1)
	fin := 0
	if fraction >= readFinished {
		fin = 1
	}
	return s.write(ctx, userID, itemID, int64(math.Round(fraction*FractionScale)), FractionScale, fin, locator, at, 0, nil, true, seen)
}

// placedAt is when the place in an item was last set: the row's time, else
// that of the «unwatched» mark, else zero.
func placedAt(ctx context.Context, q querier, userID, itemID int64) (time.Time, error) {
	var ts string
	err := q.QueryRowContext(ctx, `SELECT COALESCE(
	  (SELECT updated_at FROM progress WHERE user_id=?1 AND item_id=?2),
	  (SELECT cleared_at FROM progress_cleared WHERE user_id=?1 AND item_id=?2), '')`, userID, itemID).Scan(&ts)
	if err != nil || ts == "" {
		return time.Time{}, err
	}
	return parseTS(ts)
}

// upsertSQL is the stale-write rule: a write older than the stored row, or
// not newer than the item's «unwatched» mark (progress_cleared), changes
// nothing. Arguments: the row (8: the last is via_family, 0 for the
// profile's own write, the Family's id for its write carried to a member),
// then user, item and updated_at again.
const upsertSQL = `INSERT INTO progress(user_id,item_id,position_ms,duration_ms,finished,updated_at,locator,via_family)
  SELECT ?,?,?,?,?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM progress_cleared WHERE user_id=? AND item_id=? AND cleared_at>=?)
  ON CONFLICT(user_id,item_id) DO UPDATE SET position_ms=excluded.position_ms, duration_ms=excluded.duration_ms,
  finished=excluded.finished, updated_at=excluded.updated_at, locator=excluded.locator, via_family=excluded.via_family
  WHERE progress.updated_at < excluded.updated_at`

// WriteAt records a video position as of at (zero: now) with the rules of
// SaveAt, for a position handed over from another device: it is not
// watching, so it adds no played time and calls neither OnTouched nor
// OnPlayed. A Family's write reaches its members like any other.
func (s *Store) WriteAt(ctx context.Context, userID, itemID, posMs, durMs int64, at time.Time) error {
	posMs, durMs = max(posMs, 0), max(durMs, 0)
	fin := 0
	if Watched(posMs, durMs) {
		fin = 1
	}
	return s.write(ctx, userID, itemID, posMs, durMs, fin, "", at, 0, nil, false, nil)
}

// write writes the row with the stale-write rule; rate > 0 also credits the
// time played: spans when the player measured it (non-nil), else the time
// since the stored report (at most rate × real time). touch: call OnTouched
// after it. seen (non-nil): write only while the place is as of then (see
// SaveLocatorIf), checked in the write's own transaction. Within a Family (the writer is a Family profile or a member of
// one) the write and what follows from it (fanWrite) are one transaction.
func (s *Store) write(ctx context.Context, userID, itemID, posMs, durMs int64, fin int, locator string, at time.Time, rate float64, spans *[]Span, touch bool, seen *time.Time) (err error) {
	now := s.Now()
	if at.IsZero() || at.After(now) {
		at = now
	}
	if touch && s.OnTouched != nil {
		defer func() {
			if err == nil {
				s.OnTouched(ctx, userID, itemID)
			}
		}()
	}
	if rate > 0 && s.OnPlayed != nil && now.Sub(at) < heavy.PlayingFor {
		// after the write (the defers below it run first), a stale one too:
		// the player reported all the same
		defer func() {
			if err == nil {
				s.OnPlayed(itemID)
			}
		}()
	}
	ts := at.UTC().Format(tsLayout)
	// a position that newly reaches the watched mark is announced
	notify := s.OnWatchedChange != nil && fin == 1 && !s.finishedBefore(ctx, userID, itemID)
	apply := func(q execer, uid, via int64) (int64, error) {
		res, err := q.ExecContext(ctx, upsertSQL, uid, itemID, posMs, durMs, fin, ts, locator, via, uid, itemID, ts)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}
	role, err := roleOf(ctx, s.db, userID)
	if err != nil {
		return err
	}
	if rate <= 0 && !role.family && !role.member && seen == nil {
		n, err := apply(s.db, userID, 0)
		if err == nil && notify && n > 0 {
			s.OnWatchedChange(ctx, userID, itemID)
		}
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if seen != nil {
		// _txlock=immediate: no other write between this and the commit
		cur, err := placedAt(ctx, tx, userID, itemID)
		if err != nil {
			return err
		}
		if !cur.Truncate(time.Millisecond).Equal(seen.Truncate(time.Millisecond)) {
			return ErrMoved
		}
	}
	var prev *report
	if rate > 0 && spans == nil {
		var prevPos int64
		var prevTS string
		switch err := tx.QueryRowContext(ctx, `SELECT position_ms, updated_at FROM progress WHERE user_id=? AND item_id=?`, userID, itemID).
			Scan(&prevPos, &prevTS); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		default:
			prevAt, err := parseTS(prevTS)
			if err != nil {
				return err
			}
			prev = &report{posMs: prevPos, at: prevAt}
		}
	}
	n, err := fanWrite(ctx, tx, role, userID, itemID, ts, ownRow{pos: posMs, dur: durMs, locator: locator, played: fin},
		func(uid, via int64) (int64, error) { return apply(tx, uid, via) })
	if err != nil {
		return err
	}
	if rate > 0 && spans != nil {
		// measured on the device: counts even when the position is stale
		// (watched offline while another device moved on)
		if err := creditSpans(ctx, tx, userID, itemID, durMs, rate, now, *spans); err != nil {
			return err
		}
	} else if ms := playedMs(prev, report{posMs: posMs, at: at}, rate); n > 0 && rate > 0 && ms > 0 {
		// a stale write: nothing played since
		if _, err := tx.ExecContext(ctx, `INSERT INTO watch_time(user_id,item_id,day,ms) VALUES(?,?,?,?)
		  ON CONFLICT(user_id,item_id,day) DO UPDATE SET ms=watch_time.ms+excluded.ms`,
			userID, itemID, at.UTC().Format(time.DateOnly), ms); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if notify && n > 0 {
		s.OnWatchedChange(ctx, userID, itemID)
	}
	return nil
}

// Get returns the user's progress for an item, or ErrNotFound.
func (s *Store) Get(ctx context.Context, userID, itemID int64) (Entry, error) {
	e, err := scanEntry(s.db.QueryRowContext(ctx, selectEntry+`WHERE p.user_id=? AND p.item_id=?`, userID, itemID))
	if errors.Is(err, sql.ErrNoRows) {
		return Entry{}, ErrNotFound
	}
	return e, err
}

// MarkWatched is MarkWatchedAt as of now.
func (s *Store) MarkWatched(ctx context.Context, userID, itemID int64, watched bool) error {
	return s.MarkWatchedAt(ctx, userID, itemID, watched, time.Time{})
}

// MarkWatchedAt marks an item watched (position = duration when known) or
// unwatched as of at (zero or in the future: now). Unwatched deletes the
// progress row and keeps the time as a tombstone (progress_cleared): a
// write that is not newer (an offline queue replayed later, a «finished»
// position too) no longer brings the position or the mark back. Both keep
// the stale-write rule: a mark older than the stored state changes nothing.
//
// Within a Family: a member's mark is its own write (its own mark follows
// it, see fanWrite; «unwatched» takes the mark away); a Family's «watched»
// reaches its members, and its «unwatched» takes back the rows it wrote
// there (unwatchFanned).
func (s *Store) MarkWatchedAt(ctx context.Context, userID, itemID int64, watched bool, at time.Time) error {
	return s.MarkManyWatchedAt(ctx, userID, []int64{itemID}, watched, at)
}

// MarkManyWatchedAt is MarkWatchedAt for all the items or, on an error, for
// none. OnWatchedChange is called for one of the items of each series.
func (s *Store) MarkManyWatchedAt(ctx context.Context, userID int64, itemIDs []int64, watched bool, at time.Time) error {
	if len(itemIDs) == 0 {
		return nil
	}
	now := s.Now()
	if at.IsZero() || at.After(now) {
		at = now
	}
	ts := at.UTC().Format(tsLayout)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	role, err := roleOf(ctx, tx, userID)
	if err != nil {
		return err
	}
	for _, id := range itemIDs {
		if err := markWatched(ctx, tx, role, userID, id, watched, ts); err != nil {
			return err
		}
	}
	notify := itemIDs
	if s.OnWatchedChange != nil && len(itemIDs) > 1 {
		if notify, err = onePerSeries(ctx, tx, itemIDs); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if s.OnWatchedChange != nil {
		for _, id := range notify {
			s.OnWatchedChange(ctx, userID, id)
		}
	}
	return nil
}

// onePerSeries leaves the first of the items of each series (or comic); an
// item of none stays.
func onePerSeries(ctx context.Context, q querier, itemIDs []int64) ([]int64, error) {
	var out []int64
	seen := map[int64]bool{}
	for _, id := range itemIDs {
		series, _, err := seriesOfItem(ctx, q, id)
		if err != nil {
			return nil, err
		}
		if series != 0 && seen[series] {
			continue
		}
		seen[series] = true
		out = append(out, id)
	}
	return out, nil
}

// markWatched is MarkWatchedAt of one item in tx, as of ts.
func markWatched(ctx context.Context, tx *sql.Tx, role famRole, userID, itemID int64, watched bool, ts string) error {
	if watched {
		_, err := fanWrite(ctx, tx, role, userID, itemID, ts, ownRow{played: 1, watched: true}, func(uid, via int64) (int64, error) {
			res, err := tx.ExecContext(ctx, `INSERT INTO progress(user_id,item_id,position_ms,duration_ms,finished,updated_at,via_family)
			  SELECT ?,?,0,0,1,?,? WHERE NOT EXISTS (SELECT 1 FROM progress_cleared WHERE user_id=? AND item_id=? AND cleared_at>?)
			  ON CONFLICT(user_id,item_id) DO UPDATE SET position_ms=progress.duration_ms, finished=1, updated_at=excluded.updated_at,
			  via_family=excluded.via_family WHERE progress.updated_at <= excluded.updated_at`,
				uid, itemID, ts, via, uid, itemID, ts)
			if err != nil {
				return 0, err
			}
			return res.RowsAffected()
		})
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM progress WHERE user_id=? AND item_id=? AND updated_at<=?`, userID, itemID, ts); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO progress_cleared(user_id,item_id,cleared_at) VALUES(?,?,?)
	  ON CONFLICT(user_id,item_id) DO UPDATE SET cleared_at=excluded.cleared_at WHERE progress_cleared.cleared_at < excluded.cleared_at`,
		userID, itemID, ts); err != nil {
		return err
	}
	if role.member {
		if err := unwatchOwn(ctx, tx, userID, itemID, ts); err != nil {
			return err
		}
	}
	if role.family {
		return unwatchFanned(ctx, tx, userID, itemID, ts)
	}
	return nil
}

// ClearedAt is when the item was last marked unwatched (ok false: never).
func (s *Store) ClearedAt(ctx context.Context, userID, itemID int64) (time.Time, bool, error) {
	var ts string
	err := s.db.QueryRowContext(ctx, `SELECT cleared_at FROM progress_cleared WHERE user_id=? AND item_id=?`, userID, itemID).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	t, err := parseTS(ts)
	return t, err == nil, err
}

// EpisodeAfter is the episode after itemID in its series (season and
// episode order; specials are never "after"), whoever watched what. ok is
// false for the last one and for anything that is not an episode.
func (s *Store) EpisodeAfter(ctx context.Context, itemID int64) (int64, bool, error) {
	var series sql.NullInt64
	var season, number int64
	err := s.db.QueryRowContext(ctx, `SELECT s.parent_id, COALESCE(e.season_no,0), COALESCE(e.episode_no,0)
		FROM items e JOIN items s ON s.id=e.parent_id WHERE e.id=? AND e.kind='episode'`, itemID).Scan(&series, &season, &number)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !series.Valid) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	var next int64
	err = s.db.QueryRowContext(ctx, `SELECT e.id FROM items e JOIN items s ON s.id=e.parent_id
		WHERE s.parent_id=? AND e.kind='episode' AND e.missing_since IS NULL AND COALESCE(e.season_no,0)>0
		  AND (COALESCE(e.season_no,0) > ? OR (COALESCE(e.season_no,0)=? AND COALESCE(e.episode_no,0) > ?))
		ORDER BY e.season_no, e.episode_no, e.id LIMIT 1`, series.Int64, season, season, number).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return next, err == nil, err
}

type episode struct {
	id, season, number int64
}

// orderedEpisodes lists a series' episodes: regular seasons first by
// (season, episode), then specials (season 0).
func (s *Store) orderedEpisodes(ctx context.Context, seriesID int64) ([]episode, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT e.id, COALESCE(e.season_no,0), COALESCE(e.episode_no,0)
	  FROM items e JOIN items se ON se.id=e.parent_id WHERE e.kind='episode' AND se.parent_id=? AND e.missing_since IS NULL`, seriesID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var eps []episode
	for rows.Next() {
		var e episode
		if err := rows.Scan(&e.id, &e.season, &e.number); err != nil {
			return nil, err
		}
		eps = append(eps, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(eps, func(i, j int) bool {
		a, b := eps[i], eps[j]
		if (a.season == 0) != (b.season == 0) {
			return b.season == 0
		}
		if a.season != b.season {
			return a.season < b.season
		}
		if a.number != b.number {
			return a.number < b.number
		}
		return a.id < b.id
	})
	return eps, nil
}

// NextEpisode picks the episode to watch next in a series: starting from the
// most recently watched one (itself, if unfinished), the first unfinished
// episode after it, wrapping around to earlier unwatched ones. With no
// history it is the first episode. ok is false when everything is watched
// or the series has no episodes.
func (s *Store) NextEpisode(ctx context.Context, userID, seriesID int64) (int64, bool, error) {
	return s.nextEpisode(ctx, userID, seriesID, false)
}

// OwnNextEpisode is NextEpisode from the profile's own rows only, leaving
// out what a Family wrote (the family view of a member).
func (s *Store) OwnNextEpisode(ctx context.Context, userID, seriesID int64) (int64, bool, error) {
	return s.nextEpisode(ctx, userID, seriesID, true)
}

// ownOnlyCond leaves out the rows a Family wrote (ownOnly), for a query
// whose progress table is p.
func ownOnlyCond(ownOnly bool) string {
	if ownOnly {
		return ` AND p.via_family=0`
	}
	return ""
}

// nextEpisode is NextEpisode; ownOnly: from the profile's own rows only.
func (s *Store) nextEpisode(ctx context.Context, userID, seriesID int64, ownOnly bool) (int64, bool, error) {
	eps, err := s.orderedEpisodes(ctx, seriesID)
	if err != nil || len(eps) == 0 {
		return 0, false, err
	}
	// CROSS JOIN: from the series' episodes to their rows, not through the
	// user's whole history
	rows, err := s.db.QueryContext(ctx, `SELECT p.item_id, p.finished FROM items se
	  CROSS JOIN items e ON e.parent_id=se.id CROSS JOIN progress p ON p.item_id=e.id
	  WHERE p.user_id=? AND e.kind='episode' AND se.parent_id=? AND e.missing_since IS NULL`+ownOnlyCond(ownOnly)+` ORDER BY p.updated_at DESC, p.rowid DESC`, userID, seriesID)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	finished := map[int64]bool{}
	var last int64
	for rows.Next() {
		var id int64
		var f int
		if err := rows.Scan(&id, &f); err != nil {
			return 0, false, err
		}
		if last == 0 {
			last = id
		}
		finished[id] = f != 0
	}
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	var regular, specials []episode
	for _, e := range eps {
		if e.season == 0 {
			specials = append(specials, e)
		} else {
			regular = append(regular, e)
		}
	}
	start := 0
	for i, e := range regular {
		if e.id == last {
			start = i
			break
		}
	}
	for k := 0; k < len(regular); k++ {
		e := regular[(start+k)%len(regular)]
		if !finished[e.id] {
			return e.id, true, nil
		}
	}
	for _, e := range specials {
		if !finished[e.id] {
			return e.id, true, nil
		}
	}
	return 0, false, nil
}

// SeriesWatched reports whether the user finished every regular episode of
// a series (specials do not count); false for a series with none.
func (s *Store) SeriesWatched(ctx context.Context, userID, seriesID int64) (bool, error) {
	var total, done int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(p.item_id) FROM items e JOIN items se ON se.id=e.parent_id
	  LEFT JOIN progress p ON p.item_id=e.id AND p.user_id=? AND p.finished=1
	  WHERE e.kind='episode' AND se.parent_id=? AND e.missing_since IS NULL AND COALESCE(e.season_no,0)>0`, userID, seriesID).Scan(&total, &done)
	return total > 0 && done == total, err
}

// WatchedOf is, of the movies (or other leaf items) and series ids, the
// ones the user watched: a leaf finished, a series by SeriesWatched's rule.
// One query for each list, whatever their length.
func (s *Store) WatchedOf(ctx context.Context, userID int64, items, series []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(items) > 0 {
		rows, err := s.db.QueryContext(ctx, `SELECT item_id FROM progress WHERE user_id=? AND finished=1 AND item_id IN `+db.In(len(items)),
			append([]any{userID}, db.Args(items)...)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(series) > 0 {
		rows, err := s.db.QueryContext(ctx, `SELECT se.parent_id, COUNT(*), COUNT(p.item_id) FROM items e JOIN items se ON se.id=e.parent_id
		  LEFT JOIN progress p ON p.item_id=e.id AND p.user_id=? AND p.finished=1
		  WHERE e.kind='episode' AND se.parent_id IN `+db.In(len(series))+` AND e.missing_since IS NULL AND COALESCE(e.season_no,0)>0
		  GROUP BY se.parent_id`, append([]any{userID}, db.Args(series)...)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var total, done int
			if err := rows.Scan(&id, &total, &done); err != nil {
				rows.Close()
				return nil, err
			}
			if total > 0 && done == total {
				out[id] = true
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SeasonsWatchedOf is, of the season ids, the ones the user watched:
// every episode of the season in the library finished (a season with none
// is not watched). One grouped query, whatever the list's length.
func (s *Store) SeasonsWatchedOf(ctx context.Context, userID int64, seasons []int64) (map[int64]bool, error) {
	return s.allChildrenFinished(ctx, userID, "episode", seasons)
}

// ComicsReadOf is, of the comic series ids, the ones the user read: every
// volume of the series in the library finished (a series with none is not
// read). One grouped query, whatever the list's length.
func (s *Store) ComicsReadOf(ctx context.Context, userID int64, series []int64) (map[int64]bool, error) {
	return s.allChildrenFinished(ctx, userID, "comic_volume", series)
}

// allChildrenFinished is, of the parent ids, the ones whose children of the
// kind in the library are all finished by the user (a parent with none is
// not).
func (s *Store) allChildrenFinished(ctx context.Context, userID int64, kind string, parents []int64) (map[int64]bool, error) {
	out := map[int64]bool{}
	if len(parents) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.parent_id, COUNT(*), COUNT(p.item_id) FROM items e
	  LEFT JOIN progress p ON p.item_id=e.id AND p.user_id=? AND p.finished=1
	  WHERE e.kind=? AND e.parent_id IN `+db.In(len(parents))+` AND e.missing_since IS NULL
	  GROUP BY e.parent_id`, append([]any{userID, kind}, db.Args(parents)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var total, done int
		if err := rows.Scan(&id, &total, &done); err != nil {
			return nil, err
		}
		if total > 0 && done == total {
			out[id] = true
		}
	}
	return out, rows.Err()
}

// InProgress returns the user's unfinished entries of the given kinds
// (e.g. book, comic_volume, audiobook), newest first.
func (s *Store) InProgress(ctx context.Context, userID int64, kinds []string, limit int) ([]Entry, error) {
	return s.entriesOf(ctx, userID, kinds, false, limit)
}

// FinishedOf returns the user's finished entries of the given kinds,
// most recently finished first.
func (s *Store) FinishedOf(ctx context.Context, userID int64, kinds []string, limit int) ([]Entry, error) {
	return s.entriesOf(ctx, userID, kinds, true, limit)
}

func (s *Store) entriesOf(ctx context.Context, userID int64, kinds []string, finished bool, limit int) ([]Entry, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = -1
	}
	fin := 0
	if finished {
		fin = 1
	}
	args := append(append([]any{userID}, db.Args(kinds)...), fin, limit)
	rows, err := s.db.QueryContext(ctx, selectEntry+`WHERE p.user_id=? AND i.kind IN `+db.In(len(kinds))+`
	  AND p.finished=? AND i.missing_since IS NULL ORDER BY p.updated_at DESC, p.rowid DESC LIMIT ?`, args...)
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

// ContinueWatching (video only) returns unfinished movies and, per series, one episode:
// the last watched one if unfinished, else the next unwatched (position 0
// unless partially watched). Newest first. ownOnly: from the profile's own
// rows only, leaving out what a Family wrote.
func (s *Store) ContinueWatching(ctx context.Context, userID int64, limit int, ownOnly bool) ([]Entry, error) {
	top := limit
	if top <= 0 {
		top = -1
	}
	own := ownOnlyCond(ownOnly)
	// only the rows that can be shown: the unfinished movies (and episodes
	// of no series), and the newest row of every series
	all, err := s.list(ctx, selectEntry+`WHERE p.rowid IN (
	    SELECT rowid FROM (SELECT p.rowid FROM progress p JOIN items i ON i.id=p.item_id LEFT JOIN items se ON se.id=i.parent_id
	      WHERE p.user_id=?1 AND p.finished=0 AND (i.kind='movie' OR i.kind='episode' AND se.parent_id IS NULL) AND i.missing_since IS NULL`+own+`
	      ORDER BY p.updated_at DESC, p.rowid DESC LIMIT ?2)
	    UNION ALL
	    SELECT rid FROM (SELECT p.rowid AS rid, ROW_NUMBER() OVER (PARTITION BY se.parent_id ORDER BY p.updated_at DESC, p.rowid DESC) AS n
	      FROM progress p JOIN items i ON i.id=p.item_id JOIN items se ON se.id=i.parent_id
	      WHERE p.user_id=?1 AND i.kind='episode' AND se.parent_id IS NOT NULL AND i.missing_since IS NULL`+own+`) WHERE n=1)
	  ORDER BY p.updated_at DESC, p.rowid DESC`, userID, top)
	if err != nil {
		return nil, err
	}

	// a series whose last watched episode is finished has a next one only
	// while it has an unfinished episode: one query tells which, so the
	// ones watched to the end cost no more than that
	var finishedSeries []int64
	for _, e := range all {
		if e.SeriesID != 0 && e.Finished {
			finishedSeries = append(finishedSeries, e.SeriesID)
		}
	}
	open, err := s.seriesWithUnfinished(ctx, userID, finishedSeries, ownOnly)
	if err != nil {
		return nil, err
	}
	var out []Entry
	var nexts []int64
	for _, e := range all { // newest first
		if limit > 0 && len(out) >= limit {
			break // the rest would be cut
		}
		if !e.Finished {
			out = append(out, e)
			continue
		}
		if !open[e.SeriesID] {
			continue
		}
		next, ok, err := s.nextEpisode(ctx, userID, e.SeriesID, ownOnly)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		nexts = append(nexts, next)
		out = append(out, Entry{UserID: userID, ItemID: next, SeriesID: e.SeriesID, UpdatedAt: e.UpdatedAt})
	}
	// the places of the next episodes started before
	places := map[int64]Entry{}
	for part := range slices.Chunk(nexts, 500) {
		es, err := s.list(ctx, selectEntry+`WHERE p.user_id=? AND p.item_id IN `+db.In(len(part))+` AND i.missing_since IS NULL`+own,
			append([]any{userID}, db.Args(part)...)...)
		if err != nil {
			return nil, err
		}
		for _, e := range es {
			places[e.ItemID] = e
		}
	}
	for i, e := range out {
		if p, ok := places[e.ItemID]; ok {
			p.UpdatedAt = e.UpdatedAt // as recent as the series
			out[i] = p
		}
	}
	return out, nil
}

// seriesWithUnfinished returns which of the series have an episode the user
// has not finished (in the profile's own rows only with ownOnly): the ones
// nextEpisode can answer for.
func (s *Store) seriesWithUnfinished(ctx context.Context, userID int64, seriesIDs []int64, ownOnly bool) (map[int64]bool, error) {
	out := map[int64]bool{}
	for part := range slices.Chunk(seriesIDs, 500) {
		rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT se.parent_id FROM items e JOIN items se ON se.id=e.parent_id
		  WHERE e.kind='episode' AND e.missing_since IS NULL AND se.parent_id IN `+db.In(len(part))+`
		  AND NOT EXISTS (SELECT 1 FROM progress p WHERE p.item_id=e.id AND p.user_id=? AND p.finished<>0`+ownOnlyCond(ownOnly)+`)`, append(db.Args(part), userID)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// AddToWatchlist is idempotent.
func (s *Store) AddToWatchlist(ctx context.Context, userID, itemID int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO watchlist(user_id,item_id,added_at) VALUES(?,?,?)`, userID, itemID, s.ts())
	return err
}

func (s *Store) RemoveFromWatchlist(ctx context.Context, userID, itemID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM watchlist WHERE user_id=? AND item_id=?`, userID, itemID)
	return err
}

// Watchlist returns item ids, most recently added first.
func (s *Store) Watchlist(ctx context.Context, userID int64) ([]int64, error) {
	return s.ids(ctx, `SELECT item_id FROM watchlist WHERE user_id=? ORDER BY added_at DESC, rowid DESC`, userID)
}

// WatchlistOf is Watchlist of the shown items of these kinds.
func (s *Store) WatchlistOf(ctx context.Context, userID int64, kinds []string) ([]int64, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	return s.ids(ctx, `SELECT w.item_id FROM watchlist w JOIN items i ON i.id=w.item_id
	  WHERE w.user_id=? AND i.kind IN `+db.In(len(kinds))+` AND i.missing_since IS NULL ORDER BY w.added_at DESC, w.rowid DESC`,
		append([]any{userID}, db.Args(kinds)...)...)
}

func (s *Store) ids(ctx context.Context, q string, args ...any) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Of returns the users' entries of the items (the family view: other
// profiles' progress on a page), newest first. Missing items are left out.
// ownOnly leaves out the rows a Family wrote (every read of the family view
// passes true: a member is shown watching only what it watched itself).
func (s *Store) Of(ctx context.Context, userIDs, itemIDs []int64, ownOnly bool) ([]Entry, error) {
	if len(userIDs) == 0 || len(itemIDs) == 0 {
		return nil, nil
	}
	args := append(db.Args(userIDs), db.Args(itemIDs)...)
	return s.list(ctx, selectEntry+`WHERE p.user_id IN `+db.In(len(userIDs))+` AND p.item_id IN `+db.In(len(itemIDs))+`
	  AND i.missing_since IS NULL`+ownOnlyCond(ownOnly)+` ORDER BY p.updated_at DESC, p.rowid DESC`, args...)
}

// StartedBy returns the users' unfinished, started entries of the kinds
// updated since `since` (the Home shelf «Семья смотрит»), newest first.
// ownOnly leaves out the rows a Family wrote, as in Of.
func (s *Store) StartedBy(ctx context.Context, userIDs []int64, kinds []string, since time.Time, limit int, ownOnly bool) ([]Entry, error) {
	if len(userIDs) == 0 || len(kinds) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = -1
	}
	args := append(append(db.Args(userIDs), db.Args(kinds)...), since.UTC().Format(tsLayout), limit)
	return s.list(ctx, selectEntry+`WHERE p.user_id IN `+db.In(len(userIDs))+` AND i.kind IN `+db.In(len(kinds))+`
	  AND p.finished=0 AND p.position_ms>0 AND p.updated_at>=? AND i.missing_since IS NULL`+ownOnlyCond(ownOnly)+`
	  ORDER BY p.updated_at DESC, p.rowid DESC LIMIT ?`, args...)
}

func (s *Store) list(ctx context.Context, q string, args ...any) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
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

// Adopt is «Продолжить с места …»: from's position in an item (a time, or
// a reading locator with its fraction) becomes to's own, as of now. from's
// own place counts, not a row a Family wrote into from (take that from the
// Family). Only to's row is written (and, to being a Family, its members'
// rows, with the stale-write rule; to being a member, its own mark: see
// fanWrite). It adds no played time: the jump is not watching, and the next
// report of to's player counts from here. ok is false when from has no
// unfinished position there (nothing is written).
func (s *Store) Adopt(ctx context.Context, from, to, itemID int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var pos, dur int64
	var loc string
	err = tx.QueryRowContext(ctx, `SELECT position_ms, duration_ms, locator FROM progress WHERE user_id=? AND item_id=? AND finished=0 AND via_family=0`,
		from, itemID).Scan(&pos, &dur, &loc)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	role, err := roleOf(ctx, tx, to)
	if err != nil {
		return false, err
	}
	ts := s.ts()
	if _, err := fanWrite(ctx, tx, role, to, itemID, ts, ownRow{pos: pos, dur: dur, locator: loc}, func(uid, via int64) (int64, error) {
		q, args := upsertSQL, []any{uid, itemID, pos, dur, 0, ts, loc, via, uid, itemID, ts}
		if via == 0 { // to's own: whatever it had
			q, args = `INSERT INTO progress(user_id,item_id,position_ms,duration_ms,finished,updated_at,locator,via_family) VALUES(?,?,?,?,0,?,?,0)
			  ON CONFLICT(user_id,item_id) DO UPDATE SET position_ms=excluded.position_ms, duration_ms=excluded.duration_ms,
			  finished=0, updated_at=excluded.updated_at, locator=excluded.locator, via_family=0`, []any{uid, itemID, pos, dur, ts, loc}
		}
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// creditSpans adds to watch_time what of spans was not credited before
// (played_spans), spread over the UTC days of the time it covers. All the
// new parts of one report together count at most rate × the time they
// cover (overlaps once): the same hour under many keys is an hour.
func creditSpans(ctx context.Context, tx *sql.Tx, userID, itemID, durMs int64, rate float64, now time.Time, spans []Span) error {
	type credit struct {
		key       string
		start, to time.Time
		seen, ms  int64
	}
	byKey := map[string]int{}
	var todo []credit
	anyNew := false
	for _, sp := range spans {
		if sp.Key == "" || len(sp.Key) > spanKeyMax || sp.Ms <= 0 || sp.To.Before(sp.From) {
			continue
		}
		from, to := sp.From, sp.To
		if ahead := to.Sub(now); ahead > 0 { // a clock ahead: the span ends now
			from, to = from.Add(-ahead), now
		}
		if now.Sub(from) > spanMaxAge {
			continue
		}
		ms := min(sp.Ms, int64(float64(to.Sub(from).Milliseconds())*rate)+creditSlackMs)
		if durMs > 0 {
			ms = min(ms, durMs*spanMaxPlays)
		}
		if i, ok := byKey[sp.Key]; ok { // the same sitting twice: the larger
			if ms > todo[i].ms {
				todo[i].ms, todo[i].to = ms, later(todo[i].to, to)
			}
			continue
		}
		c := credit{key: sp.Key, start: from, to: to, ms: ms}
		var seenItem int64
		var seenTo string
		switch err := tx.QueryRowContext(ctx, `SELECT item_id, ms, to_at FROM played_spans WHERE user_id=? AND key=?`, userID, sp.Key).
			Scan(&seenItem, &c.seen, &seenTo); {
		case errors.Is(err, sql.ErrNoRows):
			anyNew = true
		case err != nil:
			return err
		default:
			if seenItem != itemID {
				continue // a key of another item: not this sitting
			}
			prevTo, err := parseTS(seenTo)
			if err != nil {
				return err
			}
			c.start = later(c.start, prevTo)
		}
		byKey[sp.Key] = len(todo)
		todo = append(todo, c)
	}
	if anyNew {
		if _, err := tx.ExecContext(ctx, `DELETE FROM played_spans WHERE user_id=? AND to_at<?`,
			userID, now.Add(-spanMaxAge).UTC().Format(tsLayout)); err != nil {
			return err
		}
	}
	todo = slices.DeleteFunc(todo, func(c credit) bool { return c.ms <= c.seen })
	sort.SliceStable(todo, func(i, j int) bool { return todo[i].start.Before(todo[j].start) })
	// the union of the new parts [start, to)
	var covered time.Duration
	var end time.Time
	for _, c := range todo {
		s := later(c.start, end)
		if c.to.After(s) {
			covered += c.to.Sub(s)
		}
		end = later(end, c.to)
	}
	var budget int64
	if covered > 0 { // nothing new covered (a retry): nothing, not the slack
		budget = int64(float64(covered.Milliseconds())*rate) + creditSlackMs
	}
	for _, c := range todo {
		// a key left without credit is kept too (its time is covered by
		// another): a retry must not credit it again
		delta := max(min(c.ms-c.seen, budget), 0)
		budget -= delta
		for day, part := range splitDays(c.start, c.to, delta) {
			if part == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO watch_time(user_id,item_id,day,ms) VALUES(?,?,?,?)
			  ON CONFLICT(user_id,item_id,day) DO UPDATE SET ms=watch_time.ms+excluded.ms`, userID, itemID, day, part); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO played_spans(user_id,key,item_id,ms,to_at) VALUES(?,?,?,?,?)
		  ON CONFLICT(user_id,key) DO UPDATE SET ms=excluded.ms, to_at=MAX(played_spans.to_at, excluded.to_at)`,
			userID, c.key, itemID, c.seen+delta, later(c.to, c.start).UTC().Format(tsLayout)); err != nil {
			return err
		}
	}
	return nil
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// splitDays spreads ms over the UTC days of [from, to) by their share of
// it (all on to's day when the span is empty).
func splitDays(from, to time.Time, ms int64) map[string]int64 {
	from, to = from.UTC(), to.UTC()
	out := map[string]int64{}
	total := to.Sub(from)
	if total <= 0 {
		out[to.Format(time.DateOnly)] = ms
		return out
	}
	left := ms
	for cur := from; cur.Before(to); {
		next := time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, time.UTC)
		if !next.Before(to) {
			out[cur.Format(time.DateOnly)] += left // the rest: no rounding lost
			break
		}
		part := int64(float64(ms) * float64(next.Sub(cur)) / float64(total))
		out[cur.Format(time.DateOnly)] += part
		left -= part
		cur = next
	}
	return out
}
