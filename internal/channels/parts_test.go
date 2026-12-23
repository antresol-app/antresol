package channels

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// A film in two files shown back to back, read from inside its second file
// (the guide from now): that file ends the showing, and the next showing
// starts with the first file again.
func TestRepeatedFilmInPartsFromItsSecondFile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := context.Background()
	m := f.movie("Фильм", 30, itemOpt{})
	f.file(m, 40)
	b := f.builder()
	b.Horizon = 3 * time.Hour
	c := f.create(Channel{Name: "Один фильм", Enabled: true, Rules: Rules{Titles: []int64{m}}})
	start := f.now
	if _, err := b.Build(ctx, c); err != nil {
		t.Fatal(err)
	}
	f.now = start.Add(40 * time.Minute) // in the second file of the first showing
	es, err := f.st.Range(ctx, c.ID, f.now, start.Add(140*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var doc bytes.Buffer
	if err := WriteXMLTV(&doc, Guide{Channels: []Channel{c}, Entries: map[int64][]Entry{c.ID: es},
		Info: map[int64]Info{m: {ItemID: m, Kind: "movie", Title: "Фильм"}}}); err != nil {
		t.Fatal(err)
	}
	// the rest of the first showing, then the second one whole
	for _, want := range []string{
		`start="` + xmltvTime(start.Add(30*time.Minute)) + `" stop="` + xmltvTime(start.Add(70*time.Minute)) + `"`,
		`start="` + xmltvTime(start.Add(70*time.Minute)) + `" stop="` + xmltvTime(start.Add(140*time.Minute)) + `"`,
	} {
		if !strings.Contains(doc.String(), want) {
			t.Fatalf("no programme %s in\n%s", want, doc.String())
		}
	}
	// an edit keeps what is on air to its end, not the next showing
	if err := f.st.CutAfterCurrent(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if es := f.entries(c.ID); len(es) != 2 || !es[1].End.Equal(start.Add(70*time.Minute)) {
		t.Fatalf("after an edit: %+v", es)
	}
}
