package iptv

import (
	"context"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/channels"
)

// askedNames: the names the categories question would carry now.
func (e *svcEnv) askedNames() []string {
	e.t.Helper()
	todo, _, err := e.svc.aiTodo(context.Background(), map[string]AIInfo{})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, it := range todo {
		out = append(out, it.name)
	}
	return out
}

// adultRows: the channels a viewer sees as adult ones.
func (e *svcEnv) adultRows() map[string]bool {
	e.t.Helper()
	out := map[string]bool{}
	for _, x := range e.visible(channels.Viewer{ID: e.user("adult-rows")}, 0) {
		out[x.Channel.Name] = x.Adult || IsAdult(x.Channel.Name, "")
	}
	return out
}

// A channel one playlist has in an adult group is an adult one; the other
// playlist that lists it elsewhere must not get it asked about, whether the
// adult entry is shown or hidden by its source's preset.
func TestCategorizeSkipsAChannelAdultInOneSource(t *testing.T) {
	for _, preset := range []bool{false, true} {
		e := newSvcEnv(t)
		e.p.put("/a.m3u", "#EXTM3U\n#EXTINF:-1 group-title=\"Взрослые\",Ночной\nhttp://a.example.test/1.m3u8\n")
		e.p.put("/b.m3u", "#EXTM3U\n#EXTINF:-1 group-title=\"Разное\",Ночной\nhttp://b.example.test/1.m3u8\n")
		e.refresh(e.source("A", "/a.m3u", func(s *Source) { s.PresetAdult = preset }).ID)
		e.refresh(e.source("B", "/b.m3u", nil).ID)
		if got := e.askedNames(); len(got) != 0 {
			t.Errorf("preset %v: asked about %v", preset, got)
		}
	}
}

// A hidden variant in a group the admin marked adult makes its channel an
// adult one.
func TestCategorizeSkipsAChannelWithAnAdultVariant(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.p.put("/a.m3u", "#EXTM3U\n#EXTINF:-1 group-title=\"Премиум\",Ночной\nhttp://a.example.test/1.m3u8\n"+
		"#EXTINF:-1 group-title=\"Кино\",Ночной HD\nhttp://a.example.test/2.m3u8\n")
	src := e.source("A", "/a.m3u", func(s *Source) { s.PresetAdult, s.PresetVariants = false, true })
	e.refresh(src.ID)
	yes := true
	if err := e.svc.Store.SetAdultGroup(ctx, src.ID, "Премиум", &yes); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	rows := e.adultRows()
	if len(rows) != 1 {
		t.Fatalf("setup: one merged channel expected: %v", rows)
	}
	for name, adult := range rows {
		if !adult {
			t.Fatalf("setup: %s is not an adult row", name)
		}
	}
	if got := e.askedNames(); len(got) != 0 {
		t.Errorf("asked about %v", got)
	}
}

// The admin moved a channel into an adult group, or renamed it with an
// adult mark: it is not asked about.
func TestCategorizeSkipsAdultByTheAdminsEdits(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.p.put("/a.m3u", "#EXTM3U\n#EXTINF:-1 group-title=\"Разное\",Первый\nhttp://a.example.test/1.m3u8\n"+
		"#EXTINF:-1 group-title=\"Разное\",Второй\nhttp://a.example.test/2.m3u8\n"+
		"#EXTINF:-1 group-title=\"Разное\",Третий\nhttp://a.example.test/3.m3u8\n")
	src := e.source("A", "/a.m3u", nil)
	e.refresh(src.ID)
	for name, d := range map[string]Decision{"Первый": {Group: "Взрослые"}, "Второй": {Name: "Второй 18+"}} {
		if err := e.svc.Store.SetManual(ctx, e.member(src, name).ID, &d); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := e.adultRows(); !rows["Первый"] || !rows["Второй 18+"] || rows["Третий"] {
		t.Fatalf("setup: %v", rows)
	}
	if got := strings.Join(e.askedNames(), ","); got != "Третий" {
		t.Errorf("asked about %q", got)
	}
}

// The variants question leaves out a cluster with an entry the admin made
// adult (by its group, or by moving it into an adult one).
func TestAskVariantsSkipsAdultByTheAdminsWord(t *testing.T) {
	for name, edit := range map[string]func(e *svcEnv, src Source) error{
		"group marked adult": func(e *svcEnv, src Source) error {
			yes := true
			return e.svc.Store.SetAdultGroup(context.Background(), src.ID, "Премиум", &yes)
		},
		"moved to an adult group": func(e *svcEnv, src Source) error {
			return e.svc.Store.SetManual(context.Background(), e.member(src, "Ночной Москва").ID, &Decision{Group: "Взрослые"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSvcEnv(t)
			ctx := context.Background()
			e.p.put("/a.m3u", "#EXTM3U\n#EXTINF:-1 group-title=\"Кино\",Ночной\nhttp://a.example.test/1.m3u8\n"+
				"#EXTINF:-1 group-title=\"Премиум\",Ночной Москва\nhttp://a.example.test/2.m3u8\n"+
				"#EXTINF:-1 group-title=\"Эфир\",Россия 1\nhttp://a.example.test/3.m3u8\n"+
				"#EXTINF:-1 group-title=\"Эфир\",Россия 1 Москва\nhttp://a.example.test/4.m3u8\n")
			src := e.source("A", "/a.m3u", func(s *Source) { s.PresetVariants = true })
			e.refresh(src.ID)
			if err := edit(e, src); err != nil {
				t.Fatal(err)
			}
			vm := &variantModel{}
			l := vm.serve(t)
			e.svc.Model = func(context.Context, channels.Feature, channels.Tier) *channels.LLM { return l }
			e.svc.AskVariants(ctx)
			q := strings.Join(vm.asked, "\n")
			if !strings.Contains(q, "Россия 1") || strings.Contains(q, "Ночной") {
				t.Errorf("asked:\n%s", q)
			}
		})
	}
}
