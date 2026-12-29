package progress

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A «watched» mark of many episodes is all of them or none, reaches a
// Family's members, and is told to the lists once per series.
func TestMarkManyWatchedAt(t *testing.T) {
	e := newFamilyEnv(t)
	var ids []int64
	for n := 1; n <= 3; n++ {
		ids = append(ids, e.ep("Show", 1, n))
	}
	other, m := e.ep("Other", 1, 1), e.movie("Film")
	ids = append(ids, other, m)
	var told []int64
	e.s.OnWatchedChange = func(_ context.Context, _, item int64) { told = append(told, item) }
	e.must(e.s.MarkManyWatchedAt(ctx, e.f, ids, true, e.at(10)))
	for _, id := range ids {
		if g := e.get(e.d, id); !g.Finished || g.ViaFamily != e.f || !e.get(e.f, id).Finished {
			t.Fatalf("item %d: %+v", id, g)
		}
	}
	if want := []int64{ids[0], other, m}; fmt.Sprint(told) != fmt.Sprint(want) {
		t.Errorf("told %v, want %v", told, want)
	}
	// one of them cannot be marked: nothing changes, nobody is told
	told = nil
	if err := e.s.MarkManyWatchedAt(ctx, e.x, []int64{ids[0], ids[1], 999_999}, true, time.Time{}); err == nil {
		t.Fatal("marking an item that does not exist: no error")
	}
	e.none(e.x, ids[0])
	if len(told) != 0 {
		t.Errorf("told %v of a mark that failed", told)
	}
	e.must(e.s.MarkManyWatchedAt(ctx, e.f, ids, false, e.at(20)))
	for _, id := range ids {
		e.none(e.f, id)
		e.none(e.d, id)
	}
}
