package api

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/antresol-app/antresol/internal/metadata/tmdb"
)

// peopleTMDB is a fake TMDB of people's external ids: 5 has an IMDb id, 6
// none, 7 a malformed one, 9 is unknown; down: it fails. hits counts the
// requests.
type peopleTMDB struct {
	mu   sync.Mutex
	down bool
	hits int
}

func newPeopleEnv(t *testing.T) (*libEnv, *peopleTMDB) {
	f := &peopleTMDB{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hits++
		if f.down {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		switch r.URL.Path {
		case "/3/person/5/external_ids":
			w.Write([]byte(`{"id":5,"imdb_id":"nm0491402"}`))
		case "/3/person/6/external_ids":
			w.Write([]byte(`{"id":6,"imdb_id":null}`))
		case "/3/person/7/external_ids":
			w.Write([]byte(`{"id":7,"imdb_id":"nm1/../..@evil.example"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	e := newLibEnvWith(t, func(d *Deps, _ *sql.DB) {
		d.Titles = &tmdb.Client{Key: "k", BaseURL: srv.URL + "/3"}
	})
	return e, f
}

// GET /api/people/{id}: the person's IMDb page, TMDB's when there is none;
// ?go=1 redirects there. TMDB is asked once per person.
func TestPerson(t *testing.T) {
	t.Parallel()
	e, f := newPeopleEnv(t)
	for id, want := range map[string]string{
		"5": "https://www.imdb.com/name/nm0491402/",
		"6": "https://www.themoviedb.org/person/6",
		"7": "https://www.themoviedb.org/person/7",
	} {
		w := e.do("GET", "/api/people/"+id, "", e.admin)
		if w.Code != 200 || decodeJSON[struct {
			URL string `json:"url"`
		}](t, w.Body.Bytes()).URL != want {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body)
		}
		w = e.do("GET", "/api/people/"+id+"?go=1", "", e.admin)
		if w.Code != http.StatusFound || w.Header().Get("Location") != want || w.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("%s go: %d %v", id, w.Code, w.Header())
		}
	}
	if f.hits != 3 {
		t.Fatalf("hits %d", f.hits)
	}
	for path, code := range map[string]int{"/api/people/9": 404, "/api/people/9?go=1": 404, "/api/people/0": 400, "/api/people/x?go=1": 400} {
		if w := e.do("GET", path, "", e.admin); w.Code != code {
			t.Errorf("%s: %d, want %d", path, w.Code, code)
		}
	}
	if w := e.do("GET", "/api/people/5", "", e.kid("")); w.Code != http.StatusForbidden {
		t.Errorf("kid: %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/people/5?go=1", "", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("no session: %d %s", w.Code, w.Body)
	}
}

// TMDB down: 502 with nothing cached, but ?go=1 still leads to the person's
// TMDB page.
func TestPersonTMDBDown(t *testing.T) {
	t.Parallel()
	e, f := newPeopleEnv(t)
	f.down = true
	if w := e.do("GET", "/api/people/5", "", e.admin); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "TMDB") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w := e.do("GET", "/api/people/5?go=1", "", e.admin)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "https://www.themoviedb.org/person/5" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	// the failure is not kept
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	if w := e.do("GET", "/api/people/5?go=1", "", e.admin); w.Header().Get("Location") != "https://www.imdb.com/name/nm0491402/" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
}
