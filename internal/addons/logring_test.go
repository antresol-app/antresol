package addons

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type filterRig struct {
	f   *lineFilter
	out []string
	t   time.Time
}

func newFilterRig() *filterRig {
	r := &filterRig{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	r.f = &lineFilter{out: func(s string) { r.out = append(r.out, s) }, now: func() time.Time { return r.t }}
	return r
}

func TestLineFilterStripsOwnTimestamp(t *testing.T) {
	r := newFilterRig()
	for _, in := range []string{
		"2026/12/01 09:59:58 queue: started",
		"2026/12/01 09:59:58.123456 queue: micro",
		"time=2026-12-01T09:59:58.000Z level=INFO msg=hello",
		"no stamp 2026/12/01 09:59:58 inside",
	} {
		r.f.line(in)
	}
	want := []string{"queue: started", "queue: micro", "level=INFO msg=hello", "no stamp 2026/12/01 09:59:58 inside"}
	if fmt.Sprint(r.out) != fmt.Sprint(want) {
		t.Fatalf("%q", r.out)
	}
}

func TestLineFilterCollapsesRepeats(t *testing.T) {
	r := newFilterRig()
	r.f.line("2026/12/01 10:00:00 poll failed")
	for i := range 5 {
		r.f.line(fmt.Sprintf("2026/12/01 10:00:0%d poll failed", i)) // another timestamp, the same line
	}
	r.f.line("recovered")
	want := []string{"poll failed", "… the line above repeated 5 more times", "recovered"}
	if fmt.Sprint(r.out) != fmt.Sprint(want) {
		t.Fatalf("%q", r.out)
	}
	// a repeat that goes on is said once a minute, and at the end
	r = newFilterRig()
	r.f.line("tick")
	r.t = r.t.Add(30 * time.Second)
	r.f.line("tick")
	r.t = r.t.Add(31 * time.Second)
	r.f.line("tick")
	r.f.line("tick")
	r.f.flush()
	want = []string{"tick", "… the line above repeated 2 more times", "… the line above repeated 1 more times"}
	if fmt.Sprint(r.out) != fmt.Sprint(want) {
		t.Fatalf("%q", r.out)
	}
}

func TestLineFilterDropsAboveTheRate(t *testing.T) {
	r := newFilterRig()
	for i := range logBurst + 50 {
		r.f.line(fmt.Sprintf("line %d", i))
	}
	if len(r.out) != logBurst {
		t.Fatalf("%d lines through, want the burst of %d", len(r.out), logBurst)
	}
	r.t = r.t.Add(time.Second) // a second refills logRate lines
	r.f.line("after")
	n := len(r.out)
	if n != logBurst+2 || r.out[n-2] != "… 50 lines dropped (too many too fast)" || r.out[n-1] != "after" {
		t.Fatalf("%d: %q", n, r.out[n-2:])
	}
	// what is still dropped at the end is said at the end
	for i := range logBurst {
		r.f.line(fmt.Sprintf("more %d", i))
	}
	r.f.flush()
	if last := r.out[len(r.out)-1]; !strings.HasPrefix(last, "… ") || !strings.HasSuffix(last, " lines dropped (too many too fast)") {
		t.Fatalf("%q", last)
	}
}

func TestLineWriterCutsLongLines(t *testing.T) {
	var got []string
	w := &lineWriter{emit: func(s string) { got = append(got, s) }}
	long := strings.Repeat("ж", 15_000) // 30 KB, a newline at the end
	w.Write([]byte("short\r\n" + long + "\nnext\n"))
	if len(got) != 3 || got[0] != "short" || got[2] != "next" {
		t.Fatalf("%d lines", len(got))
	}
	if !utf8.ValidString(got[1]) || len(got[1]) > maxEmitLine+30 || !strings.HasSuffix(got[1], "… (+28976 bytes)") {
		t.Fatalf("%d bytes, valid %v, tail %q", len(got[1]), utf8.ValidString(got[1]), got[1][len(got[1])-24:])
	}
	// a line of many writes, with no newline until the end, and an unterminated last line
	got = nil
	for range 100 {
		w.Write([]byte(strings.Repeat("x", 500)))
	}
	w.Write([]byte("\ntail"))
	w.flush()
	if len(got) != 2 || !strings.HasSuffix(got[0], "… (+48976 bytes)") || got[1] != "tail" {
		t.Fatalf("%d: %q", len(got), got)
	}
}
