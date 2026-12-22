package api

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/metadata/animeseason"
)

// recordingSeasons is an anime season source that counts what it is asked
// and can be held back.
type recordingSeasons struct {
	animeseason.Static
	mu    sync.Mutex
	asked []int
	gate  chan struct{} // closed: answers; nil: answers at once
}

func (r *recordingSeasons) Map(ctx context.Context, tmdbID int) *animeseason.Map {
	r.mu.Lock()
	r.asked = append(r.asked, tmdbID)
	r.mu.Unlock()
	if r.gate != nil {
		select {
		case <-r.gate:
		case <-ctx.Done():
			return nil
		}
	}
	return r.Static.Map(ctx, tmdbID)
}

func (r *recordingSeasons) askedIDs() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int(nil), r.asked...)
}

// episodesRaw is the episodes answer read as raw fields: animeSeasons is
// optional and its absence is part of the contract.
func (e *trackEnv) episodesRaw(path string) map[string]json.RawMessage {
	e.t.Helper()
	w := e.do("GET", path, "", e.admin)
	if w.Code != 200 {
		e.t.Fatalf("%d %s", w.Code, w.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		e.t.Fatal(err)
	}
	return raw
}

func testAnimeMap(tmdbID int) *animeseason.Map {
	return &animeseason.Map{TMDBID: tmdbID, Listed: map[int]int{1: 2}, Seasons: []animeseason.Season{
		{Number: 1, Name: "Season 1", Episodes: [][2]int{{1, 1}}},
		{Number: 2, Name: "Season 2", Episodes: [][2]int{{1, 2}, {2, 1}}},
	}}
}

func TestEpisodesCarryAnimeSeasons(t *testing.T) {
	t.Parallel()
	src := &recordingSeasons{Static: animeseason.Static{42: testAnimeMap(42)}}
	e := newTrackEnvWith(t, func(d *Deps) { d.AnimeSeasons = src })
	e.series("Сёгун", "", 42)

	raw := e.episodesRaw("/api/tracking/series/42/episodes")
	var got []struct {
		Season   int      `json:"season"`
		Name     string   `json:"name"`
		Episodes [][2]int `json:"episodes"`
	}
	if err := json.Unmarshal(raw["animeSeasons"], &got); err != nil {
		t.Fatalf("animeSeasons: %v in %s", err, raw["animeSeasons"])
	}
	if len(got) != 2 || got[0].Season != 1 || got[0].Name != "Season 1" || len(got[0].Episodes) != 1 || got[0].Episodes[0] != [2]int{1, 1} ||
		got[1].Season != 2 || len(got[1].Episodes) != 2 || got[1].Episodes[0] != [2]int{1, 2} || got[1].Episodes[1] != [2]int{2, 1} {
		t.Fatalf("%s", raw["animeSeasons"])
	}
	// the list itself stays as TMDB has it
	if out := e.episodes(42, e.admin); len(out.Episodes) != 2 || out.Episodes[0].Season != 1 || out.Episodes[1].Number != 2 {
		t.Fatalf("%+v", out)
	}
}

func TestEpisodesOmitAnimeSeasonsWithoutMap(t *testing.T) {
	t.Parallel()
	// a source with no map for the title, and no source at all
	for name, opt := range map[string]func(*Deps){
		"no map":    func(d *Deps) { d.AnimeSeasons = animeseason.Static{} },
		"no source": nil,
		"no seasons": func(d *Deps) {
			d.AnimeSeasons = animeseason.Static{42: {TMDBID: 42}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTrackEnvWith(t, opt)
			e.series("Сёгун", "", 42)
			raw := e.episodesRaw("/api/tracking/series/42/episodes")
			if _, there := raw["animeSeasons"]; there {
				t.Fatalf("animeSeasons in %s", raw["animeSeasons"])
			}
			if _, there := raw["episodes"]; !there {
				t.Fatal("no episodes")
			}
		})
	}
}

func TestEpisodesAskAnimeSeasonsOfSeriesOnly(t *testing.T) {
	t.Parallel()
	src := &recordingSeasons{Static: animeseason.Static{42: testAnimeMap(42)}}
	e := newTrackEnvWith(t, func(d *Deps) { d.AnimeSeasons = src })
	e.do("GET", "/api/tracking/movie/77/episodes", "", e.admin)
	if ids := src.askedIDs(); len(ids) != 0 {
		t.Fatalf("a movie asked for seasons: %v", ids)
	}
}

// TestEpisodesDoNotWaitForSlowAnimeSeasons: a map that is slow to load never
// holds the episode list back; it is there on the request after it loaded.
func TestEpisodesDoNotWaitForSlowAnimeSeasons(t *testing.T) {
	old := animeSeasonWait
	animeSeasonWait = 50 * time.Millisecond
	t.Cleanup(func() { animeSeasonWait = old })
	src := &recordingSeasons{Static: animeseason.Static{42: testAnimeMap(42)}, gate: make(chan struct{})}
	e := newTrackEnvWith(t, func(d *Deps) { d.AnimeSeasons = src })
	e.series("Сёгун", "", 42)

	start := time.Now()
	raw := e.episodesRaw("/api/tracking/series/42/episodes")
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the list waited %v", d)
	}
	if _, there := raw["animeSeasons"]; there {
		t.Fatalf("animeSeasons before the map loaded: %s", raw["animeSeasons"])
	}
	if out := e.episodes(42, e.admin); len(out.Episodes) != 2 {
		t.Fatalf("%+v", out)
	}
	close(src.gate)
	// the load goes on outside the requests: it is ready within moments
	deadline := time.Now().Add(3 * time.Second)
	for {
		raw = e.episodesRaw("/api/tracking/series/42/episodes")
		if _, there := raw["animeSeasons"]; there {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no animeSeasons after the map loaded")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
