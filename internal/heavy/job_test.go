package heavy

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestRecent(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	if at := now.Add(-47 * time.Hour); !Recent(at, now).Equal(at) {
		t.Error("47 h old is recent")
	}
	if got := Recent(now.Add(-FreshFor), now); !got.IsZero() {
		t.Errorf("48 h old: %v", got)
	}
	if got := Recent(time.Time{}, now); !got.IsZero() {
		t.Errorf("no time: %v", got)
	}
}

func TestChanged(t *testing.T) {
	kick := make(chan struct{}, 1)
	changed := Changed(kick, time.Hour)
	if changed() {
		t.Fatal("true with no kick")
	}
	kick <- struct{}{}
	if !changed() {
		t.Fatal("false after a kick")
	}
	if changed() {
		t.Fatal("one kick answered twice")
	}
	passed := Changed(nil, time.Millisecond)
	await(t, "the time to pass", passed)
	if Changed(nil, time.Hour)() {
		t.Fatal("true with a nil channel before its time")
	}

	// the time starts again once it has passed: a worker that keeps one for a
	// whole pass is not told to look again at every poll
	const every = 200 * time.Millisecond
	periodic := Changed(nil, every)
	var asked time.Time
	await(t, "the time to pass", func() bool {
		asked = time.Now()
		return periodic()
	})
	if periodic() && time.Since(asked) < every {
		t.Fatal("true again right after the time passed")
	}
	await(t, "the time to pass again", periodic)
}

func TestFree(t *testing.T) {
	var busy flag
	g := Free(busy.get)
	old := time.Now().Add(-100 * time.Hour)
	for name, c := range map[string]struct {
		j    Job
		want Class
	}{
		"old":                 {Job{Task: Trickplay, Item: 1, Added: old}, Backlog},
		"added now":           {Job{Task: Loudness, Added: time.Now()}, Fresh},
		"asked":               {Job{Task: Voclean, Added: old, Asked: old}, Fresh},
		"whole library, new":  {Job{Task: Optimize, Added: time.Now(), Bulk: true}, Backlog},
		"whole library asked": {Job{Task: Optimize, Asked: time.Now(), Bulk: true}, Backlog},
	} {
		if got, _ := g.Rank(c.j); got != c.want {
			t.Errorf("%s: class %d, want %d", name, got, c.want)
		}
	}
	if w := g.Window(); w.Mode != "now" || w.Windows == nil {
		t.Errorf("window: %+v", w)
	}
	if p := g.Playing(); len(p) != 0 {
		t.Errorf("playing: %v", p)
	}
	busy.set(true)
	// no queue: two at once, whatever their class and whether someone watches
	a, err := g.Acquire(context.Background(), Job{Task: Trickplay, Added: old})
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.Acquire(context.Background(), Job{Task: Loudness, Added: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if a.Class() != Backlog || b.Class() != Fresh || a.Expired() {
		t.Fatalf("classes %d %d, expired %v", a.Class(), b.Class(), a.Expired())
	}
	if !a.Hold() || !b.Hold() {
		t.Fatal("not held while someone watches")
	}
	waited := make(chan error, 1)
	go func() { waited <- a.Wait(context.Background()) }()
	select {
	case err := <-waited:
		t.Fatalf("Wait returned while busy: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	busy.set(false)
	if err := recv(t, "Wait", waited); err != nil || a.Hold() {
		t.Fatalf("after quiet: %v", err)
	}
	busy.set(true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Wait(ctx); err != context.Canceled {
		t.Fatalf("Wait of a cancelled context: %v", err)
	}
	a.Release()
	a.Release()
	if a.Context().Err() == nil || b.Context().Err() != nil {
		t.Fatal("Release ends its own context only")
	}
	g.Pass(Trickplay)()
	if _, err := g.Acquire(ctx, Job{Task: Trickplay}); err != context.Canceled {
		t.Fatalf("Acquire of a cancelled context: %v", err)
	}
	idle, err := Free(nil).Acquire(context.Background(), Job{Task: Trickplay})
	if err != nil || idle.Hold() {
		t.Fatalf("no busy func: held, %v", err)
	}
}

// The command of a held job whose title starts playing ends, and the job's
// next one runs with one thread.
func TestRunStartsAgainWithOneThread(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	b := newBench(t)
	b.s.Players = &Players{}
	j := fresh(Trickplay, time.Hour)
	j.Item = 7
	turn := b.take(j)
	b.busy.set(true)
	cmd := exec.CommandContext(turn.Context(), "sh", "-c", "while :; do :; done", "sh", "-i", "in", "out")
	done := make(chan error, 1)
	go func() { done <- Run(turn, cmd, time.Millisecond, 0) }()
	select {
	case err := <-done:
		t.Fatalf("ended while only held: %v", err)
	case <-time.After(quiet):
	}
	b.s.Players.Touch(7)
	if err := recv(t, "the command to end", done); err == nil {
		t.Fatal("the set-aside command succeeded")
	}
	if cause := context.Cause(turn.Context()); cause != ErrPreempted {
		t.Fatalf("cause %v", cause)
	}
	turn.Release()
	again := b.take(j)
	var out bytes.Buffer
	cmd = exec.CommandContext(again.Context(), "sh", "-c", `echo "$@"`, "sh", "-i", "in", "out")
	cmd.Stdout = &out
	if err := Run(again, cmd, time.Millisecond, 0); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(out.String()), "-filter_threads 1 -threads 1 -i in -threads 1 out"; got != want {
		t.Fatalf("started again with %q, want %q", got, want)
	}
}

// A class-1 job runs ffmpeg with one thread while someone watches; any other
// job, and any job with nobody watching, runs it as it is.
func TestRunUsesOneThreadForTheViewer(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	var watching flag
	s := &Scheduler{Poll: time.Millisecond, Watching: watching.get}
	run := func(j Job) string {
		turn, err := s.Acquire(context.Background(), j)
		if err != nil {
			t.Fatal(err)
		}
		defer turn.Release()
		var out bytes.Buffer
		cmd := exec.CommandContext(turn.Context(), "sh", "-c", `echo "$@"`, "sh", "-i", "in", "out")
		cmd.Stdout = &out
		if err := Run(turn, cmd, time.Millisecond, 0); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}
	if got := run(Job{Task: Trickplay, Added: time.Now()}); got != "-i in out" {
		t.Errorf("fresh: %q", got)
	}
	defer s.Pass(Trickplay)()
	s.RunNow(Trickplay)
	if got := run(Job{Task: Trickplay}); got != "-i in out" {
		t.Errorf("viewer, nobody watching: %q", got)
	}
	watching.set(true)
	if got, want := run(Job{Task: Trickplay}), "-filter_threads 1 -threads 1 -i in -threads 1 out"; got != want {
		t.Errorf("viewer: %q, want %q", got, want)
	}
}
