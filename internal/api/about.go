package api

import (
	"context"
	"encoding/json"
	"net/http"

	antresol "github.com/antresol-app/antresol"
	"github.com/antresol-app/antresol/internal/discovery"
	"github.com/antresol-app/antresol/internal/version"
	"github.com/go-chi/chi/v5"
)

// aboutInfo is GET /api/about: what runs here and where its source is
// (AGPL §13). sourceUrl is left out when the build offers no link.
//
// minClientProto and androidApp are for the native apps, which read this
// at start: the lowest client protocol level of each platform (an app below
// it shows «Обновите Антресоль») and the Android apps' latest release (left
// out while unknown), for «Доступно обновление».
type aboutInfo struct {
	Version        string         `json:"version"`
	Commit         string         `json:"commit"`
	License        string         `json:"license"`
	SourceURL      string         `json:"sourceUrl,omitempty"`
	MinClientProto map[string]int `json:"minClientProto"`
	AndroidApp     *appRelease    `json:"androidApp,omitempty"`
}

// mountAbout serves the source offer and the licence texts. Public: no
// session, so the sign-in screens can show the link too.
// appRelease (optional) fetches the Android apps' latest GitHub release.
func mountAbout(r chi.Router, appRelease func(ctx context.Context) (tag, page, body string, err error)) {
	base := aboutInfo{Version: version.Version, Commit: version.BuildCommit(), License: antresol.SPDX, SourceURL: version.SourceLink(),
		MinClientProto: minClientProto}
	var releases *appReleases
	if appRelease != nil {
		releases = &appReleases{fetch: appRelease}
		releases.refresh() // known before the first app asks
	}
	r.Get("/api/about", func(w http.ResponseWriter, _ *http.Request) {
		info := base
		if releases != nil {
			if rel, ok := releases.current(); ok {
				info.AndroidApp = &rel
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		json.NewEncoder(w).Encode(info)
	})
	text := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte(body))
		}
	}
	r.Get("/api/about/license", text(antresol.License))
	r.Get("/api/about/third-party", text(antresol.ThirdPartyLicenses))
}

// mountLocalName is GET /api/about/local: the server's name on the home
// network and the URL a browser there opens (http://antresol.local:8420),
// or why there is none (state: off, probing, bridge, failed). Behind a
// session: the state tells how the server is run.
func mountLocalName(r chi.Router, st *discovery.Status) {
	r.Get("/api/about/local", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		writeJSON(w, http.StatusOK, st.Get())
	})
}
