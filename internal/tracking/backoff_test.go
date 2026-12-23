package tracking

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestFailedRefreshIsPutOff(t *testing.T) {
	sk := &fakeSkeleton{err: errors.New("gone")}
	s, _, _ := newService(t, sk)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	now := tnow
	s.Now = func() time.Time { return now }
	for _, wait := range []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		s.refreshDue(ctx)
		got, _, _ := s.Store.TitleByID(ctx, ti.ID)
		if !got.NextCheck.Equal(now.Add(wait)) {
			t.Fatalf("next check %v after %v, want %v later", got.NextCheck, now, wait)
		}
		now = got.NextCheck
	}
	// a success starts the count again
	sk.err, sk.status = nil, "ended"
	s.refreshDue(ctx)
	sk.err = errors.New("gone")
	now = now.Add(100 * time.Hour)
	s.refreshDue(ctx)
	got, _, _ := s.Store.TitleByID(ctx, ti.ID)
	if !got.NextCheck.Equal(now.Add(time.Hour)) {
		t.Fatalf("after a success: %v", got.NextCheck.Sub(now))
	}
}
