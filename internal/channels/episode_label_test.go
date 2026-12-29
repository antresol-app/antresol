package channels

import (
	"testing"

	"github.com/antresol-app/antresol/internal/i18n"
)

// An episode's number reads as everywhere else in the app, not «S1 E5» in a
// Russian guide.
func TestEpisodeLabelLanguage(t *testing.T) {
	i := Info{Season: 1, Number: 5, Episode: "Pilot"}
	if got := EpisodeLabel(i18n.RU, i); got != "С1, Э5 · Pilot" {
		t.Errorf("ru: %q", got)
	}
	if got := EpisodeLabel(i18n.EN, i); got != "S1, E5 · Pilot" {
		t.Errorf("en: %q", got)
	}
}
