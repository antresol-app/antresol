package optimize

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
