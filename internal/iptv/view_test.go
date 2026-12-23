package iptv

import (
	"context"
	"testing"

	"github.com/antresol-app/antresol/internal/channels"
)

// The view is built once and kept until something says it changed, or
// viewTTL; it holds no opened stream address.
func TestVisibleKeptUntilChanged(t *testing.T) {
	t.Parallel()
	e := newSvcEnv(t)
	ctx := context.Background()
	e.p.put("/a.m3u", "#EXTM3U\n#EXTINF:-1,Первый\nhttp://a.example.test/1.m3u8\n#EXTINF:-1,Второй\nhttp://a.example.test/2.m3u8\n")
	src := e.source("A", "/a.m3u", nil)
	e.refresh(src.ID)
	v := channels.Viewer{ID: e.user("v")}
	names := func() (out map[string]ExtChannel) {
		out = map[string]ExtChannel{}
		for _, x := range e.visible(v, 0) {
			out[x.Channel.Name] = x
		}
		return out
	}
	first := names()
	if len(first) != 2 || first["Первый"].Streams[0].URL != "http://a.example.test/1.m3u8" {
		t.Fatalf("view: %+v", first)
	}
	for _, x := range e.svc.views.m {
		for _, c := range x.chans {
			if c.Streams[0].URL != "" {
				t.Fatalf("an opened address is kept: %+v", c.Streams)
			}
		}
	}
	// the answer is the caller's
	first["Первый"].Streams[0].URL = "spoilt"
	if got := names()["Первый"].Streams[0].URL; got != "http://a.example.test/1.m3u8" {
		t.Fatalf("the kept view was written: %q", got)
	}

	// nobody told of it: kept until viewTTL
	if _, err := e.svc.Store.DB.ExecContext(ctx, `UPDATE channels SET name='Третий' WHERE name='Второй'`); err != nil {
		t.Fatal(err)
	}
	if got := names(); got["Второй"].ChannelID == 0 {
		t.Fatalf("built again for the same question: %v", got)
	}
	e.now = e.now.Add(viewTTL)
	got := names()
	if got["Третий"].ChannelID == 0 {
		t.Fatalf("kept past viewTTL: %v", got)
	}

	// a change through the store shows at once
	m := e.member(src, "Первый")
	no := false
	if err := e.svc.Store.SetDecided(ctx, map[int64]Decision{m.ID: {Shown: &no, Why: WhyManual}}); err != nil {
		t.Fatal(err)
	}
	if got := names(); len(got) != 1 {
		t.Fatalf("hidden entry still there: %v", got)
	}
	// and a set saved or changed
	set, err := e.svc.Store.SaveSet(ctx, Set{Name: "S", Sources: []int64{src.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(e.visible(v, set.ID)); n != 1 {
		t.Fatalf("set: %d", n)
	}
	set.HiddenChannels = []int64{got["Третий"].ChannelID}
	if _, err := e.svc.Store.SaveSet(ctx, set); err != nil {
		t.Fatal(err)
	}
	if n := len(e.visible(v, set.ID)); n != 0 {
		t.Fatalf("set after a change: %d", n)
	}
}
