package api

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
	"github.com/go-chi/chi/v5"
)

// deviceIDRe: the id the native app keeps for this install.
var deviceIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{8,64}$`)

// clip trims s and cuts it to n runes.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		s = strings.TrimSpace(string(r[:n]))
	}
	return s
}

// deviceBody is the device an app names when it pairs or signs in.
type deviceBody struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Model   string `json:"model"`
	Version string `json:"version"`
	// Platform: what the app runs on (auth.Platform*; "" or absent: an app
	// that does not say, never offered as a TV).
	Platform string `json:"platform"`
}

// info is the device as auth keeps it (the names clipped).
func (d deviceBody) info() auth.DeviceInfo {
	return auth.DeviceInfo{ID: d.ID, Name: clip(d.Name, 100), Model: clip(d.Model, 64), Version: clip(d.Version, 64), Platform: d.Platform}
}

// msgBadPlatform answers a request to set the platform that names none.
const msgBadPlatform = "Неизвестная платформа"

// checkDevice answers 400 for a device that names no usable id; it reports
// whether the request may go on. Any platform is accepted (an unknown one
// is kept as auth.PlatformOther, never a TV).
func checkDevice(w http.ResponseWriter, r *http.Request, d deviceBody) bool {
	if !deviceIDRe.MatchString(d.ID) {
		writeErr(w, r, http.StatusBadRequest, "Не указано устройство")
		return false
	}
	return true
}

// deviceToken signs the native app in: the same password checks as the web
// login, but the answer carries a device token instead of a cookie. With a
// memberId the device opens the Family userId with that member's own
// password (checkMember).
func (a *authAPI) deviceToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserID   int64      `json:"userId"`
		Password string     `json:"password"`
		Device   deviceBody `json:"device"`
		// MemberID: the member of the Family userId whose password is typed (0: userId's own).
		MemberID int64 `json:"memberId"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !checkDevice(w, r, in.Device) {
		return
	}
	var (
		u  auth.User
		ok bool
	)
	if in.MemberID != 0 {
		u, ok = a.checkMember(w, r, in.UserID, in.MemberID, in.Password)
	} else {
		u, ok = a.checkLogin(w, r, in.UserID, in.Password)
	}
	if !ok {
		return
	}
	tok, err := a.sessions.CreateDevice(r.Context(), u.ID, in.Device.info())
	if err != nil {
		log.Printf("auth: device token for profile %d: %v", u.ID, err)
		writeErr(w, r, http.StatusInternalServerError, "Что-то пошло не так")
		return
	}
	if in.MemberID != 0 {
		log.Printf("auth: profile %d signed a device in to Family %d with its own password", in.MemberID, u.ID)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Token string `json:"token"`
		User  me     `json:"user"`
	}{tok, a.meOf(r, u)})
}

// checkMember is checkLogin for a device that opens the Family familyID with
// the own password of its member memberID; it returns the Family. The checks
// run in this order:
//  1. familyID is no Family: 400;
//  2. memberID is no member of it: 403;
//  3. the member is a kid (a kid never opens a Family): 403;
//  4. the member has no password (an empty one would verify): 403;
//  5. outside the home network, the Family has no password (as for any
//     profile, see checkLogin): 403;
//  6. the member's password, by checkLogin on the member: its throttle keys,
//     401 for a wrong one.
//
// The first five do not look at the password and do not count a failed
// attempt: a 403 after the right password against a 401 after a wrong one,
// or a lock after five tries, would tell the password from outside. On false
// the response has been written.
func (a *authAPI) checkMember(w http.ResponseWriter, r *http.Request, familyID, memberID int64, password string) (auth.User, bool) {
	ctx := r.Context()
	family, err := a.users.GetPerson(ctx, familyID)
	if errors.Is(err, auth.ErrNotFound) || err == nil && !family.IsFamily {
		writeErr(w, r, http.StatusBadRequest, "Это не профиль «Семья»")
		return auth.User{}, false
	}
	if err != nil {
		storeErr(w, r, err)
		return auth.User{}, false
	}
	member, err := a.users.GetPerson(ctx, memberID)
	isMember := false
	if err == nil {
		isMember, err = a.users.IsFamilyMember(ctx, familyID, memberID)
	}
	if err != nil && !errors.Is(err, auth.ErrNotFound) { // no such profile: no member
		storeErr(w, r, err)
		return auth.User{}, false
	}
	switch {
	case !isMember:
		writeErr(w, r, http.StatusForbidden, msgNotFamilyMember(ctx, family))
		return auth.User{}, false
	case member.IsKid:
		writeErr(w, r, http.StatusForbidden, i18n.T(ctx, msgPairKidFamily))
		return auth.User{}, false
	case !member.HasPassword:
		writeErr(w, r, http.StatusForbidden, i18n.T(ctx, "У «%s» нет пароля — подтвердите вход на телефоне", member.Name))
		return auth.User{}, false
	case !a.net.IsTrusted(r) && !family.HasPassword:
		log.Printf("auth: passwordless login for profile %d refused from %s (not the home network)", familyID, a.net.ClientKey(r))
		writeErr(w, r, http.StatusForbidden, auth.MsgRemotePasswordless)
		return auth.User{}, false
	}
	if _, ok := a.checkLogin(w, r, memberID, password); !ok {
		return auth.User{}, false
	}
	return family, true
}

// mediaKeyTTL is how long an app's media key works: a long film with
// pauses, or a night of AirPlay, without asking again.
const mediaKeyTTL = 12 * time.Hour

// webMediaKeyTTL: a browser's key is for one AirPlay sitting. The player
// asks for a new one with at least an hour left on every session it starts
// on a receiver (a seek, the next part, a restart after a refused segment),
// so a key that runs out mid-film costs one restart at the same place.
const webMediaKeyTTL = 4 * time.Hour

// mountDevices: «Устройства», the native apps signed in to the caller's
// profile, and media keys (inside the session guard; keys nil: no media
// keys) for the app's player and for AirPlay from the web player: the
// receiver fetches the stream itself, without the browser's cookie. A key
// is asked for with the session itself (a cookie or a Bearer token, never
// another key) and ends with that session (sign-out, a revoked device).
func mountDevices(r chi.Router, sessions *auth.Sessions, keys *auth.MediaKeys) {
	if keys != nil {
		r.Post("/api/auth/media-key", func(w http.ResponseWriter, r *http.Request) {
			sess, _ := auth.SessionFrom(r.Context())
			tok := auth.TokenFrom(r.Context())
			if tok == "" {
				writeErr(w, r, http.StatusUnauthorized, "Нужно войти")
				return
			}
			ttl := mediaKeyTTL
			if sess.Kind == auth.KindWeb {
				ttl = webMediaKeyTTL
			}
			key, exp := keys.Issue(sess, tok, ttl)
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]string{"key": key, "expiresAt": exp.UTC().Format(time.RFC3339)})
		})
	}
	// the app says what it runs on (a TV app: «tvos», «androidtv»), as
	// the sign-in does; an app signed in before the field existed says it
	// once, on its next start. The app declares it itself: on a home server
	// a profile can only misname its own device.
	r.Patch("/api/me/device", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Platform *string `json:"platform"`
		}
		if !decode(w, r, &in) {
			return
		}
		sess, ok := auth.SessionFrom(r.Context())
		if !ok || sess.Kind != auth.KindNative {
			writeErr(w, r, http.StatusForbidden, "Платформу сообщает только приложение")
			return
		}
		if in.Platform == nil {
			writeErr(w, r, http.StatusBadRequest, msgBadPlatform)
			return
		}
		switch err := sessions.SetPlatform(r.Context(), userOf(r).ID, sess.ID, *in.Platform); {
		case errors.Is(err, auth.ErrNotFound):
			writeErr(w, r, http.StatusNotFound, "Устройство не найдено")
		case err != nil:
			internalErr(w, r, "device platform", err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	// «Устройства» of the profile: its own devices, an admin's too (the
	// server's list of every profile's devices is /api/admin/devices, in
	// «Профили»; a profile's settings show only what is the profile's)
	r.Get("/api/me/devices", func(w http.ResponseWriter, r *http.Request) {
		u := userOf(r)
		cur, _ := auth.SessionFrom(r.Context())
		list, err := sessions.Devices(r.Context(), u.ID)
		if err != nil {
			internalErr(w, r, "devices", err)
			return
		}
		out := make([]deviceView, 0, len(list))
		for _, s := range list {
			out = append(out, deviceViewOf(s, cur.ID, u.Name, u.Avatar, u.Photo))
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"items": out})
	})
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAdmin)
		// every profile's devices, by the profile signed in on each
		r.Get("/api/admin/devices", func(w http.ResponseWriter, r *http.Request) {
			cur, _ := auth.SessionFrom(r.Context())
			list, err := sessions.AllDevices(r.Context())
			if err != nil {
				internalErr(w, r, "devices", err)
				return
			}
			out := make([]deviceView, 0, len(list))
			for _, d := range list {
				out = append(out, deviceViewOf(d.Session, cur.ID, d.UserName, d.UserAvatar, d.UserPhoto))
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"items": out})
		})
		// an admin signs out any profile's device
		r.Delete("/api/admin/devices/{id}", func(w http.ResponseWriter, r *http.Request) {
			err := auth.ErrNotFound
			if id, ok := pathID(r, "id"); ok {
				err = sessions.RevokeAnyDevice(r.Context(), id)
			}
			deviceRevoked(w, r, err)
		})
	})
	r.Delete("/api/me/devices/{id}", func(w http.ResponseWriter, r *http.Request) {
		err := auth.ErrNotFound
		if id, ok := pathID(r, "id"); ok {
			// the caller's own device, an admin's too (any profile's: /api/admin/devices)
			err = sessions.RevokeDevice(r.Context(), userOf(r).ID, id)
		}
		deviceRevoked(w, r, err)
	})
}

// deviceView is a device of GET /api/me/devices and /api/admin/devices.
type deviceView struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"` // native | web (a browser)
	Name      string `json:"name"`
	Model     string `json:"model"`
	Version   string `json:"version"`
	CreatedAt string `json:"createdAt"`
	LastSeen  string `json:"lastSeen"`
	Current   bool   `json:"current"`
	// the profile signed in on it
	UserID     int64  `json:"userId"`
	UserName   string `json:"userName"`
	UserAvatar string `json:"userAvatar"`
	UserPhoto  string `json:"userPhoto,omitempty"`
	// History: the managed account the device writes its history
	// into (null: the profile's own)
	History *historyRef `json:"history"`
}

func deviceViewOf(s auth.Session, current int64, name, avatar, photo string) deviceView {
	return deviceView{s.ID, s.Kind, s.Device.Name, s.Device.Model, s.Device.Version,
		s.CreatedAt.UTC().Format(time.RFC3339), s.LastSeen.UTC().Format(time.RFC3339), s.ID == current, s.UserID, name, avatar, photo, historyOf(s)}
}

// deviceRevoked answers a sign-out of a device: 204, or 404 when there is none to sign out.
func deviceRevoked(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, auth.ErrNotFound) {
		writeErr(w, r, http.StatusNotFound, "Устройство не найдено")
		return
	}
	if err != nil {
		internalErr(w, r, "revoke device", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
