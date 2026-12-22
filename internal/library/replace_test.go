package library

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// replaceFixture makes a scanner with one file row at dir/name holding
// "old"; the row's probe, duration and scan signature are filled in, so a
// test can see them reset.
func replaceFixture(t *testing.T, name string) (*Scanner, int64, string) {
	t.Helper()
	s, mv, _ := newScanner(t)
	src := filepath.Join(mv, name)
	touch(t, src, "old")
	d := s.Repo.db
	res, err := d.Exec(`INSERT INTO items(kind, title) VALUES('movie', 'M')`)
	if err != nil {
		t.Fatal(err)
	}
	item, _ := res.LastInsertId()
	res, err = d.Exec(`INSERT INTO files(item_id, path, size, mtime, probe_json, duration_ms, scan_sig) VALUES(?, ?, 3, 1, '{}', 5000, 'sig')`, item, src)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return s, id, src
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func gone(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("%s exists: %v", p, err)
	}
}

type fileRow struct {
	path       string
	size       int64
	mtime      int64
	probe      sql.NullString
	durationMS sql.NullInt64
	sig        string
}

func rowOf(t *testing.T, d *sql.DB, id int64) fileRow {
	t.Helper()
	var r fileRow
	err := d.QueryRow(`SELECT path, size, mtime, probe_json, duration_ms, scan_sig FROM files WHERE id=?`, id).
		Scan(&r.path, &r.size, &r.mtime, &r.probe, &r.durationMS, &r.sig)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReplaceFileKeepsID(t *testing.T) {
	t.Parallel()
	s, id, src := replaceFixture(t, "Film.mp4")
	out := filepath.Join(filepath.Dir(src), "Film.mkv")
	tmp := filepath.Join(filepath.Dir(src), ".Film.mkv.tmp")
	orig := filepath.Join(filepath.Dir(src), ".Film.mp4.vault-optimized-7")
	touch(t, tmp, "newer!")
	if err := s.ReplaceFile(context.Background(), s.Repo.db, id, src, tmp, out, orig); err != nil {
		t.Fatal(err)
	}
	r := rowOf(t, s.Repo.db, id)
	if r.path != out || r.size != 6 || r.probe.Valid || r.durationMS.Valid || r.sig != "" {
		t.Fatalf("row %+v", r)
	}
	if readFile(t, out) != "newer!" || readFile(t, orig) != "old" {
		t.Fatal("contents swapped wrongly")
	}
	gone(t, src)
	gone(t, tmp)
}

func TestReplaceFileSamePath(t *testing.T) {
	t.Parallel()
	s, id, src := replaceFixture(t, "Film.mkv")
	tmp := filepath.Join(filepath.Dir(src), ".Film.mkv.tmp")
	orig := filepath.Join(filepath.Dir(src), ".Film.mkv.vault-optimized-7")
	touch(t, tmp, "new")
	if err := s.ReplaceFile(context.Background(), s.Repo.db, id, src, tmp, src, orig); err != nil {
		t.Fatal(err)
	}
	if got := rowOf(t, s.Repo.db, id); got.path != src || got.sig != "" || got.probe.Valid {
		t.Fatalf("row %+v", got)
	}
	if readFile(t, src) != "new" || readFile(t, orig) != "old" {
		t.Fatal("contents swapped wrongly")
	}
	gone(t, tmp)
}

func TestReplaceFileChangesExtension(t *testing.T) {
	t.Parallel()
	s, id, src := replaceFixture(t, "Track.flac")
	out := filepath.Join(filepath.Dir(src), "Track.mp3")
	tmp := filepath.Join(filepath.Dir(src), ".Track.mp3.tmp")
	orig := filepath.Join(filepath.Dir(src), ".Track.flac.vault-optimized-3")
	touch(t, tmp, "mp3")
	if err := s.ReplaceFile(context.Background(), s.Repo.db, id, src, tmp, out, orig); err != nil {
		t.Fatal(err)
	}
	if got := rowOf(t, s.Repo.db, id); got.path != out {
		t.Fatalf("row %+v", got)
	}
	if readFile(t, out) != "mp3" || readFile(t, orig) != "old" {
		t.Fatal("contents swapped wrongly")
	}
	gone(t, src)
}

func TestReplaceFileRefusesExistingOut(t *testing.T) {
	t.Parallel()
	s, id, src := replaceFixture(t, "Film.mp4")
	out := filepath.Join(filepath.Dir(src), "Film.mkv")
	tmp := filepath.Join(filepath.Dir(src), ".Film.mkv.tmp")
	orig := filepath.Join(filepath.Dir(src), ".Film.mp4.vault-optimized-7")
	touch(t, out, "sibling")
	touch(t, tmp, "new")
	if err := s.ReplaceFile(context.Background(), s.Repo.db, id, src, tmp, out, orig); err == nil {
		t.Fatal("replaced over an existing file")
	}
	if readFile(t, src) != "old" || readFile(t, out) != "sibling" || readFile(t, tmp) != "new" {
		t.Fatal("something was renamed")
	}
	gone(t, orig)
	if got := rowOf(t, s.Repo.db, id); got.path != src || got.sig != "sig" {
		t.Fatalf("row changed: %+v", got)
	}
}

func TestReplaceFileRequiresOrig(t *testing.T) {
	t.Parallel()
	s, id, src := replaceFixture(t, "Film.mkv")
	tmp := filepath.Join(filepath.Dir(src), ".Film.mkv.tmp")
	touch(t, tmp, "new")
	if err := s.ReplaceFile(context.Background(), s.Repo.db, id, src, tmp, src, ""); err == nil {
		t.Fatal("no orig accepted")
	}
	if readFile(t, src) != "old" || readFile(t, tmp) != "new" {
		t.Fatal("something was renamed")
	}
}

func TestReplaceFileRowMovedRollsBack(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Film.mp4", "Film.mkv"} {
		s, id, src := replaceFixture(t, name)
		dir := filepath.Dir(src)
		out := filepath.Join(dir, "Film.mkv")
		tmp := filepath.Join(dir, ".Film.mkv.tmp")
		orig := filepath.Join(dir, "."+name+".vault-optimized-7")
		touch(t, tmp, "new")
		// the row now points elsewhere: a rename of the file by someone else
		if _, err := s.Repo.db.Exec(`UPDATE files SET path=? WHERE id=?`, filepath.Join(dir, "Other.mp4"), id); err != nil {
			t.Fatal(err)
		}
		err := s.ReplaceFile(context.Background(), s.Repo.db, id, src, tmp, out, orig)
		if !errors.Is(err, ErrFileMoved) {
			t.Fatalf("%s: err %v", name, err)
		}
		if readFile(t, src) != "old" || readFile(t, tmp) != "new" {
			t.Fatalf("%s: not rolled back", name)
		}
		gone(t, orig)
		if name == "Film.mp4" {
			gone(t, out)
		}
	}
}

func TestRestoreFileSamePath(t *testing.T) {
	t.Parallel()
	s, id, src := replaceFixture(t, "Film.mkv")
	tmp := filepath.Join(filepath.Dir(src), ".Film.mkv.tmp")
	orig := filepath.Join(filepath.Dir(src), ".Film.mkv.vault-optimized-7")
	touch(t, tmp, "new")
	ctx := context.Background()
	if err := s.ReplaceFile(ctx, s.Repo.db, id, src, tmp, src, orig); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreFile(ctx, s.Repo.db, id, src, orig, src); err != nil {
		t.Fatal(err)
	}
	if readFile(t, src) != "old" {
		t.Fatal("original not back")
	}
	gone(t, orig)
	gone(t, src+".optimize-revert")
	if got := rowOf(t, s.Repo.db, id); got.path != src || got.sig != "" {
		t.Fatalf("row %+v", got)
	}
}

func TestRestoreFileOtherExt(t *testing.T) {
	t.Parallel()
	s, id, src := replaceFixture(t, "Track.flac")
	dir := filepath.Dir(src)
	out := filepath.Join(dir, "Track.mp3")
	tmp := filepath.Join(dir, ".Track.mp3.tmp")
	orig := filepath.Join(dir, ".Track.flac.vault-optimized-3")
	touch(t, tmp, "mp3")
	ctx := context.Background()
	if err := s.ReplaceFile(ctx, s.Repo.db, id, src, tmp, out, orig); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreFile(ctx, s.Repo.db, id, out, orig, src); err != nil {
		t.Fatal(err)
	}
	if readFile(t, src) != "old" {
		t.Fatal("original not back")
	}
	gone(t, out)
	gone(t, orig)
	gone(t, out+".optimize-revert")
	if got := rowOf(t, s.Repo.db, id); got.path != src {
		t.Fatalf("row %+v", got)
	}
}

func TestRestoreFileRowMovedRollsBack(t *testing.T) {
	t.Parallel()
	s, id, src := replaceFixture(t, "Track.flac")
	dir := filepath.Dir(src)
	out := filepath.Join(dir, "Track.mp3")
	tmp := filepath.Join(dir, ".Track.mp3.tmp")
	orig := filepath.Join(dir, ".Track.flac.vault-optimized-3")
	touch(t, tmp, "mp3")
	ctx := context.Background()
	if err := s.ReplaceFile(ctx, s.Repo.db, id, src, tmp, out, orig); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Repo.db.Exec(`UPDATE files SET path=? WHERE id=?`, filepath.Join(dir, "Other.mp3"), id); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreFile(ctx, s.Repo.db, id, out, orig, src); !errors.Is(err, ErrFileMoved) {
		t.Fatalf("err %v", err)
	}
	if readFile(t, out) != "mp3" || readFile(t, orig) != "old" {
		t.Fatal("not rolled back")
	}
	gone(t, src)
	gone(t, out+".optimize-revert")
}

// A kept original from an earlier swap is never overwritten: the rename
// would replace it silently.
func TestReplaceFileRefusesExistingOrig(t *testing.T) {
	t.Parallel()
	s, id, src := replaceFixture(t, "Film.mkv")
	tmp := filepath.Join(filepath.Dir(src), ".Film.mkv.tmp")
	orig := filepath.Join(filepath.Dir(src), ".Film.mkv.vault-optimized-7")
	touch(t, tmp, "new")
	touch(t, orig, "kept")
	if err := s.ReplaceFile(context.Background(), s.Repo.db, id, src, tmp, src, orig); err == nil {
		t.Fatal("overwrote the kept original")
	}
	if readFile(t, orig) != "kept" || readFile(t, src) != "old" || readFile(t, tmp) != "new" {
		t.Fatal("something was renamed")
	}
	if got := rowOf(t, s.Repo.db, id); got.path != src || got.sig != "sig" {
		t.Fatalf("row changed: %+v", got)
	}
}
