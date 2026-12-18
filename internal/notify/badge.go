package notify

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db"
)

// The app badge is the number of things a profile has not opened yet: the
// push events of the topics on the badge (badgeTopics, an addon's personal
// topics) that are on for push now (seen_at still empty, not older than
// badgeWindow), counted by group, so five new episodes of one series are one
// thing, as the series is one thing on the shelf. The badge of an admin who hears RequestPending by push (the
// topic on, an app) also counts the kids' requests waiting for an answer. An
// event is seen when the profile plays its title (progress reports,
// SeenPlayed), opens its notification (SeenGroup), opens the page that shows
// events of its topic (SeenTopic: an addon's personal event has no title to
// open) or the thing is dealt with for everyone (SeenKeyAll).
//
// What the events do not count: every topic not in badgeTopics and not an
// addon's personal one (ServerHealth; RequestPending, as the requests waiting
// are counted once, as requests, not by their notifications; an addon's other
// topic, which may be on for push and still is no news for the icon), and
// what the push channel never waited for (push_on 0).

const (
	// badgeWindow: an event older than this is no news for the badge.
	badgeWindow = 30 * 24 * time.Hour
	// pendingTTL: how long the count of requests waiting is kept (it is read
	// for every admin device each time the badge is worked out).
	pendingTTL = time.Minute
	// seriesCacheMax: items whose series is remembered before the memory is
	// started afresh.
	seriesCacheMax = 4096
	// ownerTTL and ownerCacheMax: how long and how many answers of personOf
	// are kept (a player reports every few seconds).
	ownerTTL      = 10 * time.Minute
	ownerCacheMax = 1024
)

// badgeTopics are the core topics whose events the badge counts: new
// episodes, a title available, and a kid's request answered. An addon's
// personal topic counts too (Prefs.onBadge).
var badgeTopics = map[string]bool{Episodes: true, Available: true, Requests: true}

// onBadge: the events of topic count on the app badge.
func (p Prefs) onBadge(topic string) bool { return badgeTopics[topic] || p.push.personal[topic] }

// groupOf names what an event is about, the unit the badge counts by and
// the app sends back when the notification is opened: the group (the series
// of an episode; a tracked title's negative id) when it has one, else the
// item, else the event's key (a download has no item). The same name is the
// push thread and, hashed with the profile, the collapse id.
func groupOf(itemID, groupID int64, key string) string {
	switch {
	case groupID != 0:
		return "g" + strconv.FormatInt(groupID, 10)
	case itemID > 0:
		return "i" + strconv.FormatInt(itemID, 10)
	}
	sum := sha256.Sum256([]byte(key))
	return "k" + hex.EncodeToString(sum[:])[:16]
}

// badgeState is what the badge keeps in memory: per profile the library
// items and groups its unseen push events are about (so a player's report
// of an item nothing waits for costs no SQL), where an item's series is, the
// profiles whose badge changed, and the count of requests waiting.
type badgeState struct {
	mu sync.Mutex
	// unseen: a profile's item_id and group_id of its push events with no
	// seen_at, read from the database when the profile first needs them and
	// again after anything is marked seen; a queued event is added at once.
	unseen map[int64]map[int64]struct{}
	// series: the series (0: none) of an item that was asked about; a rescan
	// that moves an item under another series is seen after a restart.
	series map[int64]int64
	// dirty: profiles whose badge may differ from what their devices were
	// told (takeDirtyBadges).
	dirty map[int64]struct{}

	pendMu sync.Mutex
	pendN  int
	pendAt time.Time
	pendOK bool

	ownMu sync.Mutex
	// owners: the person a profile's history belongs to (itself unless it is
	// a managed account), as asked of the database a while ago.
	owners map[int64]ownerAt
}

// ownerAt is a remembered answer of personOf.
type ownerAt struct {
	id int64
	at time.Time
}

// Badge is the number to show on the app icon of profile uid.
func (s *Service) Badge(ctx context.Context, uid int64) (int, error) {
	p, err := s.Prefs(ctx, uid)
	if err != nil {
		return 0, err
	}
	groups := map[string]struct{}{}
	if p.pushActive() {
		rows, err := s.DB.QueryContext(ctx, `SELECT topic, item_id, group_id, key FROM notify_events
			WHERE user_id=? AND push_on=1 AND seen_at IS NULL AND created_at>?`, uid, s.now().Add(-badgeWindow).Unix())
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var topic, key string
			var item, group int64
			if err := rows.Scan(&topic, &item, &group, &key); err != nil {
				rows.Close()
				return 0, err
			}
			if p.onBadge(topic) && p.PushOn(topic) {
				groups[groupOf(item, group, key)] = struct{}{}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
	}
	n := len(groups)
	if s.PendingRequests != nil && s.Users != nil {
		u, err := s.Users.Get(ctx, uid)
		switch {
		case errors.Is(err, auth.ErrNotFound):
		case err != nil:
			return 0, err
		case u.IsAdmin && p.PushOn(RequestPending):
			c, err := s.pendingRequests(ctx)
			if err != nil {
				return 0, err
			}
			n += c
		}
	}
	return n, nil
}

// pendingRequests is the count of requests waiting for an answer, asked of
// PendingRequests at most once in pendingTTL (RequestsChanged asks for a
// fresh one).
func (s *Service) pendingRequests(ctx context.Context) (int, error) {
	b := &s.badges
	b.pendMu.Lock()
	defer b.pendMu.Unlock()
	now := s.now()
	if age := now.Sub(b.pendAt); b.pendOK && age >= 0 && age < pendingTTL {
		return b.pendN, nil
	}
	n, err := s.PendingRequests(ctx)
	if err != nil {
		return 0, err
	}
	b.pendN, b.pendAt, b.pendOK = n, now, true
	return n, nil
}

// RequestsChanged says a kid's request was made or answered: the count of
// requests waiting is asked for afresh, and the admins that have an app are
// marked for a new badge.
func (s *Service) RequestsChanged(ctx context.Context) {
	if s == nil {
		return
	}
	b := &s.badges
	b.pendMu.Lock()
	b.pendOK = false
	b.pendMu.Unlock()
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT d.user_id FROM push_devices d JOIN users u ON u.id=d.user_id AND u.is_admin=1 AND u.service=0`)
	if err != nil {
		s.log().Warn("notify: admins with an app", "err", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var uid int64
		if err := rows.Scan(&uid); err != nil {
			s.log().Warn("notify: admins with an app", "err", err)
			return
		}
		s.badgeDirty(uid)
	}
	if err := rows.Err(); err != nil {
		s.log().Warn("notify: admins with an app", "err", err)
	}
}

// badgeDirty marks uid's badge as possibly changed; the push sender takes
// the marks (takeDirtyBadges) and tells the devices whose number differs.
func (s *Service) badgeDirty(uid int64) {
	b := &s.badges
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dirty == nil {
		b.dirty = map[int64]struct{}{}
	}
	b.dirty[uid] = struct{}{}
}

// takeDirtyBadges hands over the profiles marked since the last call, in
// order of id, and forgets them.
func (s *Service) takeDirtyBadges() []int64 {
	b := &s.badges
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]int64, 0, len(b.dirty))
	for uid := range b.dirty {
		out = append(out, uid)
	}
	clear(b.dirty)
	slices.Sort(out)
	return out
}

// badgeQueued: an event push waits for was queued for uid (insert). The
// profile's unseen things, when in memory, learn it; its badge changes.
func (s *Service) badgeQueued(uid, itemID, groupID int64) {
	b := &s.badges
	b.mu.Lock()
	if set, ok := b.unseen[uid]; ok {
		for _, id := range []int64{itemID, groupID} {
			if id > 0 {
				set[id] = struct{}{}
			}
		}
	}
	b.mu.Unlock()
	s.badgeDirty(uid)
}

// unseenOf is uid's unseen items and groups, read when they are not in
// memory (a restart loses nothing). b.mu must be held.
func (s *Service) unseenOf(ctx context.Context, uid int64) (map[int64]struct{}, error) {
	b := &s.badges
	if set, ok := b.unseen[uid]; ok {
		return set, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT item_id, group_id FROM notify_events WHERE user_id=? AND push_on=1 AND seen_at IS NULL`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := map[int64]struct{}{}
	for rows.Next() {
		var item, group int64
		if err := rows.Scan(&item, &group); err != nil {
			return nil, err
		}
		for _, id := range []int64{item, group} {
			if id > 0 {
				set[id] = struct{}{}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if b.unseen == nil {
		b.unseen = map[int64]map[int64]struct{}{}
	}
	b.unseen[uid] = set
	return set, nil
}

// seriesOf is the series above item (the one its season is in, or its
// parent when that is no season: an album or a comic series is one as
// well), 0 when it has none. b.mu must be held.
func (s *Service) seriesOf(ctx context.Context, item int64) (int64, error) {
	b := &s.badges
	if id, ok := b.series[item]; ok {
		return id, nil
	}
	var id int64
	err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(CASE WHEN p.kind='season' THEN p.parent_id ELSE p.id END, 0)
		FROM items e JOIN items p ON p.id=e.parent_id WHERE e.id=?`, item).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		id, err = 0, nil
	}
	if err != nil {
		return 0, err
	}
	if b.series == nil || len(b.series) >= seriesCacheMax {
		b.series = map[int64]int64{}
	}
	b.series[item] = id
	return id, nil
}

// forgetUnseen drops uid's unseen things from memory: they are read again when
// needed (after something was marked seen they may be anything).
func (s *Service) forgetUnseen(uid int64) {
	b := &s.badges
	b.mu.Lock()
	delete(b.unseen, uid)
	b.mu.Unlock()
}

// SeenItem marks seen the push events of uid about item: those of the item
// itself, and (the item is an episode) of its series, whether the event
// names it as its item or as its group. A player calls it with
// every report, so an item nothing waits for costs no SQL: the profile's
// unseen things are in memory.
func (s *Service) SeenItem(ctx context.Context, uid, itemID int64) error {
	if s == nil || itemID <= 0 {
		return nil
	}
	b := &s.badges
	b.mu.Lock()
	set, err := s.unseenOf(ctx, uid)
	if err != nil || len(set) == 0 {
		b.mu.Unlock()
		return err
	}
	_, hit := set[itemID]
	series, err := s.seriesOf(ctx, itemID)
	if err != nil {
		b.mu.Unlock()
		return err
	}
	if _, ok := set[series]; ok && series > 0 {
		hit = true
	}
	b.mu.Unlock()
	if !hit {
		return nil
	}
	// the same things the memory keeps: an event about the item or its
	// series, as its item or as its group
	ids := []int64{itemID}
	if series > 0 {
		ids = append(ids, series)
	}
	in := db.In(len(ids))
	args := append([]any{s.now().Unix(), uid}, db.Args(ids)...)
	args = append(args, db.Args(ids)...)
	res, err := s.DB.ExecContext(ctx, `UPDATE notify_events SET seen_at=? WHERE user_id=? AND push_on=1 AND seen_at IS NULL
		AND (item_id IN `+in+` OR group_id IN `+in+`)`, args...)
	if err != nil {
		return err
	}
	s.markedSeen(uid, res)
	return nil
}

// markedSeen follows an UPDATE of seen_at: the profile's memory is read
// again, and when rows changed its badge did.
func (s *Service) markedSeen(uid int64, res sql.Result) {
	s.forgetUnseen(uid)
	if n, _ := res.RowsAffected(); n > 0 {
		s.badgeDirty(uid)
	}
}

// SeenGroup marks seen the push events of uid in group (groupOf; the app
// sends it when a notification is opened). A group nobody has is no error.
func (s *Service) SeenGroup(ctx context.Context, uid int64, group string) error {
	if s == nil || group == "" {
		return nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, item_id, group_id, key FROM notify_events WHERE user_id=? AND push_on=1 AND seen_at IS NULL`, uid)
	if err != nil {
		return err
	}
	var ids []any
	for rows.Next() {
		var id, item, grp int64
		var key string
		if err := rows.Scan(&id, &item, &grp, &key); err != nil {
			rows.Close()
			return err
		}
		if groupOf(item, grp, key) == group {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	now := s.now().Unix()
	for part := range slices.Chunk(ids, 500) {
		res, err := s.DB.ExecContext(ctx, `UPDATE notify_events SET seen_at=? WHERE seen_at IS NULL AND id IN `+db.In(len(part)),
			append([]any{now}, part...)...)
		if err != nil {
			return err
		}
		s.markedSeen(uid, res)
	}
	return nil
}

// SeenTopic marks seen all the push events of uid in topic: the page that
// shows them was opened (the requests of a kid, the downloads asked for),
// and some of them have no title to open. A topic nobody has is no error.
func (s *Service) SeenTopic(ctx context.Context, uid int64, topic string) error {
	if s == nil || topic == "" {
		return nil
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE notify_events SET seen_at=? WHERE user_id=? AND topic=? AND push_on=1 AND seen_at IS NULL`,
		s.now().Unix(), uid, topic)
	if err != nil {
		return err
	}
	s.markedSeen(uid, res)
	return nil
}

// SeenKeyAll marks seen the push events with key, of every profile that has
// one: the thing is dealt with for all (a request an admin answered). A
// message about it that has not gone yet is not sent.
func (s *Service) SeenKeyAll(ctx context.Context, key string) error {
	if s == nil {
		return nil
	}
	now := s.now().Unix()
	rows, err := s.DB.QueryContext(ctx, `UPDATE notify_events SET seen_at=?, push_sent_at=COALESCE(push_sent_at, ?)
		WHERE key=? AND push_on=1 AND seen_at IS NULL RETURNING user_id`, now, now, key)
	if err != nil {
		return err
	}
	var uids []int64
	for rows.Next() {
		var uid int64
		if err := rows.Scan(&uid); err != nil {
			rows.Close()
			return err
		}
		uids = append(uids, uid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, uid := range uids {
		s.forgetUnseen(uid)
		s.badgeDirty(uid)
	}
	// Telegram, which tells these at once, has nothing more to say of it
	// (one already on its way goes)
	_, err = s.DB.ExecContext(ctx, `UPDATE notify_events SET tg_sent_at=? WHERE key=? AND tg_sent_at IS NULL AND tg_sending_at IS NULL`, now, key)
	return err
}

// personOf is the person a history belongs to: the owner of a managed
// account (a device on a separate history reports under it), else uid
// itself. The push events are the person's, so what the account plays is
// seen by the person. Answers are kept for ownerTTL.
func (s *Service) personOf(ctx context.Context, uid int64) (int64, error) {
	b := &s.badges
	now := s.now()
	b.ownMu.Lock()
	o, ok := b.owners[uid]
	b.ownMu.Unlock()
	if ok && now.Sub(o.at) < ownerTTL && now.Sub(o.at) >= 0 {
		return o.id, nil
	}
	var owner sql.NullInt64
	err := s.DB.QueryRowContext(ctx, `SELECT owner_id FROM users WHERE id=?`, uid).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if err != nil {
		return 0, err
	}
	id := uid
	if owner.Valid {
		id = owner.Int64
	}
	b.ownMu.Lock()
	if b.owners == nil || len(b.owners) >= ownerCacheMax {
		b.owners = map[int64]ownerAt{}
	}
	b.owners[uid] = ownerAt{id, now}
	b.ownMu.Unlock()
	return id, nil
}

// SeenPlayed is SeenItem for a report of a player: the history it was
// recorded under (historyUID) may be a managed account's, and the events
// are its person's.
func (s *Service) SeenPlayed(ctx context.Context, historyUID, itemID int64) error {
	if s == nil || itemID <= 0 {
		return nil
	}
	uid, err := s.personOf(ctx, historyUID)
	if err != nil {
		return err
	}
	return s.SeenItem(ctx, uid, itemID)
}
