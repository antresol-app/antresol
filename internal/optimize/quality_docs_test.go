package optimize

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestGuideStatesTheFloors: the table in docs/updates.md and
// docs/ru/updates.md has each tier's figures as the code applies them.
func TestGuideStatesTheFloors(t *testing.T) {
	t.Parallel()
	percent := func(v float64) string { return strconv.FormatFloat(100*v, 'f', -1, 64) + "%" }
	round := func(v float64) float64 { f, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 4, 64), 64); return f }
	for page, names := range map[string]map[string]string{
		"../../docs/updates.md":    {"high": "High", "balanced": "Balanced", "compact": "Compact"},
		"../../docs/ru/updates.md": {"high": "Высокое", "balanced": "Сбалансированное", "compact": "Компактное"},
	} {
		b, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		// the Russian page writes 98,5 % with a no-break space
		text := strings.ReplaceAll(string(b), "\u00a0%", "%")
		for tier, f := range floors {
			want := []string{percent(round(f.SSIM)), percent(round(f.SSIM - f.Slack)), percent(round(f.relaxed(f.SSIM, 0)))}
			row := "| **" + names[tier] + "** | " + strings.Join(want, " | ") + " |"
			if strings.Contains(page, "/ru/") {
				row = strings.ReplaceAll(row, ".", ",")
			}
			if !strings.Contains(text, row) {
				t.Errorf("%s has no row %q", page, row)
			}
		}
	}
}
