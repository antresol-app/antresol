package notify

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
)

// flushInstant runs one round of the instant Telegram sender.
func (f *fixture) flushInstant(t *testing.T) {
	t.Helper()
	if err := f.svc.FlushTelegramInstant(f.ctx); err != nil {
		t.Fatal(err)
	}
}

// togetherTG is a Telegram fixture whose server has Watch Together, and an
// adult with a linked chat (77) and no app.
func togetherTG(t *testing.T, lang string) (*fixture, *fakeTG, auth.User) {
	t.Helper()
	f, g := newTGFixture(t)
	f.svc.TogetherOn = func(context.Context) bool { return true }
	u := f.user(t, "Аня", false, false)
	if _, err := f.svc.SetPrefs(f.ctx, u, Prefs{Lang: lang, QuietHours: true}); err != nil {
		t.Fatal(err)
	}
	f.link(t, u, 77, lang)
	g.reset()
	return f, g, u
}

// An invitation goes to the linked chat at once — in the quiet hours too, no
// digest, no hour — with one button that opens the join page; it goes once.
func TestTogetherGoesToTelegramAtOnce(t *testing.T) {
	t.Parallel()
	f, g, u := togetherTG(t, "ru")
	f.clock = time.Date(2026, 11, 2, 23, 0, 0, 0, time.UTC) // quiet hours
	f.inviteAt(t, 42, u.ID, f.clock)
	f.flushInstant(t)
	m := g.messages()
	if len(m) != 1 || m[0].Chat != 77 {
		t.Fatalf("messages: %+v", m)
	}
	if m[0].Text != "Мама зовёт смотреть вместе: Дюна" {
		t.Errorf("text %q", m[0].Text)
	}
	if m[0].Button.Text != "Присоединиться" || m[0].Button.URL != "https://antresol.example/together/42" {
		t.Errorf("button %+v", m[0].Button)
	}
	f.flushInstant(t)
	f.flush(t) // the digest does not tell it again
	f.at(2 * time.Hour)
	f.flush(t)
	if len(g.messages()) != 1 {
		t.Fatalf("sent again: %+v", g.messages())
	}
	if f.tgPending(t, u.ID) != 0 {
		t.Error("the invitation still waits for Telegram")
	}
}

// In English, and without a public address: the text alone, no button.
func TestTogetherTelegramEnglishWithoutAddress(t *testing.T) {
	t.Parallel()
	f, g, u := togetherTG(t, "en")
	f.svc.PublicURL = ""
	f.inviteAt(t, 5, u.ID, f.clock)
	f.flushInstant(t)
	m := g.messages()
	if len(m) != 1 || m[0].Text != "Мама invites you to watch together: Дюна" || m[0].Button.URL != "" {
		t.Fatalf("messages: %+v", m)
	}
}

// A button Telegram refuses (an address it does not take) does not lose the
// invitation: it goes again as text with the link under it.
func TestTogetherTelegramButtonRefused(t *testing.T) {
	t.Parallel()
	f, g, u := togetherTG(t, "en")
	f.svc.PublicURL = "http://192.168.0.10:8080"
	g.failNext("sendMessage", http.StatusBadRequest, `{"ok":false,"error_code":400,"description":"Bad Request: BUTTON_URL_INVALID"}`)
	f.inviteAt(t, 5, u.ID, f.clock)
	f.flushInstant(t)
	m := g.messages()
	if len(m) != 1 || m[0].Button.URL != "" || !strings.HasSuffix(m[0].Text, "\nhttp://192.168.0.10:8080/together/5") {
		t.Fatalf("messages: %+v", m)
	}
}

// An invitation that waited out its time (Telegram unreachable) is let go
// unsent, as push lets it go; an answered one is not sent.
func TestTogetherTelegramExpiresAndAnswered(t *testing.T) {
	t.Parallel()
	f, g, u := togetherTG(t, "ru")
	g.failNext("sendMessage", http.StatusBadGateway, `{"ok":false,"error_code":502,"description":"Bad Gateway"}`)
	f.inviteAt(t, 1, u.ID, f.clock)
	f.flushInstant(t)
	if len(g.messages()) != 0 || f.tgPending(t, u.ID) != 1 {
		t.Fatalf("a failed try: %d sent, %d waiting", len(g.messages()), f.tgPending(t, u.ID))
	}
	f.at(pushTogetherTTL + time.Minute)
	f.flushInstant(t)
	if len(g.messages()) != 0 || f.tgPending(t, u.ID) != 0 {
		t.Fatalf("an old invitation: %d sent, %d waiting", len(g.messages()), f.tgPending(t, u.ID))
	}

	f.inviteAt(t, 2, u.ID, f.clock)
	if err := f.svc.TogetherAnswered(f.ctx, 2, u.ID, f.clock); err != nil {
		t.Fatal(err)
	}
	f.flushInstant(t)
	if len(g.messages()) != 0 || f.tgPending(t, u.ID) != 0 {
		t.Fatalf("an answered invitation: %+v", g.messages())
	}
}

// The topic's switch (the one of «Смотреть вместе», shared with the apps)
// and the Telegram channel's both hold it back; a chat that is not linked
// gets nothing and nothing waits for it.
func TestTogetherTelegramFollowsTheSwitches(t *testing.T) {
	t.Parallel()
	f, g, u := togetherTG(t, "ru")
	if _, err := f.svc.SetPush(f.ctx, u, []PushTopic{{Topic: Together, On: false}}); err != nil {
		t.Fatal(err)
	}
	f.inviteAt(t, 1, u.ID, f.clock)
	f.flushInstant(t)
	if len(g.messages()) != 0 || f.count(t, `SELECT COUNT(*) FROM notify_events`) != 0 {
		t.Fatalf("topic off: %+v", g.messages())
	}
	if _, err := f.svc.SetPush(f.ctx, u, []PushTopic{{Topic: Together, On: true}}); err != nil {
		t.Fatal(err)
	}
	off := false
	if _, err := f.svc.SetChannels(f.ctx, u.ID, nil, &off); err != nil {
		t.Fatal(err)
	}
	f.inviteAt(t, 2, u.ID, f.clock)
	f.flushInstant(t)
	if len(g.messages()) != 0 {
		t.Fatalf("channel off: %+v", g.messages())
	}
	// the topic is among what the profile may switch, and it says Telegram tells it at once
	if !strings.Contains(strings.Join(f.svc.InstantTopics(f.ctx, u), ","), Together) {
		t.Error("Together is not an instant topic")
	}
}

// A kid's request goes to an admin's chat a minute after it was asked (more
// asked meanwhile go together), not in the quiet hours, and not when it was
// answered before; an adult who is no admin never hears it.
func TestRequestPendingGoesToAdminsTelegram(t *testing.T) {
	t.Parallel()
	f, g := newTGFixture(t)
	admin := f.user(t, "Папа", true, false)
	other := f.user(t, "Аня", false, false)
	for _, u := range []auth.User{admin, other} {
		if _, err := f.svc.SetPrefs(f.ctx, u, Prefs{Lang: "ru", QuietHours: true}); err != nil {
			t.Fatal(err)
		}
	}
	f.link(t, admin, 70, "ru")
	f.link(t, other, 71, "ru")
	g.reset()
	ask := func(id int64, title string) {
		t.Helper()
		if err := f.svc.RequestAsked(f.ctx, Request{ID: id, Title: title, Kind: "movie"}); err != nil {
			t.Fatal(err)
		}
	}
	ask(1, "Дюна")
	ask(2, "Мулан")
	f.flushInstant(t)
	if len(g.messages()) != 0 {
		t.Fatalf("sent before it settled: %+v", g.messages())
	}
	f.at(pushSettleFast)
	f.flushInstant(t)
	m := g.messages()
	if len(m) != 1 || m[0].Chat != 70 {
		t.Fatalf("messages: %+v", m)
	}
	if m[0].Text != "Детский запрос\nДюна — ждёт решения\nМулан — ждёт решения" || m[0].Button.Text != "Открыть" ||
		m[0].Button.URL != "https://antresol.example/requests" {
		t.Errorf("message %+v", m[0])
	}
	g.reset()

	f.clock = time.Date(2026, 11, 2, 23, 0, 0, 0, time.UTC)
	ask(3, "Холодное сердце")
	ask(4, "Тачки")
	if err := f.svc.RequestDecided(f.ctx, 4); err != nil {
		t.Fatal(err)
	}
	f.at(time.Hour)
	f.flushInstant(t)
	if len(g.messages()) != 0 {
		t.Fatalf("sent in the quiet hours: %+v", g.messages())
	}
	f.clock = time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	f.flushInstant(t)
	if m := g.messages(); len(m) != 1 || m[0].Text != "Детский запрос\nХолодное сердце — ждёт решения" {
		t.Fatalf("in the morning: %+v", m)
	}
}

// «Состояние сервера» (off by default) goes to an admin's chat once turned on.
func TestServerHealthGoesToAdminsTelegram(t *testing.T) {
	t.Parallel()
	f, g := newTGFixture(t)
	admin := f.user(t, "Папа", true, false)
	if _, err := f.svc.SetPrefs(f.ctx, admin, Prefs{Lang: "en"}); err != nil {
		t.Fatal(err)
	}
	f.link(t, admin, 70, "en")
	g.reset()
	if err := f.svc.ServerProblem(f.ctx, "disk_full", "97"); err != nil {
		t.Fatal(err)
	}
	f.at(pushSettleFast)
	f.flushInstant(t)
	if len(g.messages()) != 0 {
		t.Fatalf("off by default, yet: %+v", g.messages())
	}
	if _, err := f.svc.SetPush(f.ctx, admin, []PushTopic{{Topic: ServerHealth, On: true}}); err != nil {
		t.Fatal(err)
	}
	f.at(24 * time.Hour)
	if err := f.svc.ServerProblem(f.ctx, "disk_full", "97"); err != nil {
		t.Fatal(err)
	}
	f.at(pushSettleFast)
	f.flushInstant(t)
	if m := g.messages(); len(m) != 1 || m[0].Text != "Server\nDisk is 97% full" || m[0].Button.URL != "https://antresol.example/manage" {
		t.Fatalf("messages: %+v", m)
	}
}
