package api

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/go-chi/chi/v5"
)

// TVSignInSwitch is the admin's «Вход на ТВ» setting as the server reads it:
// Remember is Deps.TVRememberProfiles. Apply, called with every settings load
// and save, sets it; the zero value asks at every change of profile.
type TVSignInSwitch struct{ on atomic.Bool }

// Apply takes «Вход на ТВ» from the settings in force.
func (s *TVSignInSwitch) Apply(a AppSettings) { s.on.Store(a.TVRememberProfiles) }

// Remember says whether a TV keeps every profile that signed in on it.
func (s *TVSignInSwitch) Remember(context.Context) bool { return s.on.Load() }

// mountTVSignIn: GET /api/auth/tv-signin, {"tvRememberProfiles": bool}, open
// like /api/profiles: a TV reads «Вход на ТВ» before anyone is signed in, and
// a TV that is signed in asks again (the admin may change it). Never cached.
// A server without it answers 404, which an app takes for the old behaviour.
func mountTVSignIn(r chi.Router, remember func(context.Context) bool) {
	r.Get("/api/auth/tv-signin", func(w http.ResponseWriter, r *http.Request) {
		on := remember != nil && remember(r.Context())
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]bool{"tvRememberProfiles": on})
	})
}
