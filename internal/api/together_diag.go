package api

import (
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/together"
)

// The voice's diagnostics: while a device is in a session's voice room it
// reports, every few seconds, what its audio and the room's connection look
// like (the audio route and its latencies, the jitter buffer, the playout,
// the loss, the round trip). The core keeps nothing: each report is one
// compact log line, the session's and the profile's ids and never a name, so
// a delay heard in a real test can be found after it in the server's log.

const (
	// togetherDiagEvery is the least time between two reports of one profile
	// in one session (the clients send every 5 s; one sooner is 429).
	togetherDiagEvery = 4 * time.Second
	// togetherDiagMaxBody is the most a report may weigh.
	togetherDiagMaxBody = 4 << 10
	// togetherDiagMaxIn is the most incoming voices a report describes (a
	// session has four profiles at most: three others).
	togetherDiagMaxIn = 3
	// togetherDiagKeep is how many profiles' last reports are remembered
	// before the old ones are let go.
	togetherDiagKeep = 256
)

// togetherDiagIn is one incoming voice: the jitter buffer's and the
// playout's mean delay over the last report's window, the estimated
// mouth-to-ear (the sender's clock: now minus estimatedPlayoutTimestamp),
// and the running counts. A field the client could not read is absent.
type togetherDiagIn struct {
	JBMs       *float64 `json:"jbMs"`
	JBTargetMs *float64 `json:"jbTargetMs"`
	PlayoutMs  *float64 `json:"playoutMs"`
	E2EMs      *float64 `json:"e2eMs"`
	Lost       *float64 `json:"lost"`
	Concealed  *float64 `json:"concealed"`
	Samples    *float64 `json:"samples"`
	Emitted    *float64 `json:"emitted"`
}

// togetherDiag is one report. The audio route (port types), the session's
// mode and sample rate, its I/O buffer and the input and output latencies
// are the device's (iOS: AVAudioSession; a browser: its AudioContext);
// echoIn is iOS's prefersEchoCancelledInput (a browser: the microphone's
// echoCancellation), echoOn whether the system's echo-cancelled input is in
// force (iOS: off on a headset route), erl/erle the microphone's echo return
// loss and its enhancement (dB, the media source's stats), vp the platform
// voice processing (on, off, bypassed); cand/proto/rttMs the selected candidate
// pair; outPackets and outRttMs the outgoing voice; engOutRate/engInRate the
// sample rates the voice engine's graph was connected at (iOS: a graph left at
// an old route's rate while the session's rate moved on shows as a mismatch
// with rate).
type togetherDiag struct {
	Platform   string           `json:"platform"`
	In         string           `json:"in"`
	Out        string           `json:"out"`
	Mode       string           `json:"mode"`
	VP         string           `json:"vp"`
	Cand       string           `json:"cand"`
	Proto      string           `json:"proto"`
	EchoIn     *bool            `json:"echoIn"`
	EchoOn     *bool            `json:"echoOn"`
	ERL        *float64         `json:"erl"`
	ERLE       *float64         `json:"erle"`
	Rate       *float64         `json:"rate"`
	EngOutRate *float64         `json:"engOutRate"`
	EngInRate  *float64         `json:"engInRate"`
	IOMs       *float64         `json:"ioMs"`
	InLatMs    *float64         `json:"inLatMs"`
	OutLatMs   *float64         `json:"outLatMs"`
	RTTMs      *float64         `json:"rttMs"`
	OutPackets *float64         `json:"outPackets"`
	OutRTTMs   *float64         `json:"outRttMs"`
	Voices     []togetherDiagIn `json:"voices"`
}

var togetherDiagPlatforms = map[string]bool{"ios": true, "web": true, "android": true}

// diagWord: empty, or up to 40 letters, digits, '.', '_' and '-' (a port
// type, a mode, a candidate type).
func diagWord(s string) bool {
	if len(s) > 40 {
		return false
	}
	for _, c := range s {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

// diagNum: absent, or a finite number within [lo, hi].
func diagNum(v *float64, lo, hi float64) bool {
	return v == nil || !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= lo && *v <= hi
}

// valid says whether the report is one a client of ours sends.
func (d togetherDiag) valid() bool {
	if !togetherDiagPlatforms[d.Platform] || len(d.Voices) > togetherDiagMaxIn {
		return false
	}
	for _, s := range []string{d.In, d.Out, d.Mode, d.VP, d.Cand, d.Proto} {
		if !diagWord(s) {
			return false
		}
	}
	const ms, count = 600_000.0, 1e12
	if !diagNum(d.Rate, 0, 768_000) || !diagNum(d.EngOutRate, 0, 768_000) || !diagNum(d.EngInRate, 0, 768_000) || !diagNum(d.IOMs, 0, ms) || !diagNum(d.InLatMs, 0, ms) || !diagNum(d.OutLatMs, 0, ms) ||
		!diagNum(d.RTTMs, 0, ms) || !diagNum(d.OutPackets, 0, count) || !diagNum(d.OutRTTMs, 0, ms) ||
		!diagNum(d.ERL, -200, 200) || !diagNum(d.ERLE, -200, 200) {
		return false
	}
	for _, v := range d.Voices {
		// packetsLost may go below zero (duplicates); the estimate below zero (the two clocks apart)
		if !diagNum(v.JBMs, 0, ms) || !diagNum(v.JBTargetMs, 0, ms) || !diagNum(v.PlayoutMs, 0, ms) || !diagNum(v.E2EMs, -ms, ms) ||
			!diagNum(v.Lost, -count, count) || !diagNum(v.Concealed, 0, count) || !diagNum(v.Samples, 0, count) || !diagNum(v.Emitted, 0, count) {
			return false
		}
	}
	return true
}

// diagF is a number for the log: rounded to a whole, "-" when absent.
func diagF(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%.0f", *v)
}

func diagS(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func diagB(v *bool) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprint(*v)
}

// voicesLine is the incoming voices as one value: "jb=40/30 po=120 e2e=150
// lost=0 conc=12/96000 emit=96000", several joined by " | ".
func (d togetherDiag) voicesLine() string {
	if len(d.Voices) == 0 {
		return "-"
	}
	parts := make([]string, len(d.Voices))
	for i, v := range d.Voices {
		parts[i] = fmt.Sprintf("jb=%s/%s po=%s e2e=%s lost=%s conc=%s/%s emit=%s",
			diagF(v.JBMs), diagF(v.JBTargetMs), diagF(v.PlayoutMs), diagF(v.E2EMs),
			diagF(v.Lost), diagF(v.Concealed), diagF(v.Samples), diagF(v.Emitted))
	}
	return strings.Join(parts, " | ")
}

// togetherDiagLimit lets a profile report once per togetherDiagEvery in a
// session.
type togetherDiagLimit struct {
	mu   sync.Mutex
	last map[[2]int64]time.Time
}

func (l *togetherDiagLimit) allow(session, user int64, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last == nil {
		l.last = map[[2]int64]time.Time{}
	}
	key := [2]int64{session, user}
	if at, ok := l.last[key]; ok && now.Sub(at) < togetherDiagEvery {
		return false
	}
	if len(l.last) >= togetherDiagKeep {
		for k, at := range l.last {
			if now.Sub(at) >= togetherDiagEvery {
				delete(l.last, k)
			}
		}
		if len(l.last) >= togetherDiagKeep {
			return false
		}
	}
	l.last[key] = now
	return true
}

// POST /api/me/together/{id}/diag {platform, in, out, mode, …, voices: […]}
// → 204: a joined member's report of its voice, logged as one line
// ("together diag" session=… user=…). 400 for a report that is not one, 403
// for a member that is not in, 429 sooner than togetherDiagEvery.
func (t *togetherAPI) diag(w http.ResponseWriter, r *http.Request) {
	s, m, ok := t.session(w, r)
	if !ok {
		return
	}
	if m.Status != together.StatusJoined {
		writeErr(w, r, http.StatusForbidden, "Вы не в сеансе")
		return
	}
	var d togetherDiag
	if !decodeBody(w, r, &d, togetherDiagMaxBody, "", true) {
		return
	}
	if !d.valid() {
		writeErr(w, r, http.StatusBadRequest, "Неверный запрос")
		return
	}
	u := userOf(r)
	if !t.diagLimit.allow(s.ID, u.ID, togetherNow()) {
		w.Header().Set("Retry-After", "5")
		writeErr(w, r, http.StatusTooManyRequests, "Слишком часто")
		return
	}
	slog.Info("together diag", "session", s.ID, "user", u.ID, "platform", d.Platform,
		"in", diagS(d.In), "out", diagS(d.Out), "mode", diagS(d.Mode), "rate", diagF(d.Rate), "eng_out", diagF(d.EngOutRate), "eng_in", diagF(d.EngInRate),
		"io_ms", diagF(d.IOMs), "in_lat_ms", diagF(d.InLatMs), "out_lat_ms", diagF(d.OutLatMs),
		"echo_in", diagB(d.EchoIn), "echo_on", diagB(d.EchoOn), "erl", diagF(d.ERL), "erle", diagF(d.ERLE), "vp", diagS(d.VP),
		"cand", diagS(d.Cand), "proto", diagS(d.Proto), "rtt_ms", diagF(d.RTTMs),
		"out_pkts", diagF(d.OutPackets), "out_rtt_ms", diagF(d.OutRTTMs),
		"voices", d.voicesLine())
	w.WriteHeader(http.StatusNoContent)
}
