package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/channels"
)

// categoriesModel answers the categories question (500 while down).
func categoriesModel(t *testing.T, down *atomic.Bool) *channels.LLM {
	number := regexp.MustCompile(`(?m)^(\d+)\. `)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []struct{ Content string } }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if down.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		ans := map[string]any{}
		for _, m := range number.FindAllStringSubmatch(body.Messages[len(body.Messages)-1].Content, -1) {
			ans[m[1]] = map[string]any{"c": []string{"news"}, "l": "ru"}
		}
		b, _ := json.Marshal(ans)
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(b)}}}})
	}))
	t.Cleanup(srv.Close)
	return &channels.LLM{URL: srv.URL + "/v1", Model: "light"}
}

func (e *tvEnv) categories() *categoriesJSON {
	e.t.Helper()
	w := e.do("GET", "/api/tv/sources", "", e.admin)
	if w.Code != 200 {
		e.t.Fatalf("sources %d %s", w.Code, w.Body)
	}
	var l struct{ Categories *categoriesJSON }
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil {
		e.t.Fatal(err)
	}
	return l.Categories
}

// waitDone waits until every channel has its categories.
func (e *tvEnv) waitDone(total int) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		c := e.categories()
		if c != nil && c.Total == total && c.Done == total && !c.Running {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("categories %+v", c)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The sources page says how far the categories are and why they stopped;
// «Повторить» and a source's refresh go on at once. Admin only.
func TestSourcesAPICategories(t *testing.T) {
	t.Parallel()
	var down atomic.Bool
	down.Store(true)
	var model atomic.Pointer[channels.LLM]
	e := newTVEnvWith(t, nil, func(d *Deps, _ *sql.DB) {
		d.ExtIPTV.Model = func(context.Context, channels.Feature, channels.Tier) *channels.LLM { return model.Load() }
	})
	src := e.addSource("Провайдер")
	if c := e.categories(); c != nil {
		t.Fatalf("with no model: %+v", c)
	}
	model.Store(categoriesModel(t, &down))
	e.tv.Categorize(context.Background())
	if c := e.categories(); c == nil || *c != (categoriesJSON{Total: 3, Stopped: "unavailable"}) {
		t.Fatalf("after a failure: %+v", c)
	}
	ann := e.login(`{"name":"Аня"}`)
	if w := e.do("POST", "/api/tv/categories/retry", "", ann); w.Code != 403 {
		t.Fatalf("retry for a non-admin: %d", w.Code)
	}

	down.Store(false)
	w := e.do("POST", "/api/tv/categories/retry", "", e.admin)
	if w.Code != 202 {
		t.Fatalf("retry %d %s", w.Code, w.Body)
	}
	e.waitDone(3)

	// again, with a refresh of the source: new channels, the model down once
	down.Store(true)
	e.p.put("/get.php", tvPlaylist+"#EXTINF:-1,Новый канал\nhttp://stream.example.test/live/u1/secret9/5.ts\n")
	if _, err := e.tv.RefreshSource(context.Background(), src.ID, false); err != nil {
		t.Fatal(err)
	}
	e.tv.Categorize(context.Background())
	if c := e.categories(); c.Stopped != "unavailable" {
		t.Fatalf("paused: %+v", c)
	}
	down.Store(false)
	if w := e.do("POST", "/api/tv/sources/"+itoa(src.ID)+"/refresh", "", e.admin); w.Code != 200 {
		t.Fatalf("refresh %d %s", w.Code, w.Body)
	}
	e.waitDone(4)
}

// With the models of the settings: a failure sits the model out for a
// while, and «Повторить» asks it at once all the same.
func TestSourcesAPICategoriesRetryAsksACoolingModel(t *testing.T) {
	t.Parallel()
	var down atomic.Bool
	down.Store(true)
	var conn *sql.DB
	e := newTVEnvWith(t, nil, func(_ *Deps, db *sql.DB) { conn = db })
	src := e.addSource("Провайдер")
	l := categoriesModel(t, &down)
	entry := AIModel{ID: "a", URL: l.URL, Model: l.Model, Tiers: normalizeTiers(nil)}
	if err := saveAppSettings(context.Background(), conn, AppSettings{AI: AISettings{List: []AIModel{entry}}}); err != nil {
		t.Fatal(err)
	}
	e.tv.Categorize(context.Background())
	if c := e.categories(); c == nil || c.Stopped != "unavailable" {
		t.Fatalf("after a failure: %+v", c)
	}
	down.Store(false)
	if w := e.do("POST", "/api/tv/categories/retry", "", e.admin); w.Code != 202 {
		t.Fatalf("retry %d %s", w.Code, w.Body)
	}
	e.waitDone(3)

	// a refresh of a source by hand too
	down.Store(true)
	e.p.put("/get.php", tvPlaylist+"#EXTINF:-1,Новый канал\nhttp://stream.example.test/live/u1/secret9/5.ts\n")
	if _, err := e.tv.RefreshSource(context.Background(), src.ID, false); err != nil {
		t.Fatal(err)
	}
	e.tv.Categorize(context.Background())
	down.Store(false)
	if w := e.do("POST", "/api/tv/sources/"+itoa(src.ID)+"/refresh", "", e.admin); w.Code != 200 {
		t.Fatalf("refresh %d %s", w.Code, w.Body)
	}
	e.waitDone(4)
}
