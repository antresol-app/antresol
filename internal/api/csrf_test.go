package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An API key without a cookie passes the origin check (a browser
// extension's background fetch names its own origin) but not the JSON one;
// a cookie, a session token or a form keep the old answers.
func TestCSRFAPIKeyFromExtension(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := csrf(ok)
	ext := []string{"Origin", "chrome-extension://abcdefghijklmnop", "Sec-Fetch-Site", "cross-site"}
	for _, c := range []struct {
		name string
		hdr  []string
		ct   string
		want int
	}{
		{"api key, extension origin", append([]string{"Authorization", "Bearer antresol_k1"}, ext...), "application/json", 200},
		{"api key, firefox origin", []string{"Authorization", "bearer antresol_k1", "Origin", "moz-extension://1234"}, "application/json", 200},
		{"api key, no body", append([]string{"Authorization", "Bearer antresol_k1"}, ext...), "", 200},
		{"api key, form body", append([]string{"Authorization", "Bearer antresol_k1"}, ext...), "text/plain", 403},
		{"api key with a cookie", append([]string{"Authorization", "Bearer antresol_k1", "Cookie", "vault_session=x"}, ext...), "application/json", 403},
		{"session token", append([]string{"Authorization", "Bearer abc"}, ext...), "application/json", 403},
		{"no credentials", ext, "application/json", 403},
	} {
		body := ""
		if c.ct != "" {
			body = `{}`
		}
		r := httptest.NewRequest(http.MethodPost, "/api/addons/demo/x/add", strings.NewReader(body))
		if c.ct != "" {
			r.Header.Set("Content-Type", c.ct)
		}
		for i := 0; i+1 < len(c.hdr); i += 2 {
			r.Header.Set(c.hdr[i], c.hdr[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d (%s)", c.name, w.Code, c.want, w.Body)
		}
	}
}
