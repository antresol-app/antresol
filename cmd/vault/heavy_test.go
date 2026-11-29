package main

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/optimize"
	"github.com/antresol-app/antresol/internal/progress"
	"github.com/antresol-app/antresol/internal/schedule"
)

// The queue starts with the windows the optimizer had of its own, which the
// optimizer's next save cannot take away any more, and a player's report
// says what plays.
func TestNewHeavyMovesWindowsAndHearsPlayers(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	night := schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{1, 2}, From: "01:00", To: "07:00"}}}
	if err := db.PutJSON(ctx, d, "optimize", map[string]any{"schedule": night}); err != nil {
		t.Fatal(err)
	}
	users, repo, prog := auth.NewStore(d), library.NewRepo(d), progress.New(d)
	admin, err := users.CreateFirstAdmin(ctx, "Papa", "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	var episodes []int64
	for n := 1; n <= 2; n++ {
		id, err := repo.UpsertEpisode(ctx, library.EpisodeInput{SeriesTitle: "Show", Season: 1, Episode: n,
			File: library.FileInput{Path: filepath.Join("/m", "show", string(rune('0'+n))+".mkv"), Size: 1}})
		if err != nil {
			t.Fatal(err)
		}
		episodes = append(episodes, id)
	}

	busy := true
	var started atomic.Int32
	queue, players := newHeavy(ctx, d, func() bool { return busy }, prog, func() { started.Add(1) })
	t.Cleanup(players.Close) // before the database closes

	if got := queue.Window(); !reflect.DeepEqual(got, night) {
		t.Fatalf("window in force %+v, want the optimizer's %+v", got, night)
	}
	st, err := optimize.Load(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := optimize.Save(ctx, d, st); err != nil {
		t.Fatal(err)
	}
	if got, err := heavy.LoadWindow(ctx, d); err != nil || !reflect.DeepEqual(got, night) {
		t.Fatalf("stored window %+v (%v), want %+v", got, err, night)
	}
	if queue.Busy == nil || !queue.Busy() {
		t.Fatal("the queue does not ask whether someone watches")
	}
	if queue.Players != players {
		t.Fatal("the queue does not know what plays")
	}

	if err := prog.PlayedAt(ctx, admin.ID, episodes[0], 1000, 100_000, time.Time{}); err != nil {
		t.Fatal(err)
	}
	// told in the background, once the next episode is known
	for deadline := time.Now().Add(10 * time.Second); started.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if n := started.Load(); n != 1 {
		t.Fatalf("a title newly playing was heard %d times", n)
	}
	if got := queue.Playing(); !slices.Equal(got, episodes) {
		t.Fatalf("playing %v, want the episode and the next one %v", got, episodes)
	}
}

// A database that cannot be read is logged, never fatal: the queue works,
// with no window.
func TestNewHeavyWithoutSettings(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	prog := progress.New(d)
	d.Close()
	queue, players := newHeavy(context.Background(), d, nil, prog, nil)
	if queue == nil || players == nil || prog.OnPlayed == nil {
		t.Fatal("no queue")
	}
	if w := queue.Window(); w.Mode != "now" || len(w.Windows) != 0 {
		t.Fatalf("window %+v, want none", w)
	}
}
