package library

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseNFOLockData(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		element string
		want    bool
	}{
		{`<lockdata>true</lockdata>`, true},
		{`<lockdata> True </lockdata>`, true},
		{`<lockdata>false</lockdata>`, false},
		{`<lockdata>yes</lockdata>`, false},
		{``, false},
	} {
		n, ok := ParseNFO([]byte(`<movie><title>Брат</title>` + c.element + `</movie>`))
		if !ok || n.LockData != c.want {
			t.Errorf("%q: lock %v ok %v, want lock %v", c.element, n.LockData, ok, c.want)
		}
	}
	// the mark alone is worth reading
	if n, ok := ParseNFO([]byte(`<movie><lockdata>true</lockdata></movie>`)); !ok || !n.LockData {
		t.Fatalf("only the mark: %+v %v", n, ok)
	}
}

// lockNFO is a movie's .nfo with its own text; lock is the <lockdata>
// element, "" for none.
func lockNFO(lock string) string {
	return `<movie><title>Своё название</title><plot>Своё описание</plot><premiered>2020-03-04</premiered><genre>Домашнее</genre>` +
		lock + `</movie>`
}

const (
	lockedNFO   = `<lockdata>true</lockdata>`
	unlockedNFO = `<lockdata>false</lockdata>`
)

// lockedMovie scans a movie whose .nfo locks it; nfo is that file's path.
func lockedMovie(t *testing.T) (s *Scanner, nfo string) {
	t.Helper()
	s, mv, _ := newScanner(t)
	dir := filepath.Join(mv, "Clip [a1]")
	nfo = filepath.Join(dir, "Clip [a1].nfo")
	touch(t, filepath.Join(dir, "Clip [a1].mp4"), "x")
	touch(t, nfo, lockNFO(lockedNFO))
	touch(t, filepath.Join(dir, "poster.jpg"), "x")
	touch(t, filepath.Join(dir, "fanart.jpg"), "x")
	scanVideoOK(t, s)
	return s, nfo
}

func scanVideoOK(t *testing.T, s *Scanner) ScanStats {
	t.Helper()
	st, err := s.ScanVideo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// onlyItem is the library's single item of the kind.
func onlyItem(t *testing.T, r *Repo, kind string) Item {
	t.Helper()
	items, _, err := r.List(context.Background(), ListQuery{Kind: kind})
	if err != nil || len(items) != 1 {
		t.Fatalf("%s: %+v %v", kind, items, err)
	}
	return items[0]
}

// rewrite replaces the file at path, dated after minutes from now so that the
// next scan sees another signature.
func rewrite(t *testing.T, path, content string, after int) {
	t.Helper()
	touch(t, path, content)
	later := time.Now().Add(time.Duration(after) * time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
}

func TestScanKeepsLockedMovie(t *testing.T) {
	t.Parallel()
	s, nfo := lockedMovie(t)
	dir := filepath.Dir(nfo)
	check := func(when string) {
		t.Helper()
		it := onlyItem(t, s.Repo, KindMovie)
		var meta struct{ Genres []string }
		if err := json.Unmarshal([]byte(it.MetaJSON), &meta); err != nil {
			t.Fatalf("%s: meta %q: %v", when, it.MetaJSON, err)
		}
		if !it.Locked() || it.Title != "Своё название" || it.Overview != "Своё описание" || it.Year != 2020 ||
			!slices.Equal(meta.Genres, []string{"Домашнее"}) {
			t.Fatalf("%s: %+v", when, it)
		}
		if it.Poster != "file:"+filepath.Join(dir, "poster.jpg") || it.Backdrop != "file:"+filepath.Join(dir, "fanart.jpg") {
			t.Fatalf("%s: art %q %q", when, it.Poster, it.Backdrop)
		}
	}
	check("first scan")
	s.Rescan()
	if st := scanVideoOK(t, s); st.Changed != 1 {
		t.Fatalf("rescan: %+v", st)
	}
	check("rescan")
}

func TestScanUnlocksWhenFieldRemoved(t *testing.T) {
	t.Parallel()
	s, nfo := lockedMovie(t)
	step := func(when string, minutes int, content string, locked bool) {
		t.Helper()
		rewrite(t, nfo, content, minutes)
		if st := scanVideoOK(t, s); st.Changed != 1 {
			t.Fatalf("%s: %+v", when, st)
		}
		it := onlyItem(t, s.Repo, KindMovie)
		if it.Locked() != locked || strings.Contains(it.MetaJSON, `"lockdata"`) != locked {
			t.Fatalf("%s: locked %v, want %v, meta %q", when, it.Locked(), locked, it.MetaJSON)
		}
		if it.Title != "Своё название" || it.Overview != "Своё описание" {
			t.Fatalf("%s: text changed: %+v", when, it)
		}
	}
	step("field removed", 1, lockNFO(""), false)
	step("field back", 2, lockNFO(lockedNFO), true)
	step("field false", 3, lockNFO(unlockedNFO), false)
	step("locked again", 4, lockNFO(lockedNFO), true)

	if err := os.Remove(nfo); err != nil {
		t.Fatal(err)
	}
	scanVideoOK(t, s)
	if it := onlyItem(t, s.Repo, KindMovie); it.Locked() {
		t.Fatalf("the .nfo is gone, still locked: %q", it.MetaJSON)
	}
}

// An .nfo that says nothing now (an editor is rewriting it, or it cannot be
// read) leaves the mark.
func TestScanKeepsLockWhenNfoEmpty(t *testing.T) {
	t.Parallel()
	s, nfo := lockedMovie(t)
	for i, c := range []struct{ name, content string }{
		{"empty", ""},
		{"whitespace", " \r\n\t\n"},
		{"over the read limit", strings.Repeat("x", nfoLimit+1)},
	} {
		rewrite(t, nfo, c.content, i+1)
		if st := scanVideoOK(t, s); st.Changed != 1 {
			t.Fatalf("%s: %+v", c.name, st)
		}
		if it := onlyItem(t, s.Repo, KindMovie); !it.Locked() {
			t.Fatalf("%s: unlocked: %q", c.name, it.MetaJSON)
		}
	}
}

func TestScanIgnoresLockOutsideMovies(t *testing.T) {
	t.Parallel()
	s, _, sr := newScanner(t)
	dir := filepath.Join(sr, "Show", "Season 1")
	touch(t, filepath.Join(sr, "Show", "tvshow.nfo"), `<tvshow><title>Show</title><genre>Drama</genre><lockdata>true</lockdata></tvshow>`)
	touch(t, filepath.Join(dir, "Show.S01E01.mkv"), "x")
	touch(t, filepath.Join(dir, "Show.S01E01.nfo"),
		`<episodedetails><title>Pilot</title><season>1</season><episode>1</episode><lockdata>true</lockdata></episodedetails>`)
	scanVideoOK(t, s)
	for _, kind := range []string{KindSeries, KindEpisode} {
		it := onlyItem(t, s.Repo, kind)
		if it.Locked() || strings.Contains(it.MetaJSON, `"lockdata"`) {
			t.Fatalf("%s is locked: %q", kind, it.MetaJSON)
		}
	}
	// the mark counts for movies only, whatever meta_json holds
	if (Item{Kind: KindSeries, MetaJSON: `{"lockdata":true}`}).Locked() {
		t.Fatal("a series reports locked")
	}
}

// The mark does not make a tvshow.nfo count: one without a title, TMDB id or
// episode says nothing about its series.
func TestScanIgnoresTitlelessLockedShowNFO(t *testing.T) {
	t.Parallel()
	s, _, sr := newScanner(t)
	touch(t, filepath.Join(sr, "Show", "tvshow.nfo"), `<tvshow><plot>About</plot><genre>Drama</genre><lockdata>true</lockdata></tvshow>`)
	touch(t, filepath.Join(sr, "Show", "Season 1", "Show.S01E01.mkv"), "x")
	scanVideoOK(t, s)
	it := onlyItem(t, s.Repo, KindSeries)
	if it.Overview != "" || strings.Contains(it.MetaJSON, "Drama") {
		t.Fatalf("the nfo was applied: overview %q meta %q", it.Overview, it.MetaJSON)
	}
}

// A mark the database does not have yet is read by the full scan (the one
// every start makes), not by a scan of what changed.
func TestExistingLockDataPickedUpByFullScanOnly(t *testing.T) {
	t.Parallel()
	s, _ := lockedMovie(t)
	if _, err := s.Repo.db.Exec(`UPDATE items SET meta_json=json_remove(meta_json,'$.lockdata')`); err != nil {
		t.Fatal(err)
	}
	if st := scanVideoOK(t, s); st.Changed != 0 {
		t.Fatalf("plain scan: %+v", st)
	}
	if onlyItem(t, s.Repo, KindMovie).Locked() {
		t.Fatal("a plain scan read an unchanged movie")
	}
	s.Rescan()
	scanVideoOK(t, s)
	if it := onlyItem(t, s.Repo, KindMovie); !it.Locked() {
		t.Fatalf("not locked after the full scan: %q", it.MetaJSON)
	}
}

func TestSetMetadataLeavesLockedItem(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	ctx := context.Background()
	yes, no := true, false
	in := MovieInput{Title: "Clip", File: FileInput{Path: "/m/clip.mp4", Size: 1}, Lock: &yes}
	id, err := r.UpsertMovie(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	item := func() Item {
		t.Helper()
		it, err := r.Item(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	before := item()
	m := Metadata{Title: "X", Overview: "Y", MetaJSON: "{}"}
	if err := r.SetMetadata(ctx, id, m); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked item: %v", err)
	}
	if after := item(); after != before {
		t.Fatalf("locked item changed: %+v -> %+v", before, after)
	}
	if found, err := r.Search(ctx, "X", 5); err != nil || len(found) != 0 {
		t.Fatalf("the refused title is searchable: %+v %v", found, err)
	}

	in.Lock = nil // keeps the stored mark
	if _, err := r.UpsertMovie(ctx, in); err != nil {
		t.Fatal(err)
	}
	if it := item(); !it.Locked() {
		t.Fatalf("nil cleared the mark: %q", it.MetaJSON)
	}

	in.Lock = &no
	if _, err := r.UpsertMovie(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := r.SetMetadata(ctx, id, m); err != nil {
		t.Fatalf("unlocked item: %v", err)
	}
	if it := item(); it.Title != "X" || it.Overview != "Y" {
		t.Fatalf("unlocked item not written: %+v", it)
	}
	if err := r.SetMetadata(ctx, id+1, m); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such item: %v", err)
	}
}
