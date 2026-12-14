package progress

import (
	"fmt"
	"testing"
	"time"
)

// playEnv: one user and one item, a clock the reports carry explicitly
// (the server's now stays ahead of them).
type playEnv struct {
	*env
	u, item int64
	t0      time.Time
}

func newPlayEnv(t *testing.T) *playEnv {
	e := newEnv(t)
	p := &playEnv{env: e, u: e.user("a"), item: e.movie("Film"), t0: time.Date(2026, 3, 1, 20, 0, 0, 0, time.UTC)}
	e.s.Now = func() time.Time { return p.t0.Add(30 * 24 * time.Hour) }
	return p
}

const filmMs = 3 * 3_600_000

// play reports pos (seconds) at sec seconds after t0, as a player does.
func (p *playEnv) play(sec, pos int) {
	p.t.Helper()
	p.must(p.s.PlayedAt(ctx, p.u, p.item, int64(pos)*1000, filmMs, p.t0.Add(time.Duration(sec)*time.Second)))
}

// played is the user's total played time of the item, seconds.
func (p *playEnv) played() float64 {
	p.t.Helper()
	var ms int64
	if err := p.s.db.QueryRow(`SELECT COALESCE(SUM(ms),0) FROM watch_time WHERE user_id=? AND item_id=?`, p.u, p.item).Scan(&ms); err != nil {
		p.t.Fatal(err)
	}
	return float64(ms) / 1000
}

func (p *playEnv) want(sec float64) {
	p.t.Helper()
	if got := p.played(); got != sec {
		p.t.Fatalf("played %v s, want %v", got, sec)
	}
}

func TestPlayedNaturalPlayback(t *testing.T) {
	p := newPlayEnv(t)
	for s := 10; s <= 600; s += 10 {
		p.play(s, s)
	}
	p.want(600)
}

// The owner's case: a 3-hour film sought to 2:00 and stopped is not two
// hours watched.
func TestPlayedForwardSeekCountsRealTime(t *testing.T) {
	p := newPlayEnv(t)
	p.play(10, 10)
	p.play(20, 20)
	p.play(30, 7200) // sought to 2:00 between two ticks
	p.want(20 + 25)  // 10 s of real time at the fastest speed, plus slack
	p.play(40, 7210)
	p.want(55)
	// the first report sought far already: one report interval at most
	p2 := newPlayEnv(t)
	p2.item = p2.movie("Other")
	p2.play(5, 7200)
	p2.want(25)
}

func TestPlayedBackwardSeekCountsNothing(t *testing.T) {
	p := newPlayEnv(t)
	p.play(10, 10)
	p.play(20, 20)
	p.play(30, 5) // back
	p.want(20)
	p.play(40, 15) // the rewatch counts again
	p.want(30)
}

func TestPlayedPauseResume(t *testing.T) {
	p := newPlayEnv(t)
	p.play(10, 10)
	p.play(15, 15) // paused (the app reports the pause)
	p.play(3600+10, 25)
	p.want(25)
}

// An offline queue keeps one position per item: watched for an hour
// without the server, it comes back as one long delta over a long time,
// which reads as a new sitting: one interval. Sent twice (no answer the
// first time) or after a newer report, it counts nothing more.
func TestPlayedOfflineReplay(t *testing.T) {
	p := newPlayEnv(t)
	p.play(10, 10)
	p.play(3610, 3610)
	p.want(10 + 25)
	p.play(3610, 3610) // the same report again
	p.want(35)
	p.play(3620, 3620)
	p.want(45)
	p.play(3615, 3615) // an older one from another queue: stale
	p.want(45)
	if g, _ := p.s.Get(ctx, p.u, p.item); g.PositionMs != 3_620_000 {
		t.Fatalf("position %d", g.PositionMs)
	}
}

// Stopped at 0:10 last week, sought to 2:50 today to see the ending: the
// jump is not 2:40 watched, at most one report interval.
func TestPlayedSeekInANewSitting(t *testing.T) {
	p := newPlayEnv(t)
	p.play(10, 600)
	p.want(25)
	week := 7 * 24 * 3600
	p.play(week, 170*60)
	p.want(25 + 25)
	p.play(week+10, 170*60+10) // and plays on from there
	p.want(60)
	// a minute's pause, then 10 s more: counts in full
	p.play(week+80, 170*60+20)
	p.want(70)
}

// Two devices on one item: the deltas between their positions are capped
// by the real time, never the gap between the positions.
func TestPlayedTwoDevices(t *testing.T) {
	p := newPlayEnv(t)
	p.play(10, 4000) // device A, far into the film
	p.play(15, 100)  // device B, near the start
	p.play(20, 4010)
	p.play(25, 110)
	if got := p.played(); got > 25+3*(5*2+5) {
		t.Fatalf("played %v s", got)
	}
}

// Imports, sharing and «Отметить как просмотренное» record positions, not
// playing: nothing counts.
func TestPlayedNotFromSaveOrMark(t *testing.T) {
	p := newPlayEnv(t)
	p.must(p.s.SaveAt(ctx, p.u, p.item, 3_600_000, filmMs, p.t0))
	p.must(p.s.SaveListenAt(ctx, p.u, p.item, 7_200_000, filmMs, p.t0.Add(time.Hour)))
	p.must(p.s.MarkWatched(ctx, p.u, p.item, true))
	p.want(0)
}

func TestPlayedAudiobookAtSpeed(t *testing.T) {
	p := newPlayEnv(t)
	ms := func(sec, pos int) {
		p.must(p.s.ListenedAt(ctx, p.u, p.item, int64(pos)*1000, filmMs, p.t0.Add(time.Duration(sec)*time.Second)))
	}
	for s := 10; s <= 100; s += 10 {
		ms(s, 3*s) // 3×: book time is what counts
	}
	p.want(300)
	ms(110, 3000) // a seek
	p.want(300 + 35)
}

func TestPlayedPerDay(t *testing.T) {
	p := newPlayEnv(t)
	p.t0 = time.Date(2026, 3, 1, 23, 59, 50, 0, time.UTC)
	p.play(0, 100)
	p.play(10, 110) // crosses midnight: lands on the day of the report
	var day string
	var ms int64
	if err := p.s.db.QueryRow(`SELECT day, ms FROM watch_time WHERE user_id=? AND ms=10000`, p.u).Scan(&day, &ms); err != nil {
		t.Fatal(err)
	}
	if day != "2026-03-02" {
		t.Fatalf("day %s", day)
	}
}

// measured reports pos (seconds) at sec seconds after t0 with the played
// spans the player measured (offsets in seconds from t0).
func (p *playEnv) measured(sec, pos int, spans ...Span) {
	p.t.Helper()
	p.must(p.s.PlayedSpansAt(ctx, p.u, p.item, int64(pos)*1000, filmMs, p.t0.Add(time.Duration(sec)*time.Second), spans))
}

// span is ms of play from..to seconds after t0 under key.
func (p *playEnv) span(key string, from, to int, playedSec int) Span {
	return Span{Key: key, From: p.t0.Add(time.Duration(from) * time.Second), To: p.t0.Add(time.Duration(to) * time.Second),
		Ms: int64(playedSec) * 1000}
}

func (p *playEnv) day(day string) float64 {
	p.t.Helper()
	var ms int64
	if err := p.s.db.QueryRow(`SELECT COALESCE(SUM(ms),0) FROM watch_time WHERE user_id=? AND item_id=? AND day=?`, p.u, p.item, day).Scan(&ms); err != nil {
		p.t.Fatal(err)
	}
	return float64(ms) / 1000
}

// A 90-minute film watched offline, the queue replayed a month later with
// the time the player measured: 90 minutes, on the day it was watched.
// Sent again (no answer the first time): nothing more.
func TestPlayedMeasuredOfflineReplay(t *testing.T) {
	p := newPlayEnv(t)
	p.measured(5400, 5400, p.span("s1", 0, 5400, 5400))
	p.want(5400)
	if got := p.day("2026-03-01"); got != 5400 {
		t.Fatalf("on the day: %v", got)
	}
	p.measured(5400, 5400, p.span("s1", 0, 5400, 5400)) // retried
	p.want(5400)
	// an older replay of the same sitting (the queue's earlier write sent late)
	p.measured(600, 600, p.span("s1", 0, 600, 600))
	p.want(5400)
}

// A sitting from 23:15 to 0:45 counts 45 minutes on each day.
func TestPlayedMeasuredAcrossMidnight(t *testing.T) {
	p := newPlayEnv(t)
	p.t0 = time.Date(2026, 3, 1, 23, 15, 0, 0, time.UTC)
	p.measured(5400, 5400, p.span("s1", 0, 5400, 5400))
	if a, b := p.day("2026-03-01"), p.day("2026-03-02"); a != 2700 || b != 2700 {
		t.Fatalf("days %v + %v", a, b)
	}
}

// A sitting reported as it grows (online every 10 s, or a queue flushed
// part-way): each report credits what is new, on the days it is new.
func TestPlayedMeasuredGrowingSitting(t *testing.T) {
	p := newPlayEnv(t)
	for s := 10; s <= 600; s += 10 {
		p.measured(s, s, p.span("s1", 0, s, s))
	}
	p.want(600)
	// paused, then a second sitting; the queue sends both, the first unchanged
	p.measured(4200, 1200, p.span("s1", 0, 600, 600), p.span("s2", 3600, 4200, 600))
	p.want(1200)
	// played across midnight (t0 is 20:00): the new part lands after it
	p.measured(4*3600+600, 1200+3600+600, p.span("s1", 0, 600, 600), p.span("s2", 3600, 4*3600+600, 600+3*3600))
	if a, b := p.day("2026-03-01"), p.day("2026-03-02"); a != 600+600+10200 || b != 600 { // 21:10-0:10, 170 of 180 min before midnight
		t.Fatalf("days %v + %v", a, b)
	}
}

// Measured time counts even when the position is stale: another device
// moved on while this one watched offline.
func TestPlayedMeasuredStalePosition(t *testing.T) {
	p := newPlayEnv(t)
	p.play(7200, 100) // the other device, later
	p.want(25)
	p.measured(3600, 3600, p.span("s1", 0, 3600, 3600))
	p.want(25 + 3600)
	if g, _ := p.s.Get(ctx, p.u, p.item); g.PositionMs != 100_000 {
		t.Fatalf("position %d", g.PositionMs)
	}
}

// A report with spans is not inferred from the positions: an empty list (a
// pause right after a beat) counts nothing, the jump of a seek neither.
func TestPlayedMeasuredReplacesInferred(t *testing.T) {
	p := newPlayEnv(t)
	p.measured(10, 10, p.span("s1", 0, 10, 10))
	p.measured(20, 7200) // sought, nothing measured since
	p.want(10)
}

func TestPlayedMeasuredCaps(t *testing.T) {
	p := newPlayEnv(t)
	// more than the span's length at the fastest speed
	p.measured(60, 60, p.span("a", 0, 60, 1000))
	p.want(2*60 + 5)
	// more than twice the item
	p2 := newPlayEnv(t)
	p2.measured(30*3600, 100, p2.span("b", 0, 30*3600, 20*3600))
	p2.want(2 * filmMs / 1000)
	// a key of another item counts nothing here
	p3 := newPlayEnv(t)
	p3.measured(60, 60, p3.span("c", 0, 60, 60))
	other := p3.movie("Other")
	p3.must(p3.s.PlayedSpansAt(ctx, p3.u, other, 120_000, filmMs, p3.t0.Add(2*time.Minute), []Span{p3.span("c", 0, 120, 120)}))
	var ms int64
	if err := p3.s.db.QueryRow(`SELECT COALESCE(SUM(ms),0) FROM watch_time WHERE item_id=?`, other).Scan(&ms); err != nil || ms != 0 {
		t.Fatalf("other item %d %v", ms, err)
	}
	// older than the queue keeps anything: nothing
	p4 := newPlayEnv(t)
	p4.s.Now = func() time.Time { return p4.t0.Add(40 * 24 * time.Hour) }
	p4.measured(60, 60, p4.span("d", 0, 60, 60))
	p4.want(0)
}

func TestPlayedMeasuredAudiobook(t *testing.T) {
	p := newPlayEnv(t)
	p.must(p.s.ListenedSpansAt(ctx, p.u, p.item, 300_000, filmMs, p.t0.Add(100*time.Second), []Span{p.span("a", 0, 100, 300)}))
	p.want(300) // 3×: book time
}

// A merged profile brings its sittings along: a replay into the person
// counts nothing twice.
func TestPlayedMeasuredMerge(t *testing.T) {
	p := newPlayEnv(t)
	p.measured(600, 600, p.span("s1", 0, 600, 600))
	to := p.user("b")
	p.must(p.s.MergeInto(ctx, p.u, to))
	p.u = to
	p.want(600)
	p.measured(600, 600, p.span("s1", 0, 600, 600))
	p.want(600)
}

// Watched offline for an hour, marked «просмотрено» before the queue was
// sent: the app sends its played time with a position older than the mark.
// The hour counts; the mark stays (and «не просмотрено» stays too).
func TestPlayedMeasuredAfterWatchedMark(t *testing.T) {
	p := newPlayEnv(t)
	p.must(p.s.MarkWatchedAt(ctx, p.u, p.item, true, p.t0.Add(2*time.Hour)))
	p.measured(3600-86400, 3600, p.span("s1", 0, 3600, 3600))
	p.want(3600)
	if g, _ := p.s.Get(ctx, p.u, p.item); !g.Finished {
		t.Fatalf("the mark was undone: %+v", g)
	}
	p2 := newPlayEnv(t)
	p2.must(p2.s.MarkWatchedAt(ctx, p2.u, p2.item, false, p2.t0.Add(2*time.Hour)))
	p2.measured(3600-86400, 3600, p2.span("s1", 0, 3600, 3600))
	p2.want(3600)
	if _, err := p2.s.Get(ctx, p2.u, p2.item); err != ErrNotFound {
		t.Fatalf("a position came back after «не просмотрено»: %v", err)
	}
}

// One hour sent under many keys in one report (or the same key twice)
// counts one hour at most: the cap is on the time the report covers, not
// per entry.
func TestPlayedMeasuredOverlapsCountOnce(t *testing.T) {
	p := newPlayEnv(t)
	var spans []Span
	for i := range SpansMax {
		spans = append(spans, p.span(fmt.Sprintf("k%d", i), 0, 3600, 3600))
	}
	p.measured(3600, 3600, spans...)
	p.want(2*3600 + 5) // at most the fastest speed over the hour, once
	p.measured(3600, 3600, spans...)
	p.want(2*3600 + 5) // retried: nothing more

	p2 := newPlayEnv(t)
	p2.measured(3600, 3600, p2.span("s1", 0, 3600, 3600), p2.span("s1", 0, 3600, 3600))
	p2.want(3600)
	// two sittings that do not overlap both count
	p3 := newPlayEnv(t)
	p3.measured(7200, 3600, p3.span("a", 0, 3600, 3600), p3.span("b", 3600, 7200, 3600))
	p3.want(7200)
}
