package natsort

import (
	"slices"
	"testing"
)

func TestNatsort(t *testing.T) {
	s := []string{"10.mp3", "2.mp3", "1.mp3"}
	Sort(s)
	if !slices.Equal(s, []string{"1.mp3", "2.mp3", "10.mp3"}) {
		t.Fatalf("sort %v", s)
	}
	for _, c := range [][2]string{
		{"v2", "v10"},
		{"Глава 9", "Глава 10"},
		{"CD1/10", "CD2/1"},
		{"track 02", "Track 3"},
		{"ёж 1", "Еж 2"},
		{"a", "ab"},
	} {
		if !Less(c[0], c[1]) || Less(c[1], c[0]) {
			t.Fatalf("%q < %q expected", c[0], c[1])
		}
	}
	if Less("x", "x") {
		t.Fatal("x < x")
	}
}

// Compare is Less in three ways: the sign agrees with Less for every pair,
// and only equal strings give 0 (a name differing in case or ё alone is still
// ordered, so a sort by it is total).
func TestCompareAgreesWithLess(t *testing.T) {
	names := []string{"1", "01", "2", "10", "a", "A", "ё", "е", "Ёж 2", "еж 10", "Серия 2", "Серия 10", ""}
	for _, a := range names {
		for _, b := range names {
			c := Compare(a, b)
			switch {
			case a == b && c != 0:
				t.Fatalf("Compare(%q, %q) = %d", a, b, c)
			case a != b && c == 0:
				t.Fatalf("Compare(%q, %q) = 0 for different names", a, b)
			case (c < 0) != Less(a, b):
				t.Fatalf("Compare(%q, %q) = %d but Less = %v", a, b, c, Less(a, b))
			case c < -1 || c > 1:
				t.Fatalf("Compare(%q, %q) = %d: not -1, 0 or 1", a, b, c)
			}
		}
	}
}
