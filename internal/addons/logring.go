package addons

import (
	"bytes"
	"fmt"
	"regexp"
	"sync"
	"time"
	"unicode/utf8"
)

// logRingSize is how many output lines are kept per addon.
const logRingSize = 500

// maxLogLine is how much of one output line is read; the rest is dropped.
const maxLogLine = 4096

// maxEmitLine is how much of a line reaches the ring and the core's log.
const maxEmitLine = 1024

// logRing keeps the newest logRingSize lines.
type logRing struct {
	mu   sync.Mutex
	buf  []string
	next int
	full bool
}

func (r *logRing) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.buf == nil {
		r.buf = make([]string, logRingSize)
	}
	r.buf[r.next] = line
	r.next = (r.next + 1) % logRingSize
	if r.next == 0 {
		r.full = true
	}
}

// tail returns the newest n lines, oldest first; n <= 0 means all.
func (r *logRing) tail(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []string
	if r.full {
		all = append(append(all, r.buf[r.next:]...), r.buf[:r.next]...)
	} else {
		all = append(all, r.buf[:r.next]...)
	}
	if n > 0 && n < len(all) {
		all = all[len(all)-n:]
	}
	return all
}

// lineWriter splits a byte stream into lines for emit. It keeps at most
// maxLogLine bytes of a line, so output with no newline cannot grow it.
type lineWriter struct {
	mu   sync.Mutex
	buf  []byte // the line so far
	over int    // bytes of it dropped past maxLogLine
	emit func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		chunk, rest, nl := bytes.Cut(p, []byte{'\n'})
		if room := maxLogLine - len(w.buf); len(chunk) > room {
			w.over += len(chunk) - room
			chunk = chunk[:room]
		}
		w.buf = append(w.buf, chunk...)
		if !nl {
			break
		}
		w.endLine()
		p = rest
	}
	return n, nil
}

func (w *lineWriter) endLine() {
	w.emit(shorten(trimCR(string(w.buf)), w.over))
	w.buf, w.over = w.buf[:0], 0
}

// flush emits an unterminated last line.
func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.endLine()
	}
}

func trimCR(s string) string {
	if n := len(s); n > 0 && s[n-1] == '\r' {
		return s[:n-1]
	}
	return s
}

// shorten cuts s to maxEmitLine bytes, at a rune boundary, saying how
// many bytes went (over: those already dropped before s).
func shorten(s string, over int) string {
	if len(s) <= maxEmitLine {
		if over == 0 {
			return s
		}
		return s + fmt.Sprintf("… (+%d bytes)", over)
	}
	cut := maxEmitLine
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("… (+%d bytes)", len(s)-cut+over)
}

// ownTime is the timestamp an addon's own logger puts first: the core's log
// puts its own before the line, so the addon's is noise (the standard
// logger's `2006/01/02 15:04:05[.000000] `, a text slog's `time=… `).
var ownTime = regexp.MustCompile(`^(?:\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? |time=\d{4}-\d{2}-\d{2}T\S+ )`)

// Limits of a process's output into the log: a burst of logBurst lines,
// then logRate a second; a line the same as the last one is counted, and
// said once per repeatEvery while it goes on.
const (
	logBurst    = 1000
	logRate     = 100
	repeatEvery = time.Minute
)

// lineFilter is what stands between a process's output lines and the ring
// and the core's log (out): it strips the addon's own timestamp, collapses
// a line repeated one after another into one with a count, and, past
// logBurst lines then logRate a second, drops lines and says how many. An
// addon stuck in a loop thus fills neither. Call flush when the process
// ends.
type lineFilter struct {
	out func(string)
	now func() time.Time // nil: time.Now

	mu       sync.Mutex
	last     string
	repeats  int       // how many times last came again, not said yet
	said     time.Time // the last time a repeat count was said
	tokens   float64
	refilled time.Time
	dropped  int
}

func (f *lineFilter) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f *lineFilter) line(raw string) {
	s := ownTime.ReplaceAllString(raw, "")
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.clock()
	if s == f.last && f.refilled != (time.Time{}) {
		f.repeats++
		if now.Sub(f.said) >= repeatEvery {
			f.sayRepeats(now)
		}
		return
	}
	f.sayRepeats(now)
	f.last = s
	if f.refilled == (time.Time{}) {
		f.tokens, f.refilled = logBurst, now
	}
	f.tokens = min(logBurst, f.tokens+now.Sub(f.refilled).Seconds()*logRate)
	f.refilled = now
	if f.tokens < 1 {
		f.dropped++
		return
	}
	f.tokens--
	if f.dropped > 0 {
		f.out(fmt.Sprintf("… %d lines dropped (too many too fast)", f.dropped))
		f.dropped = 0
	}
	f.said = now
	f.out(s)
}

// sayRepeats says how many times the last line came again.
func (f *lineFilter) sayRepeats(now time.Time) {
	if f.repeats > 0 {
		f.out(fmt.Sprintf("… the line above repeated %d more times", f.repeats))
		f.repeats = 0
	}
	f.said = now
}

// flush says what is still counted: the process has ended.
func (f *lineFilter) flush() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayRepeats(f.clock())
	if f.dropped > 0 {
		f.out(fmt.Sprintf("… %d lines dropped (too many too fast)", f.dropped))
		f.dropped = 0
	}
}
