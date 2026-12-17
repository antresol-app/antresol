package api

import (
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/go-chi/chi/v5"
)

// The voice service's signalling (a WebSocket and the check a client makes
// when it cannot connect) reaches the clients through the core: they know
// one address, and the service need not be open to the internet for it.
// The voice service's own token decides who comes in, so these routes ask
// for no session of the core; the media itself goes straight to its UDP and
// TCP ports.

// togetherRTCPrefix is where the clients find the signalling: the voice
// client library is given {origin}/api/together/rtc as the server address.
const togetherRTCPrefix = "/api/together/rtc"

// togetherRTCPaths are the only paths forwarded (under togetherRTCPrefix):
// the signalling and its validation, in both protocol versions the pinned
// service answers. Its admin API and debug pages are never reachable here.
var togetherRTCPaths = map[string]bool{
	"/rtc": true, "/rtc/validate": true,
	"/rtc/v1": true, "/rtc/v1/validate": true,
}

// togetherRTCRoute: a path under togetherRTCPrefix (never compressed: a
// WebSocket upgrade must be handed over as it is).
func togetherRTCRoute(p string) bool {
	return p == togetherRTCPrefix || strings.HasPrefix(p, togetherRTCPrefix+"/")
}

// togetherTransport reaches the voice service itself: no proxy from the
// environment, a short dial, and a wait for the answer that a WebSocket's
// 101 meets too.
var togetherTransport = &http.Transport{
	DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	ResponseHeaderTimeout: 15 * time.Second,
	MaxIdleConnsPerHost:   4,
	IdleConnTimeout:       time.Minute,
}

// togetherClient asks the voice service whether it is up.
var togetherClient = &http.Client{Transport: togetherTransport, Timeout: togetherProbeWait,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func mountTogetherRTC(r chi.Router, deps Deps) {
	if deps.Together == nil || deps.TogetherRTC == "" {
		return
	}
	target, ok := voiceURL(deps.TogetherRTC)
	if !ok {
		log.Printf("api: together: %q is not an http(s) address: no voice proxy", deps.TogetherRTC)
		return
	}
	r.Handle(togetherRTCPrefix+"/*", togetherRTCProxy(target, deps.Network))
}

// togetherRTCProxy forwards GET {prefix}/rtc… to the voice service, the
// prefix cut off and the query kept (the token travels in it); a WebSocket
// upgrade is handed over by the reverse proxy. Anything else: 404.
func togetherRTCProxy(target *url.URL, network *auth.Network) http.Handler {
	rp := &httputil.ReverseProxy{
		Transport:     togetherTransport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			rest := strings.TrimPrefix(pr.In.URL.Path, togetherRTCPrefix)
			pr.Out.URL.Scheme, pr.Out.URL.Host = target.Scheme, target.Host
			pr.Out.URL.Path, pr.Out.URL.RawPath = path.Join("/", target.Path, rest), ""
			pr.Out.Host = target.Host
			// the core's session is not the voice service's business
			pr.Out.Header.Del("Cookie")
			if ip, ok := network.ClientIP(pr.In); ok {
				pr.Out.Header.Set("X-Forwarded-For", ip.String())
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				log.Printf("api: together voice: %v", err)
			}
			writeErr(w, r, http.StatusBadGateway, "Голосовой сервис недоступен")
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !togetherRTCPaths[strings.TrimPrefix(r.URL.Path, togetherRTCPrefix)] {
			writeErr(w, r, http.StatusNotFound, "Не найдено")
			return
		}
		rp.ServeHTTP(w, r)
	})
}
