package offers

import (
	"slices"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/voices"
)

// of is an offer named ref: a stream in h264 1080p in Russian unless set says
// otherwise.
func of(ref string, set ...func(*addonkit.Offer)) Ranked {
	o := addonkit.Offer{Way: "watch", Ref: ref, Height: 1080, Codec: "h264", VoiceLang: "ru", Start: addonkit.OfferNow}
	for _, f := range set {
		f(&o)
	}
	return Ranked{AddonID: "a", Offer: o}
}

type set = func(*addonkit.Offer)

func height(h int) set           { return func(o *addonkit.Offer) { o.Height = h } }
func codec(c string) set         { return func(o *addonkit.Offer) { o.Codec = c } }
func lang(l string) set          { return func(o *addonkit.Offer) { o.VoiceLang = l } }
func dub(d string) set           { return func(o *addonkit.Offer) { o.Dub = d } }
func studio(s string) set        { return func(o *addonkit.Offer) { o.Studio = s } }
func bitrate(k int) set          { return func(o *addonkit.Offer) { o.BitrateKbps = k } }
func original(o *addonkit.Offer) { o.Original = true }
func hdr(o *addonkit.Offer)      { o.HDR = true }
func dv(o *addonkit.Offer)       { o.DV = true }
func prepare(o *addonkit.Offer)  { o.Start = addonkit.OfferPrepare }
func ts(o *addonkit.Offer)       { o.TS = true }
func server(o *addonkit.Offer)   { o.Server = true }

func TestRank(t *testing.T) {
	yes, no := true, false
	// a 4K device that plays h264 and hevc, a Russian then English profile,
	// dubs preferred
	base := func() Viewer {
		return Viewer{Caps: addonkit.OfferCaps{VideoCodecs: []string{"h264", "hevc"}, MaxHeight: 2160},
			Langs: []string{"ru", "en"}, DubWeight: 10}
	}
	with := func(f func(*Viewer)) Viewer { v := base(); f(&v); return v }
	for _, c := range []struct {
		name string
		v    Viewer
		in   []Ranked
		want string // the refs, best first
	}{
		{"nothing", base(), nil, ""},
		{"a codec the device lacks is left out, unless the server plays it", base(),
			[]Ranked{of("av1", codec("av1")), of("converted", codec("av1"), server), of("h264")}, "converted h264"},
		{"a height over the codec's limit is left out, unless the server plays it",
			with(func(v *Viewer) { v.Caps.MaxHeights = map[string]int{"h264": 1080} }),
			[]Ranked{of("h264-4k", height(2160)), of("h264-4k-converted", height(2160), server, lang("en")), of("h264"), of("hevc-4k", codec("hevc"), height(2160))},
			"hevc-4k h264 h264-4k-converted"},
		{"over what the device asks for comes after what fits", with(func(v *Viewer) { v.Caps.MaxHeight = 720 }),
			[]Ranked{of("1080"), of("720", height(720))}, "720 1080"},
		{"an unknown codec does not lose to a lesser offer in a foreign language", base(),
			[]Ranked{of("known-de", height(480), lang("de")), of("unknown-ru", codec(""))}, "unknown-ru known-de"},
		{"nor to a lesser class in the same one, but to its equal", base(),
			[]Ranked{of("720", height(720)), of("unknown", codec("")), of("known")}, "known unknown 720"},
		{"a device that lists no codec takes all as maybe", with(func(v *Viewer) { v.Caps = addonkit.OfferCaps{} }),
			[]Ranked{of("720", height(720), codec("av1")), of("4k", height(2160))}, "4k 720"},
		{"language: the profile's in order, then unknown, then foreign", base(),
			[]Ranked{of("de", lang("de"), height(2160)), of("unknown", lang(""), height(2160)), of("en", lang("en")), of("ru", height(480))},
			"ru en unknown de"},
		{"the original sound in a language of the list counts as it", with(func(v *Viewer) { v.Langs = []string{"en", "ru"} }),
			[]Ranked{of("ru-dub", dub("dub")), of("en-original", lang("en"), original)}, "en-original ru-dub"},
		{"classes, unknown between 1080 and 720", base(),
			[]Ranked{of("480", height(480)), of("unknown", height(0)), of("720", height(720)), of("1440", height(1440)), of("1080"), of("2160", height(2160))},
			"2160 1440 1080 unknown 720 480"},
		{"classes are capped by the device: equal ones go on to the next step", with(func(v *Viewer) { v.Caps.MaxHeight = 1080 }),
			[]Ranked{of("1080", bitrate(9000)), of("4k-converted", height(2160), bitrate(8000), server)}, "1080 4k-converted"},
		{"a fetch waits behind a stream that does not say its picture", base(),
			[]Ranked{of("fetch-4k", height(2160), prepare, server), of("fetch-1080", prepare, server), of("stream", height(0), codec("")), of("stream-720", height(720))},
			"stream fetch-4k fetch-1080 stream-720"},
		{"but a stream known to be lesser does not hold it", base(),
			[]Ranked{of("stream-720", height(720)), of("fetch-4k", height(2160), prepare, server)}, "fetch-4k stream-720"},
		{"a picture taller than the screen does not win by its bitrate", with(func(v *Viewer) { v.Caps.MaxHeight = 1080 }),
			[]Ranked{of("fetch-4k", height(2160), prepare, server, bitrate(30000)), of("fetch-1080", prepare, server, bitrate(9000))}, "fetch-1080 fetch-4k"},
		{"an unknown class stays below a known one on a small screen", with(func(v *Viewer) { v.Caps.MaxHeight = 720 }),
			[]Ranked{of("unknown", height(0), bitrate(9000)), of("720", height(720))}, "720 unknown"},
		{"a Full HD stream before a better picture to fetch", base(),
			[]Ranked{of("fetch-4k", height(2160), prepare), of("stream-1080")}, "stream-1080 fetch-4k"},
		{"fetches after the Full HD streams and before the lesser ones", base(),
			[]Ranked{of("stream-720", height(720)), of("stream-unknown", height(0)), of("fetch-1080", prepare), of("fetch-4k", height(2160), prepare), of("stream-1080"), of("stream-4k", height(2160))},
			"stream-4k stream-1080 fetch-4k fetch-1080 stream-unknown stream-720"},
		{"a stream in another language holds no fetch back", base(),
			[]Ranked{of("stream-en", lang("en")), of("fetch-ru", height(2160), prepare)}, "fetch-ru stream-en"},
		{"each language by its own streams", base(),
			[]Ranked{of("fetch-en", lang("en"), height(2160), prepare), of("stream-en", lang("en")), of("stream-ru", height(720)), of("fetch-ru", prepare)},
			"fetch-ru stream-ru stream-en fetch-en"},
		{"no Full HD stream: the class decides", base(),
			[]Ranked{of("stream-720", height(720)), of("fetch-1080", prepare)}, "fetch-1080 stream-720"},
		{"a fetch leaves the streams in their order on a small screen", with(func(v *Viewer) { v.Caps.MaxHeight = 720 }),
			[]Ranked{of("fetch-720", height(720), prepare), of("stream-1080"), of("stream-720", height(720))}, "stream-720 stream-1080 fetch-720"},
		{"a stream the device cannot play does not count", base(),
			[]Ranked{of("stream-1080-av1", codec("av1")), of("stream-720", height(720)), of("fetch-1080", prepare)}, "fetch-1080 stream-720"},
		{"favourite studios in their order", with(func(v *Viewer) { v.Studios = []string{"LostFilm", "NewStudio"} }),
			[]Ranked{of("other", studio("Other"), dub("dub")), of("second", studio("new studio"), dub("single")), of("first", studio("лостфильм"), dub("single"))},
			"first second other"},
		{"dub, several voices, one voice, the original, unknown", base(),
			[]Ranked{of("unknown", bitrate(20000)), of("original", original), of("single", dub("single")), of("multi", dub("multi")), of("dub", dub("dub"))},
			"dub multi single original unknown"},
		{"the original first when the household says so", with(func(v *Viewer) { v.DubWeight, v.OriginalWeight = 6, 10 }),
			[]Ranked{of("dub", dub("dub")), of("original", original)}, "original dub"},
		{"HDR first on a device with it", with(func(v *Viewer) { v.Caps.HDR, v.Caps.DVProfiles = &yes, []int{5} }),
			[]Ranked{of("sdr", bitrate(20000)), of("hdr", hdr), of("dv", dv, bitrate(100))}, "dv hdr sdr"},
		{"HDR last on a device without it", with(func(v *Viewer) { v.Caps.HDR, v.Caps.DVProfiles = &no, []int{5} }),
			[]Ranked{of("hdr", hdr, bitrate(20000)), of("dv", dv), of("sdr")}, "sdr hdr dv"},
		{"HDR says nothing when the device does not", base(),
			[]Ranked{of("sdr", bitrate(100)), of("hdr", hdr, bitrate(200))}, "hdr sdr"},
		{"a stream before a fetch of the same class", with(func(v *Viewer) { v.Caps.MaxHeight = 720 }),
			[]Ranked{of("fetch", height(720), prepare, bitrate(9000)), of("stream", height(720))}, "stream fetch"},
		{"bitrate up to 40 Mbit, then the addons' order", base(),
			[]Ranked{of("first-90", bitrate(90000)), of("second-40", bitrate(40000)), of("third-41", bitrate(41000)), of("unknown"), of("low", bitrate(5000))},
			"first-90 second-40 third-41 low unknown"},
		{"at most six", base(),
			[]Ranked{of("1"), of("2"), of("3"), of("4"), of("5"), of("6"), of("7")}, "1 2 3 4 5 6"},
	} {
		var refs []string
		for _, r := range Rank(c.v, c.in) {
			refs = append(refs, r.Ref)
		}
		if got := strings.Join(refs, " "); got != c.want {
			t.Errorf("%s:\ngot  %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestRankFillsClassAndPlays(t *testing.T) {
	v := Viewer{Caps: addonkit.OfferCaps{VideoCodecs: []string{"h264"}}}
	in := []Ranked{of("a", height(800)), of("b", height(0), codec(""))}
	got := Rank(v, in)
	if got[0].Class != 0 || got[0].Plays != PlaysMaybe || got[1].Class != 720 || got[1].Plays != PlaysYes {
		t.Errorf("%+v", got)
	}
	if in[0].Plays != "" {
		t.Error("the input was changed")
	}
	if empty := Rank(v, nil); empty == nil || len(empty) != 0 {
		t.Errorf("no offers: %#v", empty)
	}
}

// Dolby Vision without a base layer and HEVC in MPEG-TS need the device's
// word; a server-played offer needs none.
func TestPlaysDolbyVisionAndSegments(t *testing.T) {
	yes, no := true, false
	hevc := codec("hevc")
	for _, c := range []struct {
		name  string
		dv    []int
		segTS *bool
		offer Ranked
		want  string
	}{
		{"no base layer, no profile 5", []int{8}, nil, of("", hevc, dv), PlaysNo},
		{"no base layer, no Dolby Vision at all", []int{}, nil, of("", hevc, dv), PlaysNo},
		{"no base layer, profile 5", []int{5, 8}, nil, of("", hevc, dv), PlaysYes},
		{"no base layer, the device does not say", nil, nil, of("", hevc, dv), PlaysMaybe},
		{"no base layer, unknown codec", []int{8}, nil, of("", codec(""), dv), PlaysNo},
		{"no base layer, converted", []int{}, nil, of("", hevc, dv, server), PlaysYes},
		{"with a base layer", []int{}, nil, of("", hevc, dv, hdr), PlaysYes},
		{"HEVC in TS, refused", nil, &no, of("", hevc, ts), PlaysNo},
		{"HEVC in TS, not said", nil, nil, of("", hevc, ts), PlaysMaybe},
		{"HEVC in TS, played", nil, &yes, of("", hevc, ts), PlaysYes},
		{"HEVC in TS, converted", nil, &no, of("", hevc, ts, server), PlaysYes},
		{"H.264 in TS", nil, &no, of("", ts), PlaysYes},
		{"HEVC not in TS", nil, &no, of("", hevc), PlaysYes},
	} {
		v := Viewer{Caps: addonkit.OfferCaps{VideoCodecs: []string{"h264", "hevc"}, DVProfiles: c.dv, HevcTS: c.segTS}}
		if got := v.plays(c.offer.Offer); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestClass(t *testing.T) {
	for h, want := range map[int]int{0: 0, -1: 0, 360: 480, 576: 480, 720: 720, 800: 720, 1080: 1080, 1440: 1440, 1716: 2160, 2160: 2160} {
		if got := class(h); got != want {
			t.Errorf("class(%d) = %d, want %d", h, got, want)
		}
	}
}

func TestParse(t *testing.T) {
	good := `{"way":"watch","ref":"r","start":"now"}`
	long := strings.Repeat("я", 500)
	got, err := Parse([]byte(`{"more":true,"offers":[
		{"way":"watch","ref":"r1","start":"now","live":true,"codec":"HEVC","height":99999,"bitrateKbps":-5,"sizeBytes":-1,
		 "voiceLang":"ru-RU","dub":"dubbed","voice":"a\nb","studio":"` + long + `","note":"` + long + `"},
		{"way":"","ref":"r","start":"now"},
		{"way":"two words","ref":"r","start":"now"},
		{"way":"watch","ref":"","start":"now"},
		{"way":"watch","ref":"` + strings.Repeat("x", maxRef+1) + `","start":"now"},
		{"way":"watch","ref":"r"},
		{"way":"watch","ref":"r","start":"later"},
		{"way":"watch","ref":"r","start":"now","height":"tall"},
		17,
		{"way":"keep","ref":"r2","start":"prepare","codec":"xyz","voiceLang":"russian","dub":"multi","live":true},
		` + strings.Join([]string{good, good, good, good}, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !got.More || len(got.Offers) != MaxPerAddon {
		t.Fatalf("more %v, %d offers", got.More, len(got.Offers))
	}
	want := addonkit.Offer{Way: "watch", Ref: "r1", Start: "now", Codec: "hevc", VoiceLang: "ru", Voice: "a b",
		Studio: strings.Repeat("я", maxStudio), Note: strings.Repeat("я", maxNote)}
	if got.Offers[0] != want {
		t.Errorf("first %+v", got.Offers[0])
	}
	if o := got.Offers[1]; o.Ref != "r2" || o.Codec != "" || o.VoiceLang != "" || o.Dub != "multi" || !o.Live {
		t.Errorf("second %+v", o)
	}
	if refs := []string{got.Offers[2].Ref, got.Offers[4].Ref}; !slices.Equal(refs, []string{"r", "r"}) {
		t.Errorf("the rest %v", refs)
	}
	for _, bad := range []string{`[]`, `{"offers":{}}`, `{"offers":[],"x":"` + strings.Repeat("x", maxAnswer) + `"}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%.40s is read", bad)
		}
	}
}

func live(o *addonkit.Offer) { o.Start, o.Live = addonkit.OfferPrepare, true }

// A live offer in the habitual voice plays while it downloads: it is not held
// behind the streams. Without the habit, or for another voice, it is a fetch
// like any.
func TestRankLive(t *testing.T) {
	habit := voices.Of("Кубик в Кубе", "ru", addonkit.OfferMultiVoice)
	v := Viewer{Caps: addonkit.OfferCaps{VideoCodecs: []string{"h264"}, MaxHeight: 2160}, Langs: []string{"ru", "en"}, Habit: &habit}
	none := v
	none.Habit = nil
	mine, other := voice("Кубик в Кубе"), voice("LostFilm")
	for _, c := range []struct {
		name string
		v    Viewer
		in   []Ranked
		want string
	}{
		{"before a stream in another voice", v,
			[]Ranked{of("other", other), of("mine-live", mine, live)}, "mine-live other"},
		{"a taller stream too", v,
			[]Ranked{of("other-4k", height(2160), other), of("mine-live", mine, live, height(720))}, "mine-live other-4k"},
		{"not live stays behind", v,
			[]Ranked{of("mine-fetch", mine, prepare), of("other", other)}, "other mine-fetch"},
		{"live before a longer fetch of the habit", v,
			[]Ranked{of("mine-fetch", mine, prepare, height(2160)), of("mine-live", mine, live), of("other", other)}, "mine-live other mine-fetch"},
		{"with no stream the live one leads the longer fetch", v,
			[]Ranked{of("mine-fetch", mine, prepare, height(2160)), of("mine-live", mine, live)}, "mine-live mine-fetch"},
		{"the habit's taller stream leads its live offer, other fetches stay behind it", v,
			[]Ranked{of("other-fetch", other, prepare, height(2160)), of("other", other), of("mine-live", mine, live, height(720)), of("mine", mine)},
			"mine mine-live other other-fetch"},
		{"a live offer in another voice is a fetch", v,
			[]Ranked{of("other-live", other, live, height(2160)), of("third", voice("NewStudio"))}, "third other-live"},
		{"no habit: as before", none,
			[]Ranked{of("mine-live", mine, live), of("other", other)}, "other mine-live"},
	} {
		var refs []string
		for _, r := range Rank(c.v, c.in) {
			refs = append(refs, r.Ref)
			if r.Habit != c.v.InHabit(r.Offer) {
				t.Errorf("%s: %s says habit %v", c.name, r.Ref, r.Habit)
			}
		}
		if got := strings.Join(refs, " "); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func voice(name string) set { return func(o *addonkit.Offer) { o.Voice = name } }

func TestRankHabit(t *testing.T) {
	habit := voices.Of("Кубик в Кубе", "ru", addonkit.OfferMultiVoice)
	v := Viewer{Caps: addonkit.OfferCaps{VideoCodecs: []string{"h264"}, MaxHeight: 2160}, Langs: []string{"ru", "en"}, Habit: &habit}
	for _, c := range []struct {
		name string
		in   []Ranked
		want string
	}{
		{"the habit in 1080 before 2160 in another voice",
			[]Ranked{of("other-4k", height(2160), voice("LostFilm")), of("mine", voice("kubik³"))}, "mine other-4k"},
		{"by who voiced it too",
			[]Ranked{of("other", voice("LostFilm")), of("mine", voice("Многоголосый"), studio("Кубик в Кубе"), height(720))}, "mine other"},
		{"the language comes first",
			[]Ranked{of("mine-en", voice("Кубик в Кубе"), lang("en")), of("ru", voice("LostFilm"))}, "ru mine-en"},
		{"a fetch in the habit's voice does not jump a stream",
			[]Ranked{of("mine-fetch", voice("Кубик в Кубе"), height(2160), prepare), of("other", voice("LostFilm"))}, "other mine-fetch"},
		{"not even a lesser stream",
			[]Ranked{of("mine-fetch", voice("Кубик в Кубе"), prepare), of("other-480", voice("LostFilm"), height(480))}, "other-480 mine-fetch"},
		{"the habit's stream leads its fetch",
			[]Ranked{of("mine-fetch", voice("Кубик в Кубе"), height(2160), prepare), of("other-4k", voice("LostFilm"), height(2160)), of("mine", voice("Кубик в Кубе"), height(720))},
			"mine other-4k mine-fetch"},
		{"with no stream the habit's fetch leads",
			[]Ranked{of("other-fetch", voice("LostFilm"), height(2160), prepare), of("mine-fetch", voice("Кубик в Кубе"), prepare)}, "mine-fetch other-fetch"},
	} {
		var refs []string
		for _, r := range Rank(v, c.in) {
			refs = append(refs, r.Ref)
		}
		if got := strings.Join(refs, " "); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
