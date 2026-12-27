package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/offers"
	"github.com/antresol-app/antresol/internal/releaseprefs"
	"github.com/antresol-app/antresol/internal/voices"
)

func offersReply(more bool, os ...addonkit.Offer) hookReply {
	return jsonReply(addonkit.OffersAnswer{Offers: os, More: more})
}

func offer(ref string, height int) addonkit.Offer {
	return addonkit.Offer{Way: "watch", Ref: ref, Height: height, Codec: "h264", VoiceLang: "ru", Start: addonkit.OfferNow}
}

type offersAnswer struct {
	Offers []struct {
		addonkit.Offer
		AddonID string `json:"addonId"`
		Label   string `json:"label"`
		Class   int    `json:"class"`
		Plays   string `json:"plays"`
	} `json:"offers"`
	More bool `json:"more"`
}

func (a offersAnswer) refs() string {
	var out []string
	for _, o := range a.Offers {
		out = append(out, o.AddonID+":"+o.Ref)
	}
	return strings.Join(out, " ")
}

const offerCaps = `{"caps":{"videoCodecs":["h264","hevc"],"maxHeight":2160,"hdr":false,"dvProfiles":[]}}`

func (e *famEnv) offers(c *http.Cookie, path, body string, code int) offersAnswer {
	e.t.Helper()
	w := e.do("POST", "/api/title/"+path+"/offers", body, c)
	if w.Code != code {
		e.t.Fatalf("offers %s: %d %s", path, w.Code, w.Body)
	}
	var a offersAnswer
	if code == 200 {
		a = decodeJSON[offersAnswer](e.t, w.Body.Bytes())
		if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"offers":[`) {
			e.t.Fatalf("offers %s: %v %s", path, w.Header(), w.Body)
		}
	}
	return a
}

// The addons' offers are ranked together for the profile's languages and the
// household's studios; the hook gets the title, the caps and the languages,
// with the viewer and the outside-home height in the header.
func TestTitleOffers(t *testing.T) {
	t.Parallel()
	remote := false
	var studios releaseprefs.Store
	e := newFamEnvWith(t, newTitleTMDB(t, "12", false), func(d *Deps) {
		d.ClientIsRemote = func(*http.Request) bool { return remote }
		studios.DB = d.DB
	})
	if w := e.do("PUT", "/api/me/playback-prefs", `{"audioLangs":["en","ru"],"subMode":"off","subLangs":[],"subSize":"m","subBackground":"translucent"}`, e.admin); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if err := studios.SetStudios(context.Background(), []string{"LostFilm"}); err != nil {
		t.Fatal(err)
	}
	english, favourite, tall := offer("en", 720), offer("fav", 1080), offer("tall", 2160)
	english.VoiceLang, english.Original = "en", true
	favourite.Studio = "Lost Film"
	tall.Codec = "av1" // the device lacks it
	e.addon("beta", "adults", map[string]hookReply{"ways.offers": offersReply(true, offer("plain", 1080), tall)})
	e.addon("alpha", "adults", map[string]hookReply{"ways.offers": offersReply(false, favourite, english)})
	e.fake.mu.Lock()
	in := e.fake.installed["alpha"]
	in.Manifest.Name = addons.Text{RU: "Первое", EN: "First"}
	e.fake.installed["alpha"] = in
	e.fake.mu.Unlock()

	got := e.offers(e.admin, "series/42", `{"season":1,"episode":2,"caps":{"videoCodecs":["h264"],"maxHeights":{"h264":1080},"hdr":false,"dvProfiles":[]}}`, 200)
	if got.refs() != "alpha:en alpha:fav beta:plain" || !got.More {
		t.Fatalf("%s more %v", got.refs(), got.More)
	}
	if o := got.Offers[0]; o.Label != "Первое" || o.Class != 720 || o.Plays != "yes" || o.Way != "watch" || o.Start != "now" || !o.Original {
		t.Errorf("first offer %+v", o)
	}
	call := e.callsOf("alpha", "ways.offers")[0]
	want := `{"kind":"series","tmdbId":42,"season":1,"episode":2,"caps":{"videoCodecs":["h264"],"maxHeights":{"h264":1080},` +
		`"hdr":false,"dvProfiles":[]},"langs":["en","ru"]}`
	if string(call.body) != want {
		t.Errorf("body\n got %s\nwant %s", call.body, want)
	}
	var who addonkit.User
	if err := json.Unmarshal([]byte(call.user), &who); err != nil || !who.IsAdmin || who.UID == "" || who.MaxHeight != 0 {
		t.Errorf("header %s %v", call.user, err)
	}

	// outside home, and a movie has no episode
	remote = true
	e.offers(e.admin, "movie/7", `{"season":1,"episode":2,"caps":{}}`, 200)
	call = e.callsOf("alpha", "ways.offers")[1]
	if string(call.body) != `{"kind":"movie","tmdbId":7,"caps":{},"langs":["en","ru"]}` || !strings.Contains(call.user, `"maxHeight":1080`) {
		t.Errorf("remote movie: %s %s", call.body, call.user)
	}
}

// An adult gets the adults' addons only; a kid gets nothing and nobody is
// asked; an addon that fails or sends nonsense does not cost the others.
func TestTitleOffersAccessAndFailures(t *testing.T) {
	t.Parallel()
	e := newFamEnv(t, newTitleTMDB(t, "6", false))
	_, anna := e.profile(`{"name":"Anna"}`)
	_, kid := e.profile(`{"name":"Вася","isKid":true}`)
	e.addon("good", "adults", map[string]hookReply{"ways.offers": offersReply(false, offer("g", 1080))})
	e.addon("nonsense", "adults", map[string]hookReply{"ways.offers": jsonReply([]int{1})})
	e.addon("refuses", "adults", map[string]hookReply{"ways.offers": refuseReply("нет")})
	e.addon("silent", "adults", map[string]hookReply{"ways.offers": emptyReply})
	e.addon("secret", "", map[string]hookReply{"ways.offers": offersReply(false, offer("s", 2160))})

	if got := e.offers(anna, "movie/7", offerCaps, 200); got.refs() != "good:g" || got.More {
		t.Errorf("an adult: %s more %v", got.refs(), got.More)
	}
	if got := e.offers(e.admin, "movie/7", offerCaps, 200); got.refs() != "secret:s good:g" {
		t.Errorf("an admin: %s", got.refs())
	}
	asked := len(e.callsOf("good", "ways.offers"))
	if got := e.offers(kid, "movie/7", offerCaps, 200); len(got.Offers) != 0 || got.More {
		t.Errorf("a kid: %+v", got)
	}
	if n := len(e.callsOf("good", "ways.offers")); n != asked || len(e.callsOf("secret", "ways.offers")) != 1 {
		t.Errorf("asked %d times after the kid", n)
	}
	e.offers(e.admin, "person/7", offerCaps, http.StatusNotFound)
	e.offers(e.admin, "movie/7", `{"season":-1}`, http.StatusBadRequest)
	e.offers(e.admin, "movie/7", `nonsense`, http.StatusBadRequest)
}

// A limited profile gets offers only of a title within its limit, by the
// library's rating when the library has the title.
func TestTitleOffersRatingLimit(t *testing.T) {
	t.Parallel()
	e := newFamEnv(t, newTitleTMDB(t, "16", false))
	_, petya := e.profile(`{"name":"Петя","maxRating":"12+"}`)
	e.addon("good", "adults", map[string]hookReply{"ways.offers": offersReply(false, offer("g", 1080))})

	e.offers(petya, "movie/7", offerCaps, http.StatusNotFound)
	if n := len(e.callsOf("good", "ways.offers")); n != 0 {
		t.Fatalf("asked %d times about a title over the limit", n)
	}
	id, err := e.repo.UpsertMovie(context.Background(), library.MovieInput{Title: "Дюна", TmdbID: 7,
		File: library.FileInput{Path: "/m/Dune (2024)/Dune.mkv", Size: 10}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE items SET rating='6+' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if got := e.offers(petya, "movie/7", offerCaps, 200); got.refs() != "good:g" {
		t.Errorf("within the library's rating: %s", got.refs())
	}
}

// A series the profile has a habitual voice in: its offers come first and the
// answer says whether the voice is here; a movie says nothing of it.
func TestTitleOffersHabit(t *testing.T) {
	t.Parallel()
	e := newFamEnvWith(t, newTitleTMDB(t, "12", false), nil)
	mine, other := offer("mine", 720), offer("other", 2160)
	mine.Voice, other.Voice = "kubik³", "LostFilm"
	e.addon("alpha", "adults", map[string]hookReply{"ways.offers": offersReply(false, other, mine)})
	e.addon("slow", "adults", map[string]hookReply{"ways.offers": offersReply(true)})
	ask := func(path string) (string, *offerHabit) {
		t.Helper()
		a := e.offers(e.admin, path, offerCaps, 200)
		body := e.do("POST", "/api/title/"+path+"/offers", offerCaps, e.admin).Body.Bytes()
		w := decodeJSON[struct {
			Habit *offerHabit `json:"habit"`
		}](t, body)
		return a.refs(), w.Habit
	}
	if refs, habit := ask("series/42"); refs != "alpha:other alpha:mine" || habit != nil {
		t.Fatal(refs, habit)
	}
	keep := func(name string) {
		t.Helper()
		p := library.VoicePick{Voice: voices.Of(name, "ru", ""), Source: "online"}
		if err := e.repo.KeepSeriesVoice(context.Background(), 1, 42, p, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	keep("MVO Кубик в Кубе")
	if refs, habit := ask("series/42"); refs != "alpha:mine alpha:other" || habit == nil || *habit != (offerHabit{"Кубик в Кубе", true}) {
		t.Fatal(refs, habit)
	}
	if refs, habit := ask("movie/42"); refs != "alpha:other alpha:mine" || habit != nil {
		t.Fatal(refs, habit)
	}
	// not offered while an addon still looks: not said to be missing yet
	keep("NewStudio")
	if _, habit := ask("series/42"); habit == nil || !habit.Here {
		t.Fatal(habit)
	}
	e.fake.mu.Lock()
	delete(e.fake.installed, "slow")
	e.fake.mu.Unlock()
	if _, habit := ask("series/42"); habit == nil || *habit != (offerHabit{"NewStudio", false}) {
		t.Fatal(habit)
	}
}

// A live offer in the habitual voice is there and goes before a stream in
// another voice; one that takes long is not, and stays behind. Movies and an
// addon that says nothing of live rank as before.
func TestTitleOffersHabitLive(t *testing.T) {
	t.Parallel()
	e := newFamEnvWith(t, newTitleTMDB(t, "12", false), nil)
	mine, other := offer("mine", 1080), offer("other", 1080)
	mine.Voice, other.Voice = "LostFilm", "NewStudio"
	mine.Start = addonkit.OfferPrepare
	keep := voices.Of("LostFilm", "ru", "")
	if err := e.repo.KeepSeriesVoice(context.Background(), 1, 42, library.VoicePick{Voice: keep, Source: "online"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	ask := func(path string) (string, bool) {
		t.Helper()
		body := e.do("POST", "/api/title/"+path+"/offers", offerCaps, e.admin).Body.Bytes()
		w := decodeJSON[struct {
			Offers []offers.Ranked `json:"offers"`
			Habit  *offerHabit     `json:"habit"`
		}](t, body)
		var refs []string
		for _, o := range w.Offers {
			s := o.Ref
			if o.Live {
				s += "+live"
			}
			if o.Habit {
				s += "+habit"
			}
			refs = append(refs, s)
		}
		return strings.Join(refs, " "), w.Habit != nil && w.Habit.Here
	}
	e.addon("alpha", "adults", map[string]hookReply{"ways.offers": offersReply(false, other, mine)})
	if refs, here := ask("series/42"); refs != "other mine+habit" || here {
		t.Fatal(refs, here)
	}
	mine.Live = true
	e.addon("alpha", "adults", map[string]hookReply{"ways.offers": offersReply(false, other, mine)})
	if refs, here := ask("series/42"); refs != "mine+live+habit other" || !here {
		t.Fatal(refs, here)
	}
	if refs, _ := ask("movie/42"); refs != "other mine+live" {
		t.Fatal(refs)
	}
}
