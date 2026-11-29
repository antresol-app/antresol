package schedule

import (
	"testing"
	"time"
)

func tm(day, h, m int) time.Time {
	// 2026-11-02 is a Monday.
	return time.Date(2026, 11, day, h, m, 0, 0, time.Local)
}

func TestScheduleOvernight(t *testing.T) {
	s := Schedule{Mode: "windows", Windows: []Window{{Days: []int{1}, From: "22:00", To: "06:00"}}}
	for _, c := range []struct {
		t    time.Time
		open bool
	}{
		{tm(2, 21, 59), false},
		{tm(2, 22, 0), true},
		{tm(3, 5, 59), true},
		{tm(3, 6, 0), false},
		{tm(3, 22, 30), false}, // Tuesday is not a window day
		{tm(2, 5, 0), false},   // Monday morning belongs to Sunday's window
	} {
		if got := s.Open(c.t); got != c.open {
			t.Errorf("Open(%v) = %v, want %v", c.t, got, c.open)
		}
	}
	if got, want := s.Closes(tm(2, 23, 0)), tm(3, 6, 0); !got.Equal(want) {
		t.Errorf("Closes = %v, want %v", got, want)
	}
	if got := s.Closes(tm(3, 12, 0)); !got.IsZero() {
		t.Errorf("Closes while closed = %v", got)
	}
	if got := s.Longest(); got != 8*time.Hour {
		t.Errorf("Longest = %v", got)
	}
}

func TestScheduleDaytimeAndLongest(t *testing.T) {
	s := Schedule{Mode: "windows", Windows: []Window{
		{Days: []int{1, 2}, From: "01:00", To: "03:00"},
		{Days: []int{3}, From: "10:00", To: "16:30"},
	}}
	if !s.Open(tm(4, 12, 0)) || s.Open(tm(4, 16, 30)) || s.Open(tm(4, 9, 59)) {
		t.Error("daytime window")
	}
	if got := s.Longest(); got != 6*time.Hour+30*time.Minute {
		t.Errorf("Longest = %v", got)
	}
}

func TestScheduleWindowsRunTogether(t *testing.T) {
	// 22:00-00:00 and 00:00-06:00 are one stretch: the worker must not be
	// stopped at midnight only to start again.
	s := Schedule{Mode: "windows", Windows: []Window{
		{Days: []int{1}, From: "22:00", To: "00:00"},
		{Days: []int{2}, From: "00:00", To: "06:00"},
	}}
	if got, want := s.Closes(tm(2, 23, 0)), tm(3, 6, 0); !got.Equal(want) {
		t.Errorf("Closes = %v, want %v", got, want)
	}
	if got := s.Longest(); got != 8*time.Hour {
		t.Errorf("Longest = %v", got)
	}
}

func TestScheduleNow(t *testing.T) {
	s := Schedule{Mode: "now"}
	if !s.Open(tm(2, 3, 0)) || !s.Closes(tm(2, 3, 0)).IsZero() || s.Longest() != 0 {
		t.Error("mode now is always open, never closes, has no limit")
	}
}

func TestNextOpen(t *testing.T) {
	// 22:00-06:00 on Monday and Tuesday; 06:00-08:00 and 12:00-13:00 on
	// Wednesday (the first runs on from Tuesday night's window).
	s := Schedule{Mode: "windows", Windows: []Window{
		{Days: []int{1, 2}, From: "22:00", To: "06:00"},
		{Days: []int{3}, From: "06:00", To: "08:00"},
		{Days: []int{3}, From: "12:00", To: "13:00"},
	}}
	for name, c := range map[string]struct{ t, want time.Time }{
		"closed: today's start":                {tm(2, 15, 0), tm(2, 22, 0)},
		"at a start: the following one":        {tm(2, 22, 0), tm(3, 22, 0)},
		"inside a window: the following start": {tm(2, 23, 0), tm(3, 22, 0)},
		"past midnight, inside":                {tm(3, 5, 0), tm(3, 22, 0)},
		"adjacent windows count as one":        {tm(3, 23, 0), tm(4, 12, 0)},
		"between two of a day":                 {tm(4, 9, 0), tm(4, 12, 0)},
		"next week":                            {tm(4, 14, 0), tm(9, 22, 0)},
	} {
		if got := s.NextOpen(c.t); !got.Equal(c.want) {
			t.Errorf("%s: NextOpen(%v) = %v, want %v", name, c.t, got, c.want)
		}
	}
	if got := (Schedule{Mode: "now"}).NextOpen(tm(2, 3, 0)); !got.IsZero() {
		t.Errorf("mode now: NextOpen = %v", got)
	}
	week := Schedule{Mode: "windows", Windows: []Window{{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "00:00", To: "00:00"}}}
	if got := week.NextOpen(tm(2, 3, 0)); !got.IsZero() {
		t.Errorf("open all week: NextOpen = %v", got)
	}
}

func TestValidate(t *testing.T) {
	if err := (Schedule{Mode: "windows", Windows: []Window{{Days: []int{1}, From: "01:00", To: "07:00"}}}).Validate(); err != nil {
		t.Errorf("a good window: %v", err)
	}
	if err := (Schedule{Mode: "windows"}).Validate(); err == nil {
		t.Error("mode windows without a window was accepted")
	}
}
