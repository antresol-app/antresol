package voices

import "testing"

func TestSame(t *testing.T) {
	v := func(name, lang, kind string) Voice { return Of(name, lang, kind) }
	for _, c := range []struct {
		habit, other Voice
		want         bool
	}{
		// one studio key
		{v("Кубик в Кубе", "ru", ""), v("kubik³", "ru", ""), true},
		{v("LostFilm", "ru", ""), v("MVO (Lost Film) 5.1", "ru", "multi"), true},
		{v("LostFilm", "ru", ""), v("NewStudio", "ru", ""), false},
		// an unknown studio: the normalised texts
		{v("Сыендук Ё", "ru", ""), v("сыендук-е", "ru", ""), true},
		{v("Сыендук", "ru", ""), v("Сыендук и друзья", "ru", ""), false},
		// two studios named: the whole text
		{v("LostFilm, NewStudio", "ru", ""), v("LostFilm", "ru", ""), false},
		// a name of the kind only: the same kind and language
		{v("Дублированный", "ru", ""), v("Дубляж", "rus", ""), true},
		{v("Дублированный", "ru", ""), v("Red Head Sound", "ru", "dub"), true},
		{v("Дублированный", "ru", ""), v("Dub", "en", ""), false},
		{v("Дублированный", "ru", ""), v("Многоголосый", "ru", ""), false},
		{v("Дубляж", "ru", ""), v("Дубляж", "uk", ""), false},
		{v("Дубляж", "", ""), v("Дубляж", "ru", ""), true},
		{v("Дубляж", "", ""), v("Dub", "ru", ""), false},
		{v("Original", "en", ""), v("Оригинал 5.1", "en", "original"), true},
		// a studio's habit is not found in an unnamed voice of its kind
		{v("LostFilm", "ru", "multi"), v("Многоголосый", "ru", "multi"), false},
		{v("", "ru", "dub"), v("", "ru", "dub"), false},
	} {
		if got := Same(c.habit, c.other); got != c.want {
			t.Errorf("Same(%+v, %+v) = %v", c.habit, c.other, got)
		}
	}
}

func TestOf(t *testing.T) {
	if got := Of("  Профессиональный многоголосый ", "rus", "nonsense"); got != (Voice{"Профессиональный многоголосый", "ru", "multi"}) {
		t.Fatalf("%+v", got)
	}
	if got := Of("LostFilm", "und", "dub"); got != (Voice{"LostFilm", "", "dub"}) {
		t.Fatalf("%+v", got)
	}
}

func TestNamedAndLabel(t *testing.T) {
	for name, want := range map[string]bool{"AC3 5.1": false, "": false, "Stereo": false, "Original": true, "LostFilm": true} {
		if Named(name) != want {
			t.Errorf("Named(%q) = %v", name, !want)
		}
	}
	if got := Label("MVO (кубик³) 5.1"); got != "Кубик в Кубе" {
		t.Fatal(got)
	}
	if got := Label("Сыендук"); got != "Сыендук" {
		t.Fatal(got)
	}
}
