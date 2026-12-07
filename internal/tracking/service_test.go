package tracking

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/notify"
)

type fakeSkeleton struct {
	eps    []Episode
	status string
	err    error
	calls  []int64
	mu     sync.Mutex
}

func (f *fakeSkeleton) Episodes(_ context.Context, t Title) ([]Episode, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, t.ID)
	return f.eps, f.status, f.err
}

func (f *fakeSkeleton) called() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.calls...)
}

type fakeScanner struct {
	kind string
	srcs []Source
	err  error
}

func (f *fakeScanner) Kind() string { return f.kind }
func (f *fakeScanner) Scan(context.Context, Title, []Episode) ([]Source, error) {
	return f.srcs, f.err
}

type fakeNotifier struct{ got []notify.Event }

func (f *fakeNotifier) Enqueue(_ context.Context, e notify.Event) (bool, error) {
	f.got = append(f.got, e)
	return true, nil
}

var tnow = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

func newService(t *testing.T, sk Skeleton, sc ...Scanner) (*Service, *fakeNotifier, *bytes.Buffer) {
	t.Helper()
	st := newStore(t)
	n := &fakeNotifier{}
	var logs bytes.Buffer
	return &Service{Store: st, Skeleton: sk, Scanners: sc, Notify: n, Interest: st.Interested,
		Now: func() time.Time { return tnow }, Log: slog.New(slog.NewTextHandler(&logs, nil))}, n, &logs
}

func watched(t *testing.T, s *Service, users ...string) (Title, []int64) {
	t.Helper()
	ctx := context.Background()
	ti, err := s.Store.EnsureTitle(ctx, "series", 42, "Show", "/p.jpg")
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, u := range users {
		id := addUser(t, s.Store, u)
		s.Store.SetMark(ctx, Mark{UserID: id, TitleID: ti.ID, State: Watching})
		ids = append(ids, id)
	}
	return ti, ids
}

func TestRefreshStoresSkeletonAndSources(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{
		{Season: 1, Number: 1, Name: "One", AirDate: "2026-03-01"},
		{Season: 1, Number: 2, Name: "Two", AirDate: "2026-03-08"},
	}}
	lib := &fakeScanner{kind: "library", srcs: []Source{{Season: 1, Episode: 1, Ref: "7"}}}
	s, _, _ := newService(t, sk, lib)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	var hooked []Source
	s.OnAdded = append(s.OnAdded, func(_ context.Context, got Title, added []Source) error {
		if got.ID != ti.ID {
			t.Errorf("hook title %+v", got)
		}
		hooked = append(hooked, added...)
		return nil
	})
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	s.Store.DB.QueryRow(`SELECT count(*) FROM title_episodes WHERE title_id=?`, ti.ID).Scan(&n)
	if n != 2 {
		t.Fatalf("episodes=%d", n)
	}
	src, _ := s.Store.Sources(ctx, ti.ID)
	if len(src) != 1 || src[0].Kind != "library" || src[0].Ref != "7" {
		t.Fatalf("sources %+v", src)
	}
	if len(hooked) != 1 || hooked[0].Kind != "library" {
		t.Fatalf("hooked %+v", hooked)
	}
	got, _, _ := s.Store.TitleByID(ctx, ti.ID)
	if got.Status != "airing" || !got.Refreshed.Equal(tnow) || !inCadence(got.NextCheck, tnow, 6*time.Hour) {
		t.Fatalf("title %+v", got)
	}
}

func TestNewEpisodeNotifiesInterestedProfiles(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{
		{Season: 1, Number: 7, AirDate: "2026-03-01"},
		{Season: 1, Number: 8, Name: "Eight", AirDate: "2026-03-08"},
	}}
	ext := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 7, Ref: "a"}}}
	onl := &fakeScanner{kind: "online"}
	s, n, _ := newService(t, sk, ext, onl)
	ti, users := watched(t, s, "one", "two")
	dropped := addUser(t, s.Store, "three")
	ctx := context.Background()
	s.Store.SetMark(ctx, Mark{UserID: dropped, TitleID: ti.ID, State: Dropped})

	// the first refresh is the baseline: what is already there tells nobody
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 0 {
		t.Fatalf("baseline notified: %+v", n.got)
	}
	ext.srcs = append(ext.srcs, Source{Season: 1, Episode: 8, Ref: "b"})
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 2 {
		t.Fatalf("events %+v", n.got)
	}
	for i, e := range n.got {
		if e.UserID != users[i] || e.Topic != notify.Episodes || e.Key != "trk:"+strconv.FormatInt(ti.ID, 10)+":S01E08" ||
			e.Data.Title != "Show" || e.Data.Season != 1 || e.Data.Episode != 8 || e.Data.EpisodeTitle != "Eight" ||
			e.Data.Poster != "https://image.tmdb.org/t/p/w342/p.jpg" {
			t.Fatalf("event %d: %+v", i, e)
		}
	}
	// another source of the same episode (other kind): no second letter
	onl.srcs = []Source{{Season: 1, Episode: 8, Ref: "x"}}
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 2 {
		t.Fatalf("second source notified: %+v", n.got[2:])
	}
}

func TestScannerErrorKeepsOldRows(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{{Season: 1, Number: 1}, {Season: 1, Number: 2}}}
	ext := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 1, Ref: "a"}}}
	onl := &fakeScanner{kind: "online", srcs: []Source{{Season: 1, Episode: 1, Ref: "o"}}}
	s, _, logs := newService(t, sk, ext, onl)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	ext.srcs, ext.err = nil, errors.New("source down")
	onl.srcs = []Source{{Season: 1, Episode: 2, Ref: "o2"}}
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	src, _ := s.Store.Sources(ctx, ti.ID)
	var refs []string
	for _, x := range src {
		refs = append(refs, x.Kind+":"+x.Ref)
	}
	if strings.Join(refs, ",") != "alpha:a,online:o2" {
		t.Fatalf("sources %v", refs)
	}
	if !strings.Contains(logs.String(), "source down") {
		t.Fatalf("not logged: %s", logs.String())
	}
}

// inCadence: next falls after now by the interval and no more than a fifth
// of it again (the title's own jitter).
func inCadence(next, now time.Time, interval time.Duration) bool {
	d := next.Sub(now)
	return d >= interval && d <= interval+interval/5
}

func TestNextCheckCadence(t *testing.T) {
	now := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		status string
		eps    []Episode
		want   time.Duration
	}{
		{"airing today", "airing", []Episode{{AirDate: "2026-03-03"}, {AirDate: "2026-03-10"}}, 2 * time.Hour},
		{"airing yesterday", "airing", []Episode{{AirDate: "2026-03-09"}, {AirDate: "2026-03-16"}}, 2 * time.Hour},
		{"airing otherwise", "airing", []Episode{{AirDate: "2026-03-05"}, {AirDate: "2026-03-12"}}, 6 * time.Hour},
		{"upcoming", "upcoming", []Episode{{AirDate: "2026-05-01"}}, 24 * time.Hour},
		{"ended", "ended", []Episode{{AirDate: "2026-03-10"}}, 72 * time.Hour},
		{"unknown", "unknown", nil, 72 * time.Hour},
		{"empty", "", nil, 72 * time.Hour},
	}
	for _, c := range cases {
		if got := NextCheck(Title{ID: 7, Status: c.status}, c.eps, now); !inCadence(got, now, c.want) {
			t.Errorf("%s: %v, want +%v and up to a fifth more", c.name, got, c.want)
		}
	}
}

// Titles that were added together do not come due together again: each has
// its own place in the spread of 0 to a fifth of its interval, the same at
// every check, and neighbouring ids are far apart in it.
func TestNextCheckSpreadsTitlesAddedTogether(t *testing.T) {
	now := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	const interval = 6 * time.Hour
	seen := map[time.Duration]int64{}
	var buckets [10]int
	for id := int64(1); id <= 50; id++ {
		ti := Title{ID: id, Status: "airing"}
		next := NextCheck(ti, nil, now)
		if !inCadence(next, now, interval) {
			t.Fatalf("title %d: next check %v", id, next)
		}
		if again := NextCheck(ti, nil, now); !again.Equal(next) {
			t.Fatalf("title %d: %v then %v", id, next, again)
		}
		off := next.Sub(now) - interval
		if other, dup := seen[off]; dup {
			t.Fatalf("titles %d and %d share the offset %v", other, id, off)
		}
		seen[off] = id
		buckets[min(int(off*10/(interval/5)), 9)]++
	}
	// 50 titles over ten equal parts of the spread: none is left empty
	for i, n := range buckets {
		if n == 0 {
			t.Errorf("part %d of the spread has no title: %v", i, buckets)
		}
	}
}

func TestRunRefreshesOnlyDue(t *testing.T) {
	sk := &fakeSkeleton{status: "ended"}
	s, _, _ := newService(t, sk)
	ctx := context.Background()
	u := addUser(t, s.Store, "one")
	due, _ := s.Store.EnsureTitle(ctx, "series", 1, "Due", "")
	later, _ := s.Store.EnsureTitle(ctx, "series", 2, "Later", "")
	untracked, _ := s.Store.EnsureTitle(ctx, "series", 3, "Untracked", "")
	_ = untracked
	s.Store.SetMark(ctx, Mark{UserID: u, TitleID: due.ID, State: Watching})
	s.Store.SetMark(ctx, Mark{UserID: u, TitleID: later.ID, State: Planned})
	s.Store.SetChecked(ctx, later.ID, "", tnow.Add(time.Hour), tnow)
	s.startAfter = time.Millisecond

	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { s.Run(rctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(sk.called()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	// a kicked title is refreshed even when not due
	s.Kick(later.ID)
	for len(sk.called()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	got := sk.called()
	if len(got) != 2 || got[0] != due.ID || got[1] != later.ID {
		t.Fatalf("refreshed %v, want [%d %d]", got, due.ID, later.ID)
	}
}

func TestLibraryOnlyEpisodeNotNotified(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{{Season: 1, Number: 1}, {Season: 1, Number: 2}, {Season: 1, Number: 3}}}
	lib := &fakeScanner{kind: "library"}
	ext := &fakeScanner{kind: "alpha"}
	s, n, _ := newService(t, sk, lib, ext)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	var hooked []Source
	s.OnAdded = append(s.OnAdded, func(_ context.Context, _ Title, added []Source) error {
		hooked = append(hooked, added...)
		return nil
	})
	if err := s.Refresh(ctx, ti.ID); err != nil { // baseline
		t.Fatal(err)
	}
	// E01: library only (notify.Collect mails it); E02: library and alpha
	lib.srcs = []Source{{Season: 1, Episode: 1, Ref: "7"}, {Season: 1, Episode: 2, Ref: "7"}}
	ext.srcs = []Source{{Season: 1, Episode: 2, Ref: "t"}}
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 1 || n.got[0].Data.Episode != 2 {
		t.Fatalf("events %+v", n.got)
	}
	if len(hooked) != 3 {
		t.Fatalf("hooked %+v", hooked)
	}
	// E01 later appears as alpha too: it had a source already, no letter
	ext.srcs = append(ext.srcs, Source{Season: 1, Episode: 1, Ref: "t1"})
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 1 {
		t.Fatalf("late alpha row notified: %+v", n.got)
	}
}

func episodesOf(n *fakeNotifier) []int {
	var out []int
	for _, e := range n.got {
		out = append(out, e.Data.Episode)
	}
	return out
}

func TestScannerDownAtBaselineStaysSilentLater(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{
		{Season: 1, Number: 1, AirDate: "2026-03-01"}, {Season: 1, Number: 2, AirDate: "2026-03-02"},
		{Season: 1, Number: 3, AirDate: "2026-03-03"}, {Season: 1, Number: 4, AirDate: "2026-03-09"},
	}}
	lib := &fakeScanner{kind: "library", srcs: []Source{{Season: 1, Episode: 1, Ref: "7"}}}
	ext := &fakeScanner{kind: "alpha", err: errors.New("source down")}
	s, n, _ := newService(t, sk, lib, ext)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	if err := s.Refresh(ctx, ti.ID); err != nil { // baseline with alpha down
		t.Fatal(err)
	}
	// alpha is back: its first successful scan is its baseline
	ext.err = nil
	ext.srcs = []Source{{Season: 1, Episode: 2, Ref: "a"}, {Season: 1, Episode: 3, Ref: "b"}}
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 0 {
		t.Fatalf("back catalogue mailed: %v", episodesOf(n))
	}
	ext.srcs = append(ext.srcs, Source{Season: 1, Episode: 4, Ref: "c"})
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if got := episodesOf(n); len(got) != 1 || got[0] != 4 {
		t.Fatalf("events %v, want [4]", got)
	}
}

func TestNewScannerKindBaselinesSilently(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{
		{Season: 1, Number: 1, AirDate: "2026-03-01"}, {Season: 1, Number: 5, AirDate: "2026-03-05"},
		{Season: 1, Number: 6, AirDate: "2026-03-09"},
	}}
	ext := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 1, Ref: "a"}}}
	s, n, _ := newService(t, sk, ext)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := s.Refresh(ctx, ti.ID); err != nil {
			t.Fatal(err)
		}
	}
	// a kind added later (a new scanner) baselines on its first scan
	onl := &fakeScanner{kind: "online", srcs: []Source{{Season: 1, Episode: 5, Ref: "o5"}}}
	s.Scanners = append(s.Scanners, onl)
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 0 {
		t.Fatalf("new kind mailed its baseline: %v", episodesOf(n))
	}
	onl.srcs = append(onl.srcs, Source{Season: 1, Episode: 6, Ref: "o6"})
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if got := episodesOf(n); len(got) != 1 || got[0] != 6 {
		t.Fatalf("events %v, want [6]", got)
	}
}

func TestOldEpisodeNeverMailed(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{
		{Season: 1, Number: 1, AirDate: "2026-01-01"}, // 68 days before tnow
		{Season: 1, Number: 2, AirDate: "2026-02-08"}, // 30 days: still mailed
		{Season: 1, Number: 3, AirDate: "2026-03-05"},
		{Season: 1, Number: 4}, // no air date
	}}
	ext := &fakeScanner{kind: "alpha"}
	s, n, _ := newService(t, sk, ext)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	ext.srcs = []Source{{Season: 1, Episode: 1, Ref: "a"}, {Season: 1, Episode: 2, Ref: "b"},
		{Season: 1, Episode: 3, Ref: "c"}, {Season: 1, Episode: 4, Ref: "d"}}
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if got := episodesOf(n); len(got) != 3 || got[0] != 2 || got[1] != 3 || got[2] != 4 {
		t.Fatalf("events %v, want [2 3 4]", got)
	}
}

func TestScannerUnchangedKeepsRowsAndLastSeen(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{{Season: 1, Number: 1}}}
	ext := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 1, Ref: "a"}}}
	s, _, logs := newService(t, sk, ext)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	first := tnow
	s.Now = func() time.Time { return first.Add(time.Hour) }
	ext.srcs, ext.err = nil, ErrUnchanged
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	src, _ := s.Store.Sources(ctx, ti.ID)
	if len(src) != 1 || src[0].Ref != "a" || !src[0].LastSeen.Equal(first) {
		t.Fatalf("sources %+v", src)
	}
	if logs.Len() != 0 {
		t.Fatalf("logged: %s", logs.String())
	}
}

// Each title's letters are listed under that title (a group of its own that
// never meets a library series id) with a link to its page; a film is sent
// as «появилось», not as a new episode.
func TestNotifyGroupsByTitleAndSendsFilmsAsAvailable(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{{Season: 1, Number: 1, AirDate: "2026-03-01"}}}
	ext := &fakeScanner{kind: "alpha"}
	s, n, _ := newService(t, sk, ext)
	s.TitlePath = func(t Title) string { return "/title/" + t.Kind + "/" + strconv.FormatInt(t.TMDBID, 10) }
	ctx := context.Background()
	show, _ := watched(t, s, "one")
	film, err := s.Store.EnsureTitle(ctx, "movie", 77, "Film", "/f.jpg")
	if err != nil {
		t.Fatal(err)
	}
	uid := addUser(t, s.Store, "two")
	s.Store.SetMark(ctx, Mark{UserID: uid, TitleID: film.ID, State: Planned})
	for _, id := range []int64{show.ID, film.ID} {
		if err := s.Refresh(ctx, id); err != nil { // baselines
			t.Fatal(err)
		}
	}
	ext.srcs = []Source{{Season: 1, Episode: 1, Ref: "a"}}
	if err := s.Refresh(ctx, show.ID); err != nil {
		t.Fatal(err)
	}
	sk.eps = []Episode{{Season: 0, Number: 0, AirDate: "2026-03-01"}}
	ext.srcs = []Source{{Season: 0, Episode: 0, Ref: "f"}}
	if err := s.Refresh(ctx, film.ID); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 2 {
		t.Fatalf("events %+v", n.got)
	}
	ep, mv := n.got[0], n.got[1]
	if ep.Topic != notify.Episodes || ep.GroupID != -show.ID || ep.ItemID != 0 || ep.Data.Path != "/title/series/42" {
		t.Fatalf("episode event %+v", ep)
	}
	if mv.Topic != notify.Available || mv.GroupID != -film.ID || mv.Data.Kind != "movie" ||
		mv.Data.Path != "/title/movie/77" || mv.Data.Title != "Film" || mv.UserID != uid {
		t.Fatalf("film event %+v", mv)
	}
}

// TestSetScanners_ReadEachRoundAfterInCore: the in-core scanners run first,
// then those SetScanners gives, asked again on every refresh; one whose
// kind an in-core scanner has, or that repeats a kind, is not run.
func TestSetScanners_ReadEachRoundAfterInCore(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{{Season: 1, Number: 1}}}
	onl := &fakeScanner{kind: "online", srcs: []Source{{Season: 1, Episode: 1, Ref: "o"}}}
	s, _, _ := newService(t, sk, onl)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	alpha := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 1, Ref: "a"}}}
	spoof := &fakeScanner{kind: "online", srcs: []Source{{Season: 1, Episode: 1, Ref: "spoof"}}}
	again := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 1, Ref: "again"}}}
	var list []Scanner
	rounds := 0
	s.SetScanners(func(context.Context) []Scanner { rounds++; return list })
	refs := func() string {
		src, _ := s.Store.Sources(ctx, ti.ID)
		var out []string
		for _, x := range src {
			out = append(out, x.Kind+":"+x.Ref)
		}
		return strings.Join(out, ",")
	}
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if got := refs(); got != "online:o" {
		t.Fatalf("round 1 sources %s", got)
	}
	list = []Scanner{alpha, spoof, again}
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	if got := refs(); got != "alpha:a,online:o" {
		t.Fatalf("round 2 sources %s", got)
	}
	if rounds != 2 {
		t.Fatalf("scanners asked %d times", rounds)
	}
	if len(s.Scanners) != 1 {
		t.Fatalf("in-core scanners changed: %d", len(s.Scanners))
	}
}

// TestNewEpisodeMailedOnlyWhereTheProfileMayOpenIt: a letter about a new
// episode goes only to a profile that may open one of its new sources'
// kinds (SourceKinds: the addons it has access to); a profile whose kinds
// cannot be read gets none (logged).
func TestNewEpisodeMailedOnlyWhereTheProfileMayOpenIt(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{
		{Season: 1, Number: 7, AirDate: "2026-03-01"},
		{Season: 1, Number: 8, AirDate: "2026-03-08"},
		{Season: 1, Number: 9, AirDate: "2026-03-09"},
	}}
	alpha := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 7, Ref: "a"}}}
	beta := &fakeScanner{kind: "beta"}
	s, n, logs := newService(t, sk, alpha, beta)
	ti, users := watched(t, s, "all", "beta-only", "unknown")
	s.SourceKinds = func(_ context.Context, id int64) (map[string]bool, error) {
		switch id {
		case users[0]:
			return map[string]bool{"library": true, "alpha": true, "beta": true}, nil
		case users[1]:
			return map[string]bool{"library": true, "beta": true}, nil
		}
		return nil, errors.New("no such profile")
	}
	ctx := context.Background()
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	alpha.srcs = append(alpha.srcs, Source{Season: 1, Episode: 9, Ref: "a9"})
	beta.srcs = []Source{{Season: 1, Episode: 8, Ref: "b8"}}
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	got := map[int64][]int{}
	for _, e := range n.got {
		got[e.UserID] = append(got[e.UserID], e.Data.Episode)
	}
	if len(got[users[0]]) != 2 || len(got[users[1]]) != 1 || got[users[1]][0] != 8 || len(got[users[2]]) != 0 {
		t.Fatalf("letters %v", got)
	}
	if !strings.Contains(logs.String(), "no such profile") {
		t.Fatalf("not logged: %s", logs.String())
	}
}

// funcScanner is a scanner whose Scan is a function (blocking, counting).
type funcScanner struct {
	kind string
	scan func(ctx context.Context) ([]Source, error)
}

func (f *funcScanner) Kind() string { return f.kind }
func (f *funcScanner) Scan(ctx context.Context, _ Title, _ []Episode) ([]Source, error) {
	return f.scan(ctx)
}

// TestRefreshEpisodesLeavesAddonScannersToFinish: the first half of a refresh
// stores the episode list and the core's own rows and marks the title
// refreshed, without waiting on an addon's scanner and without setting the
// next check; Finish runs the addon and sets it.
func TestRefreshEpisodesLeavesAddonScannersToFinish(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{{Season: 1, Number: 1, AirDate: "2026-03-01"}}}
	lib := &fakeScanner{kind: "library", srcs: []Source{{Season: 1, Episode: 1, Ref: "7"}}}
	s, _, _ := newService(t, sk, lib)
	ti, _ := watched(t, s, "one")
	alphaCalls := 0
	alpha := &funcScanner{kind: "alpha", scan: func(context.Context) ([]Source, error) {
		alphaCalls++
		return []Source{{Season: 1, Episode: 1, Ref: "a"}}, nil
	}}
	s.SetScanners(func(context.Context) []Scanner { return []Scanner{alpha} })
	ctx := context.Background()

	p, err := s.RefreshEpisodes(ctx, ti.ID)
	if err != nil {
		t.Fatal(err)
	}
	if alphaCalls != 0 {
		t.Fatalf("an addon scanner ran in the episodes half")
	}
	eps, _ := s.Store.Episodes(ctx, ti.ID)
	src, _ := s.Store.Sources(ctx, ti.ID)
	got, _, _ := s.Store.TitleByID(ctx, ti.ID)
	if len(eps) != 1 || len(src) != 1 || src[0].Kind != "library" {
		t.Fatalf("episodes %+v sources %+v", eps, src)
	}
	if got.Status != "airing" || !got.Refreshed.Equal(tnow) || !got.NextCheck.IsZero() {
		t.Fatalf("after the episodes half: %+v", got)
	}

	if err := p.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	src, _ = s.Store.Sources(ctx, ti.ID)
	got, _, _ = s.Store.TitleByID(ctx, ti.ID)
	if alphaCalls != 1 || len(src) != 2 {
		t.Fatalf("addon calls %d, sources %+v", alphaCalls, src)
	}
	if !inCadence(got.NextCheck, tnow, 6*time.Hour) {
		t.Fatalf("next check %v", got.NextCheck)
	}
}

// TestSplitRefreshKeepsTheLetterRule: an episode whose library row arrives
// with the episodes half and whose addon row arrives in Finish is still new
// (it had no source before the refresh), exactly as in one Refresh.
func TestSplitRefreshKeepsTheLetterRule(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{
		{Season: 1, Number: 7, AirDate: "2026-03-01"},
		{Season: 1, Number: 8, AirDate: "2026-03-08"},
	}}
	lib := &fakeScanner{kind: "library", srcs: []Source{{Season: 1, Episode: 7, Ref: "7"}}}
	alpha := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 7, Ref: "a7"}}}
	s, n, _ := newService(t, sk, lib)
	s.SetScanners(func(context.Context) []Scanner { return []Scanner{alpha} })
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	if err := s.Refresh(ctx, ti.ID); err != nil { // the baseline
		t.Fatal(err)
	}
	lib.srcs = append(lib.srcs, Source{Season: 1, Episode: 8, Ref: "8"})
	alpha.srcs = append(alpha.srcs, Source{Season: 1, Episode: 8, Ref: "a8"})
	p, err := s.RefreshEpisodes(ctx, ti.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 0 {
		t.Fatalf("told before Finish: %+v", n.got)
	}
	if err := p.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	if len(n.got) != 1 || n.got[0].Data.Episode != 8 {
		t.Fatalf("events %+v", n.got)
	}
}

// TestFinishCutShortTellsWhatItFoundAndSkipsTheCheck: when the context ends
// while a later scanner is still running, the rows an earlier one stored are
// told about (their kind has its baseline, no later round would), the title
// stays marked refreshed, and its next check is not set (the refresher takes
// it again).
func TestFinishCutShortTellsWhatItFoundAndSkipsTheCheck(t *testing.T) {
	sk := &fakeSkeleton{status: "airing", eps: []Episode{
		{Season: 1, Number: 7, AirDate: "2026-03-01"},
		{Season: 1, Number: 8, AirDate: "2026-03-08"},
	}}
	alpha := &fakeScanner{kind: "alpha", srcs: []Source{{Season: 1, Episode: 7, Ref: "a7"}}}
	s, n, _ := newService(t, sk)
	stuck := &funcScanner{kind: "beta", scan: func(ctx context.Context) ([]Source, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	s.SetScanners(func(context.Context) []Scanner { return []Scanner{alpha, stuck} })
	ti, _ := watched(t, s, "one")
	bg := context.Background()
	if err := s.Store.MarkScanned(bg, ti.ID, "alpha"); err != nil {
		t.Fatal(err)
	}
	alpha.srcs = []Source{{Season: 1, Episode: 8, Ref: "a8"}}
	p, err := s.RefreshEpisodes(bg, ti.ID)
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	if err := p.Finish(cctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Finish: %v", err)
	}
	if len(n.got) != 1 || n.got[0].Data.Episode != 8 {
		t.Fatalf("events %+v", n.got)
	}
	got, _, _ := s.Store.TitleByID(bg, ti.ID)
	if !got.Refreshed.Equal(tnow) || !got.NextCheck.IsZero() {
		t.Fatalf("title %+v", got)
	}
}

// countingScanner is a fakeScanner that counts the titles it scanned.
type countingScanner struct {
	fakeScanner
	mu     sync.Mutex
	titles []int64
}

func (c *countingScanner) Scan(ctx context.Context, t Title, eps []Episode) ([]Source, error) {
	c.mu.Lock()
	c.titles = append(c.titles, t.ID)
	c.mu.Unlock()
	return c.fakeScanner.Scan(ctx, t, eps)
}

func (c *countingScanner) scanned() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int64(nil), c.titles...)
}

func addItem(t *testing.T, s *Store, kind string, tmdbID int64) {
	t.Helper()
	if _, err := s.DB.Exec(`INSERT INTO items(kind, title, tmdb_id) VALUES(?, 'X', ?)`, kind, tmdbID); err != nil {
		t.Fatal(err)
	}
}

func kindsOf(src []Source) map[string]int {
	out := map[string]int{}
	for _, x := range src {
		out[x.Kind]++
	}
	return out
}

// Files organized into the library after a title's refresh are its library
// sources at the next SyncLibrary, without a refresh (no TMDB call, the
// refresh state as it was); an addon's rows are left alone; files gone
// leave too.
func TestSyncLibraryPicksUpFilesBetweenRefreshes(t *testing.T) {
	sk := &fakeSkeleton{status: "ended", eps: []Episode{{Season: 1, Number: 1}, {Season: 3, Number: 1}}}
	lib := &countingScanner{fakeScanner: fakeScanner{kind: "library", srcs: []Source{{Season: 3, Episode: 1, Ref: "item:9"}}}}
	s, _, _ := newService(t, sk, lib)
	s.SetScanners(func(context.Context) []Scanner {
		return []Scanner{&fakeScanner{kind: "remote", srcs: []Source{{Season: 1, Episode: 1, Ref: "t1"}}}}
	})
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	addItem(t, s.Store, "series", 42)
	// a title off the library, never with library rows: not scanned
	other, err := s.Store.EnsureTitle(ctx, "series", 77, "Other", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Store.ReplaceEpisodes(ctx, other.ID, []Episode{{Season: 1, Number: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	before, _, _ := s.Store.TitleByID(ctx, ti.ID)

	// season 1 organized into the library after the refresh
	lib.srcs = []Source{{Season: 1, Episode: 1, Ref: "item:8"}, {Season: 3, Episode: 1, Ref: "item:9"}}
	lib.titles = nil
	s.Now = func() time.Time { return tnow.Add(time.Hour) }
	s.SyncLibrary(ctx)

	src, _ := s.Store.Sources(ctx, ti.ID)
	if k := kindsOf(src); k["library"] != 2 || k["remote"] != 1 || len(src) != 3 {
		t.Fatalf("sources %+v", src)
	}
	if got := lib.scanned(); len(got) != 1 || got[0] != ti.ID {
		t.Fatalf("scanned %v, want only %d (not %d)", got, ti.ID, other.ID)
	}
	if got := sk.called(); len(got) != 1 {
		t.Fatalf("skeleton fetched again: %v", got)
	}
	after, _, _ := s.Store.TitleByID(ctx, ti.ID)
	if !after.Refreshed.Equal(before.Refreshed) || !after.NextCheck.Equal(before.NextCheck) {
		t.Fatalf("refresh state moved: %+v -> %+v", before, after)
	}

	// the series left the library: its library rows go on the next sync,
	// the addon's stay
	if _, err := s.Store.DB.Exec(`DELETE FROM items WHERE tmdb_id=42`); err != nil {
		t.Fatal(err)
	}
	lib.srcs = nil
	s.SyncLibrary(ctx)
	if src, _ := s.Store.Sources(ctx, ti.ID); len(src) != 1 || src[0].Kind != "remote" {
		t.Fatalf("after leaving the library %+v", src)
	}
}

// A title with a library item and no rows yet (a movie and a series, their
// episode lists stored) gets its library rows; a title whose list was never
// stored is left to the refresher; only the core's "library" scanners run.
func TestSyncLibraryItemOnlyTitlesAndUnrefreshed(t *testing.T) {
	other := &countingScanner{fakeScanner: fakeScanner{kind: "alpha", srcs: []Source{{Season: 0, Episode: 0, Ref: "a"}}}}
	s, _, _ := newService(t, &fakeSkeleton{}, nil, other) // the library's set below, once the titles are
	ctx := context.Background()
	movie, _ := s.Store.EnsureTitle(ctx, "movie", 10, "Film", "")
	series, _ := s.Store.EnsureTitle(ctx, "series", 20, "Show", "")
	fresh, _ := s.Store.EnsureTitle(ctx, "series", 30, "Never refreshed", "")
	for _, x := range []struct {
		kind string
		id   int64
	}{{"movie", 10}, {"series", 20}, {"series", 30}} {
		addItem(t, s.Store, x.kind, x.id)
	}
	s.Store.ReplaceEpisodes(ctx, movie.ID, []Episode{{Season: 0, Number: 0}})
	s.Store.ReplaceEpisodes(ctx, series.ID, []Episode{{Season: 1, Number: 1}})
	var seen []int64
	libByTitle := map[int64][]Source{
		movie.ID:  {{Season: 0, Episode: 0, Ref: "item:1"}},
		series.ID: {{Season: 1, Episode: 1, Ref: "item:2"}},
		fresh.ID:  {{Season: 1, Episode: 1, Ref: "item:3"}},
	}
	s.Scanners[0] = titleScanner{kind: "library", f: func(t Title) []Source { seen = append(seen, t.ID); return libByTitle[t.ID] }}
	s.SyncLibrary(ctx)
	if len(seen) != 2 {
		t.Fatalf("scanned %v, want the movie %d and the series %d", seen, movie.ID, series.ID)
	}
	for _, id := range []int64{movie.ID, series.ID} {
		if src, _ := s.Store.Sources(ctx, id); len(src) != 1 || src[0].Kind != "library" {
			t.Fatalf("title %d sources %+v", id, src)
		}
	}
	if src, _ := s.Store.Sources(ctx, fresh.ID); len(src) != 0 {
		t.Fatalf("never refreshed title synced: %+v", src)
	}
	if got := other.scanned(); len(got) != 0 {
		t.Fatalf("a non-library core scanner ran: %v", got)
	}
}

// titleScanner answers per title.
type titleScanner struct {
	kind string
	f    func(Title) []Source
}

func (t titleScanner) Kind() string { return t.kind }
func (t titleScanner) Scan(_ context.Context, ti Title, _ []Episode) ([]Source, error) {
	return t.f(ti), nil
}

// A library scanner that fails keeps the title's library rows.
func TestSyncLibraryScannerErrorKeepsRows(t *testing.T) {
	lib := &fakeScanner{kind: "library", srcs: []Source{{Season: 1, Episode: 1, Ref: "item:8"}}}
	s, _, logs := newService(t, &fakeSkeleton{status: "ended", eps: []Episode{{Season: 1, Number: 1}}}, lib)
	ti, _ := watched(t, s, "one")
	ctx := context.Background()
	addItem(t, s.Store, "series", 42)
	if err := s.Refresh(ctx, ti.ID); err != nil {
		t.Fatal(err)
	}
	lib.srcs, lib.err = nil, errors.New("disk gone")
	s.SyncLibrary(ctx)
	if src, _ := s.Store.Sources(ctx, ti.ID); len(src) != 1 || src[0].Ref != "item:8" {
		t.Fatalf("rows lost: %+v", src)
	}
	if !strings.Contains(logs.String(), "disk gone") {
		t.Fatalf("error not logged: %s", logs.String())
	}
}

// KickLibrary coalesces: kicks while a pass runs make exactly one more pass.
func TestRunLibrarySyncCoalescesKicks(t *testing.T) {
	started := make(chan struct{}, 10)
	release := make(chan struct{})
	var mu sync.Mutex
	passes := 0
	lib := titleScanner{kind: "library", f: func(Title) []Source {
		mu.Lock()
		passes++
		mu.Unlock()
		started <- struct{}{}
		<-release
		return nil
	}}
	s, _, _ := newService(t, &fakeSkeleton{}, lib)
	ctx, cancel := context.WithCancel(context.Background())
	ti, _ := s.Store.EnsureTitle(ctx, "series", 42, "Show", "")
	s.Store.ReplaceEpisodes(ctx, ti.ID, []Episode{{Season: 1, Number: 1}})
	addItem(t, s.Store, "series", 42)
	done := make(chan struct{})
	go func() { defer close(done); s.RunLibrarySync(ctx) }()
	s.KickLibrary()
	<-started
	for range 3 {
		s.KickLibrary()
	}
	release <- struct{}{} // first pass ends
	<-started             // the one more pass
	release <- struct{}{}
	select {
	case <-started:
		t.Fatal("a third pass")
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if passes != 2 {
		t.Fatalf("passes=%d", passes)
	}
}
