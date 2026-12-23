package channels

import (
	"context"
	"testing"
	"time"
)

// A set past setTTL is given out at once while Run makes it again: a tune-in
// or a guide does not wait for the folders of two days of files.
func TestTrackSetServedWhileRemade(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := &Service{Store: f.st, Builder: f.builder()}
	f.movie("Один", 90, itemOpt{})
	c := f.create(Channel{Name: "Канал", Enabled: true})
	// a built schedule asks for its set
	if err := s.BuildChannel(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if !s.setsWanted[c.ID] {
		t.Fatal("the built schedule did not ask for its set")
	}
	old := TrackSet{Audio: []Rendition{{Key: "old"}}}
	s.sets = map[int64]setEntry{c.ID: {set: old, at: time.Now().Add(-2 * setTTL)}}
	s.setsWanted, s.setsRunning = nil, true
	if got := s.TrackSet(context.Background(), c.ID, f.now); got.Audio[0].Key != "old" {
		t.Fatalf("made while asked: %+v", got)
	}
	if !s.setsWanted[c.ID] {
		t.Fatal("the old set was not asked to be made again")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.setsLoop(ctx) }()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		s.tmu.Lock()
		e := s.sets[c.ID]
		s.tmu.Unlock()
		if e.set.Audio[0].Key != "old" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the set was not made again")
		}
	}
	cancel()
	<-done

	// too old to give out: made here
	s.sets[c.ID] = setEntry{set: old, at: time.Now().Add(-2 * setMaxStale)}
	s.setsRunning = true
	if got := s.TrackSet(context.Background(), c.ID, f.now); got.Audio[0].Key == "old" {
		t.Fatal("a set past setMaxStale was given out")
	}
}
