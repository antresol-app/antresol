package api

import (
	"mime"
	"net/http"
	"strings"

	"github.com/antresol-app/antresol/internal/auth"
)

// csrf guards every state-changing request. The session cookie is
// SameSite=Lax, which does not stop requests from sibling subdomains (they
// are "same-site"), so:
//   - Sec-Fetch-Site must be same-origin/none, or, from browsers that do not
//     send it, Origin must match Host (http.CrossOriginProtection);
//   - a request with a body must be application/json, which a cross-origin
//     page can only send after a CORS preflight that we never answer.
//
// Safe methods (GET, HEAD, OPTIONS) pass through, and so do the links of
// notification letters (notifyLinkPrefix): they use no cookie — a signed
// token in the address is the whole authority — and a mail app's
// one-click unsubscribe is a cross-site form POST by design (RFC 8058).
//
// A request with an API key and no cookie (apiKeyOnly) skips the origin
// check but not the JSON one: a page cannot send an Authorization header
// across origins without the preflight we never answer, so the key is the
// whole authority, as for a script. A browser extension's background fetch
// carries its own origin (Origin: chrome-extension://…, moz-extension://…,
// Sec-Fetch-Site cross-site), which the origin check would refuse.
func csrf(next http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, r, http.StatusForbidden, "Запрос с другого сайта отклонён")
	}))
	guarded := csrfGuarded(next, cop)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, notifyLinkPrefix) {
			r.Header.Del("Cookie") // the token alone decides
			next.ServeHTTP(w, r)
			return
		}
		if apiKeyOnly(r) {
			jsonOnly(next).ServeHTTP(w, r)
			return
		}
		guarded.ServeHTTP(w, r)
	})
}

// apiKeyOnly: r carries an API key (Authorization: Bearer antresol_…) and
// no cookie at all, so no session of the browser's can ride along (the
// guard would take a session cookie before the header: auth.RequestToken).
func apiKeyOnly(r *http.Request) bool {
	if r.Header.Get("Cookie") != "" {
		return false
	}
	h := r.Header.Get("Authorization")
	return len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") && auth.IsAPIKey(strings.TrimSpace(h[7:]))
}

func csrfGuarded(next http.Handler, cop *http.CrossOriginProtection) http.Handler {
	return cop.Handler(jsonOnly(next))
}

// jsonOnly: a state-changing request with a body is JSON (or one of the
// fileUpload forms).
func jsonOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if r.ContentLength != 0 || r.Header.Get("Content-Type") != "" {
				mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if err != nil || (mt != "application/json" && !fileUpload(r, mt)) {
					writeErr(w, r, http.StatusForbidden, "Запрос с другого сайта отклонён")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// fileUpload: the «Файл» import (POST /api/import/files), «Добавить книги»
// (POST /api/books/upload), a channel's logo (POST /api/channels/{id}/logo)
// and a profile's photo (POST /api/users/{id}/photo, /api/me/photo) are multipart, a type a cross-origin form may send without a preflight, so
// they must also carry X-Vault-Upload, a header only a same-origin script can
// set. Another build may add its own upload paths (fullUploadPath).
func fileUpload(r *http.Request, mt string) bool {
	return mt == "multipart/form-data" && r.Method == http.MethodPost &&
		(r.URL.Path == "/api/import/files" || r.URL.Path == "/api/books/upload" || channelLogoPath(r.URL.Path) || userPhotoPath(r.URL.Path) || fullUploadPath(r.URL.Path)) &&
		r.Header.Get("X-Vault-Upload") != ""
}

// channelLogoPath: /api/channels/{id}/logo.
func channelLogoPath(p string) bool {
	id, ok := strings.CutPrefix(p, "/api/channels/")
	if !ok {
		return false
	}
	if id, ok = strings.CutSuffix(id, "/logo"); !ok || id == "" {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
