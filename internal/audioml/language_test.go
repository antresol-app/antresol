package audioml

import "testing"

func g(lang string, p float64, probs ...any) Guess {
	out := Guess{Lang: lang, Prob: p, Probs: map[string]float64{lang: p}}
	for i := 0; i < len(probs); i += 2 {
		out.Probs[probs[i].(string)] = probs[i+1].(float64)
	}
	return out
}

func speechless(lang string, p, noSpeech float64) Guess {
	out := g(lang, p)
	out.NoSpeech = noSpeech
	return out
}

func TestDecide(t *testing.T) {
	silent := Guess{Silent: true}
	for name, c := range map[string]struct {
		in   []Guess
		want string // "": unsure
	}{
		"nothing":                           {nil, ""},
		"all silent":                        {[]Guess{silent, silent}, ""},
		"one excerpt is not enough":         {[]Guess{g("eng", 0.99), silent}, ""},
		"agreed":                            {[]Guess{g("eng", 0.99), g("eng", 0.9), g("eng", 0.8)}, "eng"},
		"silence does not count":            {[]Guess{silent, g("fre", 0.9), g("fre", 0.9)}, "fre"},
		"two of three, one weak":            {[]Guess{g("eng", 0.99), g("eng", 0.95), g("ger", 0.4)}, "eng"},
		"a sure dissenter":                  {[]Guess{g("eng", 0.99), g("eng", 0.99), g("jpn", 0.9)}, ""},
		"disagreement":                      {[]Guess{g("eng", 0.9), g("ger", 0.7), g("fre", 0.7)}, ""},
		"all weak":                          {[]Guess{g("eng", 0.4), g("eng", 0.4), g("eng", 0.45)}, ""},
		"weak on average":                   {[]Guess{g("eng", 0.55), g("eng", 0.55), g("ger", 0.6)}, ""},
		"russian":                           {[]Guess{g("rus", 0.99, "ukr", 0.001), g("rus", 0.97), g("rus", 0.95)}, "rus"},
		"ukrainian":                         {[]Guess{g("ukr", 0.99), g("ukr", 0.98, "rus", 0.01), g("ukr", 0.9, "rus", 0.08)}, "ukr"},
		"russian with a ukrainian excerpt":  {[]Guess{g("rus", 0.99), g("rus", 0.99), g("ukr", 0.55, "rus", 0.4)}, ""},
		"russian with a weak other excerpt": {[]Guess{g("rus", 0.99), g("rus", 0.99), g("bul", 0.3, "rus", 0.2)}, ""},
		"leaning towards ukrainian":         {[]Guess{g("rus", 0.99), g("rus", 0.99), g("rus", 0.65, "ukr", 0.3)}, ""},
		"russian not sure enough":           {[]Guess{g("rus", 0.8), g("rus", 0.8), g("rus", 0.8)}, ""},
		"ukrainian against russian":         {[]Guess{g("ukr", 0.9, "rus", 0.05), g("rus", 0.9, "ukr", 0.05)}, ""},
		// no excerpt that is clearly speech: tones and music get a language too
		"not clearly speech":       {[]Guess{speechless("vie", 0.77, 0.5), speechless("vie", 0.77, 0.52)}, ""},
		"one clear excerpt enough": {[]Guess{speechless("rus", 0.99, 0.6), speechless("rus", 0.98, 0.2)}, "rus"},
	} {
		got, ok := Decide(c.in)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%s: %q %v, want %q", name, got, ok, c.want)
		}
	}
}
