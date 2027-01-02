package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/metadata/tmdb"
)

// titleTMDB is a fake TMDB: the movie 7 «Дюна» (rating: its RU
// certification, adult: TMDB's mark), the series 42 «Сёгун» (specials, an
// empty season and two regular ones), the search of «дюна», and 404 else.
// certs counts the rating-only lookups (/release_dates).
type titleTMDB struct {
	client *tmdb.Client
	certs  atomic.Int32
}

func newTitleTMDB(t *testing.T, rating string, adult bool) *titleTMDB {
	f := &titleTMDB{}
	adultJSON := "false"
	if adult {
		adultJSON = "true"
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/movie/7":
			w.Write([]byte(`{"id":7,"adult":` + adultJSON + `,"title":"Дюна","original_title":"Dune","release_date":"2024-02-27",
				"overview":"Пустыня.","runtime":166,"poster_path":"/p.jpg","backdrop_path":"/b.jpg",
				"images":{"logos":[{"file_path":"/en.png","iso_639_1":"en"},{"file_path":"/ru.png","iso_639_1":"ru"}]},
				"genres":[{"id":878,"name":"фантастика"}],"external_ids":{"imdb_id":"tt15239678"},
				"credits":{"cast":[{"id":1190668,"name":"Тимоти Шаламе","character":"Пол","profile_path":"/t.jpg"}]},
				"release_dates":{"results":[{"iso_3166_1":"RU","release_dates":[{"certification":"` + rating + `"}]}]}}`))
		case "/3/tv/42":
			w.Write([]byte(`{"id":42,"name":"Сёгун","original_name":"Сёгун","first_air_date":"2024-02-27",
				"seasons":[{"season_number":0,"episode_count":3},{"season_number":1,"episode_count":10},
				{"season_number":2,"episode_count":0},{"season_number":3,"episode_count":8}],
				"content_ratings":{"results":[{"iso_3166_1":"RU","rating":"` + rating + `"}]}}`))
		case "/3/search/movie":
			w.Write([]byte(`{"results":[{"id":7,"title":"Дюна","release_date":"2024-02-27"}]}`))
		case "/3/search/tv":
			w.Write([]byte(`{"results":[]}`))
		case "/3/movie/7/release_dates":
			f.certs.Add(1)
			w.Write([]byte(`{"results":[{"iso_3166_1":"RU","release_dates":[{"certification":"` + rating + `"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f.client = &tmdb.Client{Key: "k", BaseURL: srv.URL + "/3"}
	return f
}

// newTitleEnv: requests open (open false: closed), TMDB from tm (nil: no
// key).
func newTitleEnv(t *testing.T, tm *titleTMDB, open bool) *libEnv {
	return newCoreRequestsEnv(t, fakeRequests{}, func(d *Deps) {
		if tm != nil {
			d.Titles = tm.client
			d.Requests = TMDBRequests(tm.client, d.Library)
		}
		if !open {
			d.RequestsOpen = func(context.Context) bool { return false }
		}
	})
}

type titleAnswer struct {
	TMDBID        int      `json:"tmdbId"`
	Kind          string   `json:"kind"`
	Title         string   `json:"title"`
	OriginalTitle string   `json:"originalTitle"`
	Year          int      `json:"year"`
	Logo          string   `json:"logo"`
	Overview      string   `json:"overview"`
	Poster        string   `json:"poster"`
	Backdrop      string   `json:"backdrop"`
	Genres        []string `json:"genres"`
	Runtime       int      `json:"runtime"`
	Rating        string   `json:"rating"`
	IMDbID        string   `json:"imdbId"`
	InLibrary     bool     `json:"inLibrary"`
	LibraryItemID *int64   `json:"libraryItemId"`
	Cast          []struct {
		ID                     int
		Name, Character, Photo string
	} `json:"cast"`
	Seasons []struct {
		Number   int `json:"number"`
		Episodes int `json:"episodes"`
	} `json:"seasons"`
	KidRequest *struct {
		Key     string `json:"key"`
		Allowed bool   `json:"allowed"`
		Request *struct {
			ID int64 `json:"id"`
		} `json:"request"`
	} `json:"kidRequest"`
}

func (e *libEnv) title(c *http.Cookie, path string) titleAnswer {
	e.t.Helper()
	w := e.do("GET", path, "", c)
	if w.Code != 200 {
		e.t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	return decodeJSON[titleAnswer](e.t, w.Body.Bytes())
}

// A movie: TMDB's details, credits, external ids and rating; the library's
// copy of it makes inLibrary and libraryItemId.
func TestTitle_Movie(t *testing.T) {
	e := newTitleEnv(t, newTitleTMDB(t, "12", false), true)
	got := e.title(e.admin, "/api/title/movie/7")
	if got.TMDBID != 7 || got.Kind != "movie" || got.Title != "Дюна" || got.OriginalTitle != "Dune" || got.Year != 2024 ||
		got.Overview != "Пустыня." || got.Runtime != 166 || got.Rating != "12+" || got.IMDbID != "tt15239678" ||
		!strings.HasSuffix(got.Poster, "/w342/p.jpg") || !strings.HasSuffix(got.Backdrop, "/w1280/b.jpg") ||
		!strings.HasSuffix(got.Logo, "/w500/ru.png") || !slices.Equal(got.Genres, []string{"фантастика"}) || len(got.Cast) != 1 || got.Cast[0].Name != "Тимоти Шаламе" ||
		got.Cast[0].Character != "Пол" || got.Cast[0].ID != 1190668 || !strings.HasSuffix(got.Cast[0].Photo, "/w185/t.jpg") ||
		got.Seasons == nil || len(got.Seasons) != 0 || got.InLibrary || got.LibraryItemID != nil || got.KidRequest != nil {
		t.Fatalf("%+v", got)
	}
	id, err := e.repo.UpsertMovie(context.Background(), library.MovieInput{Title: "Дюна", TmdbID: 7,
		File: library.FileInput{Path: "/m/Dune (2024)/Dune.mkv", Size: 10}})
	if err != nil {
		t.Fatal(err)
	}
	got = e.title(e.admin, "/api/title/movie/7")
	if !got.InLibrary || got.LibraryItemID == nil || *got.LibraryItemID != id {
		t.Fatalf("in library: %+v", got)
	}
}

// The answer has the keys of the legacy title page (acquire.TitleInfo:
// Candidate's keys and the title's) without follow; libraryItemId is null
// off the library; kidRequest only for kids.
func TestTitle_Keys(t *testing.T) {
	e := newTitleEnv(t, newTitleTMDB(t, "6", false), true)
	keys := func(c *http.Cookie) []string {
		w := e.do("GET", "/api/title/movie/7", "", c)
		var m map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil || w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if string(m["libraryItemId"]) != "null" {
			t.Errorf("libraryItemId %s", m["libraryItemId"])
		}
		var ks []string
		for k := range m {
			ks = append(ks, k)
		}
		slices.Sort(ks)
		return ks
	}
	legacy := []string{"backdrop", "cast", "extId", "genres", "imdbId", "inLibrary", "kind", "libraryItemId", "logo", "originalTitle",
		"overview", "poster", "rating", "runtime", "seasons", "subtitle", "title", "tmdbId", "year"}
	if got := keys(e.admin); !slices.Equal(got, legacy) {
		t.Errorf("adult keys %v, want %v", got, legacy)
	}
	kid := append(slices.Clone(legacy), "kidRequest")
	slices.Sort(kid)
	if got := keys(e.kid("")); !slices.Equal(got, kid) {
		t.Errorf("kid keys %v, want %v", got, kid)
	}
}

// A series: regular seasons with their episodes (specials and empty
// seasons dropped).
func TestTitle_SeriesSeasons(t *testing.T) {
	e := newTitleEnv(t, newTitleTMDB(t, "16", false), true)
	got := e.title(e.admin, "/api/title/series/42")
	if got.Kind != "series" || got.Title != "Сёгун" || got.OriginalTitle != "" || got.Rating != "16+" ||
		len(got.Seasons) != 2 || got.Seasons[0].Number != 1 || got.Seasons[0].Episodes != 10 ||
		got.Seasons[1].Number != 3 || got.Seasons[1].Episodes != 8 || got.Genres == nil || got.Cast == nil {
		t.Fatalf("%+v", got)
	}
}

// Requests closed: a kid gets no title page.
func TestTitle_KidRequestsClosed(t *testing.T) {
	e := newTitleEnv(t, newTitleTMDB(t, "6", false), false)
	w := e.do("GET", "/api/title/movie/7", "", e.kid(""))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Недоступно в детском профиле") ||
		strings.Contains(w.Body.String(), "Дюна") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := e.do("GET", "/api/title/movie/7", "", e.admin); w.Code != 200 {
		t.Fatalf("adult: %d %s", w.Code, w.Body)
	}
}

// Over the kid's rating, unrated or adult: 403 with nothing of the title.
func TestTitle_KidOverRating(t *testing.T) {
	for _, c := range []struct {
		name, rating, limit string
		adult               bool
	}{
		{"over", "16", "12+", false},
		{"unrated", "", "", false},
		{"adult", "6", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTitleEnv(t, newTitleTMDB(t, c.rating, c.adult), true)
			w := e.do("GET", "/api/title/movie/7", "", e.kid(c.limit))
			body := w.Body.String()
			if w.Code != http.StatusForbidden || !strings.Contains(body, "Недоступно для этого профиля") {
				t.Fatalf("%d %s", w.Code, body)
			}
			for _, leak := range []string{"Дюна", "Dune", "p.jpg", "b.jpg", "Пустыня", "tt15239678", "Шаламе", `"tmdbId"`} {
				if strings.Contains(body, leak) {
					t.Errorf("leaks %q: %s", leak, body)
				}
			}
		})
	}
}

// Under the kid's rating: the page with its kidRequest (and the kid's
// request once it asked).
func TestTitle_KidUnderRating(t *testing.T) {
	e := newTitleEnv(t, newTitleTMDB(t, "6", false), true)
	kid := e.kid("12+")
	got := e.title(kid, "/api/title/movie/7")
	if got.Title != "Дюна" || got.KidRequest == nil || got.KidRequest.Key != "tmdb:7" || !got.KidRequest.Allowed ||
		got.KidRequest.Request != nil {
		t.Fatalf("%+v", got)
	}
	req := e.askMovie(kid, "7")
	got = e.title(kid, "/api/title/movie/7")
	if got.KidRequest == nil || got.KidRequest.Request == nil || got.KidRequest.Request.ID != req.ID {
		t.Fatalf("after asking: %+v", got)
	}
}

// The kid's title page puts the rating into the shared cache: the kid's
// search of that title asks TMDB for no rating again.
func TestTitle_RatingCached(t *testing.T) {
	tm := newTitleTMDB(t, "6", false)
	e := newTitleEnv(t, tm, true)
	kid := e.kid("12+")
	e.title(kid, "/api/title/movie/7")
	w := e.do("GET", "/api/requests/search?kind=video&q=дюна", "", kid)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"tmdbId":7`) {
		t.Fatalf("search: %d %s", w.Code, w.Body)
	}
	if n := tm.certs.Load(); n != 0 {
		t.Fatalf("%d certification lookups after the title page", n)
	}
	// control: without the page the search looks the rating up
	e2 := newTitleEnv(t, tm, true)
	if w := e2.do("GET", "/api/requests/search?kind=video&q=дюна", "", e2.kid("12+")); w.Code != 200 || tm.certs.Load() != 1 {
		t.Fatalf("control: %d %s, %d lookups", w.Code, w.Body, tm.certs.Load())
	}
}

// A kind or an id the page does not know, or a title TMDB has none of: 404.
func TestTitle_Unknown(t *testing.T) {
	e := newTitleEnv(t, newTitleTMDB(t, "6", false), true)
	for _, p := range []string{"/api/title/movie/8", "/api/title/book/7", "/api/title/movie/0", "/api/title/movie/x", "/api/title/series/-1"} {
		w := e.do("GET", p, "", e.admin)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Неизвестный фильм или сериал") {
			t.Errorf("%s: %d %s", p, w.Code, w.Body)
		}
	}
	if w := e.do("GET", "/api/title/movie/7", "", nil); w.Code != http.StatusUnauthorized {
		t.Errorf("signed out: %d", w.Code)
	}
}

// Without a TMDB key, or TMDB down: 503.
func TestTitle_TMDBOff(t *testing.T) {
	e := newTitleEnv(t, nil, true)
	if w := e.do("GET", "/api/title/movie/7", "", e.admin); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no key: %d %s", w.Code, w.Body)
	}
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	t.Cleanup(down.Close)
	e = newCoreRequestsEnv(t, fakeRequests{}, func(d *Deps) { d.Titles = &tmdb.Client{Key: "k", BaseURL: down.URL} })
	if w := e.do("GET", "/api/title/movie/7", "", e.admin); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("down: %d %s", w.Code, w.Body)
	}
}

// Ported from the legacy TestDiscoverTitle: an adult's page, a bad kind, a
// kid's page (no kidRequest on an adult's).
func TestTitle_LegacyDiscover(t *testing.T) {
	e := newTitleEnv(t, newTitleTMDB(t, "6", false), true)
	user := e.login(`{"name":"Мама"}`)
	got := e.title(user, "/api/title/movie/7")
	if got.TMDBID != 7 || got.Kind != "movie" || got.Title != "Дюна" || got.Year != 2024 || got.InLibrary || got.Genres == nil ||
		got.KidRequest != nil {
		t.Errorf("%+v", got)
	}
	if w := e.do("GET", "/api/title/book/7", "", user); w.Code != http.StatusNotFound {
		t.Errorf("bad kind: %d", w.Code)
	}
	if w := e.do("GET", "/api/title/movie/7", "", e.kid("")); w.Code != http.StatusOK {
		t.Errorf("kid: %d %s", w.Code, w.Body)
	}
}

// A rating-limited adult gets the same gate as a kid: over its limit,
// unrated or adult, 403 with nothing of the title; within it, the page
// (no kidRequest). An adult with no limit sees everything.
func TestTitle_LimitedAdult(t *testing.T) {
	for _, c := range []struct {
		name, rating string
		adult, ok    bool
	}{
		{"over", "18", false, false},
		{"unrated", "", false, false},
		{"adult", "6", true, false},
		{"within", "12", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTitleEnv(t, newTitleTMDB(t, c.rating, c.adult), false)
			limited := e.login(`{"name":"Петя","maxRating":"16+"}`)
			w := e.do("GET", "/api/title/movie/7", "", limited)
			body := w.Body.String()
			if c.ok {
				if w.Code != 200 || !strings.Contains(body, "Дюна") || strings.Contains(body, "kidRequest") {
					t.Fatalf("%d %s", w.Code, body)
				}
				return
			}
			if w.Code != http.StatusForbidden || !strings.Contains(body, "Недоступно для этого профиля") {
				t.Fatalf("%d %s", w.Code, body)
			}
			for _, leak := range []string{"Дюна", "Dune", "p.jpg", "Пустыня", `"tmdbId"`} {
				if strings.Contains(body, leak) {
					t.Errorf("leaks %q: %s", leak, body)
				}
			}
			if w := e.do("GET", "/api/title/movie/7", "", e.admin); w.Code != 200 {
				t.Fatalf("unlimited adult: %d %s", w.Code, w.Body)
			}
		})
	}
}

// famEnv is a library (with a fake TMDB when tm is given) and fake addons
// that answer the family.* hooks of the online Family.
type famEnv struct {
	*libEnv
	fake *fakeAddons

	mu      sync.Mutex
	replies map[string]hookReply     // "<addon> <hook>" → its answer
	calls   map[string][]pendingCall // "<addon> <hook>" → what it was asked
}

// hookReply writes an addon's answer to a hook call with body.
type hookReply func(w http.ResponseWriter, body []byte)

func jsonReply(v any) hookReply {
	return func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
}

func emptyReply(w http.ResponseWriter, _ []byte) { w.WriteHeader(http.StatusNoContent) }

func refuseReply(msg string) hookReply {
	return func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
}

func placesReply(ps ...addonkit.FamilyPlace) hookReply {
	return jsonReply(addonkit.FamilyOfAnswer{Places: ps})
}

func cardsReply(cs ...addonkit.ContinueCard) hookReply {
	return jsonReply(addonkit.ContinueAnswer{Cards: cs})
}

func newFamEnv(t *testing.T, tm *titleTMDB) *famEnv { return newFamEnvWith(t, tm, nil) }

// newFamEnvWith lets a test adjust the router's Deps.
func newFamEnvWith(t *testing.T, tm *titleTMDB, opt func(*Deps)) *famEnv {
	t.Helper()
	e := &famEnv{replies: map[string]hookReply{}, calls: map[string][]pendingCall{},
		fake: &fakeAddons{installed: map[string]addons.Installed{}, status: map[string]addons.Status{},
			sock: map[string]string{}, tokens: map[string]string{}, webRoot: t.TempDir()}}
	e.libEnv = newLibEnvWith(t, func(d *Deps, db *sql.DB) {
		d.DB = db
		d.AddonHooks = &addons.Hooks{T: e.fake, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		if tm != nil {
			d.Titles = tm.client
			d.Requests = TMDBRequests(tm.client, d.Library)
			d.RequestsOpen = func(context.Context) bool { return true }
		}
		if opt != nil {
			opt(d)
		}
	})
	return e
}

// addon starts addon id (access "" = admins, "adults") declaring and
// answering hooks.
func (e *famEnv) addon(id, access string, hooks map[string]hookReply) {
	e.t.Helper()
	dir, err := os.MkdirTemp("/tmp", "fh") // short: a unix socket path is at most 104 bytes on macOS
	if err != nil {
		e.t.Fatal(err)
	}
	sock := filepath.Join(dir, "a.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		e.t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		name, ok := strings.CutPrefix(r.URL.Path, "/hooks/")
		e.mu.Lock()
		reply := e.replies[id+" "+name]
		if ok && reply != nil {
			e.calls[id+" "+name] = append(e.calls[id+" "+name], pendingCall{body: b, user: r.Header.Get("X-Antresol-User")})
		}
		e.mu.Unlock()
		if reply == nil {
			http.NotFound(w, r)
			return
		}
		reply(w, b)
	})}
	go srv.Serve(ln)
	e.t.Cleanup(func() { srv.Close(); os.RemoveAll(dir) })
	var declared []string
	e.mu.Lock()
	for name, r := range hooks {
		e.replies[id+" "+name] = r
		declared = append(declared, name)
	}
	e.mu.Unlock()
	slices.Sort(declared)
	e.fake.mu.Lock()
	e.fake.installed[id] = addons.Installed{ID: id, Version: "1.0.0", Enabled: true,
		Manifest: addons.Manifest{ID: id, Version: "1.0.0", Contract: addons.ContractVersion, Access: access, Hooks: declared}}
	e.fake.status[id] = addons.StatusRunning
	e.fake.sock[id] = sock
	e.fake.mu.Unlock()
}

// reply replaces what addon id answers to hook name.
func (e *famEnv) reply(id, name string, r hookReply) {
	e.mu.Lock()
	e.replies[id+" "+name] = r
	e.mu.Unlock()
}

func (e *famEnv) callsOf(id, hook string) []pendingCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]pendingCall(nil), e.calls[id+" "+hook]...)
}

// asked is the uids the last call of hook of addon id named, sorted.
func (e *famEnv) asked(id, hook string) []string {
	e.t.Helper()
	cs := e.callsOf(id, hook)
	if len(cs) == 0 {
		e.t.Fatalf("%s %s was not called", id, hook)
	}
	var req struct {
		UIDs []string `json:"uids"`
	}
	if err := json.Unmarshal(cs[len(cs)-1].body, &req); err != nil {
		e.t.Fatal(err)
	}
	slices.Sort(req.UIDs)
	return req.UIDs
}

func (e *famEnv) uid(id int64) string {
	e.t.Helper()
	u, err := e.store.Get(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return u.UID
}

func (e *famEnv) uids(ids ...int64) []string {
	var out []string
	for _, id := range ids {
		out = append(out, e.uid(id))
	}
	slices.Sort(out)
	return out
}

func (e *famEnv) hide(id int64) {
	e.t.Helper()
	if w := e.do("PATCH", "/api/users/"+itoa(id), `{"hideProgress":true}`, e.admin); w.Code != 200 && w.Code != 204 {
		e.t.Fatalf("hide: %d %s", w.Code, w.Body)
	}
}

// family makes the Family profile name with the members and signs it in.
func (e *famEnv) family(name string, members ...int64) (int64, *http.Cookie) {
	e.t.Helper()
	id, c := e.profile(`{"name":"` + name + `","family":true}`)
	for _, m := range members {
		e.put("/api/users/"+itoa(id)+"/members/"+itoa(m), "", e.admin)
	}
	return id, c
}

type titleFamilyOut struct {
	Members []FamilyMember `json:"members"`
}

// titleFamily is GET /api/title/{kind}/{id}/family as c; it wants code.
func (e *famEnv) titleFamily(c *http.Cookie, kind string, id, code int) titleFamilyOut {
	e.t.Helper()
	w := e.do("GET", "/api/title/"+kind+"/"+itoa(int64(id))+"/family", "", c)
	if w.Code != code {
		e.t.Fatalf("family of %s %d: %d %s", kind, id, w.Code, w.Body)
	}
	if code != 200 {
		return titleFamilyOut{}
	}
	if !strings.Contains(w.Body.String(), `"members":[`) {
		e.t.Fatalf("members is not a list: %s", w.Body)
	}
	return decodeJSON[titleFamilyOut](e.t, w.Body.Bytes())
}

func memberNames(ms []FamilyMember) string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Name)
	}
	return strings.Join(out, ",")
}

// The online title page's Family is the family view's: a kid gets nobody;
// the addon is asked only for the profiles the viewer may read (not one that
// hides its progress, not a kid, not the viewer itself) and whatever it
// sends for any other is dropped; a title over the viewer's limit is 404;
// for a Family profile the profiles are its members.
func TestTitleFamilyUsesFamilyRules(t *testing.T) {
	t.Parallel()
	e := newFamEnv(t, newTitleTMDB(t, "12", false))
	adminID := e.meID(e.admin)
	annaID, anna := e.profile(`{"name":"Anna"}`)
	borisID, _ := e.profile(`{"name":"Boris"}`)
	petyaID, petya := e.profile(`{"name":"Petya","isKid":true}`)
	claraID, _ := e.profile(`{"name":"Clara"}`)
	e.hide(borisID)
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	// an addon that misbehaves: it sends the places of everyone, the hidden and the kid too
	var all []addonkit.FamilyPlace
	for i, id := range []int64{adminID, annaID, borisID, petyaID, claraID} {
		all = append(all, addonkit.FamilyPlace{UID: e.uid(id), PositionMs: 43000 + int64(i)*1000, DurationMs: 3000000,
			UpdatedAt: at.Add(time.Duration(i) * time.Minute)})
	}
	e.addon("seed", "adults", map[string]hookReply{"family.of": placesReply(all...)})

	// the admin: Anna and Clara (Clara watched it last), nobody else
	got := e.titleFamily(e.admin, "movie", 7, 200)
	if memberNames(got.Members) != "Clara,Anna" {
		t.Fatalf("members %+v", got.Members)
	}
	d := got.Members[1]
	if d.UserID != annaID || d.ItemID != 0 || d.AddonID != "seed" || d.PositionMs != 44000 || d.DurationMs != 3000000 ||
		d.Finished || d.Season != 0 || d.UpdatedAt != at.Add(time.Minute).Format(wireTime) {
		t.Fatalf("Anna's place %+v", d)
	}
	if want := e.uids(annaID, claraID); !slices.Equal(e.asked("seed", "family.of"), want) {
		t.Fatalf("asked %v, want %v", e.asked("seed", "family.of"), want)
	}
	var req addonkit.FamilyOfRequest
	json.Unmarshal(e.callsOf("seed", "family.of")[0].body, &req)
	if req.Kind != "movie" || req.TMDBID != 7 {
		t.Fatalf("request %+v", req)
	}
	if u := e.callsOf("seed", "family.of")[0].user; u != "" {
		t.Fatalf("family.of runs for no profile, got header %q", u)
	}

	// a kid: nobody, and the addon is not asked
	before := len(e.callsOf("seed", "family.of"))
	if got := e.titleFamily(petya, "movie", 7, 200); len(got.Members) != 0 {
		t.Fatalf("kid %+v", got.Members)
	}
	// over the viewer's limit: 404, nothing of the title, no call; within it: the page
	lena := e.login(`{"name":"Lena","maxRating":"6+"}`)
	e.titleFamily(lena, "movie", 7, 404)
	max := e.login(`{"name":"Max","maxRating":"12+"}`)
	if got := e.titleFamily(max, "movie", 7, 200); len(got.Members) == 0 {
		t.Fatalf("within the limit: %+v", got.Members)
	}
	if len(e.callsOf("seed", "family.of")) != before+1 {
		t.Fatalf("calls %d, want %d: a kid or a limited profile asked the addon", len(e.callsOf("seed", "family.of")), before+1)
	}

	// a Family profile: its members only, and not the hidden or the kid among them
	_, fam := e.family("Family", annaID, borisID, petyaID)
	if got := e.titleFamily(fam, "movie", 7, 200); memberNames(got.Members) != "Anna" {
		t.Fatalf("Family %+v", got.Members)
	}
	if want := e.uids(annaID); !slices.Equal(e.asked("seed", "family.of"), want) {
		t.Fatalf("Family asked %v, want %v", e.asked("seed", "family.of"), want)
	}
	_ = anna

	// not a title
	e.titleFamily(e.admin, "book", 7, 404)
	e.titleFamily(e.admin, "movie", 0, 404)
}

// A series' place carries its episode; a title of the library has the
// library's own family view: the addon is not asked.
func TestTitleFamilySeriesAndLibrary(t *testing.T) {
	t.Parallel()
	e := newFamEnv(t, newTitleTMDB(t, "12", false))
	annaID, _ := e.profile(`{"name":"Anna"}`)
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	e.addon("seed", "adults", map[string]hookReply{"family.of": placesReply(
		addonkit.FamilyPlace{UID: e.uid(annaID), Season: 1, Episode: 2, PositionMs: 43000, DurationMs: 3000000, UpdatedAt: at},
		addonkit.FamilyPlace{UID: e.uid(annaID), Season: 1, Episode: 1, Finished: true, UpdatedAt: at.Add(-time.Hour)})})
	got := e.titleFamily(e.admin, "series", 42, 200)
	if len(got.Members) != 1 || got.Members[0].Season != 1 || got.Members[0].Episode != 2 || got.Members[0].PositionMs != 43000 {
		t.Fatalf("series %+v", got.Members)
	}
	p := filepath.Join(e.media, "Дюна.mkv")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.UpsertMovie(context.Background(), library.MovieInput{Title: "Дюна", Year: 2024, Rating: "12+", TmdbID: 7,
		File: library.FileInput{Path: p, Size: 1}}); err != nil {
		t.Fatal(err)
	}
	before := len(e.callsOf("seed", "family.of"))
	if got := e.titleFamily(e.admin, "movie", 7, 200); len(got.Members) != 0 || len(e.callsOf("seed", "family.of")) != before {
		t.Fatalf("library title: %+v, %d calls", got.Members, len(e.callsOf("seed", "family.of"))-before)
	}
}

// family.of is asked only of addons that declare it, are on and running, and
// that the viewer gets (Manifest.OpenTo): an addon for admins only is never
// asked for an adult who is not one.
func TestTitleFamilyAsksOnlyAddonsTheViewerGets(t *testing.T) {
	t.Parallel()
	e := newFamEnv(t, newTitleTMDB(t, "12", false))
	claraID, _ := e.profile(`{"name":"Clara"}`)
	_, anna := e.profile(`{"name":"Anna"}`)
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	place := func(min int) hookReply {
		return placesReply(addonkit.FamilyPlace{UID: e.uid(claraID), PositionMs: 43000, DurationMs: 3000000, UpdatedAt: at.Add(time.Duration(min) * time.Minute)})
	}
	e.addon("seed", "adults", map[string]hookReply{"family.of": place(0)})
	e.addon("secret", "", map[string]hookReply{"family.of": place(5)}) // admins only
	e.addon("plain", "adults", map[string]hookReply{"home.continue": cardsReply(), "family.of": place(9)})
	e.fake.mu.Lock()
	in := e.fake.installed["plain"]
	in.Manifest.Hooks = []string{"home.continue"} // declares no family.of, though it would answer it
	e.fake.installed["plain"] = in
	e.fake.mu.Unlock()
	e.addon("off", "adults", map[string]hookReply{"family.of": place(9)})
	e.fake.mu.Lock()
	in = e.fake.installed["off"]
	in.Enabled = false
	e.fake.installed["off"] = in
	e.fake.mu.Unlock()
	e.addon("down", "adults", map[string]hookReply{"family.of": place(9)})
	e.fake.mu.Lock()
	e.fake.status["down"] = addons.StatusStopped
	e.fake.mu.Unlock()

	// an adult who is not an admin: the adults' addon alone
	got := e.titleFamily(anna, "movie", 7, 200)
	if len(got.Members) != 1 || got.Members[0].AddonID != "seed" {
		t.Fatalf("Anna %+v", got.Members)
	}
	for _, id := range []string{"secret", "plain", "off", "down"} {
		if n := len(e.callsOf(id, "family.of")); n != 0 {
			t.Errorf("%s was asked %d times", id, n)
		}
	}
	// the admin: the admins' addon too; Clara's newest place is the one shown
	got = e.titleFamily(e.admin, "movie", 7, 200)
	if len(got.Members) != 1 || got.Members[0].AddonID != "secret" {
		t.Fatalf("admin %+v", got.Members)
	}
	for _, id := range []string{"plain", "off", "down"} {
		if n := len(e.callsOf(id, "family.of")); n != 0 {
			t.Errorf("%s was asked %d times", id, n)
		}
	}
}

func (e *famEnv) adopt(c *http.Cookie, kind string, id int, body string, code int) string {
	e.t.Helper()
	w := e.do("POST", "/api/title/"+kind+"/"+itoa(int64(id))+"/adopt", body, c)
	if w.Code != code {
		e.t.Fatalf("adopt %s: %d %s", body, w.Code, w.Body)
	}
	return w.Body.String()
}

// «Продолжить отсюда»: the addon is asked where the member stopped (only for
// that member), then family.adopt runs under the caller's header with
// fromUid and the episode; anyone the caller may not read, a kid, an addon
// the caller does not get, one that does not take places over, a title over
// the limit, a place with nothing to continue from: refused, the hook not run.
func TestTitleAdoptCallsHookWithCallerHeader(t *testing.T) {
	t.Parallel()
	e := newFamEnv(t, newTitleTMDB(t, "12", false))
	annaID, _ := e.profile(`{"name":"Anna"}`)
	borisID, _ := e.profile(`{"name":"Boris"}`)
	petyaID, petya := e.profile(`{"name":"Petya","isKid":true}`)
	claraID, clara := e.profile(`{"name":"Clara"}`)
	e.hide(borisID)
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	stopped := addonkit.FamilyPlace{UID: e.uid(annaID), Season: 1, Episode: 2, PositionMs: 43000, DurationMs: 3000000, UpdatedAt: at}
	e.addon("seed", "adults", map[string]hookReply{"family.of": placesReply(stopped), "family.adopt": emptyReply})
	e.addon("secret", "", map[string]hookReply{"family.of": placesReply(stopped), "family.adopt": emptyReply})
	e.addon("half", "adults", map[string]hookReply{"family.of": placesReply(stopped)})
	body := func(id int64, addon string) string { return `{"userId":` + itoa(id) + `,"addonId":"` + addon + `"}` }
	adopts := func(id string) int { return len(e.callsOf(id, "family.adopt")) }

	e.adopt(clara, "series", 42, body(annaID, "seed"), 204)
	calls := e.callsOf("seed", "family.adopt")
	if len(calls) != 1 {
		t.Fatalf("adopt calls %d", len(calls))
	}
	var req addonkit.FamilyAdoptRequest
	if err := json.Unmarshal(calls[0].body, &req); err != nil {
		t.Fatal(err)
	}
	if req.Kind != "series" || req.TMDBID != 42 || req.FromUID != e.uid(annaID) || req.Season != 1 || req.Episode != 2 ||
		req.PositionSec != nil || req.Ref != "" {
		t.Fatalf("request %+v", req)
	}
	var who addonkit.User
	if err := json.Unmarshal([]byte(calls[0].user), &who); err != nil {
		t.Fatal(err)
	}
	if who.ID != claraID || who.UID != e.uid(claraID) || who.Name != "Clara" || who.IsAdmin {
		t.Fatalf("header %+v", who)
	}
	if want := e.uids(annaID); !slices.Equal(e.asked("seed", "family.of"), want) {
		t.Fatalf("family.of asked %v, want only Anna %v", e.asked("seed", "family.of"), want)
	}

	// refused: nothing reaches family.adopt
	e.adopt(clara, "series", 42, body(borisID, "seed"), 404)  // hides its progress
	e.adopt(clara, "series", 42, body(petyaID, "seed"), 404)  // a kid
	e.adopt(clara, "series", 42, body(claraID, "seed"), 404)  // oneself
	e.adopt(clara, "series", 42, body(9999, "seed"), 404)     // nobody
	e.adopt(petya, "series", 42, body(annaID, "seed"), 403)   // a kid does not play online
	e.adopt(clara, "series", 42, body(annaID, "secret"), 403) // admins only
	e.adopt(clara, "series", 42, body(annaID, "half"), 403)   // takes no place over
	e.adopt(clara, "series", 42, body(annaID, "nope"), 403)   // no such addon
	e.adopt(clara, "book", 42, body(annaID, "seed"), 404)
	e.adopt(clara, "series", 42, `{"userId":`+itoa(annaID)+`}`, 403)
	lena := e.login(`{"name":"Lena","maxRating":"6+"}`)
	e.adopt(lena, "series", 42, body(annaID, "seed"), 404) // over the limit
	if adopts("seed") != 1 || adopts("secret") != 0 || adopts("half") != 0 {
		t.Fatalf("adopt calls: seed %d secret %d half %d", adopts("seed"), adopts("secret"), adopts("half"))
	}

	// a place with nothing to continue from
	for name, p := range map[string]addonkit.FamilyPlace{
		"none":     {},
		"finished": {UID: e.uid(annaID), Season: 1, Episode: 2, PositionMs: 3000000, DurationMs: 3000000, Finished: true, UpdatedAt: at},
		"next":     {UID: e.uid(annaID), Season: 1, Episode: 3, Next: true, UpdatedAt: at},
		"foreign":  {UID: e.uid(petyaID), Season: 1, Episode: 2, PositionMs: 5000, UpdatedAt: at},
	} {
		if name == "none" {
			e.reply("seed", "family.of", placesReply())
		} else {
			e.reply("seed", "family.of", placesReply(p))
		}
		e.adopt(clara, "series", 42, body(annaID, "seed"), 404)
	}
	if adopts("seed") != 1 {
		t.Fatalf("adopt ran for a place with nothing to continue from")
	}

	// the addon refuses: its text; it fails: «Расширение не ответило»
	e.reply("seed", "family.of", placesReply(stopped))
	e.reply("seed", "family.adopt", refuseReply("Серия недоступна"))
	if out := e.adopt(clara, "series", 42, body(annaID, "seed"), 409); !strings.Contains(out, "Серия недоступна") {
		t.Fatalf("refusal %s", out)
	}
	e.reply("seed", "family.adopt", func(w http.ResponseWriter, _ []byte) { http.Error(w, "boom", 500) })
	e.adopt(clara, "series", 42, body(annaID, "seed"), 502)
}

// famCard is a shelf card of an addon.
type famCard struct {
	ID        int64   `json:"id"`
	Key       string  `json:"key"`
	AddonID   string  `json:"addonId"`
	Title     string  `json:"title"`
	Subtitle  string  `json:"subtitle"`
	Poster    string  `json:"poster"`
	Href      string  `json:"href"`
	Progress  float64 `json:"progress"`
	ResumeSec float64 `json:"resumeSec"`
	Viewer    *struct {
		UserID     int64  `json:"userId"`
		Name       string `json:"name"`
		PositionMs int64  `json:"positionMs"`
	} `json:"viewer"`
}

// shelfCards is the cards of shelf id of GET /api/home+query as c.
func (e *famEnv) shelfCards(c *http.Cookie, query, id string) []famCard {
	e.t.Helper()
	w := e.do("GET", "/api/home"+query, "", c)
	var out struct {
		Shelves []struct {
			ID    string    `json:"id"`
			Cards []famCard `json:"cards"`
		} `json:"shelves"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != 200 || err != nil {
		e.t.Fatalf("home: %d %s", w.Code, w.Body)
	}
	for _, s := range out.Shelves {
		if s.ID == id {
			return s.Cards
		}
	}
	e.t.Fatalf("no shelf %s", id)
	return nil
}

func famKeys(cs []famCard) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Key)
	}
	return strings.Join(out, ",")
}

// rcard is a movie card of family.recent for uid.
func rcard(uid, key string, tmdbID int64, rating string, at time.Time) addonkit.ContinueCard {
	return addonkit.ContinueCard{UID: uid, Key: key, Kind: "movie", TMDBID: tmdbID, Title: "Кино " + key, Subtitle: "С1 Э2", Rating: rating,
		Progress: 0.5, ResumeSec: 600, Href: "/addons/seed/watch/" + key, UpdatedAt: at}
}

// «Семья смотрит» of the web gets the cards of family.recent for the profiles
// the viewer may read (not a hidden one, not a kid, not the viewer): the
// core's own checks apply (the viewer's rating limit, a library title's
// own rating, the key namespaced, a poster of the image cache, an href of
// the app), one card a title with all its viewers named. It is asked only
// with addons=1 and ?family=1, and never for a kid.
func TestHomeFamilyShelfAddsAddonCards(t *testing.T) {
	e := newFamEnv(t, nil)
	adminID := e.meID(e.admin)
	annaID, _ := e.profile(`{"name":"Anna"}`)
	borisID, _ := e.profile(`{"name":"Boris"}`)
	petyaID, petya := e.profile(`{"name":"Petya","isKid":true}`)
	_, lena := e.profile(`{"name":"Lena","maxRating":"12+"}`)
	e.hide(borisID)
	// the library has this TMDB title, 16+: the card's own claim of 6+ does not count
	p := filepath.Join(e.media, "Строгий.mkv")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.UpsertMovie(context.Background(), library.MovieInput{Title: "Строгий", Year: 2000, Rating: "16+", TmdbID: 99,
		File: library.FileInput{Path: p, Size: 1}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	anna, admin := e.uid(annaID), e.uid(adminID)
	good := rcard(anna, "k1", 11, "12+", now.Add(-time.Hour))
	good.Poster = "0123456789abcdef0123456789abcdef01234567.jpg"
	shared := rcard(admin, "k1", 11, "12+", now.Add(-5*time.Hour)) // the same title, an older viewer
	bad := rcard(anna, "k2", 12, "12+", now.Add(-2*time.Hour))
	bad.Poster, bad.Href = "https://example.org/p.jpg", "//x.example"
	e.addon("seed", "adults", map[string]hookReply{"family.recent": cardsReply(
		good, shared, bad,
		rcard(anna, "k3", 13, "16+", now),                   // over Lena's limit
		rcard(anna, "k4", 99, "6+", now),                    // the library says 16+
		rcard(anna, "", 14, "12+", now),                     // no key
		rcard(e.uid(borisID), "k5", 15, "12+", now),         // hides its progress
		rcard(e.uid(petyaID), "k6", 16, "12+", now),         // a kid
		rcard(e.uid(e.meID(lena)), "k7", 17, "12+", now),    // the viewer itself
		rcard("nobody", "k8", 18, "12+", now),               // not a profile of the house
		rcard(anna, "k9", 19, "12+", now.Add(-3*time.Hour)), // one more of Anna
	)})

	got := e.shelfCards(lena, "?addons=1&family=1", "family")
	if famKeys(got) != "addon:seed:k1,addon:seed:k2,addon:seed:k9" {
		t.Fatalf("cards %+v", got)
	}
	c := got[0]
	adminName := "admin"
	if u, err := e.store.Get(context.Background(), adminID); err == nil {
		adminName = u.Name
	}
	if c.ID != 0 || c.AddonID != "seed" || c.Poster != "/api/images/"+good.Poster || c.Href != "/addons/seed/watch/k1" ||
		c.Progress != 0.5 || c.ResumeSec != 600 || c.Subtitle != "Anna, "+adminName+" · С1 Э2" {
		t.Fatalf("card %+v", c)
	}
	if got[1].Poster != "" || got[1].Href != "" || got[1].Subtitle != "Anna · С1 Э2" {
		t.Fatalf("an addon's own poster and href were kept: %+v", got[1])
	}
	if want := e.uids(annaID, adminID); !slices.Equal(e.asked("seed", "family.recent"), want) {
		t.Fatalf("asked %v, want %v", e.asked("seed", "family.recent"), want)
	}
	call := e.callsOf("seed", "family.recent")[0]
	var req addonkit.FamilyRecentRequest
	var who addonkit.User
	if err := json.Unmarshal(call.body, &req); err != nil || json.Unmarshal([]byte(call.user), &who) != nil {
		t.Fatalf("%v: %s %s", err, call.body, call.user)
	}
	if who.Name != "Lena" || who.MaxRating != "12+" || time.Since(req.Since) < 29*24*time.Hour || time.Since(req.Since) > 31*24*time.Hour {
		t.Fatalf("viewer %+v since %v", who, req.Since)
	}

	// only the web's ask: no addons=1 or no family=1 is no call; a kid's Home never asks
	n := len(e.callsOf("seed", "family.recent"))
	if got := e.shelfCards(lena, "?family=1", "family"); famKeys(got) != "" {
		t.Fatalf("without addons=1: %+v", got)
	}
	e.shelfCards(lena, "?addons=1", "continue")
	e.shelfCards(petya, "?addons=1&family=1", "family")
	if m := len(e.callsOf("seed", "family.recent")); m != n {
		t.Fatalf("%d extra calls", m-n)
	}
}

// «Продолжить» of a Family profile with ?addons=1 also has its members'
// online places: the cards of family.recent for the members that do not
// hide their progress and are not kids, each with its viewer; one card a
// title, the newest (the Family's own wins a tie); the shelf «Семья смотрит»
// does not repeat them.
func TestFamilyContinueAddsMembersOnline(t *testing.T) {
	t.Parallel()
	e := newFamEnv(t, nil)
	annaID, _ := e.profile(`{"name":"Anna"}`)
	borisID, _ := e.profile(`{"name":"Boris"}`)
	dmitriID, _ := e.profile(`{"name":"Dmitri"}`)
	petyaID, _ := e.profile(`{"name":"Petya","isKid":true}`)
	claraID, _ := e.profile(`{"name":"Clara"}`)
	famID, fam := e.family("Family", annaID, borisID, dmitriID, petyaID)
	e.hide(dmitriID)
	now := time.Now()
	anna, boris := e.uid(annaID), e.uid(borisID)
	e.addon("seed", "adults", map[string]hookReply{
		"home.continue": cardsReply(rcard("", "own", 20, "12+", now.Add(-time.Hour)), rcard("", "both", 21, "12+", now.Add(-4*time.Hour))),
		"family.recent": cardsReply(
			rcard(anna, "ka", 22, "12+", now.Add(-30*time.Minute)),
			rcard(boris, "kb", 23, "12+", now.Add(-10*time.Minute)),
			rcard(anna, "own", 20, "12+", now.Add(-2*time.Hour)),   // older than the Family's own place: not shown
			rcard(boris, "both", 21, "12+", now.Add(-2*time.Hour)), // newer than the Family's: Boris's
			rcard(anna, "kx", 24, "18+", now),                      // over the Family's limit
			rcard(e.uid(dmitriID), "kd", 25, "12+", now),           // hides
			rcard(e.uid(petyaID), "kp", 26, "12+", now),            // a kid
			rcard(e.uid(claraID), "kc", 27, "12+", now),            // no member
		)})
	// the Family's limit
	if w := e.do("PATCH", "/api/users/"+itoa(famID), `{"maxRating":"16+"}`, e.admin); w.Code != 200 && w.Code != 204 {
		t.Fatalf("limit: %d %s", w.Code, w.Body)
	}

	got := e.shelfCards(fam, "?addons=1", "continue")
	if famKeys(got) != "addon:seed:kb,addon:seed:ka,addon:seed:own,addon:seed:both" {
		t.Fatalf("cards %+v", got)
	}
	by := map[string]famCard{}
	for _, c := range got {
		by[c.Key] = c
	}
	if v := by["addon:seed:ka"].Viewer; v == nil || v.UserID != annaID || v.Name != "Anna" || v.PositionMs != 600000 {
		t.Fatalf("Anna's card %+v", by["addon:seed:ka"])
	}
	if v := by["addon:seed:both"].Viewer; v == nil || v.UserID != borisID {
		t.Fatalf("the title both watched: %+v", by["addon:seed:both"])
	}
	if v := by["addon:seed:own"].Viewer; v != nil {
		t.Fatalf("the Family's own card has a viewer: %+v", by["addon:seed:own"])
	}
	if want := e.uids(annaID, borisID); !slices.Equal(e.asked("seed", "family.recent"), want) {
		t.Fatalf("asked %v, want %v", e.asked("seed", "family.recent"), want)
	}
	var who addonkit.User
	if err := json.Unmarshal([]byte(e.callsOf("seed", "family.recent")[0].user), &who); err != nil || who.ID != famID {
		t.Fatalf("viewer %+v %v", who, err)
	}
	// the shelf «Семья смотрит» of the Family has none of what its «Продолжить» shows
	if got := e.shelfCards(fam, "?addons=1&family=1", "family"); famKeys(got) != "" {
		t.Fatalf("family shelf %+v", got)
	}
	// no addons=1: the library's «Продолжить» alone
	n := len(e.callsOf("seed", "family.recent"))
	if got := e.shelfCards(fam, "", "continue"); len(got) != 0 || len(e.callsOf("seed", "family.recent")) != n {
		t.Fatalf("without addons=1: %+v", got)
	}
}
