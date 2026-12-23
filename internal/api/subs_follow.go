package api

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/library"
)

// subWindowSlots is how many quick-pass stretches of a file are kept at a
// time (two viewers of one cold file, a seek back); a new one takes the
// oldest one's place.
const subWindowSlots = 3

// subFromSlot names the file of quick-pass slot n beside the track's
// cache file (<out>.from, <out>.from1, ...; its own .tmp while written).
func subFromSlot(n int) string {
	if n == 0 {
		return subFromSuffix
	}
	return subFromSuffix + string(rune('0'+n))
}

// subNearRetry is how long a failed quick pass of a file waits before
// another is tried (a var for the tests).
var subNearRetry = 45 * time.Second

// subWindow is the stretch of the file a quick pass read, seconds, and the
// slot its cues are in.
type subWindow struct {
	from, to float64
	slot     int
	seq      int
}

// followedSubs is a file whose embedded subtitles are being extracted for
// the first time (prefetchSubs), as the progress reports and the subtitle
// requests of its viewers see it.
type followedSubs struct {
	file library.File
	item int64
	// single: the item is this one file, so its progress position is the
	// file's (the parts of a longer item share one timeline)
	single bool
	tracks []subTrack
	// windows: what the quick passes read (the newest of them last)
	windows []subWindow
	seq     int
	// retryAt: no quick pass starts before it (the last one failed)
	retryAt time.Time
	// wake is closed when a quick pass ends (and replaced): a request that
	// waits for the full pass answers then, with the new cues
	wake chan struct{}
}

// covers: a quick pass has read the cues around second at, with margin to
// spare.
func (f followedSubs) covers(at float64) bool {
	for _, w := range f.windows {
		if w.to > w.from && at >= w.from && at < w.to-subNearMargin {
			return true
		}
	}
	return false
}

// reached: the full pass has written the cues up to second at. It reads
// from the start, every track's cues keep up with it, and the track with
// the most written (the largest file) says it best; only that one is read.
func (f followedSubs) reached(at float64) bool {
	best, size := "", int64(-1)
	for _, t := range f.tracks {
		if st, err := os.Stat(t.out + ".tmp"); err == nil && st.Size() > size {
			best, size = t.out+".tmp", st.Size()
		}
	}
	if best == "" {
		return false
	}
	b, err := os.ReadFile(best)
	if err != nil {
		return false
	}
	cues := vttCues(b)
	return len(cues) > 0 && cues[len(cues)-1].start >= at
}

// subFollowers is the set of followedSubs, by file.
type subFollowers struct {
	mu sync.Mutex
	m  map[int64]*followedSubs
}

func (s *subFollowers) add(f *followedSubs) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[int64]*followedSubs{}
	}
	f.wake = make(chan struct{})
	s.m[f.file.ID] = f
}

func (s *subFollowers) drop(fileID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, fileID)
}

// get is a copy of the file's entry.
func (s *subFollowers) get(fileID int64) (followedSubs, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.m[fileID]
	if f == nil {
		return followedSubs{}, false
	}
	c := *f
	c.windows = append([]subWindow(nil), f.windows...)
	return c, true
}

// extracts: the full pass over the file is to write the track out.
func (s *subFollowers) extracts(fileID int64, out string) bool {
	f, ok := s.get(fileID)
	return ok && slices.ContainsFunc(f.tracks, func(t subTrack) bool { return t.out == out })
}

// single is the file of item, when it has exactly one and is followed.
func (s *subFollowers) single(item int64) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, f := range s.m {
		if f.item == item && f.single {
			return id, true
		}
	}
	return 0, false
}

// nextSlot is the slot the file's next quick pass writes: a free one, else
// the oldest window's.
func (s *subFollowers) nextSlot(fileID int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.m[fileID]
	if f == nil {
		return 0
	}
	used := map[int]bool{}
	oldest := -1
	for i, w := range f.windows {
		used[w.slot] = true
		if oldest < 0 || w.seq < f.windows[oldest].seq {
			oldest = i
		}
	}
	for n := 0; n < subWindowSlots; n++ {
		if !used[n] {
			return n
		}
	}
	return f.windows[oldest].slot
}

// setWindow records what the quick pass of slot read.
func (s *subFollowers) setWindow(fileID int64, slot int, from, to float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.m[fileID]
	if f == nil {
		return
	}
	f.seq++
	w := subWindow{from: from, to: to, slot: slot, seq: f.seq}
	for i := range f.windows {
		if f.windows[i].slot == slot {
			f.windows[i] = w
			return
		}
	}
	f.windows = append(f.windows, w)
}

// failed: the file's quick pass failed; the next one waits until then.
func (s *subFollowers) failed(fileID int64, until time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.m[fileID]; f != nil {
		f.retryAt = until
	}
}

// wake is closed when a quick pass of the file ends (nil, never closed:
// the file is not followed).
func (s *subFollowers) wake(fileID int64) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.m[fileID]; f != nil {
		return f.wake
	}
	return nil
}

// woke wakes the requests waiting on wake(fileID).
func (s *subFollowers) woke(fileID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.m[fileID]; f != nil {
		close(f.wake)
		f.wake = make(chan struct{})
	}
}

// removeQuickSubs deletes what quick passes of tracks left (the windows and
// their .tmp).
func removeQuickSubs(tracks []subTrack) {
	for _, t := range tracks {
		for n := 0; n < subWindowSlots; n++ {
			os.Remove(t.out + subFromSlot(n))
			os.Remove(t.out + subFromSlot(n) + ".tmp")
		}
	}
}

// sweepSubs removes what an extraction killed with the server left in the
// subs folder: half-written .tmp files and quick-pass windows. At start no
// extraction runs, and the cache files are whole (renamed when finished).
// One server process owns the data directory: it would break another's
// running extraction.
func sweepSubs(dataDir string) {
	if dataDir == "" {
		return
	}
	dir := filepath.Join(dataDir, "subs")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || (!strings.HasSuffix(n, ".vtt.tmp") && !strings.Contains(n, ".vtt.from")) {
			continue
		}
		os.Remove(filepath.Join(dir, n))
	}
}
