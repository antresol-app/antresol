package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
)

// The interface language of a profile in the apps:
//   - GET /api/me/ui-language: {"language": the profile's choice ("" none),
//     "effective": what the apps show: the choice; "" without one, and the
//     apps follow the device's language}
//   - PUT /api/me/ui-language {"language": "ru" | "en" | ""}: "" goes back to
//     the profile's language.
func mountUILanguage(r chi.Router, h *lib) {
	r.Get("/api/me/ui-language", h.myUILanguage)
	r.Put("/api/me/ui-language", h.putMyUILanguage)
}

// uiLanguages are the languages the apps' interfaces have.
var uiLanguages = map[string]bool{"ru": true, "en": true}

func (h *lib) chosenUILanguage(ctx context.Context, uid int64) (string, error) {
	var l string
	err := h.DB.QueryRowContext(ctx, `SELECT lang FROM ui_prefs WHERE user_id=?`, uid).Scan(&l)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return l, err
}

// uiLanguageIfAny is the language profile uid chose ("" with none, or
// on a server without the store).
func (h *lib) uiLanguageIfAny(ctx context.Context, uid int64) (string, error) {
	if h.DB == nil {
		return "", nil
	}
	return h.chosenUILanguage(ctx, uid)
}

// effectiveUILanguage is the language profile uid is spoken to in: its
// choice, else its device's (the request's own when uid makes it, else the
// one its devices last stated), else, with no device heard from since the
// start, the first of its audio languages the apps speak.
func (h *lib) effectiveUILanguage(ctx context.Context, uid int64) (chosen, effective string, err error) {
	chosen, err = h.chosenUILanguage(ctx, uid)
	if err != nil || chosen != "" {
		return chosen, chosen, err
	}
	if l, ok := i18n.Stated(ctx); ok {
		if u, signed := auth.UserFrom(ctx); signed && u.ID == uid {
			return "", l, nil
		}
	}
	if l, ok := h.DeviceLanguages.Of(uid); ok {
		return "", l, nil
	}
	p, err := h.prefsFor(ctx, uid)
	if err != nil {
		return "", "", err
	}
	return "", firstUILanguage(p.AudioLangs), nil
}

// firstUILanguage is the first of langs (tags such as "en-US") the apps'
// interfaces have, "" with none.
func firstUILanguage(langs []string) string {
	for _, l := range langs {
		if l = primaryLang(strings.TrimSpace(l)); uiLanguages[l] {
			return l
		}
	}
	return ""
}

func (h *lib) myUILanguage(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	chosen, err := h.chosenUILanguage(r.Context(), u.ID)
	if err != nil {
		internalErr(w, r, "ui language", err)
		return
	}
	// without a choice the apps follow the device («» — not the audio
	// languages: an English iPhone shows English)
	writeJSON(w, http.StatusOK, map[string]string{"language": chosen, "effective": chosen})
}

func (h *lib) putMyUILanguage(w http.ResponseWriter, r *http.Request) {
	u := userOf(r)
	var in struct {
		Language string `json:"language"`
	}
	if !decode(w, r, &in) {
		return
	}
	l := strings.ToLower(strings.TrimSpace(in.Language))
	var err error
	switch {
	case l == "":
		_, err = h.DB.ExecContext(r.Context(), `DELETE FROM ui_prefs WHERE user_id=?`, u.ID)
	case uiLanguages[l]:
		_, err = h.DB.ExecContext(r.Context(), `INSERT INTO ui_prefs (user_id, lang) VALUES (?,?)
		  ON CONFLICT (user_id) DO UPDATE SET lang=excluded.lang, updated_at=strftime('%Y-%m-%dT%H:%M:%SZ','now')`, u.ID, l)
	default:
		writeErr(w, r, http.StatusBadRequest, "Неизвестный язык интерфейса")
		return
	}
	if err != nil {
		internalErr(w, r, "ui language", err)
		return
	}
	h.myUILanguage(w, r)
}
