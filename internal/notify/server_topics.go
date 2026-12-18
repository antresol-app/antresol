package notify

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/disk"
	"github.com/antresol-app/antresol/internal/i18n"
)

// Two topics are the admins' own and are told by push and, at once, in a
// linked Telegram chat (telegram_instant.go): a kid's request waiting for an
// answer, and trouble with the server (a disk that fills up, an addon that
// has stopped working). They are not among AllTopics, so no letter and no
// digest carries them: an event of these topics is done for mail when it is
// queued. Their switches are the push ones, for Telegram too. A kid, and an adult who is
// no admin, never hear them. RequestPending is on for push by default,
// ServerHealth off (pushDefault).
const (
	RequestPending = "request_pending"
	ServerHealth   = "server_health"
)

func init() {
	headings[RequestPending] = func(l string) string { return i18n.TL(l, "Запросы детей") }
	headings[ServerHealth] = func(l string) string { return i18n.TL(l, "Состояние сервера") }
	pushRenderers[RequestPending] = pushRequestPending
	pushRenderers[ServerHealth] = pushServerHealth
}

// pushOnly: topic is an admins' own (push and Telegram at once, never a letter).
func pushOnly(topic string) bool { return pushAdminOnly[topic] }

// hearsPushOnly: u may hear the topics of pushOnly.
func hearsPushOnly(u auth.User) bool { return u.IsAdmin && !u.IsKid }

// RequestPendingKey is the key of the events that tell the admins of the
// kids' request id (RequestDecided ends them).
func RequestPendingKey(id int64) string { return "reqp:" + strconv.FormatInt(id, 10) }

// RequestAsked tells the admins that have an app (and the topic on) that a
// kid asked for r.
func (s *Service) RequestAsked(ctx context.Context, r Request) error {
	if s == nil {
		return nil
	}
	return s.EnqueueAdmins(ctx, Event{Topic: RequestPending, Key: RequestPendingKey(r.ID),
		Data: Data{Title: r.Title, Year: r.Year, Kind: libraryKind(r.Kind), Path: "/requests", RequestID: r.ID}})
}

// RequestDecided is the answer to the kids' request id (approved or
// declined, by anyone): it is no longer news for any admin, and a message
// about it that has not gone yet is not sent.
func (s *Service) RequestDecided(ctx context.Context, id int64) error {
	return s.SeenKeyAll(ctx, RequestPendingKey(id))
}

// pushRequestPending: «Детский запрос» and what is asked for; the app's
// buttons answer the request by its id.
func pushRequestPending(lang string, evs []stored) PushMessage {
	m := PushMessage{Title: i18n.TL(lang, "Детский запрос"), Link: "/requests", Category: "request"}
	var lines []string
	for _, e := range evs {
		lines = append(lines, i18n.TL(lang, "%s — ждёт решения", e.data.Title))
	}
	m.Body = strings.Join(lines, "\n")
	if len(evs) == 1 {
		m.RequestID = evs[0].data.RequestID
	}
	return m
}

// DiskProblem is the server problem of the disk at u's level: its kind
// ("disk_warn", "disk_full") and how full it is, in whole percent, as the
// subject (ServerProblem); ok is false when the disk is no trouble.
func DiskProblem(u disk.Usage) (kind, subject string, ok bool) {
	var pct int
	switch u.Level {
	case disk.LevelWarn:
		kind, pct = "disk_warn", 85
	case disk.LevelFull:
		kind, pct = "disk_full", 95
	default:
		return "", "", false
	}
	if u.Total > 0 {
		pct = int(min(u.Used*100/u.Total, 100))
	}
	return kind, strconv.Itoa(pct), true
}

// ServerProblem tells the admins that turned «Состояние сервера» on of
// trouble, once a day for each kind: kind is "disk_warn" or "disk_full"
// (subject: how full the disk is, in percent) or "addon:<id>" (subject: the
// addon's name). The text is kept in both languages.
func (s *Service) ServerProblem(ctx context.Context, kind, subject string) error {
	if s == nil || kind == "" {
		return nil
	}
	text := map[string]string{i18n.RU: problemText(i18n.RU, kind, subject), i18n.EN: problemText(i18n.EN, kind, subject)}
	day := s.now().In(s.loc()).Format("2006-01-02")
	return s.EnqueueAdmins(ctx, Event{Topic: ServerHealth, Key: "health:" + kind + ":" + day,
		Data: Data{Title: text[i18n.RU], Subject: text, Path: "/manage"}})
}

// AddonUpdated tells the admins that turned «Состояние сервера» on that the
// server updated an addon by itself («Обновлять расширения автоматически»).
func (s *Service) AddonUpdated(ctx context.Context, id, name, version string) error {
	if s == nil {
		return nil
	}
	text := map[string]string{}
	for _, l := range []string{i18n.RU, i18n.EN} {
		text[l] = i18n.TL(l, "Расширение «%s» обновлено до версии %s", name, version)
	}
	return s.EnqueueAdmins(ctx, Event{Topic: ServerHealth, Key: "addon_updated:" + id + ":" + version,
		Data: Data{Title: text[i18n.RU], Subject: text, Path: "/manage/addons"}})
}

// problemText is a server problem in lang.
func problemText(lang, kind, subject string) string {
	switch {
	case kind == "disk_warn" || kind == "disk_full":
		return i18n.TL(lang, "Диск заполнен на %s %%", subject)
	case strings.HasPrefix(kind, "addon:"):
		return i18n.TL(lang, "Аддон %s не работает", subject)
	}
	return subject
}

// pushServerHealth: «Сервер» and what is wrong, in the reader's language.
func pushServerHealth(lang string, evs []stored) PushMessage {
	var lines []string
	for _, e := range evs {
		line := pickText(e.data.Subject, lang)
		if line == "" {
			line = e.data.Title
		}
		lines = append(lines, line)
	}
	return PushMessage{Title: i18n.TL(lang, "Сервер"), Body: strings.Join(lines, "\n"), Link: "/manage"}
}

// AddonDownAfter is how long an addon must stay down before the admins are
// told: one that comes back sooner (the supervisor restarts a crashed addon)
// is no news.
const AddonDownAfter = 10 * time.Minute

// AddonWatch times the addons that crashed: Crashed starts ten minutes for
// an addon, Up ends them, and Fire is called with the addon's id when they
// pass with the addon still down. A crash while the ten minutes run does not
// start them over, so an addon that keeps crashing is told too. The caller
// maps the supervisor's statuses on Crashed and Up.
type AddonWatch struct {
	// Fire is called with the id of an addon that has been down for
	// AddonDownAfter, from the timer's goroutine, with no lock held.
	Fire func(id string)
	// After runs f after d and returns what stops it (false: it ran or was
	// stopped already); nil: time.AfterFunc (tests: a fake clock).
	After func(d time.Duration, f func()) (stop func() bool)

	mu      sync.Mutex
	waiting map[string]*downTimer
}

type downTimer struct{ stop func() bool }

// Crashed: the addon id is down. It starts the ten minutes unless they run.
func (w *AddonWatch) Crashed(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.waiting[id] != nil {
		return
	}
	if w.waiting == nil {
		w.waiting = map[string]*downTimer{}
	}
	after := w.After
	if after == nil {
		after = func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop }
	}
	t := &downTimer{}
	w.waiting[id] = t
	t.stop = after(AddonDownAfter, func() { w.elapsed(id, t) })
}

// Up: the addon id runs again, or is stopped on purpose; no ten minutes
// are left for it.
func (w *AddonWatch) Up(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.waiting[id]; t != nil {
		t.stop()
		delete(w.waiting, id)
	}
}

// elapsed: t's ten minutes passed; the addon is told when t is still the one
// that waits for it.
func (w *AddonWatch) elapsed(id string, t *downTimer) {
	w.mu.Lock()
	if w.waiting[id] != t {
		w.mu.Unlock()
		return
	}
	delete(w.waiting, id)
	w.mu.Unlock()
	if w.Fire != nil {
		w.Fire(id)
	}
}
