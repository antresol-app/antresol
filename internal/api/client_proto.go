package api

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// clientHeader is how a native app says what it is and the level of the
// API it speaks: "androidtv/1.4.2 proto=1" — its platform (the names of
// auth.Platform*), its version, and its client protocol level.
const clientHeader = "X-Antresol-Client"

// minClientProto is the lowest client protocol level each platform's apps
// must speak. An app below it gets 426 client_too_old on every API call
// and shows «Обновите Антресоль». Raise a platform's level only when the
// server drops something its older apps need (a route, a field, a shape),
// together with the release of the apps that speak the new level — see
// docs/apps.md «When an app is too old». Apps that send no header (a
// browser, Jellyfin clients, builds before the header) are never refused.
var minClientProto = map[string]int{
	"ios":       1,
	"ipados":    1,
	"tvos":      1,
	"android":   1,
	"androidtv": 1,
}

// parseClientHeader reads clientHeader: the platform (lower case) and the
// level; ok false when either is missing.
func parseClientHeader(v string) (platform string, proto int, ok bool) {
	fields := strings.Fields(v)
	if len(fields) < 2 {
		return "", 0, false
	}
	platform, _, found := strings.Cut(fields[0], "/")
	if !found || platform == "" {
		return "", 0, false
	}
	for _, f := range fields[1:] {
		if n, isProto := strings.CutPrefix(f, "proto="); isProto {
			p, err := strconv.Atoi(n)
			if err != nil || p < 0 {
				return "", 0, false
			}
			return strings.ToLower(platform), p, true
		}
	}
	return "", 0, false
}

// clientTooOld answers 426 to an app below its platform's level on /api/
// calls; /api/about and /api/health still answer, so the app learns why.
func clientTooOld(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if h := r.Header.Get(clientHeader); h != "" && strings.HasPrefix(p, "/api/") &&
			p != "/api/health" && p != "/api/about" && !strings.HasPrefix(p, "/api/about/") {
			if platform, proto, ok := parseClientHeader(h); ok {
				if min, listed := minClientProto[platform]; listed && proto < min {
					writeJSON(w, http.StatusUpgradeRequired, map[string]any{
						"error": "client_too_old", "platform": platform, "proto": proto, "min": min})
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// appRelease is the latest public release of the Android apps, as
// /api/about tells the apps (androidApp): its version name, the version
// codes of the phone and the TV build, and its page.
type appRelease struct {
	Version       string `json:"version"`
	VersionCode   int    `json:"versionCode"`
	TVVersionCode int    `json:"tvVersionCode"`
	Page          string `json:"page,omitempty"`
}

// tvVersionCodeOffset: the TV build's version code is the phone's plus this
// (both share one Play package).
const tvVersionCodeOffset = 1_000_000

// versionCodeRe finds the line the apps' release job writes into the
// release's text: "versionCode: 93 (TV 1000093)".
var versionCodeRe = regexp.MustCompile(`(?mi)^\s*versionCode:\s*(\d+)\b`)

// parseAppRelease reads a GitHub release of the Android apps; ok false
// without its version code line (the check would not be exact).
func parseAppRelease(tag, page, body string) (appRelease, bool) {
	m := versionCodeRe.FindStringSubmatch(body)
	if m == nil || tag == "" {
		return appRelease{}, false
	}
	code, err := strconv.Atoi(m[1])
	if err != nil || code <= 0 || code >= tvVersionCodeOffset {
		return appRelease{}, false
	}
	return appRelease{Version: strings.TrimPrefix(tag, "v"), VersionCode: code, TVVersionCode: tvVersionCodeOffset + code, Page: page}, true
}

const (
	// appReleaseTTL: how long a known release is reused (the anonymous
	// GitHub API allows 60 requests an hour, shared with the other checks).
	appReleaseTTL = 6 * time.Hour
	// appReleaseFailTTL: a failed fetch is not repeated sooner.
	appReleaseFailTTL = 10 * time.Minute
	// appReleaseFirstWait: a call that finds nothing known yet waits this
	// long for the fetch under way (an app's first start after the server's).
	appReleaseFirstWait = 2 * time.Second
)

// appReleases caches the apps' latest release; a fetch runs detached, so
// /api/about never waits on GitHub beyond appReleaseFirstWait.
type appReleases struct {
	fetch func(ctx context.Context) (tag, page, body string, err error)
	now   func() time.Time

	mu      sync.Mutex
	rel     appRelease
	known   bool
	tried   bool
	at      time.Time // of the last answer or failure
	ok      bool      // the last fetch answered
	running chan struct{}
}

func (c *appReleases) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// refresh starts a fetch when the last one is old enough.
func (c *appReleases) refresh() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running != nil {
		return
	}
	if c.tried {
		ttl := appReleaseFailTTL
		if c.ok {
			ttl = appReleaseTTL
		}
		if c.clock().Sub(c.at) < ttl {
			return
		}
	}
	done := make(chan struct{})
	c.running = done
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		tag, page, body, err := c.fetch(ctx)
		cancel()
		rel, parsed := appRelease{}, false
		if err == nil {
			rel, parsed = parseAppRelease(tag, page, body)
		}
		c.mu.Lock()
		c.tried, c.at, c.ok = true, c.clock(), err == nil
		if parsed {
			c.rel, c.known = rel, true
		} else if err == nil {
			c.known = false // the latest release says no code: none to offer
		}
		c.running = nil
		c.mu.Unlock()
		close(done)
	}()
}

// wait waits up to d for a fetch under way.
func (c *appReleases) wait(d time.Duration) {
	c.mu.Lock()
	running := c.running
	c.mu.Unlock()
	if running == nil {
		return
	}
	select {
	case <-running:
	case <-time.After(d):
	}
}

func (c *appReleases) get() (appRelease, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rel, c.known
}

// current is the release for /api/about: refreshed when due; the first
// call waits briefly for the first fetch.
func (c *appReleases) current() (appRelease, bool) {
	c.refresh()
	c.mu.Lock()
	first := !c.tried
	c.mu.Unlock()
	if first {
		c.wait(appReleaseFirstWait)
	}
	return c.get()
}
