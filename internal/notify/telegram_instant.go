package notify

// Telegram at once: the topics someone is waiting on.
//
// The digests (telegram.go, digest.go) gather a profile's news into one
// message at most once an hour. A few topics cannot wait for that, and
// until then they were told by push alone — no use on a server without push:
//
//   - Together: an invitation to watch together. It goes at once, in the
//     quiet hours too, and is let go unsent once it is as old as the
//     invitation itself (pushTogetherTTL), as push does. It carries a
//     button «Присоединиться» that opens /together/<id> (the web page that
//     opens the app, or joins in the browser) when the server has a public
//     address; without one the text goes alone.
//   - RequestPending: a kid's request waiting for an admin's answer. It
//     waits a minute (pushSettleFast) so that what a kid asks in a row is
//     one message, and keeps the profile's quiet hours.
//   - ServerHealth: trouble with the server, for an admin who turned it on;
//     the same minute and quiet hours.
//
// A topic's switch is the one the apps' push uses (notify_push_prefs): a
// profile chooses once whether it is told of invitations, and they reach it
// where it can be reached — its apps, its Telegram chat, or both. The
// Telegram channel's own switch (telegram_on) holds them back as it holds
// the digests. Delivery is kept in the same marks as the digests' (an
// event's tg_sent_at, tg_sending_at): the digest never tells these topics
// (they are not among the letters' topics), and an answered invitation or
// request (SeenKeyAll) is done for Telegram as it is for push.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/telegram"
)

// tgInstant are the topics Telegram tells at once instead of in the digest.
var tgInstant = map[string]bool{Together: true, RequestPending: true, ServerHealth: true}

// instantList is tgInstant in a fixed order (SQL, answers).
var instantList = []string{Together, RequestPending, ServerHealth}

const (
	// tgInstantEvery: how often the instant sender looks when nothing wakes it.
	tgInstantEvery = 15 * time.Second
	// tgInstantGiveUp: an instant event that could not go for this long
	// (Telegram unreachable, a chat in trouble; longer than a night's quiet
	// hours) is let go.
	tgInstantGiveUp = 24 * time.Hour
	// tgInstantRetryMax: the longest wait before a profile's failed send is
	// tried again (from tgInstantEvery, doubling).
	tgInstantRetryMax = 10 * time.Minute
)

func init() {
	tgInstantComposers[Together] = tgTogether
}

// tgInstantComposers write one group of a topic's events as a message
// and its button's label; the others take the push message (pushCompose)
// with «Открыть».
var tgInstantComposers = map[string]func(lang string, evs []stored) (text, button string){}

// instantOn: the profile has topic on where it is told at once (the push
// switch, whatever the devices).
func (p Prefs) instantOn(topic string) bool {
	on, _ := p.pushStored(topic)
	return on
}

// InstantTopics are the topics of u that Telegram tells at once (a part of
// TopicsFor; their switches are the push ones).
func (s *Service) InstantTopics(ctx context.Context, u auth.User) []string {
	out := []string{}
	for _, t := range s.TopicsFor(ctx, u) {
		if tgInstant[t] {
			out = append(out, t)
		}
	}
	return out
}

// instantWake is the instant sender's bell (made on first use) and its
// memory of the profiles whose last send failed (retry).
type instantWake struct {
	once sync.Once
	ch   chan struct{}

	mu    sync.Mutex
	retry map[int64]instantRetry
}

type instantRetry struct {
	fails int
	next  time.Time
}

// due: uid's sends may be tried now.
func (w *instantWake) due(uid int64, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.retry[uid]
	return !ok || !now.Before(r.next)
}

// failed: uid's send failed at now; the next try waits longer each time.
func (w *instantWake) failed(uid int64, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.retry == nil {
		w.retry = map[int64]instantRetry{}
	}
	r := w.retry[uid]
	r.fails++
	wait := tgInstantRetryMax
	if r.fails < 8 {
		wait = min(tgInstantEvery<<(r.fails-1), tgInstantRetryMax)
	}
	r.next = now.Add(wait)
	w.retry[uid] = r
}

// ok: uid's send went (or nothing failed).
func (w *instantWake) ok(uid int64) {
	w.mu.Lock()
	delete(w.retry, uid)
	w.mu.Unlock()
}

func (w *instantWake) get() chan struct{} {
	w.once.Do(func() { w.ch = make(chan struct{}, 1) })
	return w.ch
}

// instantKick makes the instant sender look now.
func (s *Service) instantKick() {
	select {
	case s.tgInstantWake.get() <- struct{}{}:
	default:
	}
}

// RunTelegramInstant sends what Telegram tells at once, when an event of
// such a topic is queued and every tgInstantEvery, until ctx ends.
func (s *Service) RunTelegramInstant(ctx context.Context) {
	t := time.NewTicker(tgInstantEvery)
	defer t.Stop()
	wake := s.tgInstantWake.get()
	for {
		if err := s.FlushTelegramInstant(ctx); err != nil && ctx.Err() == nil {
			s.log().Warn("notify: telegram at once", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
	}
}

// FlushTelegramInstant sends the instant topics' events that are due. A
// profile's failure is logged and does not hold back the others.
func (s *Service) FlushTelegramInstant(ctx context.Context) error {
	b, err := s.loadBot(ctx)
	if err != nil || b.Token == "" {
		return err
	}
	in, args := db.InList(instantList)
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT user_id FROM notify_events
		WHERE tg_sent_at IS NULL AND tg_sending_at IS NULL AND topic IN `+in+` ORDER BY user_id`, args...)
	if err != nil {
		return err
	}
	var uids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		uids = append(uids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, uid := range uids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.now().Before(s.tgBlockedUntil()) {
			return nil // a 429 is in force
		}
		if !s.tgInstantWake.due(uid, s.now()) {
			continue
		}
		err := s.flushInstantOne(ctx, b.Token, uid)
		switch {
		case err == nil:
			s.tgInstantWake.ok(uid)
		case ctx.Err() == nil:
			s.tgInstantWake.failed(uid, s.now())
			s.log().Warn("notify: telegram at once", "user", uid, "err", err)
		}
	}
	return nil
}

// instantGroup is one message: a topic's events (an invitation alone).
type instantGroup struct {
	topic  string
	evs    []stored
	ids    []int64
	newest int64
}

func (s *Service) flushInstantOne(ctx context.Context, token string, uid int64) error {
	now := s.now()
	p, row, err := s.prefs(ctx, uid)
	if err != nil {
		return err
	}
	var who *auth.User
	if s.Users != nil {
		u, err := s.Users.Get(ctx, uid)
		switch {
		case err == nil:
			who = &u
		case !errors.Is(err, auth.ErrNotFound):
			return err
		}
	}
	in, args := db.InList(instantList)
	rows, err := s.DB.QueryContext(ctx, `SELECT id, topic, key, item_id, group_id, data_json, created_at FROM notify_events
		WHERE user_id=? AND tg_sent_at IS NULL AND tg_sending_at IS NULL AND topic IN `+in+` ORDER BY created_at, id LIMIT 500`,
		append([]any{uid}, args...)...)
	if err != nil {
		return err
	}
	var stale []int64
	var groups []*instantGroup
	byTopic := map[string]*instantGroup{}
	for rows.Next() {
		var e stored
		var key, raw string
		if err := rows.Scan(&e.id, &e.topic, &key, &e.itemID, &e.groupID, &raw, &e.created); err != nil {
			rows.Close()
			return err
		}
		age := now.Sub(time.Unix(e.created, 0))
		if !s.instantStill(p, who, e.topic) || age >= tgInstantGiveUp || (e.topic == Together && age >= pushTogetherTTL) {
			stale = append(stale, e.id)
			continue
		}
		e.decode(raw)
		g := byTopic[e.topic]
		if g == nil || e.topic == Together { // an invitation is a message of its own
			g = &instantGroup{topic: e.topic}
			byTopic[e.topic] = g
			groups = append(groups, g)
		}
		g.evs = append(g.evs, e)
		g.ids = append(g.ids, e.id)
		g.newest = max(g.newest, e.created)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if err := s.tgDone(ctx, stale, now); err != nil {
		return err
	}
	quiet := p.QuietHours && s.quiet(now)
	for _, g := range groups {
		if g.topic != Together && (quiet || now.Sub(time.Unix(g.newest, 0)) < pushSettleFast) {
			continue // a request may have more after it; the night waits for the morning
		}
		if err := s.sendInstant(ctx, token, uid, row.tgChat, p.Language(), g, now); err != nil {
			if telegram.IsGone(err) {
				s.log().Info("notify: telegram chat is gone, unlinked", "user", uid)
				return s.UnlinkTelegram(ctx, uid)
			}
			return err
		}
	}
	return nil
}

// instantStill: an event of topic is still for the profile in Telegram: the
// chat linked and on, the topic on, an admins' topic for an admin, never a
// kid or a service profile. who is the profile now (nil: no user store).
func (s *Service) instantStill(p Prefs, who *auth.User, topic string) bool {
	if !p.chatWants(topic) {
		return false
	}
	if s.Users != nil && (who == nil || who.Service || who.IsKid) {
		return false
	}
	if pushAdminOnly[topic] && who != nil {
		return hearsPushOnly(*who)
	}
	return true
}

// tgDone marks ids done for Telegram, sent or not.
func (s *Service) tgDone(ctx context.Context, ids []int64, now time.Time) error {
	for chunk := range slices.Chunk(ids, 500) {
		in, args := db.InList(chunk)
		if _, err := s.DB.ExecContext(ctx, `UPDATE notify_events SET tg_sent_at=`+strconv.FormatInt(now.Unix(), 10)+
			` WHERE tg_sent_at IS NULL AND id IN `+in, args...); err != nil {
			return err
		}
	}
	return nil
}

// instantMessage is g as Telegram text and its button ("" label: none; ""
// link: no public address).
func (s *Service) instantMessage(lang string, g *instantGroup) (text, label, link string) {
	m := pushCompose(lang, g.topic, Heading(lang, g.topic), g.evs)
	link = s.linker()(m.Link)
	if c := tgInstantComposers[g.topic]; c != nil {
		text, label = c(lang, g.evs)
		return text, label, link
	}
	text = strings.TrimSpace(m.Title)
	if b := strings.TrimSpace(m.Body); b != "" && b != text {
		text += "\n" + b
	}
	return text, i18n.TL(lang, "Открыть"), link
}

// tgTogether: «Мама зовёт смотреть вместе: Дюна», and «Присоединиться».
func tgTogether(lang string, evs []stored) (string, string) {
	d := evs[0].data
	text := i18n.TL(lang, "%s зовёт смотреть вместе: %s", d.From, d.Title)
	if d.From == "" { // queued by an older server: its line
		text = pickText(d.Subject, lang)
	}
	return text, i18n.TL(lang, "Присоединиться")
}

// sendInstant sends g to chat: with its button when there is a link; a
// button Telegram refuses (an address it does not take) gives way to the
// link as text. Sent, the events are done; a failure that will not mend (a
// request Telegram refuses) is done too, anything else is tried again.
func (s *Service) sendInstant(ctx context.Context, token string, uid, chat int64, lang string, g *instantGroup, now time.Time) error {
	text, label, link := s.instantMessage(lang, g)
	if _, err := s.DB.ExecContext(ctx, `UPDATE notify_events SET tg_sending_at=? WHERE tg_sent_at IS NULL AND id IN `+db.In(len(g.ids)),
		append([]any{now.Unix()}, db.Args(g.ids)...)...); err != nil {
		return err
	}
	done, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var err error
	if link != "" && label != "" {
		err = s.tgSendButton(ctx, token, chat, text, &telegram.Button{Text: label, URL: link})
		if badRequest(err) {
			err = s.tgSend(ctx, token, chat, text+"\n"+link)
		}
	} else {
		err = s.tgSend(ctx, token, chat, text)
	}
	if err == nil || badRequest(err) {
		if err != nil {
			s.log().Warn("notify: telegram refused a message", "user", uid, "topic", g.topic, "err", err)
		}
		return s.tgDone(done, g.ids, now)
	}
	_, derr := s.DB.ExecContext(done, `UPDATE notify_events SET tg_sending_at=NULL WHERE tg_sent_at IS NULL AND id IN `+db.In(len(g.ids)),
		db.Args(g.ids)...)
	return errors.Join(err, derr)
}

// badRequest: Telegram refused the message itself (it would refuse it
// again); a chat it cannot write to is not that (telegram.IsGone).
func badRequest(err error) bool {
	var e *telegram.Error
	return errors.As(err, &e) && e.Code == http.StatusBadRequest && !telegram.IsGone(err)
}
