package runkit

import (
	"context"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/i18n"
)

// A warning is kept in the report in the words of the version that moved the
// library: an English viewer reads an old one in English too.
func TestLocalizeOldKindName(t *testing.T) {
	got := LocalizeLines(i18n.WithLanguage(context.Background(), i18n.EN),
		[]Line{{Reason: "Jellyfin: не переносятся 2 отметки (исполнители)"}})
	if want := "(artists)"; len(got) != 1 || !strings.Contains(got[0].Reason, want) {
		t.Fatalf("%+v", got)
	}
}
