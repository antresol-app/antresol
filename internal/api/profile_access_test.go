package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/auth"
)

// The profile's form warns before a change of its password of what stops with
// it, so the admin's list says which profile has API keys and IPTV links, and
// the change does end both.
func TestProfileListSaysWhatAPasswordChangeEnds(t *testing.T) {
	t.Parallel()
	e := newTVEnv(t)
	create := func(body string) int64 {
		t.Helper()
		w := e.do("POST", "/api/users", body, e.admin)
		var u auth.User
		json.Unmarshal(w.Body.Bytes(), &u)
		if w.Code != 201 {
			t.Fatalf("create %d %s", w.Code, w.Body)
		}
		return u.ID
	}
	both := create(`{"name":"Оба","password":"1234"}`)
	linked := create(`{"name":"Ссылка","isKid":true}`)
	bare := create(`{"name":"Пусто"}`)

	link := func(uid int64) string {
		t.Helper()
		w := e.do("POST", "/api/tv/links", `{"userId":`+itoa(uid)+`,"name":"ТВ"}`, e.admin)
		var l struct{ Playlist string }
		json.Unmarshal(w.Body.Bytes(), &l)
		if w.Code != 201 {
			t.Fatalf("link %d %s", w.Code, w.Body)
		}
		return strings.TrimPrefix(l.Playlist, "http://example.com")
	}
	playlist := link(both)
	kidPlaylist := link(linked)
	users := auth.NewStore(e.db)
	u, err := users.Get(context.Background(), both)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := auth.NewAPIKeys(e.db).Create(context.Background(), u, "скрипт", "read"); err != nil {
		t.Fatal(err)
	}

	listed := func() map[int64]map[string]any {
		t.Helper()
		w := e.do("GET", "/api/users", "", e.admin)
		var list []map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		out := map[int64]map[string]any{}
		for _, m := range list {
			out[int64(m["id"].(float64))] = m
		}
		return out
	}
	check := func(uid int64, keys, links bool) {
		t.Helper()
		m := listed()[uid]
		if gotKeys, gotLinks := m["apiKeys"] == true, m["iptvLinks"] == true; gotKeys != keys || gotLinks != links {
			t.Errorf("profile %v: keys %v, links %v; want %v, %v", m["name"], gotKeys, gotLinks, keys, links)
		}
	}
	check(both, true, true)
	check(linked, false, true)
	check(bare, false, false)

	// the change ends what the list said it would
	if w := e.do("PATCH", "/api/users/"+itoa(both), `{"password":"5678"}`, e.admin); w.Code != 200 {
		t.Fatalf("change %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", playlist, "", nil); w.Code != 404 {
		t.Errorf("the link after a new password: %d", w.Code)
	}
	check(both, false, false)
	// a removed password too (the first one of a profile that had none, as well)
	if w := e.do("GET", kidPlaylist, "", nil); w.Code != 200 {
		t.Fatalf("another profile's link: %d %s", w.Code, w.Body)
	}
	if w := e.do("PATCH", "/api/users/"+itoa(linked), `{"password":"5678"}`, e.admin); w.Code != 200 {
		t.Fatalf("first password %d %s", w.Code, w.Body)
	}
	if w := e.do("GET", kidPlaylist, "", nil); w.Code != 404 {
		t.Errorf("the link after the first password: %d", w.Code)
	}
}
