package mediaimport

import "testing"

// Current is the run in progress with its sources done of all, from its last
// progress; another report's progress does not count; none once it ended.
func TestCurrent(t *testing.T) {
	e := newSvcEnv(t)
	if _, _, _, ok := e.s.Current(); ok {
		t.Fatal("idle: a run")
	}
	end, err := e.s.Begin("r1")
	if err != nil {
		t.Fatal(err)
	}
	if id, done, total, ok := e.s.Current(); !ok || id != "r1" || done != 0 || total != 0 {
		t.Fatalf("before progress: %q %d %d %v", id, done, total, ok)
	}
	e.s.Publish(&Report{ID: "old"}, "kavita", 2, 2)
	if _, done, total, _ := e.s.Current(); done != 0 || total != 0 {
		t.Fatalf("another report's progress counted: %d/%d", done, total)
	}
	e.s.Publish(&Report{ID: "r1"}, "jellyfin", 1, 3)
	if id, done, total, ok := e.s.Current(); !ok || id != "r1" || done != 1 || total != 3 {
		t.Fatalf("progress: %q %d %d %v", id, done, total, ok)
	}
	end()
	if _, _, _, ok := e.s.Current(); ok {
		t.Fatal("after end: a run")
	}
}
