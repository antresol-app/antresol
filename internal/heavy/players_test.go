package heavy

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestPlayersExpireAndNextEpisode(t *testing.T) {
	c := &clock{t: local(2, 12, 0)}
	started := 0
	fail := false
	p := &Players{Now: c.now, OnChange: func() { started++ }}
	p.Next = func(ctx context.Context, id int64) (int64, bool, error) {
		if end, ok := ctx.Deadline(); !ok || time.Until(end) > 5*time.Second {
			t.Errorf("the look-up of the next episode has no 5 s limit: %v %v", end, ok)
		}
		if fail {
			return 0, false, errors.New("database is locked")
		}
		return id + 1, id < 10, nil
	}
	// the look-up and the news of a start come in the background
	touch := func(id int64) {
		p.Touch(id)
		p.looks.Wait()
	}
	check := func(want ...int64) {
		t.Helper()
		if got := p.Items(); !slices.Equal(got, want) {
			t.Fatalf("playing %v, want %v", got, want)
		}
	}
	check()
	touch(0)
	check()
	touch(1)
	check(1, 2)
	if started != 1 {
		t.Fatalf("OnChange %d times", started)
	}
	c.set(c.now().Add(PlayingFor - time.Second))
	touch(1) // still the same play
	if started != 1 {
		t.Fatalf("OnChange %d times for one play", started)
	}
	fail = true
	touch(1) // a failed look-up keeps what is known
	check(1, 2)
	fail = false

	c.set(c.now().Add(time.Second))
	touch(20) // a film: no next one; the newest first
	check(20, 1, 2)
	c.set(c.now().Add(time.Second))
	touch(2) // the next episode itself starts: listed once
	check(2, 3, 20, 1)
	if started != 3 {
		t.Fatalf("OnChange %d times", started)
	}
	c.set(c.now().Add(PlayingFor - 2*time.Second))
	check(2, 3, 20) // 1 was last heard of PlayingFor ago
	c.set(c.now().Add(2 * time.Second))
	check()
	touch(1)
	if started != 4 {
		t.Fatalf("OnChange %d times after a new start", started)
	}

	// a Players with nothing to ask and nobody to tell
	var bare Players
	bare.Touch(5)
	if got := bare.Items(); !slices.Equal(got, []int64{5}) {
		t.Fatalf("playing %v", got)
	}
}

// A play or a progress report does not wait for the look-up of the episode
// after the title. The title is listed at once; whoever listens hears of it
// once the next one is known too.
func TestTouchDoesNotWaitForTheLookUp(t *testing.T) {
	release := make(chan struct{})
	var heard atomic.Int32
	p := &Players{Next: func(context.Context, int64) (int64, bool, error) { <-release; return 2, true, nil }}
	p.OnChange = func() {
		if got := p.Items(); !slices.Equal(got, []int64{1, 2}) {
			t.Errorf("told while playing %v", got)
		}
		heard.Add(1)
	}
	done := make(chan struct{})
	go func() { p.Touch(1); close(done) }()
	recv(t, "Touch", done)
	if got := p.Items(); !slices.Equal(got, []int64{1}) {
		t.Fatalf("playing %v", got)
	}
	if n := heard.Load(); n != 0 {
		t.Fatalf("told %d times before the next episode was known", n)
	}
	close(release)
	await(t, "the news", func() bool { return heard.Load() == 1 })
}

// Close ends the look-ups under way and waits for them (the database closes
// after it); nothing is looked up or told from then on.
func TestPlayersClose(t *testing.T) {
	var asked, heard atomic.Int32
	var returned atomic.Bool
	looking := make(chan struct{}, 2)
	p := &Players{
		Next: func(ctx context.Context, id int64) (int64, bool, error) {
			asked.Add(1)
			looking <- struct{}{}
			<-ctx.Done()
			time.Sleep(quiet)
			returned.Store(true)
			return 0, false, ctx.Err()
		},
		OnChange: func() { heard.Add(1) },
	}
	p.Touch(1)
	recv(t, "the look-up", looking)
	closed := make(chan struct{})
	go func() { p.Close(); close(closed) }()
	recv(t, "Close", closed)
	if !returned.Load() {
		t.Fatal("Close did not wait for the look-up")
	}
	p.Touch(2) // a request cut off by the shutdown
	p.Close()
	if a, h := asked.Load(), heard.Load(); a != 1 || h != 0 {
		t.Fatalf("after Close: %d look-ups, told %d times", a, h)
	}
	var never Players
	never.Close()
	never.Touch(3)
}
