// Package voices says what a voice-over's name is and when two names are the
// same voice: a profile goes on with a series in the voice it watched in,
// whatever plays it. It is pure: no calls, no storage.
package voices

import (
	"slices"
	"strings"
	"unicode"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/release"
)

// Original is the kind of the original sound, beside addonkit's three kinds
// of a voice-over.
const Original = "original"

// MaxName is how many runes of a voice's name are kept.
const MaxName = 100

// Voice is a voice-over as its source names it, its language (ISO 639-1) and
// kind: addonkit.OfferDub, OfferMultiVoice, OfferSingleVoice or Original.
// What the source does not say is empty.
type Voice struct {
	Name, Lang, Kind string
}

// Of is the voice a source names: the name trimmed and cut, a language it
// cannot read and a kind it does not know dropped; with no kind given, the one
// the name says.
func Of(name, lang, kind string) Voice {
	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > MaxName {
		name = strings.TrimSpace(string(r[:MaxName]))
	}
	if kind != addonkit.OfferDub && kind != addonkit.OfferMultiVoice && kind != addonkit.OfferSingleVoice && kind != Original {
		kind = kindOf(name)
	}
	return Voice{Name: name, Lang: Lang(lang), Kind: kind}
}

// langCodes are the tags and names of the languages a track or a source says.
var langCodes = map[string]string{
	"ru": "ru", "rus": "ru", "russian": "ru", "русский": "ru", "en": "en", "eng": "en", "english": "en",
	"uk": "uk", "ukr": "uk", "de": "de", "ger": "de", "deu": "de", "fr": "fr", "fre": "fr", "fra": "fr",
	"es": "es", "spa": "es", "it": "it", "ita": "it", "ja": "ja", "jpn": "ja", "zh": "zh", "chi": "zh", "zho": "zh",
	"ko": "ko", "kor": "ko", "pl": "pl", "pol": "pl", "pt": "pt", "por": "pt", "tr": "tr", "tur": "tr",
	"be": "be", "bel": "be", "kk": "kk", "kaz": "kk", "he": "he", "heb": "he", "ar": "ar", "ara": "ar",
	"sv": "sv", "swe": "sv", "fi": "fi", "fin": "fi", "nl": "nl", "dut": "nl", "nld": "nl",
	"cs": "cs", "cze": "cs", "ces": "cs", "hi": "hi", "hin": "hi",
}

// Lang is the ISO 639-1 code of a language tag or name ("rus", "pt-BR"), ""
// when it is not one known.
func Lang(tag string) string {
	p, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
	return langCodes[p]
}

// Same reports whether v is the voice habit: the names have one key; or habit
// says only its kind («Дублированный») and v is of that kind and language.
// Nothing further is guessed.
func Same(habit, v Voice) bool {
	only := onlyKind(habit.Name)
	// a name of the kind alone says nothing across languages
	if only && habit.Lang != "" && v.Lang != "" && habit.Lang != v.Lang {
		return false
	}
	if k := Key(habit.Name); k != "" && k == Key(v.Name) {
		return true
	}
	return only && habit.Kind != "" && habit.Kind == v.Kind && habit.Lang != "" && habit.Lang == v.Lang
}

// Key identifies a voice's name: the one studio it names («MVO (LostFilm)»),
// else the whole name as release.StudioKey folds it.
func Key(name string) string {
	if c, ok := release.CanonicalStudio(name); ok {
		return c
	}
	if s := release.Studios(name); len(s) == 1 {
		return s[0]
	}
	return release.StudioKey(name)
}

// Label is the voice's name for a person: the one studio it names, else the
// name itself.
func Label(name string) string {
	if s := release.Studios(name); len(s) == 1 {
		return s[0]
	}
	return name
}

// Words of a track's name that say its codec and channels, not whose voice it
// is (the web player has the same list).
var technical = []string{"ac3", "eac3", "dts", "hd", "ma", "truehd", "atmos", "aac", "flac", "mp3", "opus", "pcm", "lpcm", "dd", "ddp",
	"dolby", "digital", "plus", "stereo", "mono", "surround", "ch", "x", "kbps", "kbit", "khz", "bit", "audio", "track", "default"}

// Words that say a language or how it was done, beside a kind: whole words and
// beginnings.
var (
	neutral         = []string{"ru", "rus", "russian", "en", "eng", "english", "ukr", "укр"}
	neutralPrefixes = []string{"русск", "английск", "англ", "украинск", "закадр", "професс", "любител", "перевод", "озвуч", "полн", "дорожк", "голос"}
)

var kindWords = []struct{ word, kind string }{
	{"dub", addonkit.OfferDub}, {"дб", addonkit.OfferDub}, {"mvo", addonkit.OfferMultiVoice}, {"dvo", addonkit.OfferMultiVoice},
	{"avo", addonkit.OfferSingleVoice}, {"orig", Original}, {"original", Original},
}

var kindPrefixes = []struct{ prefix, kind string }{
	{"дубл", addonkit.OfferDub}, {"дубльов", addonkit.OfferDub}, {"многогол", addonkit.OfferMultiVoice},
	{"багатогол", addonkit.OfferMultiVoice}, {"двухгол", addonkit.OfferMultiVoice}, {"двуголос", addonkit.OfferMultiVoice},
	{"одногол", addonkit.OfferSingleVoice}, {"авторск", addonkit.OfferSingleVoice}, {"оригинал", Original},
}

func words(name string) []string {
	return strings.FieldsFunc(strings.ReplaceAll(strings.ToLower(name), "ё", "е"), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

func number(w string) bool {
	return !strings.ContainsFunc(w, func(r rune) bool { return !unicode.IsNumber(r) })
}

func kindWord(w string) string {
	for _, k := range kindWords {
		if w == k.word {
			return k.kind
		}
	}
	for _, k := range kindPrefixes {
		if strings.HasPrefix(w, k.prefix) {
			return k.kind
		}
	}
	return ""
}

// kindOf is the kind a name says, "" for none; the original sound over any
// other.
func kindOf(name string) string {
	kind := ""
	for _, w := range words(name) {
		switch k := kindWord(w); {
		case k == Original:
			return k
		case kind == "":
			kind = k
		}
	}
	return kind
}

// Named reports whether a track's name says anything of the voice: one of
// codec and channel words only («AC3 5.1») does not.
func Named(name string) bool {
	return slices.ContainsFunc(words(name), func(w string) bool { return !number(w) && !slices.Contains(technical, w) })
}

// onlyKind: the name says a kind and nothing about whose voice it is.
func onlyKind(name string) bool {
	found := false
	for _, w := range words(name) {
		switch {
		case kindWord(w) != "":
			found = true
		case number(w), slices.Contains(technical, w), slices.Contains(neutral, w),
			slices.ContainsFunc(neutralPrefixes, func(p string) bool { return strings.HasPrefix(w, p) }):
		default:
			return false
		}
	}
	return found
}
