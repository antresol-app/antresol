package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWithin(t *testing.T) {
	for _, c := range []struct {
		base, p string
		want    bool
	}{
		{"/media", "/media", true},
		{"/media", "/media/a", true},
		{"/media", "/media/a/b.mkv", true},
		{"/media", "/media2", false},
		{"/media", "/media2/a", false},
		{"/media", "/", false},
		{"/media", "/other", false},
		{"/media/a", "/media", false},
		{"/", "/", true},
		{"/", "/x", true},
		{"/", "/x/y", true},
		{"a", "a/b", true},
		{"a", "ab", false},
	} {
		if got := Within(c.base, c.p); got != c.want {
			t.Errorf("Within(%q, %q) = %v, want %v", c.base, c.p, got, c.want)
		}
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "a.json")
	if err := WriteFileAtomic(p, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(p, []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "two" {
		t.Fatalf("read %q, %v", b, err)
	}
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v, %v", st, err)
	}
	es, _ := os.ReadDir(filepath.Dir(p))
	if len(es) != 1 {
		t.Fatalf("%d files left beside the result, want 1", len(es))
	}
	// a directory in the way: the rename fails, nothing is left behind
	if err := os.MkdirAll(filepath.Join(dir, "x", "y"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(filepath.Join(dir, "x"), []byte("z"), 0o644); err == nil {
		t.Fatal("replaced a directory")
	}
	if es, _ := os.ReadDir(dir); len(es) != 2 {
		t.Fatalf("%d entries in %s, want sub and x", len(es), dir)
	}
}
