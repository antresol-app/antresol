package offers

import (
	"slices"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/addonkit"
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
			[]Ranked{of("1080"), of("720", height(720), lang("en"))}, "720 1080"},
		{"an unknown codec only ranks below a known one", base(),
			[]Ranked{of("unknown", codec(""), height(2160)), of("known", height(480), lang("de"))}, "known unknown"},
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
		{"an unknown class stays below a known one on a small screen", with(func(v *Viewer) { v.Caps.MaxHeight = 720 }),
			[]Ranked{of("unknown", height(0), bitrate(9000)), of("720", height(720))}, "720 unknown"},
		{"a title to fetch counts a class lower beside a Full HD stream", base(),
			[]Ranked{of("fetch-4k", height(2160), prepare), of("fetch-1080", prepare), of("stream-1080"), of("stream-720", height(720))},
			"fetch-4k stream-1080 stream-720 fetch-1080"},
		{"and not without one", base(),
			[]Ranked{of("fetch-1080", prepare), of("stream-720", height(720))}, "fetch-1080 stream-720"},
		{"a stream the device cannot play does not count", base(),
			[]Ranked{of("stream-1080-av1", codec("av1")), of("fetch-1080", prepare), of("stream-720", height(720))}, "fetch-1080 stream-720"},
		{"favourite studios in their order", with(func(v *Viewer) { v.Studios = []string{"LostFilm", "NewStudio"} }),
			[]Ranked{of("other", studio("Other"), dub("dub")), of("second", studio("new studio"), dub("single")), of("first", studio("лостфильм"), dub("single"))},
			"first second other"},
		{"dub, several voices, one voice, the original, unknown", base(),
			[]Ranked{of("unknown", bitrate(20000)), of("original", original), of("single", dub("single")), of("multi", dub("multi")), of("dub", dub("dub"))},
			"dub multi single original unknown"},
		{"the original first when the household says so", with(func(v *Viewer) { v.DubWeight, v.OriginalWeight = 6, 10 }),
			[]Ranked{of("dub", dub("dub")), of("original", original)}, "original dub"},
		{"HDR first on a device with it", with(func(v *Viewer) { v.Caps.HDR = &yes }),
			[]Ranked{of("sdr", bitrate(20000)), of("hdr", hdr), of("dv", dv, bitrate(100))}, "dv hdr sdr"},
		{"HDR last on a device without it", with(func(v *Viewer) { v.Caps.HDR = &no }),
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
	if got[0].Class != 720 || got[0].Plays != PlaysYes || got[1].Class != 0 || got[1].Plays != PlaysMaybe {
		t.Errorf("%+v", got)
	}
	if in[0].Plays != "" || got == nil {
		t.Error("the input was changed")
	}
	if empty := Rank(v, nil); empty == nil || len(empty) != 0 {
		t.Errorf("no offers: %#v", empty)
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
		{"way":"watch","ref":"r1","start":"now","codec":"HEVC","height":99999,"bitrateKbps":-5,"sizeBytes":-1,
		 "voiceLang":"ru-RU","dub":"dubbed","voice":"a\nb","studio":"` + long + `","note":"` + long + `"},
		{"way":"","ref":"r","start":"now"},
		{"way":"two words","ref":"r","start":"now"},
		{"way":"watch","ref":"","start":"now"},
		{"way":"watch","ref":"` + strings.Repeat("x", maxRef+1) + `","start":"now"},
		{"way":"watch","ref":"r"},
		{"way":"watch","ref":"r","start":"later"},
		{"way":"watch","ref":"r","start":"now","height":"tall"},
		17,
		{"way":"keep","ref":"r2","start":"prepare","codec":"xyz","voiceLang":"russian","dub":"multi"},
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
	if o := got.Offers[1]; o.Ref != "r2" || o.Codec != "" || o.VoiceLang != "" || o.Dub != "multi" {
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
