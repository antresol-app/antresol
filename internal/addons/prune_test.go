package addons

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStartAllClearsInterruptedInstalls(t *testing.T) {
	m, dev := newManager(t)
	ctx := context.Background()
	writeLocal(t, dev, "hello", "1.0.0", "ok", false)
	if _, err := m.Install(ctx, "local:hello", ""); err != nil {
		t.Fatal(err)
	}
	m.Sup.Stop("hello")
	left := func(id string, keep ...string) {
		t.Helper()
		ents, err := os.ReadDir(filepath.Join(m.Sup.Dir, id))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range ents {
			got = append(got, e.Name())
		}
		if !slices.Equal(got, keep) {
			t.Fatalf("%s: %v, want %v", id, got, keep)
		}
	}
	// an update cut short, and a first install that never got its row
	for _, p := range []string{"hello/.dl-1", "hello/1.1.0.tmp/x", "hello/1.2.0/x", "hello/notes", "fresh/.dl-2", "fresh/2.0.0/x", "fresh/data/x"} {
		p = filepath.Join(m.Sup.Dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m.StartAll(ctx)
	t.Cleanup(func() { m.Sup.Stop("hello") })
	left("hello", "1.0.0", "data", "notes")
	left("fresh", "data")
}
