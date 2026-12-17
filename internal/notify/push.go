package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/antresol-app/antresol/internal/library"
)

// The push sender (RunPush) looks every 30 seconds at what waits for push
// and sends it to the profile's apps, one message for each group of events
// (groupOf: the episodes of one series are one message), encrypted for each
// device (Seal) and handed to the relay; an app without Google's services
// (poll) finds it in push_outbox instead.
//
// A group goes when it has settled — its newest event ten minutes old (a
// kid's request waiting for an answer: one minute) — or when its oldest is
// half an hour old, so a series that trickles in is not held back for
// ever. Nothing visible goes in the profile's quiet hours, and at most four
// messages an hour: when more groups are ready than the hour has room for,
// the last message is a summary of the rest («5 новостей»). A group that
// does not fit waits for the hour to make room.
//
// An invitation to watch together (Together) is the exception: someone is
// waiting for the answer. It needs no settling, goes in the quiet hours,
// is not one of the four of the hour (and does not use one up), and is let
// go unsent once it is half an hour old, as old as the invitation itself
// (pushTogetherTTL).
//
// Before anything is sent each event is checked again as the letters are
// (takeBatch): the topic still on for push, an addon's topic still declared
// and the profile still in its audience, the admins' topics still for an
// admin; and the profile still has an app that can be reached. One that is
// not is done for push, unsent.
//
// The number on the app icon (Badge) goes with every message; when it
// changes otherwise (an event queued or seen) a message with only the number
// goes, at most once a minute to a device, in quiet hours as well, and is
// not counted in the four.

const (
	// pushEvery: how often RunPush looks.
	pushEvery = 30 * time.Second
	// pushSettle: how long a group waits after its newest event for more;
	// pushSettleFast the same for a request waiting for an answer.
	pushSettle     = 10 * time.Minute
	pushSettleFast = time.Minute
	// pushOldest: a group whose oldest event is this old goes, settled or not.
	pushOldest = 30 * time.Minute
	// pushTogetherTTL: an invitation to watch together older than this is
	// not sent (the session's invitation is gone by then).
	pushTogetherTTL = 30 * time.Minute
	// pushPerHour: the visible messages a profile gets in an hour at most.
	pushPerHour = 4
	// badgeGap: the least time between two numbers sent to a device alone.
	badgeGap = time.Minute
	// keepOutbox: how long a poll device's messages wait to be fetched;
	// keepPushLog how long the log of sent messages is kept (the hour's
	// count needs an hour of it).
	keepOutbox  = 7 * 24 * time.Hour
	keepPushLog = 24 * time.Hour
	// maxPushTitle and maxPushBody: the longest title and text, in characters.
	maxPushTitle = 120
	maxPushBody  = 500
	// pushPickup: the most events of a profile read at once.
	pushPickup = 2000
)

// pushAdminOnly are the topics only an admin hears.
var pushAdminOnly = map[string]bool{RequestPending: true, ServerHealth: true}

// pushRenderers write one group of a topic's events as a message, for the
// topics whose letter lines do not make a good notification; the others
// take their letter lines (pushCompose).
var pushRenderers = map[string]func(lang string, evs []stored) PushMessage{
	Episodes: pushEpisodes,
}

// RunPush sends what waits for push, every 30 seconds, until ctx ends.
func (s *Service) RunPush(ctx context.Context) {
	t := time.NewTicker(pushEvery)
	defer t.Stop()
	for {
		if err := s.FlushPush(ctx); err != nil && ctx.Err() == nil {
			s.log().Warn("notify: push", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// FlushPush sends the messages that are due, then the numbers on the app
// icons that changed. A profile's failure is logged and does not hold back
// the others; the end of ctx stops it.
func (s *Service) FlushPush(ctx context.Context) error {
	// after a start the devices may be owed a number nobody marked
	s.pushStart.Do(func() { s.badgesAfterStart(ctx) })
	now := s.now()
	uids, err := s.pushPending(ctx, now)
	if err != nil {
		return err
	}
	for _, uid := range uids {
		if err := s.flushPushOne(ctx, uid, now); err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return err
			}
			s.log().Warn("notify: push", "user", uid, "err", err)
		}
	}
	return s.flushBadges(ctx, now)
}

// pushPending are the profiles with an event that waits for push and may be
// tried now.
func (s *Service) pushPending(ctx context.Context, now time.Time) ([]int64, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT user_id FROM notify_events
		WHERE push_on=1 AND push_sent_at IS NULL AND push_next_at<=? ORDER BY user_id`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// pushTarget is a device as the sender needs it.
type pushTarget struct {
	kid, platform, token, lang string
	key                        []byte
	// badgeSent: the number the device was last told (-1: none), badgeAt when
	badgeSent int
	badgeAt   int64
}

// pushTargets are uid's devices, the earliest first; a service profile has
// none.
func (s *Service) pushTargets(ctx context.Context, uid int64) ([]pushTarget, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT d.kid, d.platform, d.token, d.lang, d.key, d.badge_sent, d.badge_sent_at
		FROM push_devices d JOIN users u ON u.id=d.user_id AND u.service=0
		WHERE d.user_id=? ORDER BY d.created_at, d.rowid`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pushTarget
	for rows.Next() {
		var d pushTarget
		if err := rows.Scan(&d.kid, &d.platform, &d.token, &d.lang, &d.key, &d.badgeSent, &d.badgeAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// pushGroup is one message's worth of a profile's events: one topic, one
// group (groupOf).
type pushGroup struct {
	topic, group   string
	evs            []stored
	ids            []int64
	oldest, newest int64
}

// pushOut is a message to send: the events it tells, its group ("" for a
// summary) and its text in a language.
type pushOut struct {
	ids     []int64
	group   string
	compose func(lang string) PushMessage
	// fast: sent at once, and not counted in the hour's messages
	fast bool
}

// flushPushOne sends what is due of uid's events.
func (s *Service) flushPushOne(ctx context.Context, uid int64, now time.Time) error {
	p, err := s.Prefs(ctx, uid)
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
	devs, err := s.pushTargets(ctx, uid)
	if err != nil {
		return err
	}
	// an app that can be reached: a poll device always, the others through
	// a relay
	reach := false
	for _, d := range devs {
		reach = reach || d.platform == PushPoll || s.Relay != nil
	}
	// the addons' topics now: the events of an addon that is off or gone (or
	// of a moment its list could not be read) wait, as the letters' do
	// (takeBatch), left out before the LIMIT so they never hold back the rest
	audience := map[string]string{}
	args := []any{uid, now.Unix(), len(addonPrefix), addonPrefix}
	for _, t := range s.declared(ctx) {
		k := AddonTopicKey(t.Addon, t.Topic)
		audience[k] = t.Audience
		args = append(args, k)
	}
	addonOK := ""
	if n := len(args) - 4; n > 0 {
		addonOK = ` OR topic IN ` + db.In(n)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, topic, key, item_id, group_id, data_json, created_at, COALESCE(push_first_try_at, 0)
		FROM notify_events WHERE user_id=? AND push_on=1 AND push_sent_at IS NULL AND push_next_at<=?
		AND (substr(topic, 1, ?)<>?`+addonOK+`)
		ORDER BY created_at, id LIMIT `+strconv.Itoa(pushPickup), args...)
	if err != nil {
		return err
	}
	var stale []int64
	var groups []*pushGroup
	byKey := map[string]*pushGroup{}
	for rows.Next() {
		var e stored
		var key, raw string
		var firstTry int64
		if err := rows.Scan(&e.id, &e.topic, &key, &e.itemID, &e.groupID, &raw, &e.created, &firstTry); err != nil {
			rows.Close()
			return err
		}
		gaveUp := firstTry > 0 && now.Sub(time.Unix(firstTry, 0)) >= pushGiveUp
		gaveUp = gaveUp || (e.topic == Together && now.Sub(time.Unix(e.created, 0)) >= pushTogetherTTL)
		if gaveUp || !reach || !s.pushStill(p, who, audience, e.topic) {
			stale = append(stale, e.id)
			continue
		}
		e.decode(raw)
		g := groupOf(e.itemID, e.groupID, key)
		k := e.topic + "\x00" + g
		grp := byKey[k]
		if grp == nil {
			grp = &pushGroup{topic: e.topic, group: g, oldest: e.created}
			byKey[k] = grp
			groups = append(groups, grp)
		}
		grp.evs = append(grp.evs, e)
		grp.ids = append(grp.ids, e.id)
		grp.newest = max(grp.newest, e.created)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := s.pushDoneNow(ctx, stale); err != nil {
		return err
	}
	var ready, fast []*pushGroup
	for _, g := range groups {
		if pushFast[g.topic] {
			fast = append(fast, g)
			continue
		}
		settle := pushSettle
		if g.topic == RequestPending {
			settle = pushSettleFast
		}
		if now.Sub(time.Unix(g.newest, 0)) >= settle || now.Sub(time.Unix(g.oldest, 0)) >= pushOldest {
			ready = append(ready, g)
		}
	}
	var out []pushOut
	for _, g := range fast {
		out = append(out, pushOut{ids: g.ids, group: g.group, compose: s.groupMessage(ctx, g), fast: true})
	}
	if len(ready) > 0 && !(p.QuietHours && s.quiet(now)) {
		more, err := s.pushWithinHour(ctx, uid, now, ready)
		if err != nil {
			return err
		}
		out = append(out, more...)
	}
	if len(out) == 0 {
		return nil
	}
	badge, err := s.Badge(ctx, uid)
	if err != nil {
		return err
	}
	gone := map[string]bool{}
	for _, o := range out {
		if err := s.deliver(ctx, uid, p, devs, gone, o, badge, now); err != nil {
			return err
		}
	}
	return nil
}

// pushWithinHour are the messages of the ready groups the hour has room for:
// one each, the last a summary of the rest when there is not room for all.
func (s *Service) pushWithinHour(ctx context.Context, uid int64, now time.Time, ready []*pushGroup) ([]pushOut, error) {
	var used int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_log WHERE user_id=? AND sent_at>?`,
		uid, now.Add(-time.Hour).Unix()).Scan(&used); err != nil {
		return nil, err
	}
	room := pushPerHour - used
	if room <= 0 {
		return nil, nil
	}
	var out []pushOut
	alone := ready
	if len(ready) > room {
		alone = ready[:room-1]
	}
	for _, g := range alone {
		out = append(out, pushOut{ids: g.ids, group: g.group, compose: s.groupMessage(ctx, g)})
	}
	if rest := ready[len(alone):]; len(rest) > 0 {
		var ids []int64
		for _, g := range rest {
			ids = append(ids, g.ids...)
		}
		n := len(rest)
		out = append(out, pushOut{ids: ids, compose: func(lang string) PushMessage {
			return PushMessage{Title: product, Body: i18n.PluralL(lang, n, "новость", "новости", "новостей"), Link: "/"}
		}})
	}
	return out, nil
}

// pushStill reports whether an event of topic is still for the profile:
// the topic on for push, the profile in an addon topic's audience (audience:
// the declared topics'; the caller leaves undeclared ones waiting), an admins' topic for an admin, never a service profile.
// who is the profile now (nil: no user store to ask, nothing checked of it).
func (s *Service) pushStill(p Prefs, who *auth.User, audience map[string]string, topic string) bool {
	if !p.PushOn(topic) {
		return false
	}
	if s.Users != nil && (who == nil || who.Service) {
		return false
	}
	if isAddonTopic(topic) {
		a, ok := audience[topic]
		return ok && (who == nil || admits(a, *who))
	}
	if pushAdminOnly[topic] && who != nil {
		return who.IsAdmin && !who.IsKid
	}
	return true
}

// groupMessage is the message of one group, in a language.
func (s *Service) groupMessage(ctx context.Context, g *pushGroup) func(lang string) PushMessage {
	return func(lang string) PushMessage {
		heading := s.TopicHeading(ctx, lang, g.topic)
		if heading == g.topic {
			heading = "" // a topic with no name of its own
		}
		m := pushCompose(lang, g.topic, heading, g.evs)
		m.Group, m.ThreadID = g.group, g.group
		return m
	}
}

// pushCompose writes a group of topic's events: the topic's push renderer,
// else its letter lines (one: the line is the title, its detail or the
// topic's name the text; more: the topic's name and the lines).
func pushCompose(lang, topic, heading string, evs []stored) PushMessage {
	if r := pushRenderers[topic]; r != nil {
		return r(lang, evs)
	}
	render := rendererOf(topic)
	if render == nil {
		render = renderPlain
	}
	lines := render(lang, evs, func(p string) string { return p })
	var m PushMessage
	switch len(lines) {
	case 0:
		m.Title = heading
	case 1:
		e := lines[0]
		m = PushMessage{Title: e.Line, Body: e.Detail, Link: e.Link, Poster: e.Poster}
		if m.Body == "" {
			m.Body = heading
		}
	default:
		m.Title, m.Link = heading, lines[0].Link
		var b []string
		for _, e := range lines {
			b = append(b, e.Line)
			if m.Poster == "" {
				m.Poster = e.Poster
			}
		}
		m.Body = strings.Join(b, "\n")
	}
	if m.Title == "" {
		m.Title = product
	}
	return m
}

// renderPlain lists events of a topic that has no letter renderer (the
// push-only topics): the addon-style subject, else the title, and the body.
func renderPlain(lang string, evs []stored, link func(string) string) []entry {
	out := make([]entry, 0, len(evs))
	for _, e := range evs {
		line := pickText(e.data.Subject, lang)
		if line == "" {
			line = titleYear(e.data)
		}
		out = append(out, entry{Line: line, Detail: pickText(e.data.Body, lang), Link: link(pathOf(e.data.Kind, e.itemID, e.data)), Poster: e.data.Poster})
	}
	return out
}

// pushEpisodes: the series is the title, the text how many came and which
// («Новых серий: 3 (S01E01–E03)», «Новая серия: S02E05»).
func pushEpisodes(lang string, evs []stored) PushMessage {
	first := evs[0]
	var eps []se
	var titled []string
	untitled := 0
	poster := ""
	for _, e := range evs {
		switch {
		case e.data.Episode > 0:
			eps = append(eps, se{e.data.Season, e.data.Episode})
		case strings.TrimSpace(e.data.EpisodeTitle) == "":
			untitled++
		default:
			if t := "«" + strings.TrimSpace(e.data.EpisodeTitle) + "»"; !slices.Contains(titled, t) {
				titled = append(titled, t)
			}
		}
		if poster == "" {
			poster = e.data.Poster
		}
	}
	uniq := map[se]bool{}
	for _, x := range eps {
		uniq[x] = true
	}
	n := len(uniq) + len(titled) + untitled
	var parts []string
	if len(eps) > 0 {
		parts = append(parts, episodeRanges(eps))
	}
	label := strings.Join(append(parts, titled...), ", ")
	var body string
	switch {
	case n <= 1 && label != "":
		body = i18n.TL(lang, "Новая серия: %s", label)
	case n <= 1:
		body = i18n.PluralL(lang, 1, "новая серия", "новые серии", "новых серий")
	default:
		body = i18n.TL(lang, "Новых серий: %d", n)
		if label != "" {
			body += " (" + label + ")"
		}
	}
	return PushMessage{Title: first.data.Title, Body: body, Link: pathOf(library.KindSeries, first.itemID, first.data), Poster: poster}
}

// pushTrim cuts s to n characters at most, the last of them «…».
func pushTrim(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// pushCollapseID is the collapse id of uid's messages of group: a newer one
// replaces the older on the device. Hashed, so the relay and the push
// services learn neither the profile nor the title.
func pushCollapseID(uid int64, group string) string {
	sum := sha256.Sum256([]byte(strconv.FormatInt(uid, 10) + ":" + group))
	return hex.EncodeToString(sum[:])[:32]
}

// pushLang is the language of a device's messages: its own, else the
// profile's.
func pushLang(dev string, p Prefs) string {
	if dev == i18n.RU || dev == i18n.EN {
		return dev
	}
	return p.Language()
}

// deliver sends o to every device of uid not yet found gone: through the
// relay (badge, the profile's number), or into push_outbox once for the
// poll devices. When one device took it the events are sent and the hour
// counts it; else a relay failure is pushFailed's to deal with, and a dead
// token drops its device (DropPushToken). The end of ctx is no failure:
// the events wait.
func (s *Service) deliver(ctx context.Context, uid int64, p Prefs, devs []pushTarget, gone map[string]bool, o pushOut, badge int, now time.Time) error {
	collapse := ""
	if o.group != "" {
		collapse = pushCollapseID(uid, o.group)
	}
	delivered, polled := false, false
	// done: once a device took the message its events are sent, whatever
	// fails after (a shutdown, the database): never sent twice
	done := func(err error) error {
		if !delivered {
			return err
		}
		mctx := context.WithoutCancel(ctx)
		_, derr := s.pushDoneNow(mctx, o.ids)
		if derr == nil && !o.fast {
			_, derr = s.DB.ExecContext(mctx, `INSERT INTO push_log(user_id, sent_at) VALUES(?,?)`, uid, now.Unix())
		}
		return errors.Join(err, derr)
	}
	msgs := map[string]PushMessage{}
	msgOf := func(dev string) PushMessage {
		lang := pushLang(dev, p)
		m, ok := msgs[lang]
		if !ok {
			m = o.compose(lang)
			m.Title = pushTrim(strings.TrimSpace(m.Title), maxPushTitle)
			m.Body = pushTrim(strings.TrimSpace(m.Body), maxPushBody)
			m.Link = AppPath(m.Link)
			m.Poster = RemotePoster(m.Poster)
			msgs[lang] = m
		}
		return m
	}
	var fail, sealErr error
	for _, d := range devs {
		if gone[d.kid] {
			continue
		}
		if d.platform == PushPoll {
			if polled {
				continue
			}
			polled = true
			js, err := json.Marshal(msgOf(d.lang))
			if err != nil {
				return done(err)
			}
			if _, err := s.DB.ExecContext(ctx, `INSERT INTO push_outbox(user_id, json, created_at) VALUES(?,?,?)`, uid, string(js), now.Unix()); err != nil {
				return done(err)
			}
			delivered = true
			continue
		}
		if s.Relay == nil {
			continue
		}
		ct, err := sealFit(d.key, d.kid, msgOf(d.lang))
		if err != nil {
			sealErr = err
			continue
		}
		// the relay's thread id is the hashed one too: the group names a
		// title of the library, which the relay is not to learn
		err = s.Relay.Send(ctx, RelayMsg{Platform: d.platform, Token: d.token, Kid: d.kid, Ciphertext: ct, Badge: badge,
			CollapseID: collapse, ThreadID: collapse})
		switch {
		case err == nil:
			delivered = true
			if _, err := s.DB.ExecContext(ctx, `UPDATE push_devices SET badge_sent=?, badge_sent_at=? WHERE kid=?`, badge, now.Unix(), d.kid); err != nil {
				return done(err)
			}
		case ctx.Err() != nil || errors.Is(err, context.Canceled):
			return done(err)
		case errors.Is(err, ErrPushGone):
			gone[d.kid] = true
			if err := s.DropPushToken(ctx, d.platform, d.token); err != nil {
				return done(err)
			}
		default:
			fail = err
		}
	}
	if delivered {
		return done(nil)
	}
	if fail == nil && sealErr != nil {
		// a message no device's key seals will not seal later either
		fail = fmt.Errorf("%w: %w", ErrPushRejected, sealErr)
	}
	if fail != nil {
		return s.pushFailed(ctx, o.ids, fail)
	}
	return nil
}

// badgesAfterStart marks every profile with a relay device for a number:
// what changed while the server was down (or before its last number went)
// was marked in a memory that is gone.
func (s *Service) badgesAfterStart(ctx context.Context) {
	uids, err := pushOwners(ctx, s.DB, `platform<>?`, PushPoll)
	if err != nil {
		s.log().Warn("notify: app badges after start", "err", err)
		return
	}
	for _, uid := range uids {
		s.badgeDirty(uid)
	}
}

// flushBadges tells the devices of the profiles whose number may have
// changed (takeDirtyBadges) the number alone, where it differs from what
// the device was told and a minute has passed since; a device that must
// wait keeps its profile marked. Poll devices fetch their number.
func (s *Service) flushBadges(ctx context.Context, now time.Time) error {
	uids := s.takeDirtyBadges()
	if s.Relay == nil {
		return nil
	}
	for i, uid := range uids {
		if ctx.Err() != nil {
			for _, u := range uids[i:] {
				s.badgeDirty(u)
			}
			return ctx.Err()
		}
		again, err := s.flushBadge(ctx, uid, now)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				for _, u := range uids[i:] {
					s.badgeDirty(u)
				}
				return err
			}
			s.log().Warn("notify: app badge", "user", uid, "err", err)
			again = true
		}
		if again {
			s.badgeDirty(uid)
		}
	}
	return nil
}

// flushBadge sends uid's number to its devices that need it; again: one
// must be tried later.
func (s *Service) flushBadge(ctx context.Context, uid int64, now time.Time) (again bool, err error) {
	devs, err := s.pushTargets(ctx, uid)
	if err != nil || len(devs) == 0 {
		return false, err
	}
	badge, err := s.Badge(ctx, uid)
	if err != nil {
		return false, err
	}
	for _, d := range devs {
		if d.platform == PushPoll || d.badgeSent == badge {
			continue
		}
		if now.Sub(time.Unix(d.badgeAt, 0)) < badgeGap {
			again = true
			continue
		}
		err := s.Relay.Send(ctx, RelayMsg{Platform: d.platform, Token: d.token, Kid: d.kid, Badge: badge})
		switch {
		case err == nil:
			if _, err := s.DB.ExecContext(ctx, `UPDATE push_devices SET badge_sent=?, badge_sent_at=? WHERE kid=?`, badge, now.Unix(), d.kid); err != nil {
				return again, err
			}
		case ctx.Err() != nil || errors.Is(err, context.Canceled):
			return again, err
		case errors.Is(err, ErrPushGone):
			if err := s.DropPushToken(ctx, d.platform, d.token); err != nil {
				return again, err
			}
		case errors.Is(err, ErrPushRejected):
			// the same number would be refused again: given up until it changes
			if _, err := s.DB.ExecContext(ctx, `UPDATE push_devices SET badge_sent=?, badge_sent_at=? WHERE kid=?`, badge, now.Unix(), d.kid); err != nil {
				return again, err
			}
		default:
			// tried: the next try a minute on
			if _, err := s.DB.ExecContext(ctx, `UPDATE push_devices SET badge_sent_at=? WHERE kid=?`, now.Unix(), d.kid); err != nil {
				return again, err
			}
			again = true
		}
	}
	return again, nil
}
