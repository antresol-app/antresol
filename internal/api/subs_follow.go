package api

import (
	"os"
	"sync"
)

// followedSubs is a file whose embedded subtitles are being extracted for
// the first time (prefetchSubs), as the progress reports and the subtitle
// requests of its viewers see it.
type followedSubs struct {
	item int64
	// single: the item is this one file, so its progress position is the
	// file's (the parts of a longer item share one timeline)
	single bool
	tracks []subTrack
	// from and to: the stretch of the file the last quick pass read, seconds
	from, to float64
	// wake is closed when a quick pass ends (and replaced): a request that
	// waits for the full pass answers then, with the new cues
	wake chan struct{}
}

// covers: a quick pass has read the cues around second at, with margin to
// spare.
func (f followedSubs) covers(at float64) bool {
	return f.to > f.from && at >= f.from && at < f.to-subNearMargin
}

// reached: the full pass has written the cues up to second at (it reads
// from the start, so its latest cue of any track says how far it is).
func (f followedSubs) reached(at float64) bool {
	for _, t := range f.tracks {
		b, err := os.ReadFile(t.out + ".tmp")
		if err != nil {
			continue
		}
		if cues := vttCues(b); len(cues) > 0 && cues[len(cues)-1].start >= at {
			return true
		}
	}
	return false
}

// subFollowers is the set of followedSubs, by file.
type subFollowers struct {
	mu sync.Mutex
	m  map[int64]*followedSubs
}

func (s *subFollowers) add(fileID int64, f *followedSubs) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[int64]*followedSubs{}
	}
	f.wake = make(chan struct{})
	s.m[fileID] = f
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
	return *f, true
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

func (s *subFollowers) setWindow(fileID int64, from, to float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.m[fileID]; f != nil {
		f.from, f.to = from, to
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
