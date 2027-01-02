package tmdb

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/library"
)

// seriesCredits is a series' aggregate_credits: two regulars (billing order
// below 500), one of them with two roles, and 40 guests (from 500 up) whose
// episode counts rise against their billing order.
func seriesCredits() string {
	cast := []string{
		`{"id":2,"name":"Second Regular","profile_path":"/r2.jpg","order":3,"total_episode_count":170,"roles":[{"character":"Cuddy","episode_count":170}]}`,
		`{"id":1,"name":"First Regular","profile_path":"/r1.jpg","order":0,"total_episode_count":40,"roles":[{"character":"Cameo","episode_count":2},{"character":"House","episode_count":38}]}`,
	}
	for i := 1; i <= 40; i++ {
		cast = append(cast, fmt.Sprintf(`{"id":%d,"name":"Guest %d","order":%d,"total_episode_count":%d,"roles":[{"character":"G","episode_count":%d}]}`,
			100+i, i, 500+i, i, i))
	}
	return `"aggregate_credits":{"cast":[` + strings.Join(cast, ",") + `]}`
}

// A series' cast is everybody of all its seasons (aggregate_credits), not
// the latest season's regulars («credits»): regulars first in billing
// order, then the guests seen most, each in their main role, with their ids.
func TestSeriesCastOfAllSeasons(t *testing.T) {
	var appended []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := r.URL.Query().Get("append_to_response")
		appended = append(appended, a)
		w.Write([]byte(`{"id":1,"name":"House",` + seriesCredits() + `,"credits":{"cast":[{"id":9,"name":"Latest Season Only"}]}}`))
	}))
	defer srv.Close()
	c := &Client{Key: "k", BaseURL: srv.URL}
	d, err := c.TV(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := c.translation(context.Background(), "tv", 1, "en-US", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cast := range [][]Person{d.Cast, tr.Cast} {
		if len(cast) != 30 {
			t.Fatalf("%d cast: %+v", len(cast), cast)
		}
		want := []Person{{ID: 1, Name: "First Regular", Character: "House", Profile: "/r1.jpg"},
			{ID: 2, Name: "Second Regular", Character: "Cuddy", Profile: "/r2.jpg"},
			{ID: 140, Name: "Guest 40", Character: "G"}, {ID: 139, Name: "Guest 39", Character: "G"}}
		for i, w := range want {
			if cast[i] != w {
				t.Errorf("cast[%d] = %+v, want %+v", i, cast[i], w)
			}
		}
	}
	for _, a := range appended {
		parts := strings.Split(a, ",")
		has := map[string]bool{}
		for _, p := range parts {
			has[p] = true
		}
		if !has["aggregate_credits"] || has["credits"] {
			t.Errorf("appended %q", a)
		}
	}
}

// A movie keeps «credits», with the ids.
func TestMovieCastHasIDs(t *testing.T) {
	var cast []string
	for i := 1; i <= 40; i++ {
		cast = append(cast, fmt.Sprintf(`{"id":%d,"name":"A","character":"C"}`, i))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.URL.Query().Get("append_to_response"); strings.Contains(a, "aggregate_credits") {
			t.Errorf("appended %q", a)
		}
		w.Write([]byte(`{"id":1,"title":"M","credits":{"cast":[` + strings.Join(cast, ",") + `]}}`))
	}))
	defer srv.Close()
	d, err := (&Client{Key: "k", BaseURL: srv.URL}).Movie(context.Background(), 1)
	if err != nil || len(d.Cast) != 30 || d.Cast[0] != (Person{ID: 1, Name: "A", Character: "C"}) {
		t.Fatalf("%v %+v", err, d.Cast)
	}
}

// A translation cached before the cast was the full one is served meanwhile
// and fetched once more.
func TestTranslationOldCastRefetched(t *testing.T) {
	f := newFakeTranslations(t)
	d := translationsDB(t)
	s := newTranslations(t, &Client{Key: "k", BaseURL: f.srv.URL + "/3"}, d)
	if _, err := d.Exec(`INSERT INTO tmdb_translations VALUES ('movie', 157336, 'en-US', '{"title":"Old","art":true}', ?)`,
		time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if tr, ok := s.Get(ctx, "movie", 157336, "en-US", nil); !ok || tr.Title != "Interstellar" {
		t.Fatalf("%v %+v", ok, tr)
	}
	s.Get(ctx, "movie", 157336, "en-US", nil)
	if f.count() != 1 {
		t.Fatalf("hits %v", f.requests())
	}
}

// A title enriched before its cast was the full one gets it on the next run,
// once, with the new photos; TMDB unreachable keeps the old cast.
func TestEnrichRefreshesOldCast(t *testing.T) {
	var mu sync.Mutex
	var hits []string
	down := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hits = append(hits, r.URL.Path+"?"+r.URL.Query().Get("language"))
		switch {
		case down:
			w.WriteHeader(http.StatusUnauthorized) // ends the run quietly, as no network does
		case strings.HasPrefix(r.URL.Path, "/t/p/"):
			w.Write([]byte("IMG"))
		case r.URL.Path == "/3/tv/1":
			w.Write([]byte(`{"id":1,"name":"House",` + seriesCredits() + `}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e, repo := setup(t, srv.URL)
	ctx := context.Background()
	if _, err := repo.UpsertEpisode(ctx, library.EpisodeInput{SeriesTitle: "House", SeriesTmdbID: 1, Season: 1, Episode: 1,
		File: library.FileInput{Path: "/s/h.mkv"}}); err != nil {
		t.Fatal(err)
	}
	items, _, err := repo.List(ctx, library.ListQuery{Kind: "series"})
	if err != nil || len(items) != 1 {
		t.Fatal(err, items)
	}
	id := items[0].ID
	now := time.Now().UTC().Format(time.RFC3339)
	old := `{"tmdb_at":"` + now + `","eps_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `","genreIds":[],"imdb_id":"",
		"countries":[],"logo":"x.png","tmdb_lang":"en-US","cast":[{"name":"Old One","profile":"/old.jpg"}],"cast_photos_at":"` + now + `"}`
	if err := repo.SetMetadata(ctx, id, library.Metadata{MetaJSON: old}); err != nil {
		t.Fatal(err)
	}
	meta := func() string {
		it, err := repo.Item(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return it.MetaJSON
	}
	if err := e.EnrichPending(ctx); err != nil {
		t.Fatal(err)
	}
	if m := meta(); !strings.Contains(m, "Old One") || len(hits) == 0 {
		t.Fatalf("offline: %v %s", hits, m)
	}
	mu.Lock()
	down, hits = false, nil
	mu.Unlock()
	if err := e.EnrichPending(ctx); err != nil {
		t.Fatal(err)
	}
	if m := meta(); strings.Contains(m, "Old One") || !strings.Contains(m, "First Regular") || !strings.Contains(m, `"cast_photos_at"`) {
		t.Fatalf("%s", m)
	}
	// asked in the language the item's text is stored in; the new photos kept
	got := strings.Join(hits, " ")
	if !strings.Contains(got, "/3/tv/1?en-US") || !strings.Contains(got, "/t/p/w185/r1.jpg") {
		t.Fatalf("hits %v", hits)
	}
	mu.Lock()
	hits = nil
	mu.Unlock()
	// the episodes were asked about after the file was added (within one
	// second here, which would ask about them once more)
	if err := repo.UpdateMetadata(ctx, id, func(_ library.Item, m map[string]any) library.Metadata {
		m["eps_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		return library.Metadata{}
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.EnrichPending(ctx); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("asked again: %v", hits)
	}
}
