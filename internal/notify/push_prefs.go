package notify

import (
	"context"
	"slices"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
)

// Push is the third channel, beside mail and Telegram: a profile hears by
// push while it has a registered app (push_devices), on topics of its own
// (notify_push_prefs) that are chosen apart from the letters'. A topic with
// no row takes its default (Prefs.pushDefault), so registering writes no rows;
// every topic is off while the profile has no device. Service profiles
// never hear by push.
//
// An event waits for push when push_on is 1 and push_sent_at is NULL: it
// was queued while the profile had a device and the topic on for push.
// When the profile loses its last device by the server's own hand
// (UnregisterPush, DropPushToken, a token taken over by RegisterPush) what
// waited for push is done at once (dropOff). A device that goes with its
// session (signing out, the profile deleted) is removed by the database,
// where no Go code runs: what waited for it is left, and the push sender
// marks it done when it finds the profile has no device.

// pushDefaultOn are the core's push topics on without a row; every other
// core topic (ServerHealth) is off. An addon's topic is on without a row only
// when its manifest says it is personal (AddonTopic.Personal); any other
// addon topic is off.
var pushDefaultOn = map[string]bool{
	Episodes: true, Available: true, Requests: true, RequestPending: true, Together: true,
}

// pushDefault is topic's push choice when the profile made none.
func (p Prefs) pushDefault(topic string) bool {
	return pushDefaultOn[topic] || p.push.personal[topic]
}

// PushPrefs are a profile's push settings: its devices (answers only) and
// its push topics. A save changes the topics it lists and no other.
type PushPrefs struct {
	Devices []PushDeviceView `json:"devices"`
	Topics  []PushTopic      `json:"topics"`
}

// PushTopic is the push choice for one topic; Title names it in the
// asker's language (answers only).
type PushTopic struct {
	Topic string `json:"topic"`
	Title string `json:"title"`
	On    bool   `json:"on"`
}

// PushDeviceView is a registered device as its session names it.
type PushDeviceView struct {
	Kid      string    `json:"kid"`
	Name     string    `json:"name"`
	Model    string    `json:"model"`
	LastSeen time.Time `json:"lastSeen"`
}

// pushState is what Prefs knows of push: the topic rows and the devices.
type pushState struct {
	rows map[string]pushRow
	// personal: the addon topics the manifests declare personal (read with
	// the rows, from the addons installed and on)
	personal map[string]bool
	// devices: how many the profile has; firstAt: when the first of them
	// was registered (Unix seconds), what a default topic is on since
	devices int
	firstAt int64
}

type pushRow struct {
	on   bool
	onAt int64
}

// pushActive: the profile has a push device.
func (p Prefs) pushActive() bool { return p.push.devices > 0 }

// PushOn reports whether topic is on for push: the profile's choice, else
// the default; off while the profile has no device.
func (p Prefs) PushOn(topic string) bool {
	if !p.pushActive() {
		return false
	}
	if r, ok := p.push.rows[topic]; ok {
		return r.on
	}
	return p.pushDefault(topic)
}

// pushStored is topic's push choice whatever the devices (a row, else the
// default) and since when it is on.
func (p Prefs) pushStored(topic string) (on bool, since int64) {
	if r, ok := p.push.rows[topic]; ok {
		return r.on, r.onAt
	}
	return p.pushDefault(topic), p.push.firstAt
}

// mailWants, chatWants and pushWants: the channel works for the profile
// and has topic on.
func (p Prefs) mailWants(topic string) bool { return p.emailActive() && p.On(topic) }
func (p Prefs) chatWants(topic string) bool {
	if tgInstant[topic] {
		// told at once, on the switch it shares with push (telegram_instant.go)
		return p.telegramActive() && p.instantOn(topic)
	}
	return p.telegramActive() && p.On(topic)
}
func (p Prefs) pushWants(topic string) bool { return p.PushOn(topic) }

// wants: some channel of the profile would tell it of topic.
func (p Prefs) wants(topic string) bool {
	return p.mailWants(topic) || p.chatWants(topic) || p.pushWants(topic)
}

// loadPush reads uid's push rows and devices into p. A service profile's
// devices do not count.
func (s *Service) loadPush(ctx context.Context, uid int64, p *Prefs) error {
	p.push = pushState{rows: map[string]pushRow{}, personal: s.personalTopics(ctx)}
	p.Push = PushPrefs{Devices: []PushDeviceView{}, Topics: []PushTopic{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT topic, enabled, on_at FROM notify_push_prefs WHERE user_id=?`, uid)
	if err != nil {
		return err
	}
	for rows.Next() {
		var t string
		var r pushRow
		if err := rows.Scan(&t, &r.on, &r.onAt); err != nil {
			rows.Close()
			return err
		}
		p.push.rows[t] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = s.DB.QueryContext(ctx, `SELECT d.kid, d.created_at, COALESCE(se.device_name, ''), COALESCE(se.device_model, ''), COALESCE(se.last_seen, '')
		FROM push_devices d JOIN users u ON u.id=d.user_id AND u.service=0
		LEFT JOIN sessions se ON se.token=d.session_token
		WHERE d.user_id=? ORDER BY d.created_at, d.rowid`, uid)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v PushDeviceView
		var at int64
		var seen string
		if err := rows.Scan(&v.Kid, &at, &v.Name, &v.Model, &seen); err != nil {
			return err
		}
		if t, err := time.Parse(time.RFC3339, seen); err == nil {
			v.LastSeen = t
		}
		if p.push.devices == 0 {
			p.push.firstAt = at
		}
		p.push.devices++
		p.Push.Devices = append(p.Push.Devices, v)
	}
	return rows.Err()
}

// PushTopics are the push topics u may turn on (TopicsFor) with p's
// choices, titled in lang.
func (s *Service) PushTopics(ctx context.Context, u auth.User, p Prefs, lang string) []PushTopic {
	out := []PushTopic{}
	for _, t := range s.TopicsFor(ctx, u) {
		on, _ := p.pushStored(t)
		out = append(out, PushTopic{Topic: t, Title: s.TopicHeading(ctx, lang, t), On: on})
	}
	return out
}

// setPushTopics saves the push choices in for uid, of the topics in
// allowed only; a topic turned on is on from now.
func (s *Service) setPushTopics(ctx context.Context, uid int64, old Prefs, in []PushTopic, allowed []string) error {
	now := s.now().Unix()
	for _, t := range in {
		if !slices.Contains(allowed, t.Topic) {
			continue
		}
		was, since := old.pushStored(t.Topic)
		if t.On && !was || since == 0 {
			since = now
		}
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO notify_push_prefs(user_id, topic, enabled, on_at) VALUES(?,?,?,?)
			ON CONFLICT(user_id, topic) DO UPDATE SET enabled=excluded.enabled, on_at=excluded.on_at`,
			uid, t.Topic, b2i(t.On), since); err != nil {
			return err
		}
	}
	return nil
}

// SetPush saves the push choices in for u and leaves everything else of the
// profile as it is (SetPrefs replaces the whole object, the letters' side
// included): the topics in in that u may turn on are changed, no other.
// What waited for a topic turned off is let go. It answers the profile's
// push settings.
func (s *Service) SetPush(ctx context.Context, u auth.User, in []PushTopic) (PushPrefs, error) {
	old, err := s.Prefs(ctx, u.ID)
	if err != nil {
		return PushPrefs{}, err
	}
	if err := s.setPushTopics(ctx, u.ID, old, in, s.TopicsFor(ctx, u)); err != nil {
		return PushPrefs{}, err
	}
	p, err := s.Prefs(ctx, u.ID)
	if err != nil {
		return PushPrefs{}, err
	}
	if err := s.dropOff(ctx, u.ID, p); err != nil {
		return PushPrefs{}, err
	}
	p.Push.Topics = s.PushTopics(ctx, u, p, p.Language())
	return p.Push, nil
}

// pushGone tidies after devices were removed from the profiles uids: one
// left without a device is done with what waited for push (dropOff).
func (s *Service) pushGone(ctx context.Context, uids []int64) error {
	for _, uid := range uids {
		p, err := s.Prefs(ctx, uid)
		if err != nil {
			return err
		}
		if p.pushActive() {
			continue
		}
		if err := s.dropOff(ctx, uid, p); err != nil {
			return err
		}
	}
	return nil
}
