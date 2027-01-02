package api

import (
	"context"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/tracking"
)

type episodeText struct {
	Episodes []struct {
		Number      int    `json:"number"`
		Name        string `json:"name"`
		Overview    string `json:"overview"`
		DurationSec int    `json:"durationSec"`
		Still       string `json:"still"`
	} `json:"episodes"`
}

// textEnv: a library series of two episodes (the first with its own text and
// both files probed) and two more that are only on TMDB.
func textEnv(t *testing.T, opt func(*Deps)) (*trackEnv, []int64) {
	e := newTrackEnvWith(t, opt)
	ids := e.series("Сёгун", "16+", 42)
	e.sk.eps = []tracking.Episode{
		{Season: 1, Number: 1, Name: "Первая", Still: "/s1e1.jpg", Overview: "TMDB 1", Runtime: 50},
		{Season: 1, Number: 2, Name: "Вторая", Overview: "TMDB 2", Runtime: 50},
		{Season: 1, Number: 3, Name: "Третья", Overview: "TMDB 3", Runtime: 45},
		{Season: 1, Number: 4, Name: "Четвёртая"},
	}
	for i, id := range ids {
		fs, err := e.repo.FilesOf(context.Background(), id)
		if err != nil || len(fs) != 1 {
			t.Fatal(err, fs)
		}
		if err := e.repo.SetProbe(context.Background(), fs[0].ID, `{}`, int64(1000*(3000+i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.db.Exec(`UPDATE items SET overview='Своя 1' WHERE id=?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	e.refresh(e.track(1, "series", 42, "Сёгун"))
	return e, ids
}

func (e *trackEnv) episodeText(lang string) (episodeText, string) {
	e.t.Helper()
	w := e.do("GET", "/api/tracking/series/42/episodes", "", e.admin, "Accept-Language", lang)
	if w.Code != 200 {
		e.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return decodeJSON[episodeText](e.t, w.Body.Bytes()), w.Body.String()
}

// Each episode of the list has its text, length and picture: a library
// episode the library's, the rest what the refresh stored from TMDB.
func TestEpisodesTextAndDuration(t *testing.T) {
	t.Parallel()
	e, ids := textEnv(t, nil)
	out, body := e.episodeText("ru")
	eps := out.Episodes
	if len(eps) != 4 {
		t.Fatalf("%s", body)
	}
	if eps[0].Overview != "Своя 1" || eps[0].DurationSec != 3000 || !strings.HasSuffix(eps[0].Still, "/s1e1.jpg") {
		t.Errorf("1: %+v", eps[0])
	}
	// no TMDB still: the library episode's own picture, as its item page has it
	if eps[1].Overview != "TMDB 2" || eps[1].DurationSec != 3001 || eps[1].Still != "/api/images/frame/"+itoa(ids[1]) {
		t.Errorf("2: %+v", eps[1])
	}
	if eps[2].Overview != "TMDB 3" || eps[2].DurationSec != 2700 || eps[2].Still != "" {
		t.Errorf("3: %+v", eps[2])
	}
	// unknown ones are left out, not sent empty
	if strings.Count(body, `"overview"`) != 3 || strings.Count(body, `"durationSec"`) != 3 {
		t.Errorf("%s", body)
	}
}

// In another language than the stored one, the translation's text.
func TestEpisodesTextTranslated(t *testing.T) {
	t.Parallel()
	f := &fakeTranslator{}
	e, _ := textEnv(t, func(d *Deps) { d.Translations = f })
	out, body := e.episodeText("en")
	if out.Episodes[0].Overview != "Ship" || out.Episodes[2].Overview != "TMDB 3" {
		t.Fatalf("%s", body)
	}
}
