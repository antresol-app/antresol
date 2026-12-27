package addonkit

import (
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

func keys(t *testing.T, v any, out *[]string) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var walk func(x any)
	walk = func(x any) {
		switch y := x.(type) {
		case map[string]any:
			for k, c := range y {
				*out = append(*out, k)
				walk(c)
			}
		case []any:
			for _, c := range y {
				walk(c)
			}
		}
	}
	walk(m)
}

func TestDTO_CamelCase(t *testing.T) {
	end := int64(5)
	raw := json.RawMessage(`{}`)
	vals := []any{
		Item{Meta: raw}, File{Probe: raw}, Track{EndMs: &end}, User{}, Text{},
		Hold{Files: []HoldFile{{}}}, RefPath{}, RefFile{},
		Bound{Missing: []string{"a"}, Taken: []string{"b"}},
		ImportResult{Files: []ImportedFile{{}}, Missing: []string{}, Taken: []string{}},
		SeriesAudio{Files: []EpisodeAudio{{Titles: []string{"x"}}}, Profiles: []ProfileVoice{{}}},
		Info{},
		InputRequest{Title: &InputTitle{}, Slow: true, ItemID: 1, Meta: raw,
			Sidecars: InputSidecars{Audio: []AudioSidecar{{}}, Subtitles: []SubtitleSidecar{{}}}},
		InputCreated{}, PlayProgress{}, ProgressEntry{}, ProgressSave{At: time.Unix(1, 0)}, EpisodeItem{},
		PendingCard{}, PendingQuery{}, PendingAnswer{Cards: []PendingCard{{}}}, ContinueAnswer{Cards: []ContinueCard{{UID: "u"}}},
		FamilyOfRequest{UIDs: []string{"u"}}, FamilyOfAnswer{Places: []FamilyPlace{{}}}, FamilyRecentRequest{UIDs: []string{"u"}},
		FamilyAdoptRequest{FromUID: "u", Ref: "r"}, WriteTargets{Members: []User{{}}},
		ChannelReady{}, ChannelCandidates{}, ChannelCandidatesAnswer{Titles: []ChannelTitle{{}}}, ChannelResolve{}, ChannelStream{}, ChannelRelease{},
		TrackingTitle{}, TrackingEpisode{}, TrackingSource{Labels: []string{"x"}},
		ImportJob{}, ImportGroup{Aliases: []string{}}, ImportTrack{}, ImportSnapshot{Tracks: []ImportSnapTrack{{}},
			Playlists: []ImportSnapPlaylist{{}}, Albums: []ImportSnapAlbum{{}}},
	}
	var all []string
	for _, v := range vals {
		keys(t, v, &all)
	}
	have := map[string]bool{}
	for _, k := range all {
		have[k] = true
		if strings.Contains(k, "_") {
			t.Errorf("key %q has an underscore", k)
		}
	}
	for _, want := range []string{"tmdbId", "itemId", "durationMs", "publicUrl", "libraryRoots", "ffmpeg", "isAdmin", "endMs", "audioTitle", "userId", "expiresAt", "positionSec", "durationSec", "inputId", "ended", "sidecars", "subtitles", "audio", "season", "episode", "kind", "slow", "title", "meta", "lang", "card", "pending", "subtitle", "tmdbKind", "status", "done", "size", "scope", "cards", "imdbId", "cert", "titleId", "number", "airDate", "ref", "provider", "quality", "labels", "firstSeen", "lastSeen", "skipKey", "albumItemId", "runSec", "quietSec", "savedAlbumsMissing", "mbReleaseGroup", "groupId", "albumArtist", "entries", "positionMs", "watched", "updatedAt", "played", "at", "resumeSec", "rating", "href", "ready", "rules", "limit", "yearFrom", "yearTo", "countries", "languages", "keywords", "maxRating", "titles", "overview", "genres", "backdrop", "runtimeMs", "channelId", "path", "token", "uids", "places", "next", "since", "fromUid", "members"} {
		if !have[want] {
			t.Errorf("missing key %q", want)
		}
	}
}

func TestDTO_InputOmitted(t *testing.T) {
	b, err := json.Marshal(InputRequest{Path: "/p", Name: "a.mkv"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	for _, k := range []string{"itemId", "title", "slow", "meta"} {
		if _, ok := m[k]; ok {
			t.Errorf("%q not omitted: %s", k, b)
		}
	}
	if _, ok := m["sidecars"].(map[string]any); !ok {
		t.Errorf("sidecars missing: %s", b)
	}
}

func TestModuleIsStdlibOnly(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	cmd.Env = append(os.Environ(), "GOFLAGS=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range strings.Fields(string(out)) {
		if p != "github.com/antresol-app/antresol/addonkit" {
			t.Errorf("non-stdlib dependency %s", p)
		}
	}
}

// PendingCard is nested ({card, pending}); the core flattens it into its own
// answer of GET /api/library/pending.
func TestDTO_PendingCardShape(t *testing.T) {
	b, err := json.Marshal(PendingCard{Card: PendingCardInfo{Kind: "movie", Title: "T"}, Pending: PendingState{Key: "k", Status: "active"}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"card":{"id":0,"kind":"movie","title":"T","subtitle":"","year":0,"poster":"","tmdbKind":"","tmdbId":0},` +
		`"pending":{"key":"k","status":"active","done":0,"size":0}}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
}

// The requests.* hooks' bodies and answers are camelCase JSON.
func TestRequestTypesJSON(t *testing.T) {
	b, _ := json.Marshal(RequestCandidate{Kind: "music", ExtID: "mb-1", Title: "A", Subtitle: "B", Year: 1988, Explicit: true, Aliases: []string{"x"}})
	if string(b) != `{"kind":"music","tmdbId":0,"extId":"mb-1","title":"A","subtitle":"B","year":1988,"poster":"","explicit":true,"aliases":["x"]}` {
		t.Fatalf("%s", b)
	}
	var q RequestSearchQuery
	if err := json.Unmarshal([]byte(`{"kind":"book","q":"сказки"}`), &q); err != nil || q.Kind != "book" || q.Q != "сказки" {
		t.Fatalf("%+v %v", q, err)
	}
	var tq RequestTitleQuery
	if err := json.Unmarshal([]byte(`{"kind":"music","extId":"mb-1"}`), &tq); err != nil || tq.ExtID != "mb-1" {
		t.Fatalf("%+v %v", tq, err)
	}
	b, _ = json.Marshal(RequestTitleAnswer{Title: "A", Subtitle: "B", Year: 1, Poster: "p", Explicit: true})
	if string(b) != `{"title":"A","subtitle":"B","year":1,"poster":"p","explicit":true}` {
		t.Fatalf("%s", b)
	}
	b, _ = json.Marshal(RequestsOpenAnswer{Open: true})
	if string(b) != `{"open":true}` {
		t.Fatalf("%s", b)
	}
	b, _ = json.Marshal(RequestSearchAnswer{Candidates: []RequestCandidate{}})
	if string(b) != `{"candidates":[]}` {
		t.Fatalf("%s", b)
	}
}

// The tracking.*, notify.interest and voiceover.origLang hooks' bodies and
// answers round-trip as the contract writes them.
func TestTrackingHookTypesJSON(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name string
		v    any
		json string
	}{
		{"ScanRequest", &ScanRequest{Title: TrackingTitle{ID: 7, Kind: "series", TMDBID: 42, Name: "N", Status: "airing"},
			Episodes: []TrackingEpisode{{TitleID: 7, Season: 1, Number: 2, Name: "E", AirDate: "2026-01-02"}}},
			`{"title":{"id":7,"kind":"series","tmdbId":42,"imdbId":"","name":"N","poster":"","status":"airing","cert":""},` +
				`"episodes":[{"titleId":7,"season":1,"number":2,"name":"E","airDate":"2026-01-02"}]}`},
		{"ScanAnswer", &ScanAnswer{Sources: []TrackingSource{{Season: 1, Episode: 2, Kind: "alpha", Ref: "r", Provider: "p", Quality: "1080p",
			Labels: []string{"x"}, Meta: TrackingSourceMeta{SourceID: "s", Lang: "ru"}}}},
			`{"sources":[{"titleId":0,"season":1,"episode":2,"kind":"alpha","ref":"r","provider":"p","quality":"1080p","labels":["x"],` +
				`"meta":{"sourceId":"s","lang":"ru"},"firstSeen":"0001-01-01T00:00:00Z","lastSeen":"0001-01-01T00:00:00Z"}]}`},
		{"ScanAnswerUnchanged", &ScanAnswer{Unchanged: true}, `{"unchanged":true}`},
		{"TitlesAnswer", &TitlesAnswer{Titles: []ExtraTitle{{Kind: "movie", TMDBID: 603, Name: "M", Poster: "/p.jpg"}}},
			`{"titles":[{"kind":"movie","tmdbId":603,"name":"M","poster":"/p.jpg"}]}`},
		{"ProgressEntry", &ProgressEntry{PositionMs: 600000, DurationMs: 8160000, Watched: true, UpdatedAt: time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)},
			`{"positionMs":600000,"durationMs":8160000,"watched":true,"updatedAt":"2026-11-17T10:00:00Z"}`},
		{"ProgressSave", &ProgressSave{UserID: 2, ItemID: 7, PositionMs: 5, DurationMs: 9, At: time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC), Played: true},
			`{"userId":2,"itemId":7,"positionMs":5,"durationMs":9,"at":"2026-11-17T10:00:00Z","played":true}`},
		{"ProgressSaveNoTime", &ProgressSave{UserID: 2, ItemID: 7}, `{"userId":2,"itemId":7,"positionMs":0,"durationMs":0,"played":false}`},
		{"EpisodeItem", &EpisodeItem{Season: 1, Episode: 2, ItemID: 7}, `{"season":1,"episode":2,"itemId":7}`},
		{"WatchedRequest", &WatchedRequest{UserID: 3, Kind: "series", TMDBID: 42}, `{"userId":3,"kind":"series","tmdbId":42}`},
		{"WatchedAnswer", &WatchedAnswer{Episodes: []WatchedEpisode{{Season: 1, Number: 2, Watched: true, PositionSec: 90}}},
			`{"episodes":[{"season":1,"number":2,"watched":true,"positionSec":90}]}`},
		{"InterestRequest", &InterestRequest{Kind: "series", TMDBID: 42}, `{"kind":"series","tmdbId":42}`},
		{"InterestAnswer", &InterestAnswer{UserIDs: []int64{1, 2}}, `{"userIds":[1,2]}`},
		{"OrigLangRequest", &OrigLangRequest{FileID: 9}, `{"fileId":9}`},
		{"OrigLangAnswer", &OrigLangAnswer{Lang: "ja"}, `{"lang":"ja"}`},
		{"ImportServicesAnswer", &ImportServicesAnswer{Services: []ImportService{{ID: "apple", Configured: true, Connect: "redirect",
			Setup: []string{"s"}, Files: []string{"xml"}}}},
			`{"services":[{"id":"apple","configured":true,"connect":"redirect","setup":["s"],"files":["xml"]}]}`},
		{"ImportStopRequest", &ImportStopRequest{JobID: 7}, `{"jobId":7}`},
		{"LeftoversRequest", &LeftoversRequest{Lang: "en"}, `{"lang":"en"}`},
		{"LeftoversAnswer", &LeftoversAnswer{Lines: []LeftoverLine{{Source: "librarr", Name: "Librarr", Status: "warning", Reason: "r"}}},
			`{"lines":[{"source":"librarr","name":"Librarr","status":"warning","reason":"r"}]}`},
		{"ImportResolveRequest", &ImportResolveRequest{IDs: []string{"v1"}}, `{"ids":["v1"]}`},
		{"ImportResolveAnswer", &ImportResolveAnswer{Tracks: []ImportSnapTrack{{Key: "v1", Artist: "A", Title: "T"}}},
			`{"tracks":[{"key":"v1","artist":"A","title":"T","album":"","albumArtist":"","isrc":"","durationMs":0,"addedAt":null,"liked":false}]}`},
		{"ImportSearchRequest", &ImportSearchRequest{Kind: "music", Q: "q"}, `{"kind":"music","q":"q"}`},
		{"ImportSearchAnswer", &ImportSearchAnswer{Candidates: []ImportCandidate{{Kind: "music", ExtID: "rg", Title: "T", Year: 1988,
			Aliases: []string{"a"}, MatchedTrack: "m", ByArtist: "b"}}},
			`{"candidates":[{"tmdbId":0,"extId":"rg","kind":"music","title":"T","subtitle":"","year":1988,"poster":"","overview":"",` +
				`"inLibrary":false,"libraryItemId":null,"aliases":["a"],"matchedTrack":"m","byArtist":"b"}]}`},
		{"TrailerFetch", &TrailerFetch{Key: "abcdefghijk", URL: "https://example.org/v/abcdefghijk", MaxHeight: 720},
			`{"key":"abcdefghijk","url":"https://example.org/v/abcdefghijk","maxHeight":720}`},
		{"TrailerFetchNoHeight", &TrailerFetch{Key: "abcdefghijk", URL: "u"}, `{"key":"abcdefghijk","url":"u"}`},
		{"TrailerFile", &TrailerFile{Path: "/media/abcdefghijk.mp4", Size: 10, DurationMs: 2000, ContentType: "video/mp4"},
			`{"path":"/media/abcdefghijk.mp4","size":10,"durationMs":2000,"contentType":"video/mp4"}`},
		{"TrailerPending", &TrailerPending{RetryAfterMs: 500}, `{"retryAfterMs":500}`},
		{"ContinueAnswer", &ContinueAnswer{Cards: []ContinueCard{{Key: "s-3", Kind: "series", TMDBID: 1399, Title: "T", Subtitle: "S1 E2",
			Year: 2011, Poster: "p.jpg", Rating: "18+", Progress: 0.25, ResumeSec: 600, Season: 1, Episode: 2, Href: "/addons/x/w?t=600",
			UpdatedAt: time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)}}},
			`{"cards":[{"key":"s-3","kind":"series","tmdbId":1399,"title":"T","subtitle":"S1 E2","year":2011,"poster":"p.jpg",` +
				`"rating":"18+","progress":0.25,"resumeSec":600,"season":1,"episode":2,"href":"/addons/x/w?t=600","updatedAt":"2026-11-17T10:00:00Z"}]}`},
		{"ContinueAnswerEmpty", &ContinueAnswer{Cards: []ContinueCard{}}, `{"cards":[]}`},
		{"OffersRequest", &OffersRequest{Kind: "series", TMDBID: 1399, Season: 1, Episode: 2, Caps: OfferCaps{VideoCodecs: []string{"h264"},
			MaxHeight: 2160, MaxHeights: map[string]int{"h264": 1080}, HDR: &no, DVProfiles: []int{}, HevcTS: &yes}, Langs: []string{"ru"}},
			`{"kind":"series","tmdbId":1399,"season":1,"episode":2,"caps":{"videoCodecs":["h264"],"maxHeight":2160,` +
				`"maxHeights":{"h264":1080},"hdr":false,"dvProfiles":[],"hevcTS":true},"langs":["ru"]}`},
		{"OffersRequestUnknownDevice", &OffersRequest{Kind: "movie", TMDBID: 603, Langs: []string{"en"}},
			`{"kind":"movie","tmdbId":603,"caps":{},"langs":["en"]}`},
		{"OffersAnswer", &OffersAnswer{Offers: []Offer{{Way: "watch", Ref: "r", Height: 2160, Codec: "hevc", HDR: true, DV: true, TS: true,
			BitrateKbps: 18000, SizeBytes: 5, Voice: "v", VoiceLang: "ru", Dub: OfferMultiVoice, Original: true, Studio: "s",
			Start: OfferPrepare, Live: true, Server: true, Note: "n"}, {Way: "watch", Ref: "q", Start: OfferNow}}, More: true},
			`{"offers":[{"way":"watch","ref":"r","height":2160,"codec":"hevc","hdr":true,"dv":true,"ts":true,"bitrateKbps":18000,"sizeBytes":5,` +
				`"voice":"v","voiceLang":"ru","dub":"multi","original":true,"studio":"s","start":"prepare","live":true,"server":true,"note":"n"},` +
				`{"way":"watch","ref":"q","start":"now"}],"more":true}`},
		{"ChannelReady", &ChannelReady{Ready: true}, `{"ready":true}`},
		{"ChannelCandidates", &ChannelCandidates{Rules: ChannelRules{Genres: []string{"Драма"}, YearFrom: 1990, YearTo: 1999,
			Countries: []string{"FR"}, Languages: []string{"fr"}, Keywords: []string{"heist"}, MaxRating: "16+"}, Limit: 12},
			`{"rules":{"genres":["Драма"],"yearFrom":1990,"yearTo":1999,"countries":["FR"],"languages":["fr"],"keywords":["heist"],"maxRating":"16+"},"limit":12}`},
		{"ChannelCandidatesAnswer", &ChannelCandidatesAnswer{Titles: []ChannelTitle{{Key: "m-603", Kind: "movie", TMDBID: 603, Title: "M",
			Year: 1999, Overview: "o", Rating: "16+", Genres: []string{"Фантастика"}, Poster: "/p.jpg", Backdrop: "/b.jpg", RuntimeMs: 8160000}}},
			`{"titles":[{"key":"m-603","kind":"movie","tmdbId":603,"title":"M","year":1999,"overview":"o","rating":"16+",` +
				`"genres":["Фантастика"],"poster":"/p.jpg","backdrop":"/b.jpg","runtimeMs":8160000,"season":0,"episode":0}]}`},
		{"ChannelResolve", &ChannelResolve{ChannelID: 4, Title: ChannelTitle{Key: "e", Kind: "episode", TMDBID: 1399, Title: "T", Season: 1, Episode: 2}},
			`{"channelId":4,"title":{"key":"e","kind":"episode","tmdbId":1399,"title":"T","year":0,"overview":"","rating":"",` +
				`"genres":null,"poster":"","backdrop":"","runtimeMs":0,"season":1,"episode":2}}`},
		{"ChannelStream", &ChannelStream{Path: "/ch/t/index.m3u8", Headers: map[string]string{"X-Token": "a"}},
			`{"path":"/ch/t/index.m3u8","headers":{"X-Token":"a"}}`},
		{"ChannelStreamNoHeaders", &ChannelStream{Path: "/f.mkv"}, `{"path":"/f.mkv"}`},
		{"ChannelRelease", &ChannelRelease{Token: "tok-1", Path: "/ch/t/index.m3u8"},
			`{"token":"tok-1","path":"/ch/t/index.m3u8"}`},
	}
	for _, c := range cases {
		b, err := json.Marshal(c.v)
		if err != nil || string(b) != c.json {
			t.Errorf("%s: marshal %s %v\nwant %s", c.name, b, err, c.json)
			continue
		}
		// decode into a fresh value of the same type and marshal again
		fresh := reflect.New(reflect.TypeOf(c.v).Elem()).Interface()
		if err := json.Unmarshal([]byte(c.json), fresh); err != nil {
			t.Errorf("%s: unmarshal %v", c.name, err)
			continue
		}
		if b2, _ := json.Marshal(fresh); string(b2) != c.json {
			t.Errorf("%s: round trip %s", c.name, b2)
		}
	}
}

// The family.* hooks' bodies and the write targets, as the core and the
// addons read them.
func TestDTO_FamilyShapes(t *testing.T) {
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		v    any
		want string
	}{
		{"of", FamilyOfRequest{Kind: "series", TMDBID: 1399, UIDs: []string{"a", "b"}},
			`{"kind":"series","tmdbId":1399,"uids":["a","b"]}`},
		{"place", FamilyOfAnswer{Places: []FamilyPlace{{UID: "a", Season: 1, Episode: 2, PositionMs: 43000, DurationMs: 3000000, Next: true, UpdatedAt: at}}},
			`{"places":[{"uid":"a","season":1,"episode":2,"positionMs":43000,"durationMs":3000000,"finished":false,"next":true,"updatedAt":"2026-12-06T10:00:00Z"}]}`},
		{"recent", FamilyRecentRequest{UIDs: []string{"a"}, Since: at}, `{"uids":["a"],"since":"2026-12-06T10:00:00Z"}`},
		{"adopt from a profile", FamilyAdoptRequest{Kind: "movie", TMDBID: 603, FromUID: "a"},
			`{"kind":"movie","tmdbId":603,"fromUid":"a","season":0,"episode":0}`},
		{"card without uid", ContinueCard{Key: "k"}, `"uid"`},
		{"card with uid", ContinueCard{Key: "k", UID: "a"}, `"uid":"a"`},
	} {
		b, err := json.Marshal(c.v)
		if err != nil {
			t.Fatal(err)
		}
		switch c.name {
		case "card without uid":
			if strings.Contains(string(b), c.want) {
				t.Errorf("%s: uid not omitted: %s", c.name, b)
			}
		case "card with uid":
			if !strings.Contains(string(b), c.want) {
				t.Errorf("%s: %s lacks %s", c.name, b, c.want)
			}
		default:
			if string(b) != c.want {
				t.Errorf("%s:\ngot  %s\nwant %s", c.name, b, c.want)
			}
		}
	}
}
