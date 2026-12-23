package library

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type enrichFunc func(context.Context) error

func (f enrichFunc) EnrichPending(ctx context.Context) error { return f(ctx) }

// OnChanged tells of a run that changed rows, once, and of no other: not a
// quiet one, not a manual scan that reads everything and finds it the same.
func TestJobsOnChangedOnlyWhenRowsChanged(t *testing.T) {
	t.Parallel()
	s, mv, _ := newScanner(t)
	film := filepath.Join(mv, "Брат (1997)", "Брат (1997).mkv")
	touch(t, film, "x")
	var told atomic.Int32
	j := &Jobs{Scanner: s, ChangeEvery: time.Hour, OnChanged: func() { told.Add(1) }}
	ctx := context.Background()
	run := func(want int32, what string) {
		t.Helper()
		j.RunOnce(ctx)
		if got := told.Load(); got != want {
			t.Fatalf("%s: told %d times, want %d", what, got, want)
		}
	}
	run(1, "a new film")
	run(1, "nothing new")
	j.TriggerFull()
	run(1, "a manual scan of the same files")
	if err := os.Remove(film); err != nil {
		t.Fatal(err)
	}
	run(2, "a removed film")
}

// A long enrichment is told of while it runs, not only at its end.
func TestJobsOnChangedDuringALongRun(t *testing.T) {
	t.Parallel()
	s, mv, _ := newScanner(t)
	touch(t, filepath.Join(mv, "Брат (1997)", "Брат (1997).mkv"), "x")
	told := make(chan struct{}, 100)
	var during bool
	j := &Jobs{Scanner: s, ChangeEvery: time.Millisecond, OnChanged: func() { told <- struct{}{} }}
	j.Enrichers = []Enricher{enrichFunc(func(ctx context.Context) error {
		select {
		case <-told:
			during = true
		case <-time.After(10 * time.Second):
		}
		return nil
	})}
	j.RunOnce(context.Background())
	if !during {
		t.Fatal("the scanned film was not told of while the enricher ran")
	}
}

// What the slow enrichers write after the scan's run is told too, one call
// for a batch of titles.
func TestJobsOnChangedAfterSlowEnrichers(t *testing.T) {
	t.Parallel()
	s, mv, _ := newScanner(t)
	for _, n := range []string{"Брат (1997)", "Брат 2 (2000)"} {
		touch(t, filepath.Join(mv, n, n+".mkv"), "x")
	}
	told := make(chan struct{}, 100)
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	var once atomic.Bool
	j := &Jobs{Scanner: s, Interval: time.Hour, ChangeEvery: time.Hour, OnChanged: func() { told <- struct{}{} }}
	j.SlowEnrichers = []Enricher{enrichFunc(func(ctx context.Context) error {
		if !once.CompareAndSwap(false, true) {
			return nil
		}
		<-release
		items, _, err := s.Repo.List(ctx, ListQuery{})
		if err != nil {
			return err
		}
		for _, it := range items {
			if err := s.Repo.SetMetadata(ctx, it.ID, Metadata{Overview: "О братьях"}); err != nil {
				return err
			}
		}
		return nil
	})}
	done := make(chan struct{})
	go func() { j.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	wait := func(what string) {
		t.Helper()
		select {
		case <-told:
		case <-time.After(10 * time.Second):
			t.Fatal("not told of " + what)
		}
	}
	wait("the scan")
	close(release)
	wait("the enrichment")
	if len(told) != 0 {
		t.Fatalf("told %d times more", len(told))
	}
}
