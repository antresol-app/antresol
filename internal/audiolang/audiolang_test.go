package audiolang

import (
	"maps"
	"os"
	"regexp"
	"testing"

	"github.com/antresol-app/antresol/internal/media"
)

func TestCode(t *testing.T) {
	for in, want := range map[string]string{"rus": "rus", " ENG ": "eng", "deu": "ger", "fra": "fre", "zho": "chi"} {
		if got, ok := Code(in); !ok || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "und", "ru", "xx", "mul", "zxx", "russian"} {
		if _, ok := Code(in); ok {
			t.Errorf("%q taken", in)
		}
	}
}

func probe(langs ...string) media.ProbeResult {
	var p media.ProbeResult
	for i, l := range langs {
		p.Audio = append(p.Audio, media.AudioStream{Index: i + 1, Codec: "ac3", Channels: 6, Lang: l})
	}
	return p
}

// A statement covers the file's tag, again and again alike, and gives it
// back when it is gone; another layout does not take it.
func TestApply(t *testing.T) {
	p := probe("", "und")
	layout := Layout(p.Audio)
	set := Set{2: {{Source: Manual, Lang: "eng", Layout: layout}}}
	for range 2 {
		set.Apply(&p)
		if a := p.Audio[1]; a.Lang != "eng" || !a.Stated || a.FileLang != "und" || p.Audio[0].Stated {
			t.Fatalf("%+v", p.Audio)
		}
	}
	if !(Set{}).Apply(&p) || p.Audio[1].Lang != "und" || p.Audio[1].Stated || p.Audio[1].FileLang != "" {
		t.Fatalf("cleared: %+v", p.Audio)
	}
	for name, change := range map[string]func(*media.ProbeResult){
		"codec":    func(p *media.ProbeResult) { p.Audio[0].Codec = "eac3" },
		"channels": func(p *media.ProbeResult) { p.Audio[1].Channels = 2 },
		"title":    func(p *media.ProbeResult) { p.Audio[1].Title = "Commentary" },
		"count":    func(p *media.ProbeResult) { p.Audio = p.Audio[:1] },
		"index":    func(p *media.ProbeResult) { p.Audio[0].Index, p.Audio[1].Index = 0, 2 },
	} {
		p := probe("", "")
		change(&p)
		if set.Apply(&p) {
			t.Errorf("%s: applied to %+v", name, p.Audio)
		}
	}
}

// A manual value wins over a detected one; a detected one fills untagged
// streams only, and is what is left when the manual one is for another layout.
func TestApplySources(t *testing.T) {
	for _, tag := range []string{"", "und", "ger"} {
		p := probe(tag, "")
		layout := Layout(p.Audio)
		Set{1: {{Source: Detected, Lang: "rus", Layout: layout}}}.Apply(&p)
		if want := tag != "ger"; p.Audio[0].Stated != want {
			t.Errorf("detected over %q: %+v", tag, p.Audio[0])
		}
		both := Set{1: {{Source: Manual, Lang: "eng", Layout: layout}, {Source: Detected, Lang: "rus", Layout: layout}}}
		both.Apply(&p)
		if p.Audio[0].Lang != "eng" || p.Audio[0].FileLang != tag {
			t.Errorf("manual over %q: %+v", tag, p.Audio[0])
		}
		both[1][0].Layout = "another"
		both.Apply(&p)
		if want := map[bool]string{true: "rus", false: tag}[Untagged(tag)]; p.Audio[0].Lang != want {
			t.Errorf("stale manual over %q: %+v", tag, p.Audio[0])
		}
	}
}

// The file's own tags are part of the layout: a tagged episode or a properly
// tagged replacement does not take a statement made for untagged tracks. A
// stated language is not: the statement still matches once laid over.
func TestLayoutHasOwnTags(t *testing.T) {
	untagged := probe("", "und")
	set := Set{1: {{Source: Manual, Lang: "rus", Layout: Layout(untagged.Audio)}}}
	tagged := probe("jpn", "eng")
	if set.Apply(&tagged) || tagged.Audio[0].Lang != "jpn" {
		t.Fatalf("laid over a tagged file: %+v", tagged.Audio)
	}
	before := Token(untagged.Audio)
	set.Apply(&untagged)
	if !untagged.Audio[0].Stated || Token(untagged.Audio) != before {
		t.Fatalf("%+v", untagged.Audio)
	}
}

// The admin's picker offers every language the server takes.
func TestPickerOffersEveryCode(t *testing.T) {
	src, err := os.ReadFile("../../web/src/pages/manage/TrackLanguages.tsx")
	if err != nil {
		t.Fatal(err)
	}
	common := regexp.MustCompile(`(?s)const COMMON = \[(.*?)\]`).FindSubmatch(src)
	others := regexp.MustCompile(`(?s)const OTHERS[^{]*\{(.*?)\}`).FindSubmatch(src)
	if common == nil || others == nil {
		t.Fatal("the lists are not there")
	}
	offered := map[string]bool{}
	for _, m := range regexp.MustCompile(`'([a-z]{3})'`).FindAllSubmatch(common[1], -1) {
		offered[string(m[1])] = true
	}
	for _, m := range regexp.MustCompile(`\b([a-z]{3}):`).FindAllSubmatch(others[1], -1) {
		offered[string(m[1])] = true
	}
	if !maps.Equal(offered, codes) {
		t.Fatalf("offered %d, taken %d", len(offered), len(codes))
	}
}
