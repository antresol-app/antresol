package addons

import (
	"bytes"
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"testing"
	"time"
)

// autoFake is a Manager for AutoUpdate: its addons, pins, the newer
// release of each, and the updates asked for.
type autoFake struct {
	list    []Installed
	pinned  map[string]bool
	checks  map[string]UpdateCheck
	failing map[string]error
	checked []string
	updated []string
}

func (f *autoFake) List(context.Context) ([]Installed, error) { return f.list, nil }
func (f *autoFake) Pinned(id string) bool                     { return f.pinned[id] }
func (f *autoFake) CheckUpdate(_ context.Context, id string, fresh bool) UpdateCheck {
	if fresh {
		panic("an automatic check reuses a recent one")
	}
	f.checked = append(f.checked, id)
	return f.checks[id]
}
func (f *autoFake) Update(_ context.Context, id, version string) (Installed, error) {
	f.updated = append(f.updated, id+"@"+version)
	if err := f.failing[id]; err != nil {
		return Installed{}, err
	}
	return Installed{ID: id, Version: version, Enabled: true}, nil
}

func autoAddon(id string) Installed {
	return Installed{ID: id, Version: "1.0.0", Source: "github.com/a/" + id, Enabled: true}
}

func newAuto(f *autoFake, on bool) (*AutoUpdate, *bytes.Buffer) {
	var buf bytes.Buffer
	return &AutoUpdate{M: f, On: func(context.Context) bool { return on }, Log: log.New(&buf, "", 0)}, &buf
}

func TestAutoUpdate_OffDoesNothing(t *testing.T) {
	f := &autoFake{list: []Installed{autoAddon("a")}, checks: map[string]UpdateCheck{"a": {Version: "1.1.0"}}}
	a, _ := newAuto(f, false)
	if a.Round(context.Background()) {
		t.Fatal("busy with the setting off")
	}
	if len(f.checked)+len(f.updated) != 0 {
		t.Fatalf("checked %v, updated %v", f.checked, f.updated)
	}
}

func TestAutoUpdate_UpdatesNewer(t *testing.T) {
	f := &autoFake{list: []Installed{autoAddon("a"), autoAddon("b")},
		checks: map[string]UpdateCheck{"a": {Version: "1.1.0"}, "b": {}}}
	a, buf := newAuto(f, true)
	var heard []string
	a.Updated = func(_ context.Context, in Installed, from string) {
		heard = append(heard, in.ID+" "+from+"→"+in.Version)
	}
	if a.Round(context.Background()) {
		t.Fatal("busy")
	}
	if !slices.Equal(f.updated, []string{"a@1.1.0"}) {
		t.Fatalf("updated %v", f.updated)
	}
	if !slices.Equal(heard, []string{"a 1.0.0→1.1.0"}) {
		t.Fatalf("heard %v", heard)
	}
	if !strings.Contains(buf.String(), "addons: auto-updated a 1.0.0 → 1.1.0") {
		t.Fatalf("log %q", buf.String())
	}
}

func TestAutoUpdate_Skips(t *testing.T) {
	pinned, local, off, core := autoAddon("pinned"), autoAddon("local"), autoAddon("off"), autoAddon("core")
	local.Source = LocalPrefix + "local"
	off.Enabled = false
	f := &autoFake{list: []Installed{pinned, local, off, core},
		pinned: map[string]bool{"pinned": true},
		checks: map[string]UpdateCheck{
			"pinned": {Version: "2.0.0"}, "local": {Version: "2.0.0"}, "off": {Version: "2.0.0"},
			"core": {NeedsCore: true, Err: errors.New("needs a newer core")},
		}}
	a, _ := newAuto(f, true)
	a.Round(context.Background())
	if !slices.Equal(f.checked, []string{"core"}) || len(f.updated) != 0 {
		t.Fatalf("checked %v, updated %v", f.checked, f.updated)
	}
}

func TestAutoUpdate_PlaybackSkipsRound(t *testing.T) {
	f := &autoFake{list: []Installed{autoAddon("a")}, checks: map[string]UpdateCheck{"a": {Version: "1.1.0"}}}
	a, _ := newAuto(f, true)
	a.Playing = func() bool { return true }
	if !a.Round(context.Background()) {
		t.Fatal("not busy while playing")
	}
	if len(f.updated) != 0 {
		t.Fatalf("updated %v while playing", f.updated)
	}
	a.Playing = func() bool { return false }
	a.Round(context.Background())
	if !slices.Equal(f.updated, []string{"a@1.1.0"}) {
		t.Fatalf("updated %v after playback", f.updated)
	}
}

func TestAutoUpdate_FailedVersionNotRetried(t *testing.T) {
	f := &autoFake{list: []Installed{autoAddon("a")}, checks: map[string]UpdateCheck{"a": {Version: "1.1.0"}},
		failing: map[string]error{"a": errors.New("did not start")}}
	a, buf := newAuto(f, true)
	a.Round(context.Background())
	a.Round(context.Background())
	if !slices.Equal(f.updated, []string{"a@1.1.0"}) {
		t.Fatalf("updated %v", f.updated)
	}
	if n := strings.Count(buf.String(), "auto-update of a"); n != 1 {
		t.Fatalf("failure logged %d times: %q", n, buf.String())
	}
	// a newer release is tried
	f.checks["a"] = UpdateCheck{Version: "1.2.0"}
	a.Round(context.Background())
	if !slices.Equal(f.updated, []string{"a@1.1.0", "a@1.2.0"}) {
		t.Fatalf("updated %v", f.updated)
	}
}

func TestAutoUpdate_RunStopsWithCtx(t *testing.T) {
	f := &autoFake{list: []Installed{autoAddon("a")}, checks: map[string]UpdateCheck{"a": {Version: "1.1.0"}}}
	a, _ := newAuto(f, true)
	a.First, a.Every, a.Jitter = time.Millisecond, time.Hour, time.Millisecond
	got := make(chan string, 1)
	a.Updated = func(_ context.Context, in Installed, _ string) { got <- in.Version }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	select {
	case v := <-got:
		if v != "1.1.0" {
			t.Fatalf("updated to %s", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no round ran")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
}
