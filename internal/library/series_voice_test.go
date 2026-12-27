package library

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/db/dbtest"
	"github.com/antresol-app/antresol/internal/voices"
)

func TestSeriesVoice(t *testing.T) {
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx, r := context.Background(), NewRepo(d)
	res, err := d.Exec(`INSERT INTO users(name, avatar) VALUES('Мама', 'grad-1')`)
	if err != nil {
		t.Fatal(err)
	}
	uid, _ := res.LastInsertId()
	pick := func(name string, episode int, byHand bool) VoicePick {
		return VoicePick{Voice: voices.Of(name, "ru", ""), Season: 1, Episode: episode, ByHand: byHand, Source: "online", Options: []string{name, "NewStudio"}}
	}
	keep := func(p VoicePick, played time.Duration) {
		t.Helper()
		if err := r.KeepSeriesVoice(ctx, uid, 42, p, played); err != nil {
			t.Fatal(err)
		}
	}
	habit := func() string {
		t.Helper()
		v, ok, err := r.SeriesHabit(ctx, uid, 42)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return ""
		}
		return v.Name
	}
	count := func(q string) (n int) {
		t.Helper()
		if err := d.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	keep(pick("LostFilm", 1, false), VoiceStay-time.Second)
	if habit() != "" {
		t.Fatal("under 3 minutes counted")
	}
	keep(pick("LostFilm", 1, true), VoiceStay)
	keep(pick("LostFilm", 1, false), VoiceStay+time.Minute) // the next report
	if habit() != "LostFilm" || count(`SELECT COUNT(*) FROM series_voice_picks WHERE by_hand=1`) != 1 || count(`SELECT COUNT(*) FROM series_voice_picks`) != 1 {
		t.Fatal(habit(), count(`SELECT COUNT(*) FROM series_voice_picks`))
	}
	// a change on the way: a short try does not count, the voice stayed in does
	keep(pick("NewStudio", 2, true), time.Minute)
	if habit() != "LostFilm" {
		t.Fatal("a try counted")
	}
	keep(pick("NewStudio", 2, true), VoiceStay)
	if habit() != "NewStudio" {
		t.Fatal(habit())
	}
	for i := range MaxVoicePicks + 5 {
		keep(pick("LostFilm", 10+i, false), VoiceStay)
	}
	if n := count(`SELECT COUNT(*) FROM series_voice_picks`); n != MaxVoicePicks {
		t.Fatal(n)
	}
	// another series and no TMDB id keep apart
	if _, ok, _ := r.SeriesHabit(ctx, uid, 43); ok {
		t.Fatal("another series")
	}
	// a profile's deletion deletes its rows
	if _, err := d.Exec(`DELETE FROM users WHERE id=?`, uid); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT (SELECT COUNT(*) FROM series_voices) + (SELECT COUNT(*) FROM series_voice_picks)`); n != 0 {
		t.Fatal(n)
	}
}
