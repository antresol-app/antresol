// Package schedule is a weekly set of time windows in which background work
// may run, in the server process's local time.
package schedule

import (
	"fmt"
	"slices"
	"time"
)

// Window is a time of day, on the given weekdays, in which the work may
// run. Days are the weekdays it starts on (0 is Sunday); To at or before
// From makes it run overnight into the next day.
type Window struct {
	Days []int  `json:"days"`
	From string `json:"from"` // "HH:MM"
	To   string `json:"to"`   // "HH:MM"
}

// Schedule says when the work may run. Times are the server process's
// local time.
type Schedule struct {
	Mode    string   `json:"mode"` // now|windows
	Windows []Window `json:"windows"`
}

// maxChain bounds how many windows that run into each other are followed:
// a week of windows that cover every hour has no end worth naming.
const maxChain = 14

// Validate checks the mode and, in mode windows, that there is at least one
// window and each is well formed.
func (s Schedule) Validate() error {
	if s.Mode != "now" && s.Mode != "windows" {
		return fmt.Errorf("schedule: mode %q is not now or windows", s.Mode)
	}
	if s.Mode == "windows" && len(s.Windows) == 0 {
		return fmt.Errorf("schedule: mode windows needs at least one window")
	}
	for i, w := range s.Windows {
		if len(w.Days) == 0 {
			return fmt.Errorf("schedule: window %d has no days", i+1)
		}
		for _, d := range w.Days {
			if d < 0 || d > 6 {
				return fmt.Errorf("schedule: window %d: day %d is outside 0..6", i+1, d)
			}
		}
		if _, ok := minutes(w.From); !ok {
			return fmt.Errorf("schedule: window %d: from %q is not HH:MM", i+1, w.From)
		}
		if _, ok := minutes(w.To); !ok {
			return fmt.Errorf("schedule: window %d: to %q is not HH:MM", i+1, w.To)
		}
	}
	return nil
}

// minutes parses "HH:MM" (two digits each, 00:00..23:59) into minutes since
// midnight.
func minutes(hhmm string) (int, bool) {
	if len(hhmm) != 5 || hhmm[2] != ':' {
		return 0, false
	}
	for _, i := range []int{0, 1, 3, 4} {
		if hhmm[i] < '0' || hhmm[i] > '9' {
			return 0, false
		}
	}
	h, m := int(hhmm[0]-'0')*10+int(hhmm[1]-'0'), int(hhmm[3]-'0')*10+int(hhmm[4]-'0')
	if h > 23 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// at is the wall-clock time min minutes after midnight on the calendar day
// of day, in its zone (built from the date, not by adding a duration, so a
// daylight-saving change does not shift it).
func at(day time.Time, min int) time.Time {
	y, m, d := day.Date()
	return time.Date(y, m, d, min/60, min%60, 0, 0, day.Location())
}

// windowEnd returns the end of the window w that contains t (the zero time
// when none does). The window that started on t's day or on the day before
// (an overnight one) is looked at.
func (w Window) windowEnd(t time.Time) time.Time {
	from, _ := minutes(w.From)
	to, _ := minutes(w.To)
	for back := 0; back <= 1; back++ {
		day := t.AddDate(0, 0, -back)
		if !slices.Contains(w.Days, int(day.Weekday())) {
			continue
		}
		start, end := at(day, from), at(day, to)
		if to <= from {
			end = at(day.AddDate(0, 0, 1), to)
		}
		if !t.Before(start) && t.Before(end) {
			return end
		}
	}
	return time.Time{}
}

// end is when the window containing t closes, the latest of the windows
// that contain t; zero when none does.
func (s Schedule) end(t time.Time) time.Time {
	var end time.Time
	for _, w := range s.Windows {
		if e := w.windowEnd(t); e.After(end) {
			end = e
		}
	}
	return end
}

// Open reports whether the work may run at t. t is taken in the server's
// local time.
func (s Schedule) Open(t time.Time) bool {
	if s.Mode != "windows" {
		return true
	}
	return !s.end(t.In(time.Local)).IsZero()
}

// Closes returns when the open stretch that contains t ends; zero in mode
// now (it never ends) and when t is outside every window. Windows that
// follow each other without a gap (22:00-00:00, then 00:00-06:00) are one
// stretch: stopping at midnight only to start again would waste the work.
func (s Schedule) Closes(t time.Time) time.Time {
	if s.Mode != "windows" {
		return time.Time{}
	}
	e := s.end(t.In(time.Local))
	for i := 0; i < maxChain && !e.IsZero(); i++ {
		next := s.end(e)
		if next.IsZero() {
			return e
		}
		e = next
	}
	return e
}

// Longest is the length of the longest open stretch; 0 (unlimited) in mode
// now and when the windows cover the whole week.
func (s Schedule) Longest() time.Duration {
	if s.Mode != "windows" {
		return 0
	}
	// A week without a daylight-saving change in most zones, starting on a
	// Sunday: every stretch starts at some window's From on one of its days.
	week := time.Date(2001, 1, 7, 0, 0, 0, 0, time.Local)
	var longest time.Duration
	for _, w := range s.Windows {
		from, _ := minutes(w.From)
		for _, d := range w.Days {
			start := at(week.AddDate(0, 0, d), from)
			end := s.Closes(start)
			if end.IsZero() || end.Sub(start) >= 7*24*time.Hour {
				return 0
			}
			longest = max(longest, end.Sub(start))
		}
	}
	return longest
}

// NextOpen returns when the next open stretch after t starts (inside one:
// the stretch after it closes); zero in mode now and when the windows cover
// the whole week. A window that runs on from another starts no stretch.
func (s Schedule) NextOpen(t time.Time) time.Time {
	if s.Mode != "windows" {
		return time.Time{}
	}
	t = t.In(time.Local)
	var next time.Time
	for _, w := range s.Windows {
		from, _ := minutes(w.From)
		// the same weekday a week on is the farthest a start can be
		for ahead := 0; ahead <= 7; ahead++ {
			day := t.AddDate(0, 0, ahead)
			if !slices.Contains(w.Days, int(day.Weekday())) {
				continue
			}
			start := at(day, from)
			if start.After(t) && (next.IsZero() || start.Before(next)) && !s.Open(start.Add(-time.Nanosecond)) {
				next = start
			}
		}
	}
	return next
}
