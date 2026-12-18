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

// togetherRTCShort are the same paths as a client library asks for them when
// it takes the address it was given ({origin}/api/together/rtc) for one that
// already ends in its own "rtc" and cuts that off (the Swift library does):
// {prefix}, {prefix}/validate, {prefix}/v1, {prefix}/v1/validate.
var togetherRTCShort = map[string]string{
	"": "/rtc", "/validate": "/rtc/validate",
	"/v1": "/rtc/v1", "/v1/validate": "/rtc/v1/validate",
}

// togetherRTCPath is the voice service's path for what follows the prefix;
// false for a path that is not forwarded.
func togetherRTCPath(rest string) (string, bool) {
	if togetherRTCPaths[rest] {
		return rest, true
	}
	p, ok := togetherRTCShort[rest]
	return p, ok
}

// togetherBearerToken is the voice token a client library sent in
// Authorization (the Swift one does, never in the query): a Bearer whose
// value has a JWT's three parts. Anything else there (the core's own session,
// which an app's HTTP stack may add) is not one and goes nowhere.
func togetherBearerToken(h http.Header) (string, bool) {
	v := h.Get("Authorization")
	if len(v) < 7 || !strings.EqualFold(v[:7], "Bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(v[7:])
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return "", false
	}
	for _, p := range parts {
		if p == "" || strings.Trim(p, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return "", false
		}
	}
	return tok, true
}

// togetherRTCHeader says whether a request header goes on to the voice
// service: what a WebSocket upgrade and its client library need (the
// upgrade itself, Sec-WebSocket-*, Origin, User-Agent, Accept*) and nothing
// else. Above all not Authorization: the apps' HTTP stacks may add the
// core's session token to every request they make, and the service's own
// token travels in the query (access_token), never in a header. Host is the
// proxy's, Cookie is the core's, X-Forwarded-For is the core's own.
func togetherRTCHeader(name string) bool {
	switch name = http.CanonicalHeaderKey(name); name {
	case "Upgrade", "Connection", "Origin", "User-Agent":
		return true
	}
	return strings.HasPrefix(name, "Sec-Websocket-") || strings.HasPrefix(name, "Accept")
}

// togetherRTCResponse holds the voice service, which answers on the core's
// origin, to the rule of an addon's answers: it sets no cookie, wipes none
// of the origin's data, opens it to no other origin, widens no service
// worker's scope, and no page of its runs as the core's.
func togetherRTCResponse(resp *http.Response) error { return addonResponse(resp) }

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
	h := togetherRTCProxy(target, deps.Network)
	r.Handle(togetherRTCPrefix, h)
	r.Handle(togetherRTCPrefix+"/*", h)
}

// togetherRTCProxy forwards GET {prefix}/rtc… (or its short form) to the
// voice service, the prefix cut off and the query kept (the token travels in
// it; a voice token that came in Authorization joins it there when the query
// has none); a WebSocket upgrade is handed over by the reverse proxy.
// Anything else: 404.
func togetherRTCProxy(target *url.URL, network *auth.Network) http.Handler {
	rp := &httputil.ReverseProxy{
		Transport:     togetherTransport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			rest, _ := togetherRTCPath(strings.TrimPrefix(pr.In.URL.Path, togetherRTCPrefix))
			pr.Out.URL.Scheme, pr.Out.URL.Host = target.Scheme, target.Host
			pr.Out.URL.Path, pr.Out.URL.RawPath = path.Join("/", target.Path, rest), ""
			if tok, ok := togetherBearerToken(pr.In.Header); ok {
				if q := pr.Out.URL.Query(); q.Get("access_token") == "" {
					q.Set("access_token", tok)
					pr.Out.URL.RawQuery = q.Encode()
				}
			}
			pr.Out.Host = target.Host
			// the core's session is not the voice service's business, nor is
			// any other header the client's HTTP stack adds
			for k := range pr.Out.Header {
				if !togetherRTCHeader(k) {
					delete(pr.Out.Header, k)
				}
			}
			if ip, ok := network.ClientIP(pr.In); ok {
				pr.Out.Header.Set("X-Forwarded-For", ip.String())
			}
		},
		ModifyResponse: togetherRTCResponse,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				log.Printf("api: together voice: %v", err)
			}
			writeErr(w, r, http.StatusBadGateway, "Голосовой сервис недоступен")
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := togetherRTCPath(strings.TrimPrefix(r.URL.Path, togetherRTCPrefix)); r.Method != http.MethodGet || !ok {
			writeErr(w, r, http.StatusNotFound, "Не найдено")
			return
		}
		rp.ServeHTTP(w, r)
	})
}
