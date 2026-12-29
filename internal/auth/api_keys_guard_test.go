package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestKeyForbiddenPaths(t *testing.T) {
	for _, c := range []struct {
		method, path string
		forbidden    bool
	}{
		{"GET", "/api/me/app-password", true},
		{"POST", "/api/me/managed/4/app-password", true},
		{"POST", "/api/me/api-keys", true},
		{"POST", "/api/auth/pair/approve", true},
		{"PATCH", "/api/users/3", true},
		{"GET", "/api/users", false},
		{"GET", "/api/items/app-passwords", false},
		{"POST", "/api/items/5/watched", false},
		// a key does not register or let go of an app's push device, as it
		// does not touch the profile's other devices; it may read
		{"DELETE", "/api/me/devices/4", true},
		{"GET", "/api/me/devices", false},
		{"POST", "/api/me/push/device", true},
		{"DELETE", "/api/me/push/device", true},
		{"DELETE", "/api/me/push/devices/0123456789abcdef", true},
		{"GET", "/api/me/push/config", false},
		{"GET", "/api/me/push/feed", false},
		// the platform an app declares is its own sign-in's
		{"PATCH", "/api/me/device", true},
		// «Продолжить на TV»: a signed-in app's alone
		{"POST", "/api/sendto", true},
		{"POST", "/api/sendto/5/accept", true},
		{"POST", "/api/sendto/5/decline", true},
		{"GET", "/api/sendto/targets", true},
		{"GET", "/api/sendto/pending", true},
		{"GET", "/api/sendtomorrow", false},
		// «Смотреть вместе»: a signed-in app's alone (it hands out voice tokens)
		{"GET", "/api/me/together", true},
		{"POST", "/api/me/together", true},
		{"GET", "/api/me/together/config", true},
		{"GET", "/api/me/together/people", true},
		{"POST", "/api/me/together/7/join", true},
		{"PUT", "/api/me/together/7/state", true},
		{"GET", "/api/me/togetherness", false},
		// the profiles' IPTV links: a link's token would outlive the key
		{"GET", "/api/tv/devices", true},
		{"PUT", "/api/tv/devices/assign", true},
		{"POST", "/api/tv/links", true},
		{"DELETE", "/api/tv/links/0123456789abcdef", true},
		{"GET", "/api/tv/sources", false},
		{"GET", "/api/channels", false},
		{"GET", "/api/me/badge", false},
		{"POST", "/api/me/badge/seen", false},
	} {
		if got := keyForbidden(httptest.NewRequest(c.method, c.path, nil)); got != c.forbidden {
			t.Errorf("%s %s: forbidden %v, want %v", c.method, c.path, got, c.forbidden)
		}
	}
}

func TestAdminKeyMay(t *testing.T) {
	for _, c := range []struct {
		method, path string
		ok           bool
	}{
		{"POST", "/api/library/scan", true},
		{"POST", "/mcp", true},
		{"POST", "/api/addons/sample/disable", true},
		{"POST", "/api/addons/sample/enable", true},
		{"POST", "/api/addons/sample/x/acquire", true},
		{"POST", "/api/addons", false},
		{"POST", "/api/addons/preview", false},
		{"POST", "/api/addons/sample/update", false},
		{"DELETE", "/api/addons/sample", false},
		{"GET", "/api/addons/sample/enable", false},
		{"POST", "/api/addons/a/b/enable", false},
		{"POST", "/api/addons/sample/x/admin/settings", false},
		{"PUT", "/api/settings", false},
		{"POST", "/api/files/trash", false},
		{http.MethodPost, "/api/library/scan/", false},
	} {
		if got := adminKeyMay(httptest.NewRequest(c.method, c.path, nil)); got != c.ok {
			t.Errorf("%s %s: %v, want %v", c.method, c.path, got, c.ok)
		}
	}
}
