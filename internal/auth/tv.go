package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"
)

// What an app says it runs on (DeviceInfo.Platform).
const (
	PlatformIOS       = "ios"
	PlatformIPadOS    = "ipados"
	PlatformAndroid   = "android"
	PlatformTVOS      = "tvos"
	PlatformAndroidTV = "androidtv"
	PlatformWeb       = "web"
	// PlatformOther is kept for any other value an app names (a platform
	// newer than this server): it is accepted, and is never a TV.
	PlatformOther = "other"
)

// platforms are the values kept as named; "" (not said) is one too.
var platforms = []string{"", PlatformIOS, PlatformIPadOS, PlatformAndroid, PlatformTVOS, PlatformAndroidTV, PlatformWeb}

// tvPlatforms are the platforms of a TV, the targets of «Продолжить на TV».
var tvPlatforms = []string{PlatformTVOS, PlatformAndroidTV}

// NormalPlatform is the platform as it is kept: "" or one of the Platform*
// values as named, PlatformOther for anything else. An app newer than the
// server may name a platform the server does not know: it signs in and
// pairs all the same, and is not taken for a TV.
func NormalPlatform(p string) string {
	if slices.Contains(platforms, p) {
		return p
	}
	return PlatformOther
}

// IsTV: the session's app said it is a TV (tvOS or Android TV). A session
// without a platform is never one, whatever its model says: an app older
// than the field has no way to show an offer, so it is not offered one.
func IsTV(s Session) bool { return slices.Contains(tvPlatforms, s.Device.Platform) }

// DeviceKey is the public name of a device in «Продолжить на TV»: the
// opaque key the apps and the web send a TV by, so a device id (what an app
// signs in with) is never handed to another profile.
func DeviceKey(deviceID string) string {
	sum := sha256.Sum256([]byte("sendto:" + deviceID))
	return hex.EncodeToString(sum[:])[:16]
}

// SetPlatform records the platform the app of the native session id of
// userID says it runs on ("" clears it; an unknown one is kept as
// PlatformOther, see NormalPlatform),
// ErrNotFound for another profile's session or a browser's. The app says it
// on start and when it switches to a profile it kept the token of, so the
// session counts as used now (last_seen, not throttled): TVs names the
// TV's profile at once.
func (s *Sessions) SetPlatform(ctx context.Context, userID, id int64, platform string) error {
	platform = NormalPlatform(platform)
	res, err := s.db.ExecContext(ctx, `UPDATE sessions SET platform=?, last_seen=strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE rowid=? AND user_id=? AND kind=?`, platform, id, userID, KindNative)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// TVs lists the TVs of the server that were on (a session used) since: one
// row per device id, by its freshest session, so a TV two profiles signed
// in on is one TV, the one of the profile that used it last. A device whose
// freshest session did not say it is a TV is not one; the most recently used
// TV is first.
func (s *Sessions) TVs(ctx context.Context, since time.Time) ([]FamilyDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+familyDeviceCols+`
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.kind = ? AND s.device_id <> '' AND u.service = 0 AND s.platform IN (?,?) AND s.last_seen >= ?
		AND s.rowid = (SELECT t.rowid FROM sessions t JOIN users tu ON tu.id = t.user_id
			WHERE t.kind = s.kind AND t.device_id = s.device_id AND tu.service = 0
			ORDER BY t.last_seen DESC, t.rowid DESC LIMIT 1)
		ORDER BY s.last_seen DESC, s.rowid DESC`,
		KindNative, tvPlatforms[0], tvPlatforms[1], since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	return s.scanFamilyDevices(ctx, rows)
}
