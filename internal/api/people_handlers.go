package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/metadata/tmdb"
	"github.com/go-chi/chi/v5"
)

// PeopleSource is the part of *tmdb.Client a cast member's page uses.
type PeopleSource interface {
	// PersonIMDbID is a person's IMDb id ("" = none).
	PersonIMDbID(ctx context.Context, id int) (string, error)
}

const (
	// personWait: how long a click waits for TMDB.
	personWait = 5 * time.Second
	// personMem bounds the IMDb ids kept in memory.
	personMem = 4096
)

// imdbPerson is an IMDb person id: nothing else goes into a redirect.
var imdbPerson = regexp.MustCompile(`^nm\d+$`)

// personIDs keeps the people's IMDb ids asked of TMDB ("" = none there).
type personIDs struct {
	mu sync.Mutex
	m  map[int]string
}

func (p *personIDs) get(id int) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.m[id]
	return v, ok
}

func (p *personIDs) put(id int, imdb string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil || len(p.m) >= personMem {
		p.m = map[int]string{}
	}
	p.m[id] = imdb
}

func mountPeople(r chi.Router, h *lib) {
	src, _ := h.Titles.(PeopleSource) // nil without a TMDB key
	ids := &personIDs{}
	r.Get("/api/people/{id}", func(w http.ResponseWriter, r *http.Request) { h.person(w, r, src, ids) })
}

// person: GET /api/people/{id} (a TMDB person id, CastMember.ID) → {"url"}:
// the person's IMDb page, TMDB's when there is no IMDb id. With ?go=1 it
// redirects there instead (a plain link in a new tab), and to TMDB's page
// when TMDB cannot be asked. Not for kid profiles.
func (h *lib) person(w http.ResponseWriter, r *http.Request, src PeopleSource, ids *personIDs) {
	if userOf(r).IsKid {
		writeErr(w, r, http.StatusForbidden, "Недоступно в детском профиле")
		return
	}
	id64, ok := pathID(r, "id")
	if !ok || id64 > 1<<31-1 {
		writeErr(w, r, http.StatusBadRequest, "Неверный id")
		return
	}
	id, redirect := int(id64), r.URL.Query().Get("go") == "1"
	imdb, known := ids.get(id)
	if !known {
		err := errTMDBDown
		if src != nil {
			ctx, cancel := context.WithTimeout(r.Context(), personWait)
			defer cancel()
			imdb, err = src.PersonIMDbID(ctx, id)
		}
		switch {
		case err == nil:
			ids.put(id, imdb)
		case errors.Is(err, tmdb.ErrNotFound):
			writeErr(w, r, http.StatusNotFound, "Не найдено")
			return
		case r.Context().Err() != nil:
			return // the client went away
		default:
			log.Printf("api: person %d: %v", id, err)
			if !redirect {
				writeErr(w, r, http.StatusBadGateway, "TMDB сейчас недоступен. Попробуйте позже")
				return
			}
		}
	}
	url := "https://www.themoviedb.org/person/" + strconv.Itoa(id)
	if imdbPerson.MatchString(imdb) {
		url = "https://www.imdb.com/name/" + imdb + "/"
	}
	if redirect {
		// the other site is not told where the link was
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, url, http.StatusFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": url})
}
