package api

import (
	"net/http/httptest"
	"testing"
	"time"
)

type placeOut struct {
	Locator   string  `json:"locator"`
	Fraction  float64 `json:"fraction"`
	UpdatedAt *string `json:"updatedAt"`
}

func (e *libEnv) place(id int64) placeOut {
	e.t.Helper()
	w := e.do("GET", "/api/progress/"+itoa(id), "", e.admin)
	if w.Code != 200 {
		e.t.Fatalf("get %d %s", w.Code, w.Body)
	}
	return decodeJSON[placeOut](e.t, w.Body.Bytes())
}

func (e *libEnv) saveIf(id int64, locator, seen string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do("PUT", "/api/progress/"+itoa(id), `{"locator":"`+locator+`","fraction":0.5,"ifUpdatedAt":"`+seen+`"}`, e.admin)
}

// wantPlace checks a conditional save's answer: the status and the place in it.
func wantPlace(t *testing.T, w *httptest.ResponseRecorder, code int, locator string) placeOut {
	t.Helper()
	if w.Code != code {
		t.Fatalf("%d %s, want %d", w.Code, w.Body, code)
	}
	p := decodeJSON[placeOut](t, w.Body.Bytes())
	if p.Locator != locator {
		t.Fatalf("locator %q, want %q", p.Locator, locator)
	}
	return p
}

func TestSaveLocatorIfUpdatedAt(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	b := e.book("Мастер и Маргарита", ".epub")

	// "": nothing stored yet
	first := wantPlace(t, e.saveIf(b, "page:1", ""), 200, "page:1")
	if first.UpdatedAt == nil || first.Fraction != 0.5 || *first.UpdatedAt != *e.place(b).UpdatedAt {
		t.Fatalf("%+v", first)
	}
	// …which is no longer so: refused, with the current place
	wantPlace(t, e.saveIf(b, "page:2", ""), 409, "page:1")

	// another device reads on (no condition: as before, 204)
	time.Sleep(2 * time.Millisecond) // times on the wire are milliseconds
	if w := e.do("PUT", "/api/progress/"+itoa(b), `{"locator":"page:9","fraction":0.9}`, e.admin); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	other := wantPlace(t, e.saveIf(b, "page:3", *first.UpdatedAt), 409, "page:9")
	if p := e.place(b); p.Locator != "page:9" || *p.UpdatedAt != *other.UpdatedAt {
		t.Fatalf("overwritten: %+v", p)
	}
	// with the time just learnt it goes through
	time.Sleep(2 * time.Millisecond)
	wantPlace(t, e.saveIf(b, "page:10", *other.UpdatedAt), 200, "page:10")

	if w := e.saveIf(b, "page:11", "вчера"); w.Code != 400 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if p := e.place(b); p.Locator != "page:10" {
		t.Fatalf("%+v", p)
	}
}

// «Непрочитано» leaves a time of its own: that is what a writer must have seen.
func TestSaveLocatorIfUpdatedAt_Unwatched(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	b := e.book("Идиот", ".epub")
	read := wantPlace(t, e.saveIf(b, "page:1", ""), 200, "page:1")
	time.Sleep(2 * time.Millisecond)
	if w := e.do("POST", "/api/items/"+itoa(b)+"/watched", `{"watched":false}`, e.admin); w.Code/100 != 2 {
		t.Fatalf("unwatched %d %s", w.Code, w.Body)
	}
	cleared := wantPlace(t, e.saveIf(b, "page:2", *read.UpdatedAt), 409, "")
	if cleared.UpdatedAt == nil {
		t.Fatalf("%+v", cleared)
	}
	time.Sleep(2 * time.Millisecond)
	wantPlace(t, e.saveIf(b, "page:2", *cleared.UpdatedAt), 200, "page:2")
}

// The book's page tells the reader which place it opened at.
func TestBookDetailProgressUpdatedAt(t *testing.T) {
	t.Parallel()
	e := newLibEnv(t)
	b := e.book("Бесы", ".epub")
	saved := wantPlace(t, e.saveIf(b, "page:1", ""), 200, "page:1")
	got := decodeJSON[struct {
		Progress *placeOut `json:"progress"`
	}](t, e.do("GET", "/api/books/"+itoa(b), "", e.admin).Body.Bytes())
	if got.Progress == nil || got.Progress.UpdatedAt == nil || *got.Progress.UpdatedAt != *saved.UpdatedAt {
		t.Fatalf("%+v", got.Progress)
	}
}
