package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/library"
)

// profile creates a profile and signs it in.
func (e *libEnv) profile(userJSON string) (int64, *http.Cookie) {
	e.t.Helper()
	w := e.do("POST", "/api/users", userJSON, e.admin)
	if w.Code != 201 {
		e.t.Fatalf("%d %s", w.Code, w.Body)
	}
	var u auth.User
	if err := json.Unmarshal(w.Body.Bytes(), &u); err != nil {
		e.t.Fatal(err)
	}
	c := session(e.do("POST", "/api/login", `{"userId":`+itoa(u.ID)+`}`, nil))
	if c == nil {
		e.t.Fatal("login")
	}
	return u.ID, c
}

// series adds a series of one season with n episodes; returns its id and the episodes'.
func (e *libEnv) series(title, rating string, n int) (int64, []int64) {
	e.t.Helper()
	var eps []int64
	for i := 1; i <= n; i++ {
		p := filepath.Join(e.media, title+" s01e0"+itoa(int64(i))+".mkv")
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			e.t.Fatal(err)
		}
		id, err := e.repo.UpsertEpisode(context.Background(), library.EpisodeInput{SeriesTitle: title, SeriesRating: rating,
			Season: 1, Episode: i, File: library.FileInput{Path: p, Size: 1}})
		if err != nil {
			e.t.Fatal(err)
		}
		eps = append(eps, id)
	}
	ep, _ := e.repo.Item(context.Background(), eps[0])
	season, _ := e.repo.Item(context.Background(), ep.ParentID)
	return season.ParentID, eps
}

type familyOut struct {
	Members []FamilyMember `json:"members"`
}

func (e *libEnv) familyOf(id int64, c *http.Cookie) familyOut {
	e.t.Helper()
	w := e.do("GET", "/api/items/"+itoa(id)+"/family", "", c)
	if w.Code != 200 {
		e.t.Fatalf("family %d: %d %s", id, w.Code, w.Body)
	}
	return decodeJSON[familyOut](e.t, w.Body.Bytes())
}

func (e *libEnv) put(path, body string, c *http.Cookie) {
	e.t.Helper()
	if w := e.do("PUT", path, body, c); w.Code != 204 {
		e.t.Fatalf("PUT %s: %d %s", path, w.Code, w.Body)
	}
}

type famProgress struct {
	PositionMs int64   `json:"positionMs"`
	DurationMs int64   `json:"durationMs"`
	Finished   bool    `json:"finished"`
	Locator    string  `json:"locator"`
	Fraction   float64 `json:"fraction"`
	UpdatedAt  *string `json:"updatedAt"`
}

func (e *libEnv) myProgress(id int64, c *http.Cookie) famProgress {
	e.t.Helper()
	w := e.do("GET", "/api/progress/"+itoa(id), "", c)
	if w.Code != 200 {
		e.t.Fatalf("progress %d: %d %s", id, w.Code, w.Body)
	}
	return decodeJSON[famProgress](e.t, w.Body.Bytes())
}

// Every kind with progress keeps one position per profile, end to end:
// the save, the read back, «Продолжить» / «Читаю сейчас» and the watched mark.
func TestProgressIsPerProfile(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	movie, _ := e.movie("Брат", "16+", "0123456789")
	_, eps := e.series("Сёгун", "16+", 2)
	book := e.book("Мастер", ".epub")
	audio, _ := e.audiobook("Война", 2)
	_, vols := e.comic("Берсерк", "16+", 2)
	_, mom := e.profile(`{"name":"Мама"}`)

	e.put("/api/progress/"+itoa(movie), `{"positionMs":1000,"durationMs":4000}`, e.admin)
	e.put("/api/progress/"+itoa(eps[0]), `{"positionMs":1000,"durationMs":4000}`, e.admin)
	e.put("/api/progress/"+itoa(audio), `{"positionMs":60000,"durationMs":600000}`, e.admin)
	e.put("/api/progress/"+itoa(book), `{"locator":"epubcfi(/6/4!/4/2)","fraction":0.4}`, e.admin)
	e.put("/api/progress/"+itoa(vols[0].id), `{"locator":"page:2","fraction":0.66}`, e.admin)
	for _, id := range []int64{movie, eps[0], audio, book, vols[0].id} {
		if p := e.myProgress(id, mom); p.PositionMs != 0 || p.Locator != "" || p.UpdatedAt != nil {
			t.Fatalf("item %d: Мама sees Папа's progress %+v", id, p)
		}
		if p := e.myProgress(id, e.admin); p.UpdatedAt == nil {
			t.Fatalf("item %d: Папа's own progress lost", id)
		}
	}
	// Мама's shelves are hers: nothing to continue or being read
	w := e.do("GET", "/api/home", "", mom)
	var home struct {
		Shelves []shelf `json:"shelves"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &home); err != nil {
		t.Fatal(err)
	}
	for _, s := range home.Shelves {
		if (s.ID == "continue" || s.ID == "reading") && len(s.Cards) > 0 {
			t.Fatalf("Мама's %s: %+v", s.ID, s.Cards)
		}
	}
	if w := e.do("GET", "/api/books/home", "", mom); strings.Contains(w.Body.String(), `"reading"`) {
		t.Fatalf("Мама's books home: %s", w.Body)
	}
	// Мама's watched mark is hers alone
	if w := e.do("POST", "/api/items/"+itoa(movie)+"/watched", `{"watched":true}`, mom); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if p := e.myProgress(movie, e.admin); p.Finished || p.PositionMs != 1000 {
		t.Fatalf("Мама's mark changed Папа's progress: %+v", p)
	}
	if w := e.do("POST", "/api/items/"+itoa(movie)+"/watched", `{"watched":false}`, e.admin); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if p := e.myProgress(movie, mom); !p.Finished {
		t.Fatalf("Папа's unmark removed Мама's: %+v", p)
	}
}

func TestFamilyViewMovieAndBooks(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	movie, _ := e.movie("Брат", "16+", "0123456789")
	book := e.book("Мастер", ".epub")
	_, vols := e.comic("Берсерк", "16+", 1)
	momID, mom := e.profile(`{"name":"Мама","avatar":"grad-3"}`)

	if got := e.familyOf(movie, e.admin).Members; len(got) != 0 {
		t.Fatalf("nobody else has progress: %+v", got)
	}
	e.put("/api/progress/"+itoa(movie), `{"positionMs":2040000,"durationMs":6000000}`, mom)
	e.put("/api/progress/"+itoa(book), `{"locator":"epubcfi(/6/14!/4/2)","fraction":0.42}`, mom)
	e.put("/api/progress/"+itoa(vols[0].id), `{"locator":"page:2","fraction":0.66}`, mom)

	m := e.familyOf(movie, e.admin).Members
	if len(m) != 1 || m[0].UserID != momID || m[0].Name != "Мама" || m[0].Avatar != "grad-3" || m[0].ItemID != movie ||
		m[0].PositionMs != 2040000 || m[0].DurationMs != 6000000 || m[0].Finished || m[0].UpdatedAt == "" {
		t.Fatalf("movie: %+v", m)
	}
	if m := e.familyOf(book, e.admin).Members; len(m) != 1 || m[0].Locator != "epubcfi(/6/14!/4/2)" || m[0].Fraction != 0.42 {
		t.Fatalf("book: %+v", m)
	}
	if m := e.familyOf(vols[0].id, e.admin).Members; len(m) != 1 || m[0].Page != 2 || m[0].Pages != 3 || m[0].Volume != 1 {
		t.Fatalf("volume: %+v", m)
	}
	// the caller is never in their own family view
	if m := e.familyOf(movie, mom).Members; len(m) != 0 {
		t.Fatalf("Мама sees herself: %+v", m)
	}
	// an unknown item has none
	if w := e.do("GET", "/api/items/999999/family", "", e.admin); w.Code != 404 {
		t.Fatalf("missing item: %d", w.Code)
	}
}

func TestFamilyViewSeriesWhereEveryoneIs(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	series, eps := e.series("Сёгун", "16+", 3)
	_, mom := e.profile(`{"name":"Мама"}`)
	_, son := e.profile(`{"name":"Петя"}`)
	_, gran := e.profile(`{"name":"Бабушка"}`)

	// Мама is in the middle of E2; Петя finished E1 (next: E2); Бабушка watched them all
	e.put("/api/progress/"+itoa(eps[0]), `{"positionMs":4000,"durationMs":4000}`, mom)
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":1000,"durationMs":4000}`, mom)
	e.put("/api/progress/"+itoa(eps[0]), `{"positionMs":4000,"durationMs":4000}`, son)
	for _, ep := range eps {
		e.put("/api/progress/"+itoa(ep), `{"positionMs":4000,"durationMs":4000}`, gran)
	}
	by := map[string]FamilyMember{}
	for _, m := range e.familyOf(series, e.admin).Members {
		by[m.Name] = m
	}
	if m := by["Мама"]; m.ItemID != eps[1] || m.Season != 1 || m.Episode != 2 || m.PositionMs != 1000 || m.Next || m.Finished || m.Done != 1 || m.Total != 3 {
		t.Fatalf("Мама: %+v", m)
	}
	if m := by["Петя"]; m.ItemID != eps[1] || m.Episode != 2 || !m.Next || m.PositionMs != 0 || m.Done != 1 {
		t.Fatalf("Петя: %+v", m)
	}
	if m := by["Бабушка"]; !m.Finished || m.Done != 3 || m.Total != 3 {
		t.Fatalf("Бабушка: %+v", m)
	}
	// per episode: only who has a position in it
	if m := e.familyOf(eps[1], e.admin).Members; len(m) != 2 {
		t.Fatalf("episode 2: %+v", m)
	}
}

func TestFamilyVisibility(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	movie, _ := e.movie("Ёжик", "6+", "0123456789")
	_, mom := e.profile(`{"name":"Мама"}`)
	kidID, kid := e.profile(`{"name":"Вася","isKid":true,"maxRating":"12+"}`)
	_, kid2 := e.profile(`{"name":"Маша","isKid":true,"maxRating":"12+"}`)

	for _, c := range []*http.Cookie{e.admin, mom, kid, kid2} {
		e.put("/api/progress/"+itoa(movie), `{"positionMs":1000,"durationMs":4000}`, c)
	}
	names := func(c *http.Cookie) string {
		var out []string
		for _, m := range e.familyOf(movie, c).Members {
			out = append(out, m.Name)
		}
		return strings.Join(out, ",")
	}
	// adults see adults and kids; kids see nobody
	if got := names(mom); !strings.Contains(got, "Папа") || !strings.Contains(got, "Вася") || !strings.Contains(got, "Маша") {
		t.Fatalf("Мама sees %q", got)
	}
	if got := names(kid); got != "" {
		t.Fatalf("a kid sees %q", got)
	}
	// opting out hides one's own progress from everyone
	if w := e.do("PATCH", "/api/me", `{"hideProgress":true}`, mom); w.Code != 200 || !strings.Contains(w.Body.String(), `"hideProgress":true`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := names(e.admin); strings.Contains(got, "Мама") {
		t.Fatalf("hidden Мама still shown: %q", got)
	}
	// …but she still sees the others
	if got := names(mom); !strings.Contains(got, "Папа") {
		t.Fatalf("Мама sees %q", got)
	}
	// a kid's setting is the admin's
	if w := e.do("PATCH", "/api/me", `{"hideProgress":true}`, kid); w.Code != 403 {
		t.Fatalf("kid opt-out: %d", w.Code)
	}
	if w := e.do("PATCH", "/api/users/"+itoa(kidID), `{"hideProgress":true}`, e.admin); w.Code != 200 {
		t.Fatalf("admin: %d %s", w.Code, w.Body)
	}
	if got := names(e.admin); strings.Contains(got, "Вася") || !strings.Contains(got, "Маша") {
		t.Fatalf("after hiding Вася: %q", got)
	}
}

func TestAdoptWritesOnlyOwnProgress(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	movie, _ := e.movie("Брат", "16+", "0123456789")
	book := e.book("Мастер", ".epub")
	momID, mom := e.profile(`{"name":"Мама"}`)
	kidID, kid := e.profile(`{"name":"Вася","isKid":true,"maxRating":"18+"}`)

	e.put("/api/progress/"+itoa(movie), `{"positionMs":2000000,"durationMs":6000000}`, mom)
	e.put("/api/progress/"+itoa(book), `{"locator":"epubcfi(/6/14!/4/2)","fraction":0.42}`, mom)
	before := e.myProgress(movie, mom)

	w := e.do("POST", "/api/progress/"+itoa(movie)+"/adopt", `{"userId":`+itoa(momID)+`}`, e.admin)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if p := decodeJSON[famProgress](t, w.Body.Bytes()); p.PositionMs != 2000000 || p.DurationMs != 6000000 || p.UpdatedAt == nil {
		t.Fatalf("adopted: %+v", p)
	}
	if p := e.myProgress(movie, e.admin); p.PositionMs != 2000000 {
		t.Fatalf("Папа's own: %+v", p)
	}
	if p := e.myProgress(movie, mom); *p.UpdatedAt != *before.UpdatedAt || p.PositionMs != before.PositionMs {
		t.Fatalf("Мама's progress was written: %+v", p)
	}
	// the jump is not watching: no played time
	var ms int64
	if err := e.db.QueryRow(`SELECT COALESCE(SUM(ms),0) FROM watch_time WHERE user_id=1`).Scan(&ms); err != nil || ms != 0 {
		t.Fatalf("watch time %d %v", ms, err)
	}
	if w := e.do("POST", "/api/progress/"+itoa(book)+"/adopt", `{"userId":`+itoa(momID)+`}`, e.admin); w.Code != 200 {
		t.Fatalf("book: %d %s", w.Code, w.Body)
	}
	if p := e.myProgress(book, e.admin); p.Locator != "epubcfi(/6/14!/4/2)" || p.Fraction != 0.42 {
		t.Fatalf("book adopted: %+v", p)
	}
	// a kid cannot take an adult's place (nobody is in a kid's family view)
	if w := e.do("POST", "/api/progress/"+itoa(movie)+"/adopt", `{"userId":`+itoa(momID)+`}`, kid); w.Code != 404 {
		t.Fatalf("kid adopt: %d", w.Code)
	}
	// nor anyone a hidden profile's
	if w := e.do("PATCH", "/api/me", `{"hideProgress":true}`, mom); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := e.do("POST", "/api/progress/"+itoa(movie)+"/adopt", `{"userId":`+itoa(momID)+`}`, e.admin); w.Code != 404 {
		t.Fatalf("hidden adopt: %d", w.Code)
	}
	// no position to take
	if w := e.do("POST", "/api/progress/"+itoa(movie)+"/adopt", `{"userId":`+itoa(kidID)+`}`, e.admin); w.Code != 404 {
		t.Fatalf("no position: %d", w.Code)
	}
	if w := e.do("POST", "/api/progress/"+itoa(movie)+"/adopt", `{"userId":1}`, e.admin); w.Code != 404 {
		t.Fatalf("self: %d", w.Code)
	}
}

func TestFamilyRespectsRatingLimit(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	adult, _ := e.movie("Брат", "18+", "0123456789")
	_, mom := e.profile(`{"name":"Мама"}`)
	_, teen := e.profile(`{"name":"Вася","isKid":true,"maxRating":"12+"}`)
	e.put("/api/progress/"+itoa(adult), `{"positionMs":1000,"durationMs":4000}`, mom)
	if w := e.do("GET", "/api/items/"+itoa(adult)+"/family", "", teen); w.Code != 404 {
		t.Fatalf("hidden title's family view: %d", w.Code)
	}
}

func TestHomeFamilyShelf(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	movie, _ := e.movie("Брат", "16+", "0123456789")
	adult, _ := e.movie("Ночь", "18+", "0123456789")
	mine, _ := e.movie("Мой", "16+", "0123456789")
	series, eps := e.series("Сёгун", "12+", 2)
	_, mom := e.profile(`{"name":"Мама"}`)
	_, kid := e.profile(`{"name":"Вася","isKid":true,"maxRating":"16+"}`)

	e.put("/api/progress/"+itoa(movie), `{"positionMs":1000,"durationMs":4000}`, mom)
	e.put("/api/progress/"+itoa(adult), `{"positionMs":1000,"durationMs":4000}`, mom)
	e.put("/api/progress/"+itoa(mine), `{"positionMs":1000,"durationMs":4000}`, mom)
	e.put("/api/progress/"+itoa(mine), `{"positionMs":2000,"durationMs":4000}`, e.admin) // in my «Продолжить»
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":1000,"durationMs":4000}`, kid)
	e.put("/api/progress/"+itoa(eps[0]), `{"positionMs":1000,"durationMs":4000}`, mom)

	shelfOf := func(c *http.Cookie, q string) *shelf {
		w := e.do("GET", "/api/home"+q, "", c)
		var home struct {
			Shelves []shelf `json:"shelves"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &home); err != nil {
			t.Fatal(err)
		}
		for i := range home.Shelves {
			if home.Shelves[i].ID == "family" {
				return &home.Shelves[i]
			}
		}
		return nil
	}
	if shelfOf(e.admin, "") != nil {
		t.Fatal("plain /api/home (the app) has no family shelf")
	}
	s := shelfOf(e.admin, "?family=1")
	if s == nil || s.Title != "Семья смотрит" {
		t.Fatalf("%+v", s)
	}
	var ids []int64
	for _, c := range s.Cards {
		ids = append(ids, c.ID)
	}
	if len(ids) != 3 || ids[0] != series || !strings.HasPrefix(s.Cards[0].Subtitle, "Мама, Вася · С1, Э") {
		t.Fatalf("cards %+v", s.Cards)
	}
	for _, c := range s.Cards {
		if c.ID == mine {
			t.Fatal("a title of my own «Продолжить» is left out")
		}
	}
	// a title over a profile's rating limit is never on its shelf
	_, aunt := e.profile(`{"name":"Тётя","maxRating":"16+"}`)
	for _, c := range shelfOf(aunt, "?family=1").Cards {
		if c.ID == adult {
			t.Fatal("an 18+ title on a 16+ profile's shelf")
		}
	}
	// a kid gets an empty shelf
	if s := shelfOf(kid, "?family=1"); s == nil || len(s.Cards) != 0 {
		t.Fatalf("kid: %+v", s)
	}
}

// A member's series card in the family view shows its own watching: the
// next episode comes from its own rows, not from what the Family wrote.
func TestFamilyViewNextEpisodeIsOwn(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	series, eps := e.series("Show", "16+", 3)
	annaID, anna := e.profile(`{"name":"Anna"}`)
	famID, fam := e.profile(`{"name":"Family","family":true}`)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(annaID), "", e.admin)

	e.put("/api/progress/"+itoa(eps[0]), `{"positionMs":4000,"durationMs":4000}`, anna)
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":4000,"durationMs":4000}`, fam)
	var m FamilyMember
	for _, x := range e.familyOf(series, e.admin).Members {
		if x.UserID == annaID {
			m = x
		}
	}
	if m.ItemID != eps[1] || !m.Next || m.Done != 1 {
		t.Fatalf("Anna: %+v", m)
	}
}

// ownOut is the member's own mark in GET /api/progress/{itemId}.
type ownOut struct {
	ItemID     int64 `json:"itemId"`
	Season     int   `json:"season"`
	Episode    int   `json:"episode"`
	PositionMs int64 `json:"positionMs"`
	Played     bool  `json:"played"`
}

type ownProgress struct {
	famProgress
	Own       *ownOut `json:"own"`
	ViaFamily *struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"viaFamily"`
}

func (e *libEnv) ownProgress(method string, id int64, c *http.Cookie, want int) ownProgress {
	e.t.Helper()
	path := "/api/progress/" + itoa(id)
	if method == "POST" {
		path += "/own"
	}
	w := e.do(method, path, "", c)
	if w.Code != want {
		e.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	if want != 200 {
		return ownProgress{}
	}
	return decodeJSON[ownProgress](e.t, w.Body.Bytes())
}

// A member who watched with the Family goes back to its own place: the
// progress of an item says where the Family took it from (viaFamily) and
// what the member's own mark is; the restore gives the mark back.
func TestOwnMarkAPI(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	series, eps := e.series("Show", "16+", 3)
	movie, _ := e.movie("Film", "16+", "0123456789")
	played, _ := e.movie("Other Film", "16+", "abcdefghij")
	annaID, anna := e.profile(`{"name":"Anna"}`)
	boris, borisC := e.profile(`{"name":"Boris"}`)
	famID, fam := e.profile(`{"name":"Семья","family":true}`)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(annaID), "", e.admin)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(boris), "", e.admin)

	// Anna's own second episode, then the Family's at 65 s; Boris never watches by himself
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":43000,"durationMs":100000,"updatedAt":"2026-12-01T10:00:00.000Z"}`, anna)
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":65000,"durationMs":100000,"updatedAt":"2026-12-01T11:00:00.000Z"}`, fam)

	for _, id := range []int64{eps[1], series} {
		p := e.ownProgress("GET", id, anna, 200)
		if p.ViaFamily == nil || p.ViaFamily.ID != famID || p.ViaFamily.Name != "Семья" {
			t.Fatalf("item %d: viaFamily %+v", id, p.ViaFamily)
		}
		if p.Own == nil || p.Own.ItemID != eps[1] || p.Own.Season != 1 || p.Own.Episode != 2 || p.Own.PositionMs != 43000 || p.Own.Played {
			t.Fatalf("item %d: own %+v", id, p.Own)
		}
	}
	// the episode's row is the Family's place; the series has none of its own
	if p := e.ownProgress("GET", eps[1], anna, 200); p.PositionMs != 65000 {
		t.Fatalf("episode: %+v", p)
	}
	// the Family has no mark of its own, and its rows are its own; Boris has no mark of his own
	for _, id := range []int64{eps[1], series} {
		if p := e.ownProgress("GET", id, fam, 200); p.Own != nil || p.ViaFamily != nil {
			t.Fatalf("the Family, item %d: %+v %+v", id, p.Own, p.ViaFamily)
		}
		if p := e.ownProgress("GET", id, borisC, 200); p.Own != nil || p.ViaFamily == nil {
			t.Fatalf("Boris, item %d: own %+v via %+v", id, p.Own, p.ViaFamily)
		}
	}
	// an item the Family did not touch has neither
	if p := e.ownProgress("GET", movie, anna, 200); p.Own != nil || p.ViaFamily != nil {
		t.Fatalf("movie: %+v %+v", p.Own, p.ViaFamily)
	}
	// no mark, nothing to go back to; Boris has none, the Family neither
	e.ownProgress("POST", movie, anna, 404)
	e.ownProgress("POST", series, borisC, 404)
	e.ownProgress("POST", series, fam, 404)
	if p := e.ownProgress("GET", series, anna, 200); p.Own == nil {
		t.Fatal("their failed restores spent Anna's mark")
	}

	// back to the mark: by the series; the answer is the series' progress as GET gives it
	p := e.ownProgress("POST", series, anna, 200)
	if p.Own != nil || p.ViaFamily != nil {
		t.Fatalf("after: %+v %+v", p.Own, p.ViaFamily)
	}
	e.ownProgress("POST", series, anna, 404)
	e.ownProgress("POST", eps[1], anna, 404)
	if p := e.ownProgress("GET", eps[1], anna, 200); p.PositionMs != 43000 || p.Own != nil || p.ViaFamily != nil {
		t.Fatalf("episode after: %+v", p)
	}
	// Boris's row is still the Family's: his own mark never existed
	if p := e.ownProgress("GET", eps[1], borisC, 200); p.PositionMs != 65000 || p.ViaFamily == nil {
		t.Fatalf("Boris after: %+v", p)
	}
	// a movie: the mark has no episode, and going back brings the row back
	e.put("/api/progress/"+itoa(played), `{"positionMs":20000,"durationMs":100000,"updatedAt":"2026-12-02T10:00:00.000Z"}`, anna)
	e.put("/api/progress/"+itoa(played), `{"positionMs":50000,"durationMs":100000,"updatedAt":"2026-12-02T11:00:00.000Z"}`, fam)
	p = e.ownProgress("GET", played, anna, 200)
	if p.ViaFamily == nil || p.Own == nil || p.Own.ItemID != played || p.Own.Episode != 0 || p.Own.Season != 0 || p.Own.PositionMs != 20000 {
		t.Fatalf("movie: %+v %+v", p.ViaFamily, p.Own)
	}
	if p = e.ownProgress("POST", played, anna, 200); p.PositionMs != 20000 || p.Own != nil || p.ViaFamily != nil {
		t.Fatalf("movie after: %+v", p)
	}
}

// homeShelf is the shelf id of GET /api/home+query for c (nil: no such shelf).
func (e *libEnv) homeShelf(c *http.Cookie, query, id string) *shelf {
	e.t.Helper()
	w := e.do("GET", "/api/home"+query, "", c)
	if w.Code != 200 {
		e.t.Fatalf("home: %d %s", w.Code, w.Body)
	}
	var home struct {
		Shelves []shelf `json:"shelves"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &home); err != nil {
		e.t.Fatal(err)
	}
	for i := range home.Shelves {
		if home.Shelves[i].ID == id {
			return &home.Shelves[i]
		}
	}
	return nil
}

// What only the Family watched is the Family's in every family view: on the
// title page and on «Семья смотрит» of a profile that is not a member, not
// the place of a member the row was carried to.
func TestFamilyShelfSkipsFannedRows(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	film, _ := e.movie("Film A", "16+", "0123456789")
	series, eps := e.series("Show", "16+", 3)
	annaID, anna := e.profile(`{"name":"Anna"}`)
	boris, _ := e.profile(`{"name":"Boris"}`)
	famID, fam := e.profile(`{"name":"Family","family":true}`)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(boris), "", e.admin)

	// the shelf holds the last familyShelfDays, so the times count from now
	at := func(hours int) string {
		return time.Now().UTC().Add(-time.Duration(hours) * time.Hour).Format("2006-01-02T15:04:05.000Z")
	}
	e.put("/api/progress/"+itoa(film), `{"positionMs":65000,"durationMs":100000,"updatedAt":"`+at(1)+`"}`, fam)
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":30000,"durationMs":100000,"updatedAt":"`+at(2)+`"}`, fam)

	s := e.homeShelf(anna, "?family=1", "family")
	if s == nil || len(s.Cards) != 2 {
		t.Fatalf("shelf: %+v", s)
	}
	by := map[int64]Card{}
	for _, c := range s.Cards {
		by[c.ID] = c
	}
	if c := by[film]; c.Subtitle != "Family" {
		t.Fatalf("the film's card: %+v", c)
	}
	if c := by[series]; c.Subtitle != "Family · С1, Э2" {
		t.Fatalf("the series' card: %+v", c)
	}
	// the title pages: one place, the Family's
	for _, id := range []int64{film, eps[1], series} {
		ms := e.familyOf(id, anna).Members
		if len(ms) != 1 || ms[0].UserID != famID || ms[0].Name != "Family" {
			t.Fatalf("item %d: %+v", id, ms)
		}
	}
	// Anna is no member: her own «Продолжить» has none of it
	if c := e.homeShelf(anna, "", "continue"); c == nil || len(c.Cards) != 0 {
		t.Fatalf("Anna's continue: %+v", c)
	}
	_ = annaID
}

// «Продолжить» of a Family profile is its own watching and its members':
// a member's own place carries the member (viewer), one card a title, the
// newest; what the Family wrote into a member is the Family's, not theirs.
func TestFamilyContinueShowsMembers(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	filmA, _ := e.movie("Film A", "16+", "0123456789")
	filmB, _ := e.movie("Film B", "16+", "0123456789")
	filmC, _ := e.movie("Film C", "16+", "0123456789")
	filmE, _ := e.movie("Film E", "16+", "0123456789")
	filmG, _ := e.movie("Film G", "16+", "0123456789")
	filmH, _ := e.movie("Film H", "16+", "0123456789")
	filmR, _ := e.movie("Film R", "18+", "0123456789")
	filmF, _ := e.movie("Film F", "16+", "0123456789")
	series, eps := e.series("Show", "16+", 3)
	annaID, anna := e.profile(`{"name":"Anna"}`)
	borisID, boris := e.profile(`{"name":"Boris"}`)
	_, clara := e.profile(`{"name":"Clara"}`)
	dmitriID, dmitri := e.profile(`{"name":"Dmitri"}`)
	famID, fam := e.profile(`{"name":"Family","family":true,"maxRating":"16+"}`)
	for _, id := range []int64{annaID, borisID, dmitriID} {
		e.put("/api/users/"+itoa(famID)+"/members/"+itoa(id), "", e.admin)
	}
	if w := e.do("PATCH", "/api/users/"+itoa(dmitriID), `{"hideProgress":true}`, e.admin); w.Code != 200 && w.Code != 204 {
		t.Fatalf("hide: %d %s", w.Code, w.Body)
	}
	pos := func(ms int64, at string) string {
		return `{"positionMs":` + itoa(ms) + `,"durationMs":100000,"updatedAt":"2026-12-01T` + at + `:00.000Z"}`
	}
	// Anna by herself: A (0:43), G (12:00, after the Family's, 11:00) and an 18+ title
	e.put("/api/progress/"+itoa(filmA), pos(43000, "10:00"), anna)
	e.put("/api/progress/"+itoa(filmG), pos(30000, "12:00"), anna)
	e.put("/api/progress/"+itoa(filmR), pos(30000, "10:30"), anna)
	e.put("/api/progress/"+itoa(filmH), pos(20000, "09:00"), anna)
	e.put("/api/progress/"+itoa(eps[0]), pos(20000, "09:10"), anna)
	e.put("/api/progress/"+itoa(filmG), pos(10000, "11:00"), fam) // older than Anna's: hers stays the newest
	// the Family, later than Anna's own, on H and on the series' second episode
	e.put("/api/progress/"+itoa(filmH), pos(50000, "13:00"), fam)
	e.put("/api/progress/"+itoa(eps[1]), pos(40000, "13:30"), fam)
	e.put("/api/progress/"+itoa(filmF), pos(5000, "08:00"), fam) // the Family alone
	// B finished by Boris; C by Clara (no member); E by Dmitri (hides his progress)
	e.put("/api/progress/"+itoa(filmB), pos(100000, "10:00"), boris)
	e.put("/api/progress/"+itoa(filmC), pos(10000, "10:00"), clara)
	e.put("/api/progress/"+itoa(filmE), pos(10000, "10:00"), dmitri)

	s := e.homeShelf(fam, "", "continue")
	if s == nil {
		t.Fatal("no shelf")
	}
	by := map[int64]Card{}
	var ids []int64
	for _, c := range s.Cards {
		if _, dup := by[c.ID]; dup {
			t.Fatalf("a card twice: %+v", s.Cards)
		}
		by[c.ID] = c
		ids = append(ids, c.ID)
	}
	// newest first: the series' episode (13:30), H (13:00), G (12:00), A (10:00), F (08:00)
	want := []int64{eps[1], filmH, filmG, filmA, filmF}
	if len(ids) != len(want) {
		t.Fatalf("cards %v want %v: %+v", ids, want, s.Cards)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("cards %v want %v", ids, want)
		}
	}
	for _, c := range []Card{by[filmA], by[filmG]} {
		if c.Viewer == nil || c.Viewer.Name != "Anna" || c.Viewer.UserID != annaID {
			t.Fatalf("%s: viewer %+v", c.Title, c.Viewer)
		}
	}
	if v := by[filmA].Viewer; v.PositionMs != 43000 || by[filmA].Progress != 0.43 {
		t.Fatalf("A: %+v progress %v", v, by[filmA].Progress)
	}
	if v := by[filmG].Viewer; v.PositionMs != 30000 {
		t.Fatalf("G: %+v", v)
	}
	// the Family's: newer than Anna's own or the only one, no viewer
	for _, id := range []int64{eps[1], filmH, filmF} {
		if v := by[id].Viewer; v != nil {
			t.Fatalf("item %d: viewer %+v", id, v)
		}
	}
	// the card is the Family's place in H: its position, not Anna's older one
	if by[filmH].Progress != 0.5 {
		t.Fatalf("H: %+v", by[filmH])
	}
	// the one title (the series), the newer place: the Family's second episode, not Anna's first
	if _, ok := by[eps[0]]; ok {
		t.Fatal("two cards of one series")
	}
	_ = series
}

// What a Family wrote into its members is the Family's: «Продолжить» of
// the Family shows it without a viewer, and a member's carried row gives no
// card of its own.
func TestFamilyContinueNoViewerForOwnFanout(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	film, _ := e.movie("Film A", "16+", "0123456789")
	_, eps := e.series("Show", "16+", 3)
	annaID, _ := e.profile(`{"name":"Anna"}`)
	borisID, _ := e.profile(`{"name":"Boris"}`)
	famID, fam := e.profile(`{"name":"Family","family":true}`)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(annaID), "", e.admin)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(borisID), "", e.admin)

	e.put("/api/progress/"+itoa(film), `{"positionMs":65000,"durationMs":100000,"updatedAt":"2026-12-01T10:00:00.000Z"}`, fam)
	e.put("/api/progress/"+itoa(eps[1]), `{"positionMs":30000,"durationMs":100000,"updatedAt":"2026-12-01T11:00:00.000Z"}`, fam)
	// another Family Anna is a member of watched a title too: it is that Family's, not Anna's
	other, _ := e.movie("Film Z", "16+", "0123456789")
	otherID, otherFam := e.profile(`{"name":"Family Two","family":true}`)
	e.put("/api/users/"+itoa(otherID)+"/members/"+itoa(annaID), "", e.admin)
	e.put("/api/progress/"+itoa(other), `{"positionMs":20000,"durationMs":100000,"updatedAt":"2026-12-01T12:00:00.000Z"}`, otherFam)

	s := e.homeShelf(fam, "", "continue")
	if s == nil || len(s.Cards) != 2 || s.Cards[0].ID != eps[1] || s.Cards[1].ID != film {
		t.Fatalf("%+v", s)
	}
	for _, c := range s.Cards {
		if c.Viewer != nil {
			t.Fatalf("%s: viewer %+v", c.Title, c.Viewer)
		}
	}
}

// A member's card on the Family's «Продолжить» says whose place it is and
// where (viewer): the app adopts that place into the Family
// (POST /api/progress/{id}/adopt) and plays from it. After it the Family's
// own row is that place, and the card is the Family's.
func TestFamilyContinueCardAdoptsMemberPlace(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	film, _ := e.movie("Film A", "16+", "0123456789")
	annaID, anna := e.profile(`{"name":"Anna"}`)
	famID, fam := e.profile(`{"name":"Family","family":true}`)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(annaID), "", e.admin)
	e.put("/api/progress/"+itoa(film), `{"positionMs":43000,"durationMs":100000}`, anna)

	s := e.homeShelf(fam, "", "continue")
	if s == nil || len(s.Cards) != 1 || s.Cards[0].Viewer == nil {
		t.Fatalf("%+v", s)
	}
	c := s.Cards[0]
	if c.ID != film || c.Viewer.UserID != annaID || c.Viewer.PositionMs != 43000 {
		t.Fatalf("card %+v viewer %+v", c, c.Viewer)
	}
	// the Family has no place of its own in it yet
	if p := e.myProgress(film, fam); p.UpdatedAt != nil {
		t.Fatalf("the Family's: %+v", p)
	}
	if w := e.do("POST", "/api/progress/"+itoa(c.ID)+"/adopt", `{"userId":`+itoa(c.Viewer.UserID)+`}`, fam); w.Code != 200 {
		t.Fatalf("adopt: %d %s", w.Code, w.Body)
	}
	if p := e.myProgress(film, fam); p.PositionMs != 43000 {
		t.Fatalf("the Family's after: %+v", p)
	}
	s = e.homeShelf(fam, "", "continue")
	if s == nil || len(s.Cards) != 1 || s.Cards[0].Viewer != nil || s.Cards[0].Progress != 0.43 {
		t.Fatalf("after: %+v", s)
	}
}

// Adopting from a member takes the member's own place only: the row the
// Family wrote into Boris is the Family's, and is not adoptable as his.
func TestAdoptSkipsRowsAFamilyWrote(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	film, _ := e.movie("Film A", "16+", "0123456789")
	borisID, _ := e.profile(`{"name":"Boris"}`)
	_, clara := e.profile(`{"name":"Clara"}`)
	famID, fam := e.profile(`{"name":"Family","family":true}`)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(borisID), "", e.admin)
	e.put("/api/progress/"+itoa(film), `{"positionMs":65000,"durationMs":100000}`, fam)

	if w := e.do("POST", "/api/progress/"+itoa(film)+"/adopt", `{"userId":`+itoa(borisID)+`}`, clara); w.Code != 404 {
		t.Fatalf("adopt a carried row: %d %s", w.Code, w.Body)
	}
	if p := e.myProgress(film, clara); p.UpdatedAt != nil {
		t.Fatalf("Clara got it: %+v", p)
	}
	// the Family's own is adoptable
	if w := e.do("POST", "/api/progress/"+itoa(film)+"/adopt", `{"userId":`+itoa(famID)+`}`, clara); w.Code != 200 {
		t.Fatalf("adopt from the Family: %d %s", w.Code, w.Body)
	}
	if p := e.myProgress(film, clara); p.PositionMs != 65000 {
		t.Fatalf("Clara: %+v", p)
	}
}

// «Продолжить» is filled with what the viewer may see: a 12+ Family whose
// adult member has a full shelf of newer 18+ places still shows the older
// 12+ one, and so does a kid member's own shelf under the Family's 18+ rows.
func TestFamilyContinueFilledAfterVisibility(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	safe, _ := e.movie("Safe", "12+", "0123456789")
	var adult []int64
	for i := 0; i < shelfSize; i++ {
		id, _ := e.movie("Adult "+itoa(int64(i)), "18+", "0123456789")
		adult = append(adult, id)
	}
	kidSafe, _ := e.movie("Cartoon", "6+", "0123456789")
	annaID, anna := e.profile(`{"name":"Anna"}`)
	kidID, kid := e.profile(`{"name":"Boris","isKid":true,"maxRating":"12+"}`)
	famID, fam := e.profile(`{"name":"Family","family":true,"maxRating":"12+"}`)
	for _, id := range []int64{annaID, kidID} {
		e.put("/api/users/"+itoa(famID)+"/members/"+itoa(id), "", e.admin)
	}
	pos := func(min int) string {
		return `{"positionMs":30000,"durationMs":100000,"updatedAt":"2026-12-01T10:` + string(rune('0'+min/10)) + string(rune('0'+min%10)) + `:00.000Z"}`
	}
	// the kid's own older place, then Anna's 12+ one, then her newer 18+ ones
	e.put("/api/progress/"+itoa(kidSafe), pos(0), kid)
	e.put("/api/progress/"+itoa(safe), pos(1), anna)
	for i, id := range adult {
		e.put("/api/progress/"+itoa(id), pos(10+i), anna)
	}
	has := func(c *http.Cookie, id int64) bool {
		s := e.homeShelf(c, "", "continue")
		if s == nil {
			return false
		}
		for _, card := range s.Cards {
			if card.ID == id {
				return true
			}
		}
		return false
	}
	if !has(fam, safe) {
		t.Fatal("the 12+ Family's shelf lost Anna's 12+ place under her 18+ ones")
	}
	// a Family without a limit watches the 18+ titles: carried to the kid too
	famID, fam = e.profile(`{"name":"Household","family":true}`)
	e.put("/api/users/"+itoa(famID)+"/members/"+itoa(kidID), "", e.admin)
	for i, id := range adult {
		e.put("/api/progress/"+itoa(id), pos(40+i), fam)
	}
	var n int
	e.db.QueryRow(`SELECT COUNT(*) FROM progress WHERE user_id=? AND via_family=?`, kidID, famID).Scan(&n)
	if n != shelfSize {
		t.Fatalf("the kid has %d carried rows, want %d", n, shelfSize)
	}
	if !has(kid, kidSafe) {
		t.Fatal("the kid's shelf lost its own place under the Family's 18+ rows")
	}
}
