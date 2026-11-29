package db

import (
	"path/filepath"
	"testing"
	"time"
)

// A file row knows when it came into the library; a rescan of the same path
// keeps that time.
func TestFilesAddedAt(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	added := func(path string) string {
		t.Helper()
		var at string
		if err := d.QueryRow(`SELECT COALESCE(added_at,'') FROM files WHERE path=?`, path).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	exec(`INSERT INTO items (id, kind, title) VALUES (1, 'movie', 'Film')`)
	const upsert = `INSERT INTO files(item_id,path,size) VALUES(1,?,?) ON CONFLICT(path) DO UPDATE SET size=excluded.size`
	began := time.Now().Add(-time.Second)
	exec(upsert, "/m/a.mkv", 1)
	at, err := time.Parse(time.RFC3339, added("/m/a.mkv"))
	if err != nil || at.Before(began.Truncate(time.Second)) || at.After(time.Now().Add(time.Second)) {
		t.Fatalf("added_at %q (%v), want now", added("/m/a.mkv"), err)
	}
	exec(`UPDATE files SET added_at='2020-01-01T00:00:00Z'`)
	exec(upsert, "/m/a.mkv", 2)
	if got := added("/m/a.mkv"); got != "2020-01-01T00:00:00Z" {
		t.Fatalf("after an upsert of the same path: %q", got)
	}
	exec(`INSERT INTO files(item_id,path,added_at) VALUES(1,'/m/b.mkv','2021-05-05T05:05:05Z')`)
	if got := added("/m/b.mkv"); got != "2021-05-05T05:05:05Z" {
		t.Fatalf("a given time: %q", got)
	}
}
