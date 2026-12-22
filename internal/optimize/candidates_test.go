package optimize

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/db"
)

// fx is a library on disk and in the database.
type fx struct {
	t   *testing.T
	db  *sql.DB
	dir string
}

func newFx(t *testing.T) *fx { return &fx{t: t, db: openDB(t), dir: t.TempDir()} }

func (x *fx) exec(q string, args ...any) int64 {
	x.t.Helper()
	res, err := x.db.Exec(q, args...)
	if err != nil {
		x.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// item inserts an item of the kind under parent (0: none).
func (x *fx) item(kind string, parent int64) int64 {
	var p any
	if parent != 0 {
		p = parent
	}
	return x.exec(`INSERT INTO items(kind, parent_id, title) VALUES(?,?,?)`, kind, p, kind)
}

// file writes a 100-byte file called name and puts it under item.
func (x *fx) file(item int64, name string) (int64, string) {
	x.t.Helper()
	path := filepath.Join(x.dir, name)
	if err := os.WriteFile(path, make([]byte, 100), 0o644); err != nil {
		x.t.Fatal(err)
	}
	return x.exec(`INSERT INTO files(item_id, path, size, mtime) VALUES(?,?,100,1)`, item, path), path
}

// movie is a movie with one file.
func (x *fx) movie(name string) (int64, string) { return x.file(x.item("movie", 0), name) }

func (x *fx) track(item, file, startMs int64) {
	x.exec(`INSERT INTO tracks(item_id, file_id, start_ms) VALUES(?,?,?)`, item, file, startMs)
}

var anyParams = func(kind string) Params {
	return ParamsFor(Settings{Video: VideoRule{HEVC: true, Quality: "balanced"}, Music: MusicRule{MP3: "320"}}, kind)
}

func (x *fx) candidates(c Checker, sc Scope) ([]Candidate, Skipped) {
	x.t.Helper()
	c.DB = x.db
	out, sk, err := c.Candidates(context.Background(), sc, anyParams)
	if err != nil {
		x.t.Fatal(err)
	}
	return out, sk
}

func ids(cs []Candidate) []int64 {
	out := []int64{}
	for _, c := range cs {
		out = append(out, c.FileID)
	}
	return out
}

func TestCandidatesSkipRules(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	ok, _ := x.movie("ok.mkv")
	addon, _ := x.movie("addon.mkv")
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, addon)
	// the old built-in engine's column holds nothing: the addon refs do
	tied, _ := x.movie("tied.mkv")
	x.exec(`UPDATE files SET torrent_infohash='abc' WHERE id=?`, tied)
	_, heldPath := x.movie("held.mkv")
	// a file the library forgot (deleted in the app) is not listed at all
	missing, _ := x.movie("missing.mkv")
	x.exec(`UPDATE files SET missing_since='2026-11-01T00:00:00Z' WHERE id=?`, missing)
	_, gonePath := x.movie("gone.mkv") // in the library, not on the disk
	os.Remove(gonePath)
	_, linked := x.movie("linked.mkv")
	if err := os.Link(linked, filepath.Join(x.dir, "other-name.mkv")); err != nil {
		t.Fatal(err)
	}
	x.movie("film.ts")
	x.movie("Film.M2TS")
	x.movie("repacked.mkv")
	// the Repacker's original of repacked.ts (the .mkv took its place)
	if err := db.PutJSON(context.Background(), x.db, "repack_originals", map[string]string{
		filepath.Join(x.dir, ".repacked.ts.vault-original"): "1",
		// another film's original must not hold ok.mkv
		filepath.Join(x.dir, ".ok2.ts.vault-original"): "1",
	}); err != nil {
		t.Fatal(err)
	}
	tried, triedPath := x.movie("tried.mkv")
	fi, _ := os.Stat(triedPath)
	if err := (Store{DB: x.db}).Skip(context.Background(), tried, Stamp(fi.Size(), fi.ModTime(), anyParams("video")), "conforms"); err != nil {
		t.Fatal(err)
	}

	got, sk := x.candidates(Checker{Held: func(p string) bool { return p == heldPath }}, Scope{Library: true})
	if g := ids(got); len(g) != 2 || g[0] != ok || g[1] != tied {
		t.Errorf("candidates %v, want [%d %d]", g, ok, tied)
	}
	// other-name.mkv, the second name of linked.mkv, has no row of its own
	want := Skipped{"addon": 1, "held": 1, "missing": 1, "hardlink": 1, "transport_stream": 2, "repack_pending": 1, "tried": 1}
	for k, v := range want {
		if sk[k] != v {
			t.Errorf("skipped[%s] = %d, want %d (all: %v)", k, sk[k], v, sk)
		}
	}
	if len(sk) != len(want) {
		t.Errorf("skipped %v, want %v", sk, want)
	}
}

// Check still calls a forgotten file of a queued job missing.
func TestCheckForgottenFileMissing(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	id, _ := x.movie("forgotten.mkv")
	x.exec(`UPDATE files SET missing_since='2026-11-01T00:00:00Z' WHERE id=?`, id)
	_, reason, err := Checker{DB: x.db}.Check(context.Background(), id)
	if err != nil || reason != "missing" {
		t.Fatalf("Check: %q %v", reason, err)
	}
}

func TestCandidatesKindsAndCue(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	ep := x.item("episode", x.item("season", x.item("series", 0)))
	epFile, _ := x.file(ep, "ep.mkv")
	book, _ := x.file(x.item("book", 0), "book.epub")
	plain := x.item("track", x.item("album", 0))
	plainFile, _ := x.file(plain, "song.flac")
	x.track(plain, plainFile, 0)
	album := x.item("album", 0)
	cueFile, _ := x.file(album, "image.flac")
	x.track(x.item("track", album), cueFile, 0)
	x.track(x.item("track", album), cueFile, 180000)

	got, sk := x.candidates(Checker{}, Scope{Library: true})
	if len(sk) != 0 {
		t.Errorf("skipped %v", sk)
	}
	kinds := map[int64]Candidate{}
	for _, c := range got {
		kinds[c.FileID] = c
	}
	if len(got) != 3 || kinds[epFile].Kind != "video" || kinds[plainFile].Kind != "audio" || kinds[cueFile].Kind != "audio" {
		t.Errorf("candidates %+v", got)
	}
	if _, ok := kinds[book]; ok {
		t.Error("a book is a candidate")
	}
	if !kinds[cueFile].CueSplit || kinds[plainFile].CueSplit || kinds[epFile].CueSplit {
		t.Errorf("CueSplit: %+v", kinds)
	}
	if c := kinds[epFile]; c.Size != 100 || c.Title != "episode" || c.Path == "" || c.MTime.IsZero() {
		t.Errorf("disk facts: %+v", c)
	}
}

func TestCandidatesAutoSince(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	a, _ := x.movie("a.mkv")
	b, _ := x.movie("b.mkv")
	c, _ := x.movie("c.mkv")
	got, _ := x.candidates(Checker{}, Scope{Library: true, Auto: true, AutoSince: b})
	if g := ids(got); len(g) != 1 || g[0] != c {
		t.Errorf("after %d: %v, want [%d]", b, g, c)
	}
	got, _ = x.candidates(Checker{}, Scope{Library: true})
	if g := ids(got); len(g) != 3 || g[0] != a {
		t.Errorf("no watermark: %v", g)
	}
	// a watermark without Auto is not looked at
	got, _ = x.candidates(Checker{}, Scope{Library: true, AutoSince: b})
	if g := ids(got); len(g) != 3 {
		t.Errorf("watermark without Auto: %v", g)
	}
	// Auto with watermark 0: every file is after it
	got, _ = x.candidates(Checker{}, Scope{Library: true, Auto: true})
	if g := ids(got); len(g) != 3 {
		t.Errorf("Auto, watermark 0: %v", g)
	}
	// the watermark narrows an explicit scope too
	got, _ = x.candidates(Checker{}, Scope{FileIDs: []int64{a, c}, Auto: true, AutoSince: b})
	if g := ids(got); len(g) != 1 || g[0] != c {
		t.Errorf("file ids after the watermark: %v", g)
	}
}

func TestCandidatesItemExpandsSeries(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	series := x.item("series", 0)
	s1 := x.item("season", series)
	e1 := x.item("episode", s1)
	e2 := x.item("episode", s1)
	f1, _ := x.file(e1, "e1.mkv")
	f2, _ := x.file(e2, "e2.mkv")
	other, _ := x.movie("other.mkv")

	for _, id := range []int64{series, s1} {
		got, _ := x.candidates(Checker{}, Scope{ItemIDs: []int64{id}})
		if g := ids(got); len(g) != 2 || g[0] != f1 || g[1] != f2 {
			t.Errorf("item %d: %v, want [%d %d]", id, g, f1, f2)
		}
	}
	got, _ := x.candidates(Checker{}, Scope{ItemIDs: []int64{e2}, FileIDs: []int64{other}})
	if g := ids(got); len(g) != 2 || g[0] != f2 || g[1] != other {
		t.Errorf("episode and file: %v", g)
	}
	// an album stands for its tracks, a CUE image's included
	album := x.item("album", 0)
	img, _ := x.file(album, "img.flac")
	x.track(x.item("track", album), img, 0)
	got, _ = x.candidates(Checker{}, Scope{ItemIDs: []int64{album}})
	if g := ids(got); len(g) != 1 || g[0] != img {
		t.Errorf("album: %v", g)
	}
	if got, sk := x.candidates(Checker{}, Scope{}); len(got) != 0 || len(sk) != 0 {
		t.Errorf("an empty scope took %v %v", got, sk)
	}
}

func TestCandidatesTriedStampChanges(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	id, path := x.movie("a.mkv")
	fi, _ := os.Stat(path)
	if err := (Store{DB: x.db}).Skip(context.Background(), id, Stamp(fi.Size(), fi.ModTime(), anyParams("video")), "conforms"); err != nil {
		t.Fatal(err)
	}
	if got, sk := x.candidates(Checker{}, Scope{Library: true}); len(got) != 0 || sk["tried"] != 1 {
		t.Fatalf("same stamp: %v %v", got, sk)
	}
	// the rule changed
	c := Checker{DB: x.db}
	other := func(string) Params { return Params{Kind: "video", MaxHeight: 720, HEVC: true, Quality: "balanced"} }
	if got, _, _ := c.Candidates(context.Background(), Scope{Library: true}, other); len(got) != 1 {
		t.Errorf("params changed: %v", got)
	}
	// the file changed
	later := fi.ModTime().Add(time.Hour)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if got, sk := x.candidates(Checker{}, Scope{Library: true}); len(got) != 1 || sk["tried"] != 0 {
		t.Errorf("mtime changed: %v %v", got, sk)
	}
}

func TestCheckSeesNewRef(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	id, path := x.movie("a.mkv")
	held := false
	c := Checker{DB: x.db, Held: func(string) bool { return held }}
	ctx := context.Background()
	cand, reason, err := c.Check(ctx, id)
	if err != nil || reason != "" || cand.FileID != id || cand.Path != path || cand.Size != 100 || cand.Kind != "video" {
		t.Fatalf("eligible: %+v %q %v", cand, reason, err)
	}
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, id)
	if _, reason, _ := c.Check(ctx, id); reason != "addon" {
		t.Errorf("bound to an addon: %q", reason)
	}
	x.exec(`DELETE FROM addon_file_refs`)
	held = true
	if _, reason, _ := c.Check(ctx, id); reason != "held" {
		t.Errorf("held: %q", reason)
	}
	held = false
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, reason, _ := c.Check(ctx, id); reason != "missing" {
		t.Errorf("removed from the disk: %q", reason)
	}
	x.exec(`DELETE FROM files WHERE id=?`, id)
	if _, reason, err := c.Check(ctx, id); reason != "missing" || err != nil {
		t.Errorf("no row: %q %v", reason, err)
	}
}

func TestRepackPending(t *testing.T) {
	t.Parallel()
	m := map[string]string{"/m/.a.ts.vault-original": "1", "/m/.b.c.M2TS.vault-original": "1", "/m/.d.mkv.vault-original": "1"}
	for path, want := range map[string]bool{
		"/m/a.mkv": true, "/m/b.c.mkv": true, "/m/d.mkv": true,
		"/m/b.mkv": false, "/m/a.b.mkv": false, "/x/a.mkv": false, "/m/e.mkv": false,
	} {
		if got := repackPending(path, m); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

func TestCandidatesManualBypassesTried(t *testing.T) {
	t.Parallel()
	x := newFx(t)
	id, path := x.movie("a.mkv")
	fi, _ := os.Stat(path)
	if err := (Store{DB: x.db}).Skip(context.Background(), id, Stamp(fi.Size(), fi.ModTime(), anyParams("video")), "conforms"); err != nil {
		t.Fatal(err)
	}
	if got, sk := x.candidates(Checker{}, Scope{Library: true}); len(got) != 0 || sk["tried"] != 1 {
		t.Fatalf("the full pass: %v %v", got, sk)
	}
	got, sk := x.candidates(Checker{}, Scope{FileIDs: []int64{id}, Manual: true})
	if g := ids(got); len(g) != 1 || g[0] != id || sk["tried"] != 0 {
		t.Errorf("manual: %v %v", g, sk)
	}
	// every other rule still holds for a manual pick
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, id)
	got, sk = x.candidates(Checker{}, Scope{FileIDs: []int64{id}, Manual: true})
	if len(got) != 0 || sk["addon"] != 1 {
		t.Errorf("manual, bound to an addon: %v %v", got, sk)
	}
}
