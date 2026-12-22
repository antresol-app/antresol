package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/bgtask"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/mediaimport"
	"github.com/antresol-app/antresol/internal/optimize"
	"github.com/antresol-app/antresol/internal/playlistimport"
)

var runAt = time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC)

// fakeNamer names item n «Item n» (an episode 100: of «Сериал», S2E3),
// file n is of item n, profile n is «User n».
type fakeNamer struct{}

func (fakeNamer) item(_ context.Context, id int64) (itemName, bool) {
	if id == 100 {
		return itemName{title: "Сериал", subtitle: "Пилот", season: 2, episode: 3, link: "/item/99"}, true
	}
	return itemName{title: "Item " + itoa(id), link: "/item/" + itoa(id)}, true
}
func (fakeNamer) fileItem(_ context.Context, id int64) (int64, bool) { return id, true }
func (fakeNamer) user(_ context.Context, uid int64) string           { return "User " + itoa(uid) }

func sources(live *LiveWork) *runningSources {
	if live != nil && live.Now == nil {
		live.Now = func() time.Time { return runAt }
	}
	return &runningSources{now: func() time.Time { return runAt }, names: fakeNamer{}, live: live}
}

type runHLS []media.SessionInfo

func (f runHLS) Sessions() []media.SessionInfo { return f }

// A transcode is listed with its owner, device, hardware, speed, title and
// where the viewer is; a paused one says so; a direct play is listed from
// LiveWork; a direct play the viewer left is gone after playSeenFor.
func TestRunningPlayback(t *testing.T) {
	t.Parallel()
	clock := runAt
	live := &LiveWork{Now: func() time.Time { return clock }}
	s := sources(live)
	s.hls = runHLS{
		{ID: "a", UserID: 1, FileID: 100, Device: "iPhone", Mode: "transcode", HW: "qsv", TargetHeight: 720, Speed: 2.5, StartedAt: runAt, Running: true},
		{ID: "b", UserID: 2, FileID: 5, Mode: "remux", Paused: true, Running: true},
	}
	live.Progress(1, 100, 600_000, 2_400_000)
	live.DirectPlay(3, 7, 7, "Safari, Mac")
	got := s.playback(context.Background())
	if len(got) != 3 {
		t.Fatalf("rows = %+v", got)
	}
	a, b, c := got[0], got[1], got[2]
	if a.ID != "hls:a" || a.Kind != RunPlayback || a.Mode != "transcode" || a.HW != "qsv" || a.Height != 720 || a.Speed != 2.5 ||
		a.User != "User 1" || a.Device != "iPhone" || a.Title != "Сериал" || a.Subtitle != "Пилот" || a.Season != 2 || a.Episode != 3 ||
		a.Link != "/item/99" || a.PositionSec != 600 || a.DurationSec != 2400 || a.Percent == nil || *a.Percent != 25 || a.State != "" {
		t.Fatalf("transcode = %+v", a)
	}
	if b.Mode != "remux" || b.State != "paused" || b.Title != "Item 5" || b.Percent != nil {
		t.Fatalf("remux = %+v", b)
	}
	if c.ID != "direct:3:7" || c.Mode != "direct" || c.Device != "Safari, Mac" || c.User != "User 3" || c.Title != "Item 7" {
		t.Fatalf("direct = %+v", c)
	}
	// the player reports again: still on; then nothing for playSeenFor: gone
	clock = clock.Add(time.Minute)
	live.Progress(3, 7, 1000, 2000)
	clock = clock.Add(time.Minute)
	if got := s.playback(context.Background()); len(got) != 3 {
		t.Fatalf("after a report: %d rows", len(got))
	}
	clock = clock.Add(playSeenFor + time.Second)
	if got := s.playback(context.Background()); len(got) != 2 {
		t.Fatalf("after the viewer left: %+v", got)
	}
	// a session replaces the direct play
	live.DirectPlay(3, 7, 7, "")
	live.StopDirect(3, 7)
	if got := s.playback(context.Background()); len(got) != 2 {
		t.Fatalf("after StopDirect: %+v", got)
	}
}

// The writes sweep the stale entries now and then, so that LiveWork stays
// small on a server whose «Задачи» nobody opens.
func TestLiveWorkPrunesOnWrite(t *testing.T) {
	t.Parallel()
	clock := runAt
	live := &LiveWork{Now: func() time.Time { return clock }}
	for i := range int64(50) {
		live.DirectPlay(1, i, i, "")
		live.Progress(1, i, 1000, 2000)
		live.CopyAsked(strconv.FormatInt(i, 10), 1, "")
	}
	clock = clock.Add(askerKeep + time.Hour)
	live.Progress(2, 1, 1000, 2000) // one write, past pruneEvery
	live.mu.Lock()
	plays, pos, copies := len(live.plays), len(live.pos), len(live.copies)
	live.mu.Unlock()
	if plays != 0 || pos != 1 || copies != 0 {
		t.Fatalf("after a write: %d plays, %d positions, %d askers", plays, pos, copies)
	}
}

type fakeCopies []media.CopyJob

func (f fakeCopies) Jobs() []media.CopyJob { return f }

// A copy being made has its percent and what is left; a queued one says so;
// the device is the asker's.
func TestRunningDeviceCopies(t *testing.T) {
	t.Parallel()
	live := &LiveWork{}
	s := sources(live)
	live.CopyAsked("c1", 1, "iPad")
	s.copies = fakeCopies{
		{ID: "c1", UserID: 1, FileID: 4, State: media.CopyRunning, Done: 0.25, HW: "vaapi", StartedAt: runAt.Add(-time.Minute)},
		{ID: "c2", UserID: 2, FileID: 5, State: media.CopyQueued, VideoCopy: true, QueuedAt: runAt},
	}
	got := s.deviceCopies(context.Background())
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	r, q := got[0], got[1]
	if r.Kind != RunCopy || r.Mode != "transcode" || r.HW != "vaapi" || r.Device != "iPad" || *r.Percent != 25 || r.EtaSec != 180 || r.Title != "Item 4" {
		t.Fatalf("running = %+v", r)
	}
	if q.State != "queued" || q.Mode != "copy" || q.HW != "" || q.Percent != nil || q.User != "User 2" {
		t.Fatalf("queued = %+v", q)
	}
}

// A download is listed once it ran transferShowAfter, with the bytes from
// its range start, its speed and what is left; it goes when it ends.
func TestRunningDownloads(t *testing.T) {
	t.Parallel()
	clock := runAt
	live := &LiveWork{Now: func() time.Time { return clock }}
	s := sources(live)
	tr := live.BeginTransfer(1, 9, "", "Pixel", 1000, 200)
	tr.Add(100)
	if got := s.downloads(context.Background()); len(got) != 0 {
		t.Fatalf("a short read listed: %+v", got)
	}
	clock = clock.Add(4 * time.Second)
	got := s.downloads(context.Background())
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	d := got[0]
	if d.Kind != RunDownload || d.Mode != "original" || d.BytesDone != 300 || d.BytesTotal != 1000 || d.BytesPerSec != 25 || d.EtaSec != 28 ||
		*d.Percent != 30 || d.Device != "Pixel" || d.Title != "Item 9" {
		t.Fatalf("download = %+v", d)
	}
	tr.End()
	if got := s.downloads(context.Background()); len(got) != 0 {
		t.Fatalf("after End: %+v", got)
	}
}

// the Range header's start
func TestRangeStart(t *testing.T) {
	t.Parallel()
	for h, want := range map[string]int64{"": 0, "bytes=100-": 100, "bytes=5-9": 5, "bytes=-500": 0, "bytes=1-2,5-6": 0, "items=3-": 0} {
		if got := rangeStart(h); got != want {
			t.Errorf("%q: %d, want %d", h, got, want)
		}
	}
}

// GET /api/download/{id} is listed while it is sent (through the router's
// LiveWork), and a HEAD is not.
func TestTrackTransferCounts(t *testing.T) {
	t.Parallel()
	live := &LiveWork{Now: func() time.Time { return runAt }}
	var during []TransferInfo
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w2, end := live.trackTransfer(w, r, 3, "", 10)
		defer end()
		w2.Write([]byte("abcd"))
		live.Now = func() time.Time { return runAt.Add(time.Minute) }
		during = live.Transfers()
	})
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Range", "bytes=2-")
	req = req.WithContext(auth.WithUser(req.Context(), auth.User{ID: 4}))
	h.ServeHTTP(httptest.NewRecorder(), req)
	if len(during) != 1 || during[0].Done != 6 || during[0].UserID != 4 || during[0].FileID != 3 {
		t.Fatalf("during = %+v", during)
	}
	if got := live.Transfers(); len(got) != 0 {
		t.Fatalf("after = %+v", got)
	}
	live.Now = func() time.Time { return runAt }
	head := httptest.NewRequest("HEAD", "/x", nil)
	http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, end := live.trackTransfer(w, r, 3, "", 10)
		defer end()
		live.mu.Lock()
		n := len(live.transfers)
		live.mu.Unlock()
		if n != 0 {
			t.Error("a HEAD is tracked")
		}
	}).ServeHTTP(httptest.NewRecorder(), head)
}

// readerFromRecorder is a ResponseWriter with net/http's ReadFrom (its
// sendfile path): it records the readers it is handed.
type readerFromRecorder struct {
	*httptest.ResponseRecorder
	calls []io.Reader
}

func (r *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.calls = append(r.calls, src)
	return io.Copy(r.ResponseRecorder, src)
}

// a tracked download still reaches the connection's ReadFrom (sendfile)
// with the file itself under one LimitedReader, a chunk at a time, and
// every byte is counted
func TestTrackTransferKeepsSendfile(t *testing.T) {
	t.Parallel()
	size := 2*transferChunk + 100
	p := filepath.Join(t.TempDir(), "f.bin")
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	live := &LiveWork{Now: func() time.Time { return runAt }}
	rec := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	var sent int64
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fh, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		defer fh.Close()
		w2, end := live.trackTransfer(w, r, 3, "", int64(size))
		defer func() { sent = w2.(countingWriter).t.Sent(); end() }()
		http.ServeContent(w2, r, "f.bin", runAt, fh)
	})
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Range", "bytes=50-")
	h.ServeHTTP(rec, req.WithContext(auth.WithUser(req.Context(), auth.User{ID: 4})))
	if want := int64(size - 50); sent != want || int64(rec.Body.Len()) != want {
		t.Fatalf("sent %d, body %d, want %d", sent, rec.Body.Len(), want)
	}
	if len(rec.calls) != 3 {
		t.Fatalf("ReadFrom calls = %d, want 3 chunks", len(rec.calls))
	}
	for _, c := range rec.calls {
		lr, ok := c.(*io.LimitedReader)
		if !ok {
			t.Fatalf("chunk reader %T, want *io.LimitedReader", c)
		}
		if _, ok := lr.R.(*os.File); !ok {
			t.Fatalf("chunk over %T, want *os.File (sendfile)", lr.R)
		}
	}
}

// a native app is named by its device, a browser by its name and system
func TestDeviceOf(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15")
	if got := deviceOf(r); got != "Safari, Mac" {
		t.Fatalf("browser: %q", got)
	}
	app := r.WithContext(auth.WithSession(r.Context(), auth.Session{Kind: auth.KindNative, Device: auth.DeviceInfo{Name: "iPhone Анны", Model: "iPhone17,1"}}))
	if got := deviceOf(app); got != "iPhone Анны" {
		t.Fatalf("app: %q", got)
	}
	noName := r.WithContext(auth.WithSession(r.Context(), auth.Session{Kind: auth.KindNative, Device: auth.DeviceInfo{Model: "AppleTV14,1"}}))
	if got := deviceOf(noName); got != "AppleTV14,1" {
		t.Fatalf("app without a name: %q", got)
	}
}

type fakeOptimize struct {
	id       int64
	pct      int
	phase    string
	phasePct int
	more     []optimize.RunState // jobs run beside it (the fast pace)
	jobs     []optimize.Job
	err      error
}

func (f fakeOptimize) Runs() []optimize.RunState {
	if f.id == 0 {
		return f.more
	}
	r := optimize.RunState{JobID: f.id, Percent: f.pct}
	if f.phase != "" {
		r.Phase, r.PhasePct = f.phase, f.phasePct
	}
	return append([]optimize.RunState{r}, f.more...)
}
func (f fakeOptimize) InFlight(context.Context) ([]optimize.Job, error) {
	return f.jobs, f.err
}

// The compression's running job: its title, percent, size and what is
// left; none when nothing is encoded.
func TestRunningOptimize(t *testing.T) {
	t.Parallel()
	s := sources(nil)
	started := runAt.Add(-10 * time.Minute)
	s.optimize = fakeOptimize{id: 2, pct: 40, jobs: []optimize.Job{{ID: 1, Title: "Другой"}, {ID: 2, Title: "Дюна", SizeBefore: 5 << 30, StartedAt: &started}}}
	got := s.optimizeJobs(context.Background())
	if len(got) != 1 || got[0].Title != "Дюна" || *got[0].Percent != 40 || got[0].EtaSec != 900 || got[0].BytesTotal != 5<<30 ||
		got[0].Link != "/manage/processing/compression" || !got[0].StartedAt.Equal(started) {
		t.Fatalf("%+v", got)
	}
	if got[0].Phase != "" {
		t.Errorf("a stage without one told: %+v", got[0])
	}
	// the stage: its percent, and the time left only while it encodes
	jobs := fakeOptimize{id: 2, pct: 0, phase: "probe", phasePct: 30, jobs: []optimize.Job{{ID: 2, Title: "Дюна", StartedAt: &started}}}
	s.optimize = jobs
	if got := s.optimizeJobs(context.Background()); len(got) != 1 || got[0].Phase != "probe" || *got[0].Percent != 30 || got[0].EtaSec != 0 {
		t.Errorf("probe: %+v", got)
	}
	jobs.phase, jobs.pct, jobs.phasePct = "encode", 40, 40
	s.optimize = jobs
	if got := s.optimizeJobs(context.Background()); len(got) != 1 || got[0].Phase != "encode" || *got[0].Percent != 40 || got[0].EtaSec != 900 {
		t.Errorf("encode: %+v", got)
	}
	// two at once (the fast pace): each its own row, in the order they started
	jobs.more = []optimize.RunState{{JobID: 1, Percent: 0, Phase: "scan", PhasePct: 70}}
	jobs.jobs = append(jobs.jobs, optimize.Job{ID: 1, Title: "Другой"})
	s.optimize = jobs
	if got := s.optimizeJobs(context.Background()); len(got) != 2 || got[0].Title != "Дюна" || got[1].Title != "Другой" ||
		got[1].Phase != "scan" || *got[1].Percent != 70 || got[1].ID != "optimize:1" {
		t.Errorf("two: %+v", got)
	}
	s.optimize = fakeOptimize{}
	if got := s.optimizeJobs(context.Background()); len(got) != 0 {
		t.Fatalf("idle: %+v", got)
	}
	s.optimize = fakeOptimize{id: 2, err: errors.New("db")}
	if got := s.optimizeJobs(context.Background()); len(got) != 0 {
		t.Fatalf("failed read: %+v", got)
	}
}

// The scan is listed while it runs.
func TestRunningScan(t *testing.T) {
	t.Parallel()
	s := sources(nil)
	s.scan = func() library.JobStatus { return library.JobStatus{Running: true, StartedAt: runAt} }
	if got := s.scanJob(); len(got) != 1 || got[0].Kind != RunScan || !got[0].StartedAt.Equal(runAt) {
		t.Fatalf("%+v", got)
	}
	s.scan = func() library.JobStatus { return library.JobStatus{} }
	if got := s.scanJob(); len(got) != 0 {
		t.Fatalf("idle: %+v", got)
	}
}

type runHeavy []heavy.Running

func (f runHeavy) Running() []heavy.Running { return f }

// A heavy task's turn is listed on its item, with the worker's percent when
// it tells one and its settings page; a worker running outside the queue
// with a name is listed by it; the compression is left to optimizeJobs.
func TestRunningWorkers(t *testing.T) {
	t.Parallel()
	s := sources(nil)
	var voc, tp, tr, opt bgtask.Tracker
	tp.Begin(0, 3)
	tp.SetNow("кадры", 40)
	tr.Begin(0, 1)
	tr.SetNow("Книга", 70)
	opt.Begin(0, 1)
	opt.SetNow("Фильм", 10)
	s.workers = []BackgroundTask{{ID: "voclean", Progress: voc.Snapshot}, {ID: "trickplay", Progress: tp.Snapshot},
		{ID: "transcripts", Progress: tr.Snapshot}, {ID: "optimize", Progress: opt.Snapshot}}
	s.heavy = runHeavy{{Task: heavy.Voclean, Item: 100, Since: runAt}, {Task: heavy.Trickplay, Item: 5, Since: runAt}, {Task: heavy.Optimize, Item: 6}}
	s.optimize = fakeOptimize{}
	got := s.workerJobs(context.Background())
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	v, p, x := got[0], got[1], got[2]
	if v.Kind != "voclean" || v.Title != "Сериал" || v.Episode != 3 || v.Percent != nil || v.Link != "/manage/processing/voclean" {
		t.Fatalf("voclean = %+v", v)
	}
	if p.Kind != "trickplay" || p.Title != "Item 5" || p.Percent == nil || *p.Percent != 40 {
		t.Fatalf("trickplay = %+v", p)
	}
	if x.Kind != "transcripts" || x.Title != "Книга" || *x.Percent != 70 || x.Link != "/manage/settings/ai" {
		t.Fatalf("transcripts = %+v", x)
	}
}

// An addon's titles on their way: active, waiting and organizing ones with
// their bytes and page; paused and failed ones are not listed.
func TestRunningAddons(t *testing.T) {
	t.Parallel()
	s := sources(nil)
	s.pending = func(context.Context) []LibraryPendingCard {
		return []LibraryPendingCard{
			{Card: Card{Title: "Дюна"}, Pending: PendingState{Key: "downloads:a", Status: "active", Done: 50, Size: 200, Hint: "12 источников", Href: "/addons/downloads/a"}},
			{Card: Card{Title: "Место"}, Pending: PendingState{Key: "downloads:b", Status: "waiting"}},
			{Card: Card{Title: "Пауза"}, Pending: PendingState{Key: "downloads:c", Status: "paused"}},
			{Card: Card{Title: "Ошибка"}, Pending: PendingState{Key: "downloads:d", Status: "error"}},
		}
	}
	got := s.addonJobs(context.Background())
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	a, w := got[0], got[1]
	if a.Kind != RunAddon || a.Source != "downloads" || a.Title != "Дюна" || a.Subtitle != "12 источников" || *a.Percent != 25 ||
		a.BytesDone != 50 || a.BytesTotal != 200 || a.Link != "/addons/downloads/a" || a.State != "" || a.ID != "addon:downloads:a" {
		t.Fatalf("active = %+v", a)
	}
	if w.State != "waiting" || w.Percent != nil {
		t.Fatalf("waiting = %+v", w)
	}
}

type fakeImports struct {
	job playlistimport.Job
	ok  bool
	p   playlistimport.Progress
}

func (f fakeImports) ActiveJob(context.Context) (playlistimport.Job, bool, error) {
	return f.job, f.ok, nil
}
func (f fakeImports) Progress(context.Context, int64) (playlistimport.Progress, error) {
	return f.p, nil
}

// An import is listed with its service, stage, owner and share done: while
// matching, every song looked at counts; while downloading, only the
// finished ones.
func TestRunningImport(t *testing.T) {
	t.Parallel()
	s := sources(nil)
	p := playlistimport.Progress{Total: 10, Matched: 4, Queued: 2, Done: 1, Have: 1}
	s.imports = fakeImports{job: playlistimport.Job{ID: 3, UserID: 1, Service: "file", Status: playlistimport.StatusMatching}, ok: true, p: p}
	got := s.importJobs(context.Background())
	if len(got) != 1 || got[0].Source != "file" || got[0].Mode != "matching" || got[0].User != "User 1" || *got[0].Percent != 80 || got[0].Link != "/manage/import" {
		t.Fatalf("matching: %+v", got)
	}
	s.imports = fakeImports{job: playlistimport.Job{ID: 3, Status: playlistimport.StatusDownloading}, ok: true, p: p}
	if got := s.importJobs(context.Background()); *got[0].Percent != 20 {
		t.Fatalf("downloading: %v", *got[0].Percent)
	}
	s.imports = fakeImports{}
	if got := s.importJobs(context.Background()); len(got) != 0 {
		t.Fatalf("idle: %+v", got)
	}
}

type fakeMigrate struct {
	id          string
	done, total int
	rep         *mediaimport.Report
}

func (f fakeMigrate) Current() (string, int, int, bool) { return f.id, f.done, f.total, f.id != "" }
func (f fakeMigrate) Report(string) (*mediaimport.Report, error) {
	if f.rep == nil {
		return nil, errors.New("none")
	}
	return f.rep, nil
}

// «Переезд» while it runs: its sources and how many are done (of the
// report's sources before the first ends).
func TestRunningMigrate(t *testing.T) {
	t.Parallel()
	s := sources(nil)
	s.migrate = fakeMigrate{id: "r1", rep: &mediaimport.Report{ID: "r1", Sources: []string{"jellyfin", "kavita"}, StartedAt: runAt, DryRun: true}}
	got := s.migrateJobs()
	if len(got) != 1 || got[0].Source != "jellyfin,kavita" || got[0].Mode != "dryRun" || *got[0].Percent != 0 || got[0].Link != "/manage/migrate" {
		t.Fatalf("%+v", got)
	}
	s.migrate = fakeMigrate{id: "r1", done: 1, total: 2}
	if got := s.migrateJobs(); *got[0].Percent != 50 {
		t.Fatalf("half: %+v", got)
	}
	s.migrate = fakeMigrate{}
	if got := s.migrateJobs(); len(got) != 0 {
		t.Fatalf("idle: %+v", got)
	}
}

// An episode is named by its series, a track with its album.
func TestNameOf(t *testing.T) {
	t.Parallel()
	items := map[int64]library.Item{
		1:  {ID: 1, Kind: library.KindSeries, Title: "Сериал"},
		2:  {ID: 2, Kind: library.KindSeason, ParentID: 1, SeasonNo: 2},
		10: {ID: 10, Kind: library.KindAlbum, Title: "Альбом"},
	}
	parent := func(id int64) (library.Item, bool) { it, ok := items[id]; return it, ok }
	ep := nameOf(library.Item{ID: 3, Kind: library.KindEpisode, ParentID: 2, Title: "Пилот", SeasonNo: 2, EpisodeNo: 1}, parent)
	if ep.title != "Сериал" || ep.subtitle != "Пилот" || ep.season != 2 || ep.episode != 1 || ep.link != "/item/1" {
		t.Fatalf("episode = %+v", ep)
	}
	tr := nameOf(library.Item{ID: 11, Kind: library.KindTrack, ParentID: 10, Title: "Песня"}, parent)
	if tr.title != "Песня" || tr.subtitle != "Альбом" || tr.link != "/music/album/10" {
		t.Fatalf("track = %+v", tr)
	}
	if mv := nameOf(library.Item{ID: 5, Kind: library.KindMovie, Title: "Фильм"}, parent); mv.link != "/item/5" {
		t.Fatalf("movie = %+v", mv)
	}
}

// GET /api/admin/tasks lists «Сейчас» from the managers: a direct play the
// router's LiveWork noted, in one answer with the rest.
func TestTasksRunning(t *testing.T) {
	t.Parallel()
	live := &LiveWork{}
	live.DirectPlay(1, 7, 7, "Safari, Mac")
	_, body := getAdmin(t, Deps{Live: live}, "/api/admin/tasks", true)
	var out struct {
		Running []RunningJob `json:"running"`
	}
	if err := json.Unmarshal(body, &out); err != nil || len(out.Running) != 1 || out.Running[0].Mode != "direct" || out.Running[0].Device != "Safari, Mac" {
		t.Fatalf("%s", body)
	}
	if !strings.Contains(string(body), `"kind":"playback"`) {
		t.Fatalf("%s", body)
	}
}

// A play notes what «Сейчас» lists: a direct play with its device, where the
// viewer is by its progress reports, and an HLS session started with the
// device; the session takes the direct play's place.
func TestPlayNotesLiveWork(t *testing.T) {
	t.Parallel()
	live := &LiveWork{}
	e := newLibEnvWith(t, func(d *Deps, _ *sql.DB) { d.Live = live })
	it, f := e.movie("Брат", "16+", "0123456789")
	e.probeJSON(f, `{"Container":"mp4","Video":{"Codec":"h264","Height":720,"BitDepth":8},"Audio":[{"Index":1,"Codec":"aac","Default":true}],"DurationMs":60000}`)
	ua := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15"
	direct := `{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["mp4"]}}`
	if w := e.do("POST", "/api/play/"+itoa(f), direct, e.admin, "User-Agent", ua); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := live.Directs()
	if len(got) != 1 || got[0].FileID != f || got[0].ItemID != it || got[0].Device != "Safari, Mac" {
		t.Fatalf("direct = %+v", got)
	}
	if w := e.do("PUT", "/api/progress/"+itoa(it), `{"positionMs":30000,"durationMs":60000}`, e.admin); w.Code != 204 {
		t.Fatalf("progress %d %s", w.Code, w.Body)
	}
	if pos, dur, ok := live.Position(got[0].UserID, it); !ok || pos != 30000 || dur != 60000 {
		t.Fatalf("position = %d %d %v", pos, dur, ok)
	}
	// the same file through a transcode (a client that plays no h264)
	if w := e.do("POST", "/api/play/"+itoa(f), `{"caps":{"videoCodecs":["vp9"],"audioCodecs":["aac"],"containers":["mp4"]}}`, e.admin, "User-Agent", ua); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(e.hls.opts) != 1 || e.hls.opts[0].Device != "Safari, Mac" {
		t.Fatalf("session options = %+v", e.hls.opts)
	}
	if got := live.Directs(); len(got) != 0 {
		t.Fatalf("direct after the session: %+v", got)
	}
}
