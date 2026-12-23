package tmdb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/library"
)

// failingTMDB answers every movie lookup with answer(id) and movieJSON
// otherwise; hits counts the lookups per path.
func failingTMDB(t *testing.T, answer func(path string) (int, string)) (string, map[string]int) {
	t.Helper()
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/3")
		if strings.HasPrefix(r.URL.Path, "/t/p/") {
			w.Write([]byte("IMG"))
			return
		}
		hits[p]++
		code, body := answer(p)
		w.WriteHeader(code)
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, hits
}

func addMovie(t *testing.T, repo *library.Repo, title string, tmdbID int64) int64 {
	t.Helper()
	id, err := repo.UpsertMovie(context.Background(), library.MovieInput{Title: title, TmdbID: tmdbID,
		File: library.FileInput{Path: "/m/" + title + ".mkv"}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestBadAnswerPutsOffThatTitleAlone(t *testing.T) {
	for name, bad := range map[string]struct {
		code int
		body string
	}{"5xx": {500, "{}"}, "4xx": {422, "{}"}, "garbage": {200, "<html>"}} {
		t.Run(name, func(t *testing.T) {
			base, hits := failingTMDB(t, func(p string) (int, string) {
				if p == "/movie/1" {
					return bad.code, bad.body
				}
				return 200, movieJSON
			})
			e, repo := setup(t, base)
			ctx := context.Background()
			good := addMovie(t, repo, "good", 157336)
			broken := addMovie(t, repo, "broken", 1) // newest: asked first
			for range 2 {
				if err := e.EnrichPending(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if it, _ := repo.Item(ctx, good); !strings.Contains(it.MetaJSON, `"tmdb_at"`) {
				t.Fatalf("the title after the bad one was not enriched: %s", it.MetaJSON)
			}
			it, _ := repo.Item(ctx, broken)
			if !strings.Contains(it.MetaJSON, `"tmdb_err"`) || strings.Contains(it.MetaJSON, `"tmdb_at"`) {
				t.Fatalf("meta %s", it.MetaJSON)
			}
			if hits["/movie/1"] != 1 {
				t.Fatalf("asked again within a day: %d", hits["/movie/1"])
			}
		})
	}
}

func TestRunStopsOnRepeatedOrGeneralFailures(t *testing.T) {
	for _, c := range []struct {
		code, want int
		stamped    bool
	}{{500, maxItemFails, true}, {401, 1, false}, {403, 1, false}} {
		base, hits := failingTMDB(t, func(string) (int, string) { return c.code, "{}" })
		e, repo := setup(t, base)
		ctx := context.Background()
		var ids []int64
		for i := range 5 {
			ids = append(ids, addMovie(t, repo, string(rune('a'+i)), int64(i+1)))
		}
		if err := e.EnrichPending(ctx); err != nil {
			t.Fatal(err)
		}
		total := 0
		for _, n := range hits {
			total += n
		}
		if total != c.want {
			t.Fatalf("%d: %d lookups, want %d", c.code, total, c.want)
		}
		it, _ := repo.Item(ctx, ids[len(ids)-1])
		if got := strings.Contains(it.MetaJSON, `"tmdb_err"`); got != c.stamped {
			t.Fatalf("%d: stamped %v: %s", c.code, got, it.MetaJSON)
		}
	}
}

func TestBadSeasonDoesNotStopTheRun(t *testing.T) {
	base, hits := failingTMDB(t, func(p string) (int, string) {
		switch p {
		case "/tv/5":
			return 200, `{"id":5,"name":"Show"}`
		case "/tv/5/season/1":
			return 500, "{}"
		case "/tv/5/season/2":
			return 200, `{"season_number":2,"episodes":[{"episode_number":1,"name":"Second"}]}`
		}
		return 200, movieJSON
	})
	e, repo := setup(t, base)
	ctx := context.Background()
	good := addMovie(t, repo, "good", 157336)
	var eps []int64
	for season := 1; season <= 2; season++ {
		id, err := repo.UpsertEpisode(ctx, library.EpisodeInput{SeriesTitle: "Show", SeriesTmdbID: 5, Season: season, Episode: 1,
			File: library.FileInput{Path: "/s/" + string(rune('0'+season)) + ".mkv"}})
		if err != nil {
			t.Fatal(err)
		}
		eps = append(eps, id)
	}
	for range 2 {
		if err := e.EnrichPending(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if it, _ := repo.Item(ctx, good); !strings.Contains(it.MetaJSON, `"tmdb_at"`) {
		t.Fatalf("the title after the series was not enriched: %s", it.MetaJSON)
	}
	if it, _ := repo.Item(ctx, eps[1]); it.Title != "Second" {
		t.Fatalf("the season after the bad one: %q", it.Title)
	}
	if hits["/tv/5/season/1"] != 1 {
		t.Fatalf("asked again within a day: %d", hits["/tv/5/season/1"])
	}
}
