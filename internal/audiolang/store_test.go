package audiolang_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/db/dbtest"
)

// Each source keeps its own row: a detected value never overwrites a manual
// one, and clearing the manual one leaves the detected one.
func TestStoreSources(t *testing.T) {
	ctx := context.Background()
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, q := range []string{
		`INSERT INTO items(id, kind, title, added_at) VALUES(1,'movie','Film','2026-01-01T00:00:00Z')`,
		`INSERT INTO files(id, item_id, path, size, mtime) VALUES(1,1,'/x/film.mkv',1,1)`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	put := func(source, lang string) {
		t.Helper()
		if err := audiolang.Put(ctx, d, 1, 1, audiolang.Statement{Source: source, Lang: lang, Layout: "l", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	said := func() (out []string) {
		t.Helper()
		set, err := audiolang.Load(ctx, d, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range set[1] {
			out = append(out, s.Source+" "+s.Lang)
		}
		return out
	}
	put(audiolang.Manual, "eng")
	put(audiolang.Detected, "rus")
	put(audiolang.Detected, "ukr")
	if got := said(); len(got) != 2 || got[0] != "manual eng" || got[1] != "detected ukr" {
		t.Fatal(got)
	}
	if err := audiolang.ClearManual(ctx, d, 1, 1); err != nil {
		t.Fatal(err)
	}
	if got := said(); len(got) != 1 || got[0] != "detected ukr" {
		t.Fatal(got)
	}
}
