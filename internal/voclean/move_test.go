package voclean

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The tracks made in DataDir/audio come to the folder set later: whole, their
// rows with them, the old files gone a pass after.
func TestMoveTracks(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	old := fx.w.oldDir()
	fx.w.Dir = filepath.Join(t.TempDir(), "cleaned")
	for _, d := range []string{old, fx.w.dir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	id := fx.file("film", fx.item("movie", 0, "film", 1, 0, 0), probeOf(stereoVo, stereoOrig))
	name := outName(id, 1)
	fx.exec(`INSERT INTO cleaned_audio(file_id, vo_index, orig_index, studio, lang, title, state, path, file_size, file_mtime, updated_at)
		VALUES(?,1,2,'','rus','','done',?,1000,1700000000,'')`, id, filepath.Join(old, name))
	const orphan, foreign = "999-1.mka", "notes.txt"
	for _, n := range []string{name, orphan, foreign} {
		if err := os.WriteFile(filepath.Join(old, n), []byte("track "+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// what a copy that broke off left behind
	if err := os.WriteFile(filepath.Join(fx.w.dir(), name), []byte("tra"), 0o644); err != nil {
		t.Fatal(err)
	}
	there := func(p string) bool { _, err := os.Stat(p); return err == nil }
	move := func() {
		t.Helper()
		if err := fx.w.move(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	full := false
	fx.w.Disk = func() bool { return !full }
	full = true
	move()
	if !there(filepath.Join(old, orphan)) {
		t.Fatal("moved to a disk that is full or away")
	}
	full = false

	move()
	var path string
	if err := fx.w.DB.QueryRow(`SELECT path FROM cleaned_audio WHERE file_id=?`, id).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(fx.w.dir(), name); path != want {
		t.Fatalf("the row names %q, want %q", path, want)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "track "+name {
		t.Fatalf("the moved track: %q %v", b, err)
	}
	if !there(filepath.Join(old, name)) {
		t.Fatal("the old file is gone at once: a player just told its path would not find it")
	}
	if there(filepath.Join(old, orphan)) || there(filepath.Join(fx.w.dir(), orphan)) {
		t.Fatal("a track no row names was kept")
	}

	move()
	if there(filepath.Join(old, name)) || !there(path) {
		t.Fatal("the next pass must remove the old file, and only it")
	}
	if !there(filepath.Join(old, foreign)) {
		t.Fatal("a file that is not ours was removed")
	}
}

// Between two disks the file is copied.
func TestPlaceCopy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old, path := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.WriteFile(old, []byte("track"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := copyFile(ctx, old, path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "track" {
		t.Fatalf("copied %q", b)
	}
	cancel()
	if err := copyFile(ctx, old, filepath.Join(dir, "c")); err == nil {
		t.Fatal("a copy went on after its end")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("a broken copy left something: %v", entries)
	}
}
