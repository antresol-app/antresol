package api

import (
	"encoding/json"
	"fmt"
	"testing"
)

func (f *progFix) post(tok, path, body string, want int) string {
	f.t.Helper()
	w := f.do("POST", "/api/addon-core/v1"+path, body, nil, "Authorization", "Bearer "+tok, "Content-Type", "application/json")
	if w.Code != want {
		f.t.Fatalf("POST %s %s: %d %s (want %d)", path, body, w.Code, w.Body, want)
	}
	return w.Body.String()
}

type voiceMatch struct {
	Habit *voiceIn `json:"habit"`
	Index int      `json:"index"`
}

func (f *progFix) match(user, tmdb int64, list string) voiceMatch {
	f.t.Helper()
	body := f.post("tok-prog", "/voices/match", fmt.Sprintf(`{"userId":%d,"tmdbId":%d,"voices":%s}`, user, tmdb, list), 200)
	var m voiceMatch
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		f.t.Fatal(err, body)
	}
	return m
}

func TestAddonVoices(t *testing.T) {
	t.Parallel()
	f := newProgFix(t)
	watched := func(user int64, kind, voice string, playedMs int, want int) {
		t.Helper()
		f.post("tok-prog", "/voices/watched", fmt.Sprintf(`{"userId":%d,"kind":%q,"tmdbId":42,"season":1,"episode":2,"voice":%q,"lang":"ru","dub":"multi",`+
			`"byHand":true,"options":[%q,"Дубляж"],"playedMs":%d}`, user, kind, voice, voice, playedMs), want)
	}
	sources := `[{"voice":"NewStudio","lang":"ru"},{"voice":"Кубик в Кубе","lang":"ru","dub":"multi"}]`
	watched(f.masha, "series", "kubik v kube", 179_000, 204)
	if m := f.match(f.masha, 42, sources); m.Habit != nil || m.Index != -1 {
		t.Fatalf("%+v", m)
	}
	watched(f.masha, "movie", "kubik v kube", 600_000, 204) // movies are left alone
	if m := f.match(f.masha, 42, sources); m.Habit != nil {
		t.Fatalf("%+v", m)
	}
	watched(f.masha, "series", "kubik v kube", 180_000, 204)
	if m := f.match(f.masha, 42, sources); m.Habit == nil || *m.Habit != (voiceIn{"kubik v kube", "ru", "multi"}) || m.Index != 1 {
		t.Fatalf("%+v", m)
	}
	if m := f.match(f.masha, 42, `[{"voice":"NewStudio"}]`); m.Habit == nil || m.Index != -1 {
		t.Fatalf("%+v", m)
	}
	if m := f.match(f.admin, 42, sources); m.Habit != nil {
		t.Fatalf("another profile: %+v", m)
	}
	var n int
	f.db.QueryRow(`SELECT COUNT(*) FROM series_voice_picks WHERE user_id=? AND source='prog' AND by_hand=1 AND season=1 AND episode=2`, f.masha).Scan(&n)
	if n != 1 {
		t.Fatal(n)
	}
	// kids and unknown profiles, an addon without the permission
	watched(f.vasya, "series", "LostFilm", 600_000, 400)
	watched(9999, "series", "LostFilm", 600_000, 400)
	f.post("tok-lib", "/voices/watched", `{}`, 403)
	f.post("tok-lib", "/voices/match", `{}`, 403)
	f.post("tok-prog", "/voices/watched", fmt.Sprintf(`{"userId":%d,"kind":"show","tmdbId":42}`, f.masha), 400)
	// a series over the profile's limit reads as a missing one
	f.limit("6+", "6+", "18+")
	watched(f.masha, "series", "LostFilm", 600_000, 404)
	f.post("tok-prog", "/voices/match", fmt.Sprintf(`{"userId":%d,"tmdbId":42,"voices":[]}`, f.masha), 404)
}
