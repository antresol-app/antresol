package api

import (
	"testing"
	"time"
)

// A phone that watched a saved copy without the server sends each position
// as of when it was made, the next time it reaches the server. The server
// takes the viewing at that time: the watched mark, «Продолжить» and its
// order, and the next episode follow the offline viewing, and a newer place
// from another device is never overwritten by the older replay.
func TestOfflineViewingReplayedLater(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	series, eps := e.series("Сёгун", "16+", 3)
	film, _ := e.movie("Брат", "16+", "0123456789")
	wire := func(d time.Duration) string { return time.Now().Add(d).UTC().Format("2006-01-02T15:04:05.000Z") }
	at := func(wire string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339, wire)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	continueIDs := func() []int64 {
		t.Helper()
		sh := e.homeShelf(e.admin, "", "continue")
		if sh == nil {
			t.Fatal("no continue shelf")
		}
		var ids []int64
		for _, c := range sh.Cards {
			ids = append(ids, c.ID)
		}
		return ids
	}

	// 1. Episode 1 watched to its end on a plane, two hours ago; sent now.
	offline := wire(-2 * time.Hour)
	e.put("/api/progress/"+itoa(eps[0]), `{"positionMs":1300000,"durationMs":1300000,"updatedAt":"`+offline+`"}`, e.admin)
	p := e.myProgress(eps[0], e.admin)
	if !p.Finished || p.PositionMs != 1300000 || p.UpdatedAt == nil {
		t.Fatalf("finished offline: %+v", p)
	}
	// in history with the time it was watched, not the time it was sent
	if got := at(*p.UpdatedAt); !got.Equal(at(offline)) {
		t.Fatalf("updatedAt %v, want the offline time %v", got, at(offline))
	}
	// «Продолжить» moves on to the next episode of the series, not back to the finished one
	ids := continueIDs()
	if len(ids) != 1 || ids[0] != eps[1] {
		t.Fatalf("continue after the offline finish: %v, want the next episode %d", ids, eps[1])
	}

	// 2. A film left half-way an hour ago on the phone: it comes before the
	// show (watched earlier), though it reached the server later than a
	// write made online half an hour ago would have.
	e.put("/api/progress/"+itoa(film), `{"positionMs":3000000,"durationMs":6000000,"updatedAt":"`+wire(-time.Hour)+`"}`, e.admin)
	ids = continueIDs()
	if len(ids) != 2 || ids[0] != film || ids[1] != eps[1] {
		t.Fatalf("continue order: %v, want the film %d (an hour ago) before the next episode %d (two hours ago)", ids, film, eps[1])
	}

	// 3. Another device watched episode 2 for a while 30 minutes ago. The
	// phone's older offline replay of the same episode (an hour ago) is
	// ignored; a newer one (10 minutes ago) wins.
	newer := wire(-30 * time.Minute)
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":400000,"durationMs":1300000,"updatedAt":"`+newer+`"}`, e.admin)
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":10000,"durationMs":1300000,"updatedAt":"`+wire(-time.Hour)+`"}`, e.admin)
	p = e.myProgress(eps[1], e.admin)
	if p.PositionMs != 400000 || p.UpdatedAt == nil || !at(*p.UpdatedAt).Equal(at(newer)) {
		t.Fatalf("an older offline write overwrote a newer one: %+v", p)
	}
	later := wire(-10 * time.Minute)
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":900000,"durationMs":1300000,"updatedAt":"`+later+`"}`, e.admin)
	if p = e.myProgress(eps[1], e.admin); p.PositionMs != 900000 || !at(*p.UpdatedAt).Equal(at(later)) {
		t.Fatalf("a newer offline write was not applied: %+v", p)
	}

	// 4. The same write sent again (the answer of the first send was lost) changes nothing.
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":900000,"durationMs":1300000,"updatedAt":"`+later+`"}`, e.admin)
	if p = e.myProgress(eps[1], e.admin); p.PositionMs != 900000 || p.Finished {
		t.Fatalf("a repeated send: %+v", p)
	}

	// 5. Episode 2 finished offline five minutes ago: the series goes on at episode 3,
	// and the series page's own place follows.
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":1290000,"durationMs":1300000,"updatedAt":"`+wire(-5*time.Minute)+`"}`, e.admin)
	if p = e.myProgress(eps[1], e.admin); !p.Finished {
		t.Fatalf("episode 2 finished offline: %+v", p)
	}
	ids = continueIDs()
	if len(ids) != 2 || ids[0] != eps[2] || ids[1] != film {
		t.Fatalf("continue after the second finish: %v, want episode 3 %d then the film %d (series %d)", ids, eps[2], film, series)
	}

	// 6. The film finished offline: it leaves «Продолжить» and counts as watched.
	e.put("/api/progress/"+itoa(film), `{"positionMs":6000000,"durationMs":6000000,"updatedAt":"`+wire(-time.Minute)+`"}`, e.admin)
	if p = e.myProgress(film, e.admin); !p.Finished {
		t.Fatalf("film finished offline: %+v", p)
	}
	for _, id := range continueIDs() {
		if id == film {
			t.Fatalf("a film finished offline is still in «Продолжить»")
		}
	}
}

// A film watched offline for 90 minutes two days ago, sent now with the time
// the app measured ("played"): 90 minutes of watch time on the days it was
// watched; the same report again adds nothing. A report without "played"
// (web, TV apps, older apps) is still inferred from the positions.
func TestOfflineWatchTimeReplayed(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	film, _ := e.movie("Брат", "16+", "0123456789")
	other, _ := e.movie("Сёстры", "16+", "9876543210")
	day := time.Now().UTC().Add(-48 * time.Hour).Truncate(24 * time.Hour)
	from, to := day.Add(23*time.Hour+15*time.Minute), day.Add(24*time.Hour+45*time.Minute)
	w := func(t time.Time) string { return t.Format(time.RFC3339) }
	body := `{"positionMs":5400000,"durationMs":6000000,"updatedAt":"` + w(to) + `",
	  "played":[{"id":"sitting-1","from":"` + w(from) + `","to":"` + w(to) + `","ms":5400000}]}`
	sum := func(item int64, day string) int64 {
		t.Helper()
		var ms int64
		q := `SELECT COALESCE(SUM(ms),0) FROM watch_time WHERE item_id=? AND (?='' OR day=?)`
		if err := e.db.QueryRow(q, item, day, day).Scan(&ms); err != nil {
			t.Fatal(err)
		}
		return ms
	}
	e.put("/api/progress/"+itoa(film), body, e.admin)
	if got := sum(film, ""); got != 5_400_000 {
		t.Fatalf("watch time %d ms, want 90 min", got)
	}
	if a, b := sum(film, day.Format(time.DateOnly)), sum(film, to.Format(time.DateOnly)); a != 2_700_000 || b != 2_700_000 {
		t.Fatalf("per day %d + %d, want 45 min each", a, b)
	}
	e.put("/api/progress/"+itoa(film), body, e.admin) // retried: no answer the first time
	if got := sum(film, ""); got != 5_400_000 {
		t.Fatalf("retried: %d ms", got)
	}
	// a malformed entry is left out, not refused (the queue would resend it forever)
	e.put("/api/progress/"+itoa(film), `{"positionMs":5400000,"durationMs":6000000,"played":[{"id":"","from":"x","ms":1}]}`, e.admin)
	if got := sum(film, ""); got != 5_400_000 {
		t.Fatalf("malformed: %d ms", got)
	}
	// without "played": as before, one report interval for a first report
	e.put("/api/progress/"+itoa(other), `{"positionMs":3600000,"durationMs":6000000,"updatedAt":"`+w(to)+`"}`, e.admin)
	if got := sum(other, ""); got != 25_000 {
		t.Fatalf("inferred: %d ms", got)
	}
}
