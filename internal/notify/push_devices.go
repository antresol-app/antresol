package notify

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
)

// Push platforms: where a registered app is reached.
const (
	// PushAPNs and PushAPNsSandbox: an iPhone, by Apple's production or
	// development service (a build from Xcode).
	PushAPNs        = "apns"
	PushAPNsSandbox = "apns-sandbox"
	// PushFCM: an Android with Google services.
	PushFCM = "fcm"
	// PushPoll: an Android without them. It has no token and nothing goes to
	// the relay; its messages wait in push_outbox for the app to fetch.
	PushPoll = "poll"
)

const (
	// pushKeyLen is the device key: AES-256.
	pushKeyLen = 32
	// maxPushToken is the longest token taken (an FCM token is about 160
	// characters, an APNs one 64 hex digits; this leaves room to grow).
	maxPushToken = 4096
)

// Errors of RegisterPush.
var (
	ErrBadPlatform  = errors.New("notify: not a push platform")
	ErrBadKey       = errors.New("notify: a push key is 32 bytes")
	ErrBadPushToken = errors.New("notify: a push token is missing or too long")
)

// PushDevice is an app session that asked to be told by push: where to
// reach it and the key its messages are encrypted with. SessionToken is the
// hash the sessions table keeps (auth.TokenHash), so the device goes with
// its session; Kid names the key to the app (the associated data of the
// encryption).
type PushDevice struct {
	SessionToken, Kid, Platform, Token, Lang string
	UserID                                   int64
	Key                                      []byte
	CreatedAt                                time.Time
}

// check reports why d cannot be registered. A token is needed on every
// platform but poll, which has none to give (it may send one; it is kept
// as given and never used).
func (d PushDevice) check() error {
	switch d.Platform {
	case PushAPNs, PushAPNsSandbox, PushFCM:
		if d.Token == "" {
			return ErrBadPushToken
		}
	case PushPoll:
	default:
		return ErrBadPlatform
	}
	if len(d.Token) > maxPushToken {
		return ErrBadPushToken
	}
	if len(d.Key) != pushKeyLen {
		return ErrBadKey
	}
	return nil
}

// RegisterPush records that the session with the hash sessionTokenHash, of
// profile uid, is to be told by push at d (its Platform, Token, Key and
// Lang; the rest is the server's) and returns the new kid, 16 random bytes
// in hex. It replaces the session's earlier registration, and takes the
// token over from any other row, of any profile: an install keeps one
// token, so after another profile signs in on it only that profile hears.
// A poll device has no token to take. A session that registers again keeps
// the moment it first registered (CreatedAt: what its poll feed starts
// from), so a refreshed token or key loses no message it has not fetched.
// The session must be uid's (auth.ErrNotFound otherwise); nothing changes
// then, nor when d is refused.
// A profile the token is taken from that is left without a device is done
// with what waited for push (pushGone; a failure there is only logged).
func (s *Service) RegisterPush(ctx context.Context, sessionTokenHash string, uid int64, d PushDevice) (kid string, err error) {
	if err := d.check(); err != nil {
		return "", err
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	kid = hex.EncodeToString(b)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	created := s.now().Unix()
	if err := tx.QueryRowContext(ctx, `SELECT created_at FROM push_devices WHERE session_token=? AND user_id=?`, sessionTokenHash, uid).Scan(&created); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var others []int64
	if d.Token != "" {
		if others, err = pushOwners(ctx, tx, `platform=? AND token=? AND user_id<>?`, d.Platform, d.Token, uid); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM push_devices WHERE platform=? AND token=?`, d.Platform, d.Token); err != nil {
			return "", err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM push_devices WHERE session_token=?`, sessionTokenHash); err != nil {
		return "", err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO push_devices(session_token, user_id, kid, platform, token, key, lang, created_at)
		SELECT ?,?,?,?,?,?,?,? WHERE EXISTS (SELECT 1 FROM sessions WHERE token=? AND user_id=?)`,
		sessionTokenHash, uid, kid, d.Platform, d.Token, d.Key, d.Lang, created, sessionTokenHash, uid)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", auth.ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	// the device is registered whatever the tidying of the others does
	if err := s.pushGone(ctx, others); err != nil {
		s.log().Warn("notify: push devices taken over", "err", err)
	}
	return kid, nil
}

// pushOwners are the profiles of the devices where (a condition on
// push_devices) holds.
func pushOwners(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, where string, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT user_id FROM push_devices WHERE `+where, args...)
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

// UnregisterPush ends the session's push registration (the app turned push
// off or signs out); a session with none is fine. A profile left without a
// device is done with what waited for push (pushGone).
func (s *Service) UnregisterPush(ctx context.Context, sessionTokenHash string) error {
	uids, err := pushOwners(ctx, s.DB, `session_token=?`, sessionTokenHash)
	if err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM push_devices WHERE session_token=?`, sessionTokenHash); err != nil {
		return err
	}
	return s.pushGone(ctx, uids)
}

// PushDevices are uid's registered devices, the earliest first.
func (s *Service) PushDevices(ctx context.Context, uid int64) ([]PushDevice, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT session_token, user_id, kid, platform, token, key, lang, created_at
		FROM push_devices WHERE user_id=? ORDER BY created_at, rowid`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PushDevice{}
	for rows.Next() {
		var d PushDevice
		var at int64
		if err := rows.Scan(&d.SessionToken, &d.UserID, &d.Kid, &d.Platform, &d.Token, &d.Key, &d.Lang, &at); err != nil {
			return nil, err
		}
		d.CreatedAt = time.Unix(at, 0)
		out = append(out, d)
	}
	return out, rows.Err()
}

// DropPushToken deletes the devices at token on platform (the relay said it
// is dead: the app was removed). An empty token names no device. A profile
// left without a device is done with what waited for push (pushGone).
func (s *Service) DropPushToken(ctx context.Context, platform, token string) error {
	if token == "" {
		return nil
	}
	uids, err := pushOwners(ctx, s.DB, `platform=? AND token=?`, platform, token)
	if err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM push_devices WHERE platform=? AND token=?`, platform, token); err != nil {
		return err
	}
	return s.pushGone(ctx, uids)
}
