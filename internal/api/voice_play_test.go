package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/voices"
)

const voicedProbe = `{"Container":"mp4","DurationMs":3000000,"Video":{"Codec":"h264","Height":720,"BitDepth":8},"Audio":[
 {"Index":1,"Codec":"aac","Lang":"rus","Title":"LostFilm","Default":true},
 {"Index":2,"Codec":"aac","Lang":"rus","Title":"MVO Кубик в Кубе"},
 {"Index":3,"Codec":"aac","Lang":"eng","Title":"Original"}]}`

// voiced is a series of n episodes with TMDB id 77, each with the tracks of
// voicedProbe: the episodes' item and file ids.
func (e *libEnv) voiced(n int) (items, files []int64) {
	e.t.Helper()
	series, eps := e.series("Сёгун", "6+", n)
	if _, err := e.db.Exec(`UPDATE items SET tmdb_id=77 WHERE id=?`, series); err != nil {
		e.t.Fatal(err)
	}
	for _, ep := range eps {
		fs, err := e.repo.FilesOf(context.Background(), ep)
		if err != nil || len(fs) != 1 {
			e.t.Fatal(err, fs)
		}
		e.probeJSON(fs[0].ID, voicedProbe)
		files = append(files, fs[0].ID)
	}
	return eps, files
}

func (e *libEnv) playVoice(file int64, audio int, startSec int, c *http.Cookie) {
	e.t.Helper()
	body := fmt.Sprintf(`{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["mp4"]},"audioIndex":%d,"startSec":%d}`, audio, startSec)
	if w := e.do("POST", "/api/play/"+itoa(file), body, c); w.Code != 200 {
		e.t.Fatalf("play: %d %s", w.Code, w.Body)
	}
}

// reports sends n progress reports 5 s apart from fromSec: the most a report
// that follows at once may count.
func (e *libEnv) reports(item int64, fromSec, n int, c *http.Cookie) {
	e.t.Helper()
	for i := 1; i <= n; i++ {
		e.put("/api/progress/"+itoa(item), fmt.Sprintf(`{"positionMs":%d,"durationMs":3000000}`, (fromSec+5*i)*1000), c)
	}
}

func (e *libEnv) habitOf(uid int64) string {
	e.t.Helper()
	v, _, err := e.repo.SeriesHabit(context.Background(), uid, 77)
	if err != nil {
		e.t.Fatal(err)
	}
	return v.Name
}

func (e *libEnv) count(q string) (n int) {
	e.t.Helper()
	if err := e.db.QueryRow(q).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// Library play: three minutes in a track make its voice the series' habit,
// which a change on the way takes over only after three minutes of its own.
func TestVoiceFromLibraryPlay(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	eps, files := e.voiced(3)
	momID, mom := e.profile(`{"name":"Мама"}`)

	e.playVoice(files[0], 1, 0, mom)
	e.reports(eps[0], 0, 35, mom) // 2:55
	if got := e.habitOf(momID); got != "" {
		t.Fatal("under 3 minutes:", got)
	}
	// a jump counts nothing
	e.put("/api/progress/"+itoa(eps[0]), `{"positionMs":1500000,"durationMs":3000000}`, mom)
	if got := e.habitOf(momID); got != "" {
		t.Fatal("a seek counted:", got)
	}
	e.reports(eps[0], 1500, 1, mom)
	if got := e.habitOf(momID); got != "LostFilm" {
		t.Fatal(got)
	}

	// a change by hand: not before 3 minutes in it
	e.put("/api/items/"+itoa(eps[0])+"/track-prefs", `{"audio":{"lang":"rus","title":"MVO Кубик в Кубе"}}`, mom)
	e.playVoice(files[0], 2, 1505, mom)
	e.reports(eps[0], 1505, 12, mom)
	if got := e.habitOf(momID); got != "LostFilm" {
		t.Fatal("a short try:", got)
	}
	e.reports(eps[0], 1565, 24, mom)
	if got := e.habitOf(momID); got != "MVO Кубик в Кубе" {
		t.Fatal(got)
	}
	if n := e.count(`SELECT COUNT(*) FROM series_voice_picks WHERE by_hand=1 AND voice='MVO Кубик в Кубе' AND source='library'
		AND season=1 AND episode=1 AND lang='ru' AND dub='multi' AND options LIKE '%LostFilm%Original%'`); n != 1 {
		t.Fatal(n)
	}
	if n := e.count(`SELECT COUNT(*) FROM series_voice_picks WHERE by_hand=0 AND voice='LostFilm'`); n != 1 {
		t.Fatal("the automatic pick:", n)
	}
	// the admin's own habit is apart
	if got := e.habitOf(1); got != "" {
		t.Fatal(got)
	}
}

// The habit is the starting track of an episode where the series has no
// remembered one of its own; kids and movies are left as they were.
func TestVoiceStartsLibraryTrack(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	eps, files := e.voiced(2)
	momID, mom := e.profile(`{"name":"Мама"}`)
	if tp := e.trackPrefsOf(eps[1], mom); tp.Series != nil {
		t.Fatalf("%+v", tp.Series)
	}
	keep := func(uid int64, name string) {
		t.Helper()
		p := library.VoicePick{Voice: voices.Of(name, "ru", ""), Source: "online"}
		if err := e.repo.KeepSeriesVoice(context.Background(), uid, 77, p, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	keep(momID, "kubik³") // a stream's name of the studio
	tp := e.trackPrefsOf(eps[1], mom)
	if tp.Series == nil || tp.Series.Audio == nil || tp.Series.Audio.Title != "MVO Кубик в Кубе" || tp.Series.Audio.Lang != "rus" || tp.Series.SubtitlesOff {
		t.Fatalf("%+v", tp.Series)
	}
	// a voice no track has: nothing
	keep(momID, "NewStudio")
	if tp := e.trackPrefsOf(eps[1], mom); tp.Series != nil {
		t.Fatalf("%+v", tp.Series)
	}
	// subtitles remembered, no voice: the habit's track joins them
	keep(momID, "Кубик в Кубе")
	e.put("/api/items/"+itoa(eps[0])+"/track-prefs", `{"subtitleOff":true}`, mom)
	if tp := e.trackPrefsOf(eps[1], mom); tp.Series == nil || tp.Series.Audio == nil || tp.Series.Audio.Title != "MVO Кубик в Кубе" || !tp.Series.SubtitlesOff {
		t.Fatalf("%+v", tp.Series)
	}
	// the series' own track wins
	e.put("/api/items/"+itoa(eps[0])+"/track-prefs", `{"audio":{"lang":"eng","title":"Original"}}`, mom)
	if tp := e.trackPrefsOf(eps[1], mom); tp.Series.Audio.Title != "Original" {
		t.Fatalf("%+v", tp.Series.Audio)
	}

	// a kid: neither counted nor applied
	kidID, kid := e.profile(`{"name":"Вася","isKid":true,"maxRating":"12+"}`)
	e.playVoice(files[0], 2, 0, kid)
	e.reports(eps[0], 0, 40, kid)
	if got := e.habitOf(kidID); got != "" {
		t.Fatal("a kid:", got)
	}
	keep(kidID, "Кубик в Кубе")
	if tp := e.trackPrefsOf(eps[1], kid); tp.Series != nil {
		t.Fatalf("a kid: %+v", tp.Series)
	}
	// a movie
	movie, mf := e.movie("Брат", "16+", "0123456789")
	e.probeJSON(mf, voicedProbe)
	e.playVoice(mf, 2, 0, mom)
	e.reports(movie, 0, 40, mom)
	if n := e.count(`SELECT COUNT(*) FROM series_voices WHERE tmdb_id<>77`); n != 0 {
		t.Fatal(n)
	}
	if tp := e.trackPrefsOf(movie, mom); tp.Series != nil {
		t.Fatalf("a movie: %+v", tp.Series)
	}
}

// A play that names no track starts in the series' own voice.
func TestPlayStartsInTheSeriesVoice(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	eps, files := e.voiced(2)
	momID, mom := e.profile(`{"name":"Мама"}`)
	kidID, kid := e.profile(`{"name":"Вася","isKid":true,"maxRating":"12+"}`)
	starts := func(file int64, named string, c *http.Cookie) int {
		t.Helper()
		w := e.do("POST", "/api/play/"+itoa(file), `{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["mp4"]}`+named+`}`, c)
		var out struct {
			AudioIndex int `json:"audioIndex"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
			t.Fatalf("play: %d %s", w.Code, w.Body)
		}
		return out.AudioIndex
	}
	want := func(what string, got, index int) {
		t.Helper()
		if got != index {
			t.Fatalf("%s: track %d, want %d", what, got, index)
		}
	}
	want("nothing known", starts(files[1], "", mom), 1)
	for _, uid := range []int64{momID, kidID} {
		p := library.VoicePick{Voice: voices.Of("Кубик в Кубе", "ru", ""), Source: "online"}
		if err := e.repo.KeepSeriesVoice(context.Background(), uid, 77, p, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	want("the habit", starts(files[1], "", mom), 2)
	want("a named track", starts(files[1], `,"audioIndex":1`, mom), 1)
	want("a kid has no habit", starts(files[1], "", kid), 1)
	e.put("/api/items/"+itoa(eps[0])+"/track-prefs", `{"audio":{"lang":"eng","title":"original"}}`, mom)
	want("the remembered track", starts(files[1], "", mom), 3)
	e.put("/api/items/"+itoa(eps[0])+"/track-prefs", `{"audio":{"lang":"rus","title":"NewStudio"}}`, mom)
	want("a remembered voice no track has", starts(files[1], "", mom), 1)
	e.put("/api/items/"+itoa(eps[0])+"/track-prefs", `{"audio":{"lang":"rus","title":"Кубик в Кубе"}}`, kid)
	want("a kid's remembered track", starts(files[1], "", kid), 2)

	_, mf := e.movie("Брат", "16+", "0123456789")
	e.probeJSON(mf, voicedProbe)
	want("a movie", starts(mf, "", mom), 1)
}
