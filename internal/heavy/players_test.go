package heavy

import (
	"context"
	"errors"
	"slices"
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
	check := func(want ...int64) {
		t.Helper()
		if got := p.Items(); !slices.Equal(got, want) {
			t.Fatalf("playing %v, want %v", got, want)
		}
	}
	check()
	p.Touch(0)
	check()
	p.Touch(1)
	check(1, 2)
	if started != 1 {
		t.Fatalf("OnChange %d times", started)
	}
	c.set(c.now().Add(PlayingFor - time.Second))
	p.Touch(1) // still the same play
	if started != 1 {
		t.Fatalf("OnChange %d times for one play", started)
	}
	fail = true
	p.Touch(1) // a failed look-up keeps what is known
	check(1, 2)
	fail = false

	c.set(c.now().Add(time.Second))
	p.Touch(20) // a film: no next one; the newest first
	check(20, 1, 2)
	c.set(c.now().Add(time.Second))
	p.Touch(2) // the next episode itself starts: listed once
	check(2, 3, 20, 1)
	if started != 3 {
		t.Fatalf("OnChange %d times", started)
	}
	c.set(c.now().Add(PlayingFor - 2*time.Second))
	check(2, 3, 20) // 1 was last heard of PlayingFor ago
	c.set(c.now().Add(2 * time.Second))
	check()
	p.Touch(1)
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

// The playing title is known before its next episode is looked up.
func TestPlayersListsTheTitleWhileLookingUp(t *testing.T) {
	release := make(chan struct{})
	p := &Players{Next: func(context.Context, int64) (int64, bool, error) { <-release; return 2, true, nil }}
	done := make(chan struct{})
	go func() { p.Touch(1); close(done) }()
	await(t, "the title", func() bool { return slices.Equal(p.Items(), []int64{1}) })
	close(release)
	recv(t, "Touch", done)
	if got := p.Items(); !slices.Equal(got, []int64{1, 2}) {
		t.Fatalf("playing %v", got)
	}
}
