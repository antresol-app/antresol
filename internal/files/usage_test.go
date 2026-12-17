package files

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestUsageCountsHardlinksOnce(t *testing.T) {
	s, mr := testSandbox(t)
	write(t, filepath.Join(mr, "downloads/x.mkv"), 4096)
	if err := os.Link(filepath.Join(mr, "downloads/x.mkv"), filepath.Join(mr, "media/movies/x.mkv")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(mr, "media/series/e.mkv"), 1000)
	u := &Usage{Sandbox: s}
	r, err := u.Report(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Total <= 0 || r.Used <= 0 || r.Free <= 0 {
		t.Fatalf("%+v", r)
	}
	got := map[string]int64{}
	for _, c := range r.Categories {
		got[c.ID] = c.Bytes
	}
	if got["movies"] != 4096 || got["downloads"] != 0 || got["series"] != 1000 {
		t.Fatalf("categories %+v", r.Categories)
	}

	dir := filepath.Join(mr, "media")
	if _, ok := u.DirSize(dir); ok {
		t.Fatal("first call must compute in background")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if n, ok := u.DirSize(dir); ok {
			if n != 5096 {
				t.Fatalf("dir size %d", n)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dir size never computed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A library-only server: no downloads or stream cache roots, only the
// library categories whose roots exist and «other»; the disk figures are
// reported as on any server (without them «Файлы» drew an empty card).
func TestUsageLibraryOnly(t *testing.T) {
	full, mr := testSandbox(t)
	write(t, filepath.Join(mr, "media/movies/x.mkv"), 4096)
	write(t, filepath.Join(mr, "downloads/t.mkv"), 1000)
	s := NewSandbox(mr, LibraryOnlyRoots(full.Roots()))
	for _, id := range []string{"downloads", "stream-cache", "disk"} {
		if _, err := s.Root(id); err == nil {
			t.Fatalf("%s kept", id)
		}
	}
	if _, err := s.Root("movies"); err != nil {
		t.Fatal("library roots must stay")
	}
	u := &Usage{Sandbox: s, LibraryOnly: true}
	u.statfs = func(string) (int64, int64, int64, error) { return 1 << 30, 1 << 20, 1<<30 - 1<<20, nil }
	r, err := u.Report(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.Total != 1<<30 || r.Used != 1<<20 || r.Free != 1<<30-1<<20 {
		t.Fatalf("disk figures: %+v", r)
	}
	got := map[string]int64{}
	for _, c := range r.Categories {
		got[c.ID] = c.Bytes
	}
	if len(got) != 3 || got["movies"] != 4096 || got["other"] != 1<<20-4096 {
		t.Fatalf("categories %+v, want movies, series and other", r.Categories)
	}
}

// ReportSoon answers at once while a long walk runs: the disk figures of
// now and pending, then the walk's report; a stale report's next walk
// answers the last count's categories meanwhile.
func TestUsageReportSoon(t *testing.T) {
	s, mr := testSandbox(t)
	write(t, filepath.Join(mr, "media/movies/x.mkv"), 4096)
	release := make(chan struct{})
	walks := 0
	u := &Usage{Sandbox: s, soonWait: 50 * time.Millisecond, extraTimeout: time.Minute}
	u.statfs = func(string) (int64, int64, int64, error) { return 1 << 30, 1 << 20, 1<<30 - 1<<20, nil }
	u.Extra = func(context.Context) []ExtraSegment { // the slow part of the walk
		walks++
		<-release
		return nil
	}
	ctx := context.Background()
	start := time.Now()
	r, err := u.ReportSoon(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Pending || r.Total != 1<<30 || r.Free != 1<<30-1<<20 || len(r.Categories) != 0 {
		t.Fatalf("first answer %+v", r)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("waited %v for the walk", d)
	}
	if r, _ := u.ReportSoon(ctx); !r.Pending { // the same walk, not a second
		t.Fatalf("second answer %+v", r)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		r, err = u.ReportSoon(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Pending {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never counted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if walks != 1 || r.Categories[0].ID != "movies" || r.Categories[0].Bytes != 4096 {
		t.Fatalf("walks %d, report %+v", walks, r)
	}

	// stale: the next walk blocks, the last count's categories are answered
	u.mu.Lock()
	u.snap.at = time.Now().Add(-2 * usageTTL)
	u.mu.Unlock()
	release = make(chan struct{})
	defer close(release)
	r, err = u.ReportSoon(ctx)
	if err != nil || !r.Pending || len(r.Categories) == 0 || r.Categories[0].Bytes != 4096 {
		t.Fatalf("stale answer %+v %v", r, err)
	}
}

// A quick walk is answered whole, not pending.
func TestUsageReportSoonQuickWalk(t *testing.T) {
	s, mr := testSandbox(t)
	write(t, filepath.Join(mr, "media/movies/x.mkv"), 4096)
	u := &Usage{Sandbox: s, soonWait: 5 * time.Second}
	r, err := u.ReportSoon(context.Background())
	if err != nil || r.Pending || r.Total <= 0 || len(r.Categories) == 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

// Folder-size walks are bounded: at most dirSizeConcurrency run at once,
// the rest report pending without starting a walk, and evicting the cache
// never forgets running walks (which would start duplicates).
func TestDirSizeBoundedWalks(t *testing.T) {
	s, mr := testSandbox(t)
	release := make(chan struct{})
	var mu sync.Mutex
	active, peak, started := 0, 0, map[string]int{}
	u := &Usage{Sandbox: s, walk: func(ctx context.Context, dir string) int64 {
		mu.Lock()
		active++
		peak = max(peak, active)
		started[dir]++
		mu.Unlock()
		<-release
		mu.Lock()
		active--
		mu.Unlock()
		return 7
	}}
	var dirs []string
	for i := range 20 {
		dirs = append(dirs, filepath.Join(mr, "media", fmt.Sprint("d", i)))
	}
	for range 3 {
		for _, d := range dirs {
			if _, ok := u.DirSize(d); ok {
				t.Fatal("size before any walk finished")
			}
		}
	}
	// Overflow the cache with finished entries: running ones must survive.
	u.dmu.Lock()
	for i := range 10001 {
		u.dirs[fmt.Sprint("/done/", i)] = dirSize{size: 1, at: time.Now(), done: true}
	}
	u.dmu.Unlock()
	u.DirSize(filepath.Join(mr, "media/fresh"))
	for _, d := range dirs {
		u.DirSize(d)
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if peak > dirSizeConcurrency {
		t.Errorf("peak concurrent walks %d > %d", peak, dirSizeConcurrency)
	}
	for d, n := range started {
		if n > 1 {
			t.Errorf("%s walked %d times concurrently", d, n)
		}
	}
	mu.Unlock()
	u.dmu.Lock()
	if len(u.dirs) > 10001 {
		t.Errorf("cache not bounded: %d", len(u.dirs))
	}
	u.dmu.Unlock()
	close(release)
	// Once the running walks finish, the queued folders get their turn.
	deadline := time.Now().Add(5 * time.Second)
	for _, d := range dirs {
		for {
			if n, ok := u.DirSize(d); ok {
				if n != 7 {
					t.Fatalf("%s: %d", d, n)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s never computed", d)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

// A sparse file counts what it takes on the disk, not its length: a stream
// written into a file made at its full size is mostly holes.
func TestTreeSizeSparseFile(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "film.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 64<<10)); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(10 << 30); err != nil {
		t.Fatal(err)
	}
	f.Close()
	got := treeSize(context.Background(), dir, map[inode]bool{})
	if got < 64<<10 || got > 1<<20 {
		t.Fatalf("a 10 GiB sparse file with 64 KiB written counts %d bytes", got)
	}
}
