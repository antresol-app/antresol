package tracking

import (
	"context"
	"testing"
	"time"
)

func TestPruneDropsOnlyUnneededSources(t *testing.T) {
	sk := &fakeSkeleton{status: "ended", eps: []Episode{{Season: 1, Number: 1}}}
	ext := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 1, Ref: "a"}}}
	s, n, _ := newService(t, sk, ext)
	ctx := context.Background()
	now := tnow
	s.Now = func() time.Time { return now }
	title := func(tmdbID int64) Title {
		ti, err := s.Store.EnsureTitle(ctx, "series", tmdbID, "Show", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Refresh(ctx, ti.ID); err != nil {
			t.Fatal(err)
		}
		return ti
	}
	idle, marked, extra, owned := title(1), title(2), title(3), title(4)
	u := addUser(t, s.Store, "one")
	if err := s.Store.SetMark(ctx, Mark{UserID: u, TitleID: marked.ID, State: Watching}); err != nil {
		t.Fatal(err)
	}
	s.Store.ExtraTracked = func(context.Context) ([]int64, error) { return []int64{extra.ID}, nil }
	if _, err := s.Store.DB.Exec(`INSERT INTO items(kind, title, tmdb_id) VALUES('series', 'Show', 4)`); err != nil {
		t.Fatal(err)
	}
	left := func(ti Title) int {
		src, err := s.Store.Sources(ctx, ti.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(src)
	}

	now = tnow.Add(13 * 24 * time.Hour)
	s.prune(ctx)
	if left(idle) != 1 {
		t.Fatal("pruned before two weeks")
	}
	now = tnow.Add(15 * 24 * time.Hour)
	s.prune(ctx)
	if left(idle) != 0 || left(marked) != 1 || left(extra) != 1 || left(owned) != 1 {
		t.Fatalf("left: idle %d marked %d extra %d owned %d", left(idle), left(marked), left(extra), left(owned))
	}
	if kinds, _ := s.Store.ScannedKinds(ctx, idle.ID); len(kinds) != 0 {
		t.Fatalf("scans kept: %v", kinds)
	}
	if got, _, _ := s.Store.TitleByID(ctx, idle.ID); !got.Refreshed.IsZero() {
		t.Fatalf("still reads as refreshed: %v", got.Refreshed)
	}

	// opened and followed again: the sources are back and nobody is told
	if err := s.Store.SetMark(ctx, Mark{UserID: u, TitleID: idle.ID, State: Watching}); err != nil {
		t.Fatal(err)
	}
	if err := s.Refresh(ctx, idle.ID); err != nil {
		t.Fatal(err)
	}
	if left(idle) != 1 || len(n.got) != 0 {
		t.Fatalf("sources %d, letters %+v", left(idle), n.got)
	}
}
