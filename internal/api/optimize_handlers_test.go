package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/db/dbtest"
	"github.com/antresol-app/antresol/internal/disk"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/optimize"
)

const optGiB = int64(1) << 30

// optEnv is the router over a library on disk with the optimizer's service;
// kicked counts the wake-ups of the worker.
type optEnv struct {
	*env
	svc    *optimize.Service
	dir    string
	admin  *http.Cookie
	kicked int
}

func newOptimizeEnv(t *testing.T) *optEnv {
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	x := &optEnv{dir: t.TempDir()}
	x.svc = &optimize.Service{DB: d, Store: optimize.Store{DB: d}, Checker: optimize.Checker{DB: d},
		Kick: func() { x.kicked++ }}
	a := &media.Accel{Resolve: func(_ context.Context, o media.HWOptions) media.HWStatus {
		return media.HWStatus{Mode: media.HWVAAPI, Requested: o.Mode, Device: "/dev/dri/renderD128", HEVC: true}
	}}
	a.Apply(context.Background(), media.AccelConfig{Mode: "auto", HEVC: true}, false)
	st, ss := auth.NewStore(d), auth.NewSessions(d)
	x.env = &env{db: d, t: t, store: st, h: NewRouter(Deps{Users: st, Sessions: ss, DB: d, Accel: a, Optimize: x.svc})}
	x.admin = x.setup()
	return x
}

// video is a movie of an H.264 file of size bytes that plays for ten minutes,
// with a cached probe (a sparse file: a gigabyte costs nothing).
func (x *optEnv) video(name string, size int64) (int64, string) {
	x.t.Helper()
	path := filepath.Join(x.dir, name)
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		x.t.Fatal(err)
	}
	if err := os.Truncate(path, size); err != nil {
		x.t.Fatal(err)
	}
	res, err := x.db.Exec(`INSERT INTO items(kind, title) VALUES('movie', ?)`, name)
	if err != nil {
		x.t.Fatal(err)
	}
	item, _ := res.LastInsertId()
	res, err = x.db.Exec(`INSERT INTO files(item_id, path, size, mtime, probe_json) VALUES(?,?,?,1,?)`, item, path, size,
		`{"DurationMs":600000,"Video":{"Codec":"h264","Width":1920,"Height":1080,"BitDepth":8},"Audio":[{"Codec":"ac3","Channels":2}]}`)
	if err != nil {
		x.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id, path
}

func (x *optEnv) call(method, path, body string) *httptest.ResponseRecorder {
	return x.do(method, path, body, x.admin)
}

func optJSON[T any](t *testing.T, w *httptest.ResponseRecorder, wantCode int) T {
	t.Helper()
	if w.Code != wantCode {
		t.Fatalf("status %d, want %d: %s", w.Code, wantCode, w.Body)
	}
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	return v
}

type optJob struct {
	ID        int64      `json:"id"`
	FileID    int64      `json:"fileId"`
	Title     string     `json:"title"`
	Source    string     `json:"source"`
	State     string     `json:"state"`
	SizeAfter int64      `json:"sizeAfter"`
	EstAfter  int64      `json:"estAfter"`
	OrigUntil *time.Time `json:"origUntil"`
	CanRevert bool       `json:"canRevert"`
}

type optJobs struct {
	Jobs   []optJob `json:"jobs"`
	Totals struct {
		Freed            int64 `json:"freed"`
		PendingOriginals int64 `json:"pendingOriginals"`
		PendingSaving    int64 `json:"pendingSaving"`
		Queued           int   `json:"queued"`
	} `json:"totals"`
}

func TestOptimizeAdminOnly(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	x.addUser(`{"name":"Маша","password":"masha-pass-1"}`, x.admin)
	w := x.do("POST", "/api/login", `{"userId":2,"password":"masha-pass-1"}`, nil)
	user := session(w)
	if user == nil {
		t.Fatalf("login %d %s", w.Code, w.Body)
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/settings/optimize", ""},
		{"PUT", "/api/settings/optimize", `{}`},
		{"POST", "/api/admin/optimize/estimate", `{"scope":{"library":true}}`},
		{"GET", "/api/admin/optimize/suggestions", ""},
		{"GET", "/api/admin/optimize/skipped?reasons=addon", ""},
		{"GET", "/api/admin/optimize/savings", ""},
		{"POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`},
		{"GET", "/api/admin/optimize/jobs", ""},
		{"POST", "/api/admin/optimize/jobs/1/revert", ""},
		{"POST", "/api/admin/optimize/jobs/1/cancel", ""},
		{"POST", "/api/admin/optimize/jobs/1/retry", ""},
		{"POST", "/api/admin/optimize/originals/delete", ""},
	} {
		if w := x.do(c.method, c.path, c.body, user); w.Code != 403 {
			t.Errorf("%s %s as a member: %d", c.method, c.path, w.Code)
		}
		if w := x.do(c.method, c.path, c.body, nil); w.Code != 401 {
			t.Errorf("%s %s signed out: %d", c.method, c.path, w.Code)
		}
	}
}

func TestOptimizeSettings(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	for i := 0; i < 3; i++ {
		x.video("f"+string(rune('a'+i))+".mkv", optGiB)
	}
	type view struct {
		Settings  optimize.Settings `json:"settings"`
		Encoder   string            `json:"encoder"`
		TimeZone  string            `json:"timeZone"`
		UTCOffset string            `json:"utcOffset"`
		Totals    struct {
			Queued int `json:"queued"`
		} `json:"totals"`
	}
	first := x.call("GET", "/api/settings/optimize", "")
	// a fresh install has no windows: the web app reads a list, never null
	if !strings.Contains(first.Body.String(), `"windows":[]`) {
		t.Errorf("fresh install: windows is not an empty list: %s", first.Body)
	}
	v := optJSON[view](t, first, 200)
	if v.UTCOffset == "" || !strings.HasPrefix(v.UTCOffset, "UTC") {
		t.Errorf("utcOffset %q", v.UTCOffset)
	}
	if v.Settings.AnyRule() || v.Settings.MinSavingPct != 15 || v.Settings.KeepDays != 7 || v.Encoder != "vaapi" {
		t.Fatalf("defaults %+v", v)
	}
	body := `{"video":{"maxHeight":1080,"hevc":true,"quality":"high"},"music":{"lossless":false,"mp3":"v0"},"auto":true,
		"autoSince":999,"minSavingPct":20,"keepDays":3,"freeFloorPct":12,
		"schedule":{"mode":"windows","windows":[{"days":[1,2],"from":"23:00","to":"06:00"}]}}`
	saved := optJSON[optimize.Settings](t, x.call("PUT", "/api/settings/optimize", body), 200)
	if !saved.Video.HEVC || saved.Video.Quality != "high" || saved.Music.MP3 != "v0" || saved.KeepDays != 3 {
		t.Fatalf("saved %+v", saved)
	}
	// the watermark is the server's: the highest file id when a rule went on
	if saved.AutoSince != 3 {
		t.Errorf("autoSince %d, want 3 (the client's 999 is ignored)", saved.AutoSince)
	}
	if x.kicked != 1 {
		t.Errorf("worker kicked %d times", x.kicked)
	}
	v = optJSON[view](t, x.call("GET", "/api/settings/optimize", ""), 200)
	if v.Settings.KeepDays != 3 || v.Settings.AutoSince != 3 || !v.Settings.Auto {
		t.Errorf("stored %+v", v.Settings)
	}
	// a partial body leaves the rest as it was
	saved = optJSON[optimize.Settings](t, x.call("PUT", "/api/settings/optimize", `{"keepDays":9}`), 200)
	if saved.KeepDays != 9 || !saved.Video.HEVC || saved.MinSavingPct != 20 {
		t.Errorf("partial %+v", saved)
	}

	// «Режим сжатия»: normal by default, fast with its number of files
	if saved.Pace != optimize.PaceNormal || saved.Parallel != 2 {
		t.Errorf("pace by default %q %d", saved.Pace, saved.Parallel)
	}
	saved = optJSON[optimize.Settings](t, x.call("PUT", "/api/settings/optimize", `{"pace":"fast","parallel":3}`), 200)
	if saved.Pace != optimize.PaceFast || saved.Parallel != 3 || saved.KeepDays != 9 {
		t.Errorf("fast %+v", saved)
	}
	saved = optJSON[optimize.Settings](t, x.call("PUT", "/api/settings/optimize", `{"pace":"background"}`), 200)
	if saved.Pace != optimize.PaceBackground || saved.Parallel != 3 {
		t.Errorf("background keeps the number for fast: %+v", saved)
	}

	for _, bad := range []string{
		`{"video":{"maxHeight":999,"quality":"high"}}`,
		`{"keepDays":-1}`,
		`not json`,
		`{"pace":"turbo"}`,
		`{"pace":"fast","parallel":5}`,
		`{"parallel":1}`,
	} {
		w := x.call("PUT", "/api/settings/optimize", bad)
		if w.Code != 400 || !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body)
		}
	}
	if got := optJSON[view](t, x.call("GET", "/api/settings/optimize", ""), 200); got.Settings.KeepDays != 9 {
		t.Errorf("a refused PUT changed the settings: %+v", got.Settings)
	}
	// the shared window replaced the optimizer's schedule: one that is sent,
	// good or not, is answered as «now»
	for _, sent := range []string{body, `{"schedule":{"mode":"windows","windows":[]}}`,
		`{"schedule":{"mode":"windows","windows":[{"days":[1],"from":"25:00","to":"06:00"}]}}`} {
		for _, w := range []*httptest.ResponseRecorder{x.call("PUT", "/api/settings/optimize", sent), x.call("GET", "/api/settings/optimize", "")} {
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"schedule":{"mode":"now","windows":[]}`) {
				t.Errorf("%s: %d %s", sent, w.Code, w.Body)
			}
		}
	}
}

// «Когда сжимать»: the library's switch and its window are the settings' own,
// the shared window is the default, and a window that is wrong is refused.
func TestOptimizeWhen(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	first := x.call("GET", "/api/settings/optimize", "")
	if !strings.Contains(first.Body.String(), `"autoLibrary":false`) || !strings.Contains(first.Body.String(), `"when":{"mode":"inherit","windows":[]}`) {
		t.Errorf("a fresh install: %s", first.Body)
	}
	body := `{"autoLibrary":true,"when":{"mode":"windows","windows":[{"days":[6,0],"from":"01:00","to":"07:00"}]}}`
	saved := optJSON[optimize.Settings](t, x.call("PUT", "/api/settings/optimize", body), 200)
	if !saved.AutoLibrary || saved.When.Mode != "windows" || len(saved.When.Windows) != 1 || saved.When.Windows[0].To != "07:00" {
		t.Fatalf("saved %+v", saved)
	}
	if x.kicked != 1 {
		t.Errorf("the worker was kicked %d times: it looks at the library when the switch is on", x.kicked)
	}
	// a partial body keeps them; the windows stay when another mode is chosen
	got := optJSON[optimize.Settings](t, x.call("PUT", "/api/settings/optimize", `{"keepDays":5,"when":{"mode":"now","windows":[{"days":[6,0],"from":"01:00","to":"07:00"}]}}`), 200)
	if !got.AutoLibrary || got.When.Mode != "now" || len(got.When.Windows) != 1 || got.KeepDays != 5 {
		t.Errorf("partial %+v", got)
	}
	for _, bad := range []string{
		`{"when":{"mode":"always"}}`,
		`{"when":{"mode":"windows","windows":[]}}`,
		`{"when":{"mode":"windows","windows":[{"days":[],"from":"01:00","to":"07:00"}]}}`,
		`{"when":{"mode":"now","windows":[{"days":[1],"from":"25:00","to":"07:00"}]}}`,
	} {
		if w := x.call("PUT", "/api/settings/optimize", bad); w.Code != 400 {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body)
		}
	}
	if v := optJSON[struct{ Settings optimize.Settings }](t, x.call("GET", "/api/settings/optimize", ""), 200); v.Settings.When.Mode != "now" {
		t.Errorf("a refused PUT changed the window: %+v", v.Settings.When)
	}
}

func TestOptimizeEstimateAndEnqueue(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	a, _ := x.video("a.mkv", optGiB)
	b, _ := x.video("b.mkv", optGiB)
	var est optimize.Estimate

	// every rule is off: a pass has nothing to do, a hand pick still does
	est = optJSON[optimize.Estimate](t, x.call("POST", "/api/admin/optimize/estimate", `{"scope":{"library":true}}`), 200)
	if est.Files != 0 || est.Skipped["rule_off"] != 2 {
		t.Fatalf("pass estimate %+v", est)
	}
	est = optJSON[optimize.Estimate](t, x.call("POST", "/api/admin/optimize/estimate",
		`{"scope":{"fileIds":[`+itoa(a)+`]},"params":{"kind":"video","hevc":true,"quality":"balanced"}}`), 200)
	if est.Files != 1 || est.Bytes != optGiB || est.EstBytes <= 0 || est.EstBytes >= optGiB {
		t.Fatalf("manual estimate %+v", est)
	}
	// an estimate queues nothing
	if jobs := optJSON[optJobs](t, x.call("GET", "/api/admin/optimize/jobs", ""), 200); len(jobs.Jobs) != 0 {
		t.Fatalf("estimate queued %+v", jobs)
	}

	q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs",
		`{"scope":{"fileIds":[`+itoa(a)+`]},"params":{"kind":"video","hevc":true,"quality":"balanced"},"now":true}`), 200)
	if q.Queued != 1 || x.kicked != 1 {
		t.Fatalf("queued %+v, kicked %d", q, x.kicked)
	}
	// the same file again is already queued
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs",
		`{"scope":{"fileIds":[`+itoa(a)+`]},"params":{"kind":"video","hevc":true,"quality":"balanced"}}`), 200); q.Queued != 0 {
		t.Errorf("queued twice: %+v", q)
	}
	// «Оптимизировать всё» with the rules off takes nothing, with one on both
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`), 200); q.Queued != 0 {
		t.Errorf("pass with no rule: %+v", q)
	}
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`), 200); q.Queued != 1 {
		t.Errorf("pass: %+v (the second file only, the first is queued)", q)
	}

	jobs := optJSON[optJobs](t, x.call("GET", "/api/admin/optimize/jobs", ""), 200)
	if len(jobs.Jobs) != 2 || jobs.Totals.Queued != 2 {
		t.Fatalf("jobs %+v", jobs)
	}
	// newest first: the pass's job for b, then the hand pick of a
	if j := jobs.Jobs[0]; j.FileID != b || j.Source != "pass" || j.State != "queued" || j.Title != "b.mkv" || j.EstAfter <= 0 || j.CanRevert {
		t.Errorf("job %+v", j)
	}
	if j := jobs.Jobs[1]; j.FileID != a || j.Source != "manual" {
		t.Errorf("job %+v", j)
	}

	for _, bad := range []string{`{"scope":{"library":true},"params":{"kind":"video","maxHeight":5,"quality":"high"}}`,
		`{"scope":{"library":true},"params":{"kind":"book"}}`, `nope`} {
		for _, p := range []string{"estimate", "jobs"} {
			if w := x.call("POST", "/api/admin/optimize/"+p, bad); w.Code != 400 {
				t.Errorf("%s %s: %d", p, bad, w.Code)
			}
		}
	}
}

func TestOptimizeSuggestions(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	a, _ := x.video("a.mkv", optGiB)
	x.video("b.mkv", 2*optGiB)
	// every rule is off: the list is an offer (HEVC under the settings' quality)
	sg := optJSON[optimize.Suggestions](t, x.call("GET", "/api/admin/optimize/suggestions", ""), 200)
	if !sg.Preview || sg.VideoRule || len(sg.Files) != 2 || sg.Files[0].Title != "b.mkv" || sg.Bytes != 3*optGiB || sg.EstBytes <= 0 || sg.EstBytes >= sg.Bytes {
		t.Fatalf("rule off: %+v", sg)
	}
	if f := sg.Files[1]; f.FileID != a || f.Codec != "h264" || f.Quality != "balanced" || f.OutHeight != 1080 {
		t.Errorf("file %+v", f)
	}
	// with the rule on it is the library pass's own list; what it names can be queued as it is
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"compact"}}`)
	sg = optJSON[optimize.Suggestions](t, x.call("GET", "/api/admin/optimize/suggestions", ""), 200)
	if sg.Preview || !sg.VideoRule || len(sg.Files) != 2 || sg.Files[0].Quality != "compact" {
		t.Fatalf("rule on: %+v", sg)
	}
	q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"fileIds":[`+itoa(sg.Files[0].FileID)+`]}}`), 200)
	if q.Queued != 1 {
		t.Fatalf("queued %+v", q)
	}
	if sg = optJSON[optimize.Suggestions](t, x.call("GET", "/api/admin/optimize/suggestions", ""), 200); len(sg.Files) != 1 || sg.Skipped["queued"] != 1 {
		t.Errorf("after queueing: %+v", sg)
	}
	// the lists are lists, never null
	if raw := x.call("GET", "/api/admin/optimize/suggestions", "").Body.String(); strings.Contains(raw, ":null") {
		t.Errorf("null in %s", raw)
	}
}

func TestOptimizeSkipped(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	ok, _ := x.video("ok.mkv", 4*optGiB)
	owned, _ := x.video("owned.mkv", 3*optGiB)
	if _, err := x.db.Exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, owned); err != nil {
		t.Fatal(err)
	}
	linked, p := x.video("linked.mkv", 2*optGiB)
	if err := os.Link(p, filepath.Join(x.dir, "second-name.mkv")); err != nil {
		t.Fatal(err)
	}
	hevc, _ := x.video("hevc.mkv", optGiB)
	if _, err := x.db.Exec(`UPDATE files SET probe_json=? WHERE id=?`, `{"DurationMs":600000,"Video":{"Codec":"hevc","Width":1920,"Height":1080},"Audio":[]}`, hevc); err != nil {
		t.Fatal(err)
	}

	type skippedList struct {
		Files []optimize.SkippedFile `json:"files"`
		Total int                    `json:"total"`
		Bytes int64                  `json:"bytes"`
	}
	sg := optJSON[optimize.Suggestions](t, x.call("GET", "/api/admin/optimize/suggestions", ""), 200)
	all := optJSON[skippedList](t, x.call("GET", "/api/admin/optimize/skipped", ""), 200)
	// the same files the counts say, the biggest first, each with the reason it is counted under
	if all.Total != 3 || len(all.Files) != 3 || all.Bytes != 6*optGiB {
		t.Fatalf("all %+v", all)
	}
	for i, want := range []struct {
		id     int64
		reason string
	}{{owned, "addon"}, {linked, "hardlink"}, {hevc, "conforms"}} {
		if f := all.Files[i]; f.FileID != want.id || f.Reason != want.reason || f.Size == 0 || f.Codec == "" {
			t.Errorf("file %d: %+v, want %d under %s", i, f, want.id, want.reason)
		}
		if sg.Skipped[want.reason] != 1 {
			t.Errorf("%s: counted %d", want.reason, sg.Skipped[want.reason])
		}
	}
	for _, f := range all.Files {
		if f.FileID == ok {
			t.Errorf("the offered file is listed: %+v", f)
		}
	}
	// a group is its codes
	held := optJSON[skippedList](t, x.call("GET", "/api/admin/optimize/skipped?reasons=addon,hardlink,held", ""), 200)
	if held.Total != 2 || len(held.Files) != 2 || held.Files[0].FileID != owned || held.Files[1].FileID != linked {
		t.Errorf("held %+v", held)
	}
	if one := optJSON[skippedList](t, x.call("GET", "/api/admin/optimize/skipped?reasons=conforms&limit=1", ""), 200); one.Total != 1 || len(one.Files) != 1 || one.Files[0].FileID != hevc {
		t.Errorf("conforms %+v", one)
	}
	if cut := optJSON[skippedList](t, x.call("GET", "/api/admin/optimize/skipped?limit=1", ""), 200); cut.Total != 3 || len(cut.Files) != 1 || cut.Files[0].FileID != owned {
		t.Errorf("limit 1 %+v", cut)
	}
	// nothing under a reason: an empty list, never null
	w := x.call("GET", "/api/admin/optimize/skipped?reasons=dolby_vision", "")
	if none := optJSON[skippedList](t, w, 200); none.Total != 0 || none.Files == nil || strings.Contains(w.Body.String(), ":null") {
		t.Errorf("empty: %s", w.Body)
	}
}

// The queue as the page shows it: what is not over, the encode first with how
// far it is, each job with its file told as a suggestion is.
func TestOptimizeActiveJobsAsCards(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	ctx := context.Background()
	ids := make([]int64, 4)
	for i := range ids {
		ids[i], _ = x.video("m"+itoa(int64(i))+".mkv", optGiB*int64(i+1))
	}
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`), 200); q.Queued != 4 {
		t.Fatalf("queued %+v", q)
	}
	all, _ := x.svc.Store.InState(ctx, optimize.StateQueued)
	// job 3 is the one encoded (100 s ago, half way), job 4 is done
	started := time.Now().Add(-100 * time.Second)
	run, done := all[2], all[3]
	run.State, run.StartedAt = optimize.StateRunning, &started
	done.State = optimize.StateDone
	for _, j := range []optimize.Job{run, done} {
		if err := x.svc.Store.Set(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	x.svc.Running = func() (int64, int) { return run.ID, 50 }

	type card struct {
		optJob
		SizeBefore int64                `json:"sizeBefore"`
		Progress   int                  `json:"progress"`
		Eta        int                  `json:"eta"`
		File       *optimize.Suggestion `json:"file"`
	}
	list := optJSON[struct{ Jobs []card }](t, x.call("GET", "/api/admin/optimize/jobs?state=active", ""), 200)
	if len(list.Jobs) != 3 || list.Jobs[0].ID != run.ID || list.Jobs[1].ID != all[1].ID || list.Jobs[2].ID != all[0].ID {
		t.Fatalf("active jobs %+v", list.Jobs)
	}
	r := list.Jobs[0]
	if r.State != "running" || r.Progress != 50 || r.Eta < 95 || r.Eta > 110 {
		t.Errorf("the encode: state %s progress %d eta %d", r.State, r.Progress, r.Eta)
	}
	for _, c := range list.Jobs {
		if c.File == nil || c.File.FileID != c.FileID || c.File.Codec != "h264" || c.File.Height != 1080 || c.File.Quality != "balanced" || c.File.Size != c.SizeBefore {
			t.Errorf("job %d is not told as a suggestion: %+v", c.ID, c.File)
		}
		if c.ID != run.ID && (c.Progress != 0 || c.Eta != 0) {
			t.Errorf("a queued job %d has progress %d eta %d", c.ID, c.Progress, c.Eta)
		}
	}
	// the queued ones in the queue's order (the greater saving of a pass first); paged; a job that is over is told no file
	if page := optJSON[struct{ Jobs []card }](t, x.call("GET", "/api/admin/optimize/jobs?state=active&limit=1&offset=1", ""), 200); len(page.Jobs) != 1 || page.Jobs[0].ID != all[1].ID {
		t.Errorf("page %+v", page.Jobs)
	}
	if d := optJSON[struct{ Jobs []card }](t, x.call("GET", "/api/admin/optimize/jobs?state=done", ""), 200); len(d.Jobs) != 1 || d.Jobs[0].File != nil {
		t.Errorf("done %+v", d.Jobs)
	}
	type phased struct {
		ID            int64   `json:"id"`
		Progress      int     `json:"progress"`
		Phase         *string `json:"phase"`
		PhaseProgress *int    `json:"phaseProgress"`
	}
	// a server that does not tell the stage: no phase, no phaseProgress
	for _, c := range optJSON[struct{ Jobs []phased }](t, x.call("GET", "/api/admin/optimize/jobs?state=active", ""), 200).Jobs {
		if c.Phase != nil || c.PhaseProgress != nil {
			t.Errorf("job %d has a stage without one told: %+v", c.ID, c)
		}
	}
	// the probes: the stage and its percent, 0 included; the encode's progress stays its own
	for _, tc := range []struct {
		phase string
		pct   int
	}{{"scan", 0}, {"probe", 37}, {"encode", 50}, {"verify", 100}} {
		x.svc.Phase = func() (int64, string, int) { return run.ID, tc.phase, tc.pct }
		jobs := optJSON[struct{ Jobs []phased }](t, x.call("GET", "/api/admin/optimize/jobs?state=active", ""), 200).Jobs
		r := jobs[0]
		if r.Phase == nil || *r.Phase != tc.phase || r.PhaseProgress == nil || *r.PhaseProgress != tc.pct || r.Progress != 50 {
			t.Errorf("%s: %+v", tc.phase, r)
		}
		for _, c := range jobs[1:] {
			if c.Phase != nil || c.PhaseProgress != nil {
				t.Errorf("a queued job %d has a stage: %+v", c.ID, c)
			}
		}
	}
	// no stage said: nothing told
	x.svc.Phase = func() (int64, string, int) { return run.ID, "", 0 }
	if r := optJSON[struct{ Jobs []phased }](t, x.call("GET", "/api/admin/optimize/jobs?state=active", ""), 200).Jobs[0]; r.Phase != nil || r.PhaseProgress != nil {
		t.Errorf("no stage: %+v", r)
	}
	// the progress and the stage are the running job's alone: the worker says another one is going
	x.svc.Running = func() (int64, int) { return 999, 80 }
	x.svc.Phase = func() (int64, string, int) { return 999, "probe", 40 }
	if again := optJSON[struct{ Jobs []phased }](t, x.call("GET", "/api/admin/optimize/jobs?state=active", ""), 200); again.Jobs[0].Progress != 0 || again.Jobs[0].Phase != nil || again.Jobs[0].PhaseProgress != nil {
		t.Errorf("progress of another job: %+v", again.Jobs[0])
	}
}

// The queue's page tells how far the run is (done, skipped, failed, left,
// and the bytes still to do) and which estimates are a job's own: a queued
// video's prior is not, a probed or encoding one's is.
func TestOptimizeActiveRunAndProbedEstimates(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	ctx := context.Background()
	type runView struct {
		Total, Done, Skipped, Failed, Left int
		Bytes, LeftBytes                   int64
	}
	type card struct {
		ID        int64 `json:"id"`
		EstAfter  int64 `json:"estAfter"`
		EstProbed bool  `json:"estProbed"`
	}
	type active struct {
		Jobs []card   `json:"jobs"`
		Run  *runView `json:"run"`
	}
	w := x.call("GET", "/api/admin/optimize/jobs?state=active", "")
	if a := optJSON[active](t, w, 200); a.Run != nil || !strings.Contains(w.Body.String(), `"run":null`) {
		t.Fatalf("an empty queue has no run: %s", w.Body)
	}
	for i := 0; i < 5; i++ {
		x.video("r"+itoa(int64(i))+".mkv", optGiB*int64(i+1))
	}
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`), 200); q.Queued != 5 {
		t.Fatalf("queued %+v", q)
	}
	all, _ := x.svc.Store.InState(ctx, optimize.StateQueued)
	now := time.Now()
	set := func(j optimize.Job, state string) {
		j.State = state
		if state != optimize.StateQueued && state != optimize.StateRunning {
			j.FinishedAt = &now
		}
		if err := x.svc.Store.Set(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	set(all[0], optimize.StateDone)
	set(all[1], optimize.StateSkipped)
	running := all[2]
	running.StartedAt = &now
	set(running, optimize.StateRunning)
	probed := all[3]
	probed.Quality, probed.EstAfter = &optimize.QualityReport{Tier: "balanced", Windows: 4}, optGiB
	set(probed, optimize.StateQueued)
	x.svc.Phase = func() (int64, string, int) { return running.ID, "probe", 40 }

	a := optJSON[active](t, x.call("GET", "/api/admin/optimize/jobs?state=active", ""), 200)
	want := runView{Total: 5, Done: 1, Skipped: 1, Left: 3, Bytes: 15 * optGiB, LeftBytes: (3 + 4 + 5) * optGiB}
	if a.Run == nil || *a.Run != want {
		t.Fatalf("run %+v, want %+v", a.Run, want)
	}
	firm := map[int64]bool{}
	for _, c := range a.Jobs {
		firm[c.ID] = c.EstProbed
		if c.EstAfter <= 0 {
			t.Errorf("job %d has no estimate at all", c.ID)
		}
	}
	if firm[running.ID] || !firm[probed.ID] || firm[all[4].ID] {
		t.Errorf("probing, probed, the prior: %v", firm)
	}
	// once it encodes its size is its own
	x.svc.Phase = func() (int64, string, int) { return running.ID, "encode", 10 }
	for _, c := range optJSON[active](t, x.call("GET", "/api/admin/optimize/jobs?state=active", ""), 200).Jobs {
		if c.ID == running.ID && !c.EstProbed {
			t.Errorf("the encode's estimate is not told as its own")
		}
	}
	// the other lists say nothing of a run
	if w := x.call("GET", "/api/admin/optimize/jobs", ""); strings.Contains(w.Body.String(), `"run"`) {
		t.Errorf("the history has a run: %s", w.Body)
	}
}

// The cards stand in the order the worker takes the jobs: a file picked by
// hand after a library pass runs next, so it is the first card, not the last
// of the pass's jobs.
func TestOptimizeActiveJobsInTheOrderTheWorkerTakes(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	for i := 0; i < 3; i++ {
		x.video("m"+itoa(int64(i))+".mkv", optGiB*int64(i+2))
	}
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`), 200); q.Queued != 3 {
		t.Fatalf("queued %+v", q)
	}
	pick, _ := x.video("pick.mkv", optGiB)
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"fileIds":[`+itoa(pick)+`]}}`), 200); q.Queued != 1 {
		t.Fatalf("queued %+v", q)
	}
	list := optJSON[struct{ Jobs []optJob }](t, x.call("GET", "/api/admin/optimize/jobs?state=active", ""), 200)
	if len(list.Jobs) != 4 || list.Jobs[0].FileID != pick || list.Jobs[0].Source != "manual" {
		t.Fatalf("the cards: %+v", list.Jobs)
	}
	for i, j := range list.Jobs[1:] {
		if j.Source != "pass" {
			t.Errorf("card %d is of source %s", i+1, j.Source)
		}
	}
}

func TestEtaSeconds(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		pct  int
		ran  time.Duration
		want int
	}{{50, 100 * time.Second, 100}, {25, 60 * time.Second, 180}, {1, time.Minute, 0}, {0, time.Minute, 0}, {100, time.Minute, 0}, {50, 0, 0}} {
		if got := etaSeconds(c.pct, start, start.Add(c.ran)); got != c.want {
			t.Errorf("%d%% after %v: %d, want %d", c.pct, c.ran, got, c.want)
		}
	}
	if got := etaSeconds(50, time.Time{}, start); got != 0 {
		t.Errorf("never started: %d", got)
	}
}

func TestOptimizeJobsListAndActions(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	ctx := context.Background()
	ids := make([]int64, 3)
	paths := make([]string, 3)
	for i := range ids {
		ids[i], paths[i] = x.video("m"+itoa(int64(i))+".mkv", optGiB)
	}
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`), 200); q.Queued != 3 {
		t.Fatalf("queued %+v", q)
	}
	all, err := x.svc.Store.InState(ctx, optimize.StateQueued)
	if err != nil || len(all) != 3 {
		t.Fatal(all, err)
	}
	// job 0 is done and its original is there, job 1 is done and its original was deleted by hand
	until := time.Now().Add(48 * time.Hour)
	for i := 0; i < 2; i++ {
		j := all[i]
		j.State, j.SizeAfter, j.OrigUntil = optimize.StateDone, optGiB/2, &until
		j.OrigPath = filepath.Join(x.dir, "."+filepath.Base(paths[i])+".vault-optimized-"+itoa(j.ID))
		j.OutPath = paths[i]
		if i == 0 {
			if err := os.WriteFile(j.OrigPath, make([]byte, 1000), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := x.svc.Store.Set(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	jobs := optJSON[optJobs](t, x.call("GET", "/api/admin/optimize/jobs", ""), 200)
	by := map[int64]optJob{}
	for _, j := range jobs.Jobs {
		by[j.ID] = j
	}
	if !by[all[0].ID].CanRevert || by[all[1].ID].CanRevert || by[all[2].ID].CanRevert || by[all[0].ID].OrigUntil == nil {
		t.Errorf("canRevert %+v", jobs.Jobs)
	}
	// both originals are still kept as far as the rows say: nothing is freed yet
	if jobs.Totals.Freed != 0 || jobs.Totals.PendingSaving != optGiB || jobs.Totals.PendingOriginals != 2*optGiB || jobs.Totals.Queued != 1 {
		t.Errorf("totals %+v", jobs.Totals)
	}

	// filters: by file ids (the page's rows), by state, paging
	f := optJSON[optJobs](t, x.call("GET", "/api/admin/optimize/jobs?fileIds="+itoa(ids[0])+","+itoa(ids[2]), ""), 200)
	if len(f.Jobs) != 2 || f.Jobs[0].FileID != ids[2] || f.Jobs[1].FileID != ids[0] {
		t.Errorf("fileIds filter %+v", f.Jobs)
	}
	if f := optJSON[optJobs](t, x.call("GET", "/api/admin/optimize/jobs?state=done", ""), 200); len(f.Jobs) != 2 {
		t.Errorf("state filter %+v", f.Jobs)
	}
	// the history: the jobs that are over (not the queued one), with how many ended each way
	over := optJSON[struct {
		Jobs   []optJob       `json:"jobs"`
		Counts map[string]int `json:"counts"`
	}](t, x.call("GET", "/api/admin/optimize/jobs?state=over", ""), 200)
	if len(over.Jobs) != 2 || over.Counts["done"] != 2 || over.Counts["failed"] != 0 {
		t.Errorf("over: %+v", over)
	}
	if raw := x.call("GET", "/api/admin/optimize/jobs?state=done", "").Body.String(); strings.Contains(raw, `"counts"`) {
		t.Errorf("only the history says the counts: %s", raw)
	}
	if f := optJSON[optJobs](t, x.call("GET", "/api/admin/optimize/jobs?limit=1&offset=1", ""), 200); len(f.Jobs) != 1 || f.Jobs[0].ID != all[1].ID {
		t.Errorf("paging %+v", f.Jobs)
	}
	for _, bad := range []string{"fileIds=1,x", "state=bogus"} {
		if w := x.call("GET", "/api/admin/optimize/jobs?"+bad, ""); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}

	// the original of job 1 is gone: nothing to restore
	w := x.call("POST", "/api/admin/optimize/jobs/"+itoa(all[1].ID)+"/revert", "")
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"original_gone"`) {
		t.Errorf("revert without the original: %d %s", w.Code, w.Body)
	}
	if w := x.call("POST", "/api/admin/optimize/jobs/999/revert", ""); w.Code != 404 {
		t.Errorf("revert of no job: %d", w.Code)
	}
	if w := x.call("POST", "/api/admin/optimize/jobs/x/revert", ""); w.Code != 400 {
		t.Errorf("revert of a bad id: %d", w.Code)
	}

	// cancel the queued one, then retry it; a done job is neither
	if w := x.call("POST", "/api/admin/optimize/jobs/"+itoa(all[2].ID)+"/cancel", ""); w.Code != 204 {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
	if w := x.call("POST", "/api/admin/optimize/jobs/"+itoa(all[2].ID)+"/cancel", ""); w.Code != 409 {
		t.Errorf("second cancel: %d", w.Code)
	}
	if w := x.call("POST", "/api/admin/optimize/jobs/"+itoa(all[2].ID)+"/retry", ""); w.Code != 204 {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	if w := x.call("POST", "/api/admin/optimize/jobs/"+itoa(all[0].ID)+"/retry", ""); w.Code != 409 {
		t.Errorf("retry of a done job: %d", w.Code)
	}
	if q, _ := x.svc.Store.InState(ctx, optimize.StateQueued); len(q) != 1 || q[0].FileID != ids[2] || q[0].Source != "manual" {
		t.Errorf("after retry %+v", q)
	}

	// delete the kept originals: the one that is there is freed
	freed := optJSON[struct{ Freed int64 }](t, x.call("POST", "/api/admin/optimize/originals/delete", ""), 200)
	if freed.Freed != 1000 {
		t.Errorf("freed %d", freed.Freed)
	}
	jobs = optJSON[optJobs](t, x.call("GET", "/api/admin/optimize/jobs?state=done", ""), 200)
	for _, j := range jobs.Jobs {
		if j.CanRevert || j.OrigUntil != nil {
			t.Errorf("job %d after the delete: %+v", j.ID, j)
		}
	}
}

// A file that was optimized twice offers «Вернуть оригинал» on its newest
// finished job only.
func TestOptimizeCanRevertNewestOnly(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	ctx := context.Background()
	id, path := x.video("twice.mkv", optGiB)
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	until := time.Now().Add(48 * time.Hour)
	var done []int64
	for i := 0; i < 2; i++ {
		if n, err := x.svc.Enqueue(ctx, optimize.Scope{FileIDs: []int64{id}}, nil, "manual", false); err != nil || n != 1 {
			t.Fatalf("enqueue %d: %d %v", i, n, err)
		}
		q, _ := x.svc.Store.InState(ctx, optimize.StateQueued)
		j := q[0]
		j.State, j.SizeAfter, j.OrigUntil, j.OutPath = optimize.StateDone, optGiB/2, &until, path
		j.OrigPath = filepath.Join(x.dir, "."+filepath.Base(path)+".vault-optimized-"+itoa(j.ID))
		if err := os.WriteFile(j.OrigPath, []byte("o"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := x.svc.Store.Set(ctx, j); err != nil {
			t.Fatal(err)
		}
		done = append(done, j.ID)
	}
	jobs := optJSON[optJobs](t, x.call("GET", "/api/admin/optimize/jobs", ""), 200)
	by := map[int64]optJob{}
	for _, j := range jobs.Jobs {
		by[j.ID] = j
	}
	if len(by) != 2 || by[done[0]].CanRevert || !by[done[1]].CanRevert {
		t.Errorf("canRevert on the older job, or not on the newest: %+v", jobs.Jobs)
	}
}

func TestServerZone(t *testing.T) {
	t.Parallel()
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no zoneinfo:", err)
	}
	kolkata, _ := time.LoadLocation("Asia/Kolkata")
	winter := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	summer := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name         string
		loc          *time.Location
		tz           string
		now          time.Time
		wantN, wantO string
	}{
		{"named location", berlin, "", winter, "Europe/Berlin", "UTC+1"},
		{"offset follows the date", berlin, "", summer, "Europe/Berlin", "UTC+2"},
		{"half an hour", kolkata, "", winter, "Asia/Kolkata", "UTC+5:30"},
		{"no name known", time.UTC, "", winter, "UTC", "UTC+0"},
	} {
		n, o := serverZone(c.loc, c.tz, c.now)
		if n != c.wantN || o != c.wantO {
			t.Errorf("%s: got %q %q, want %q %q", c.name, n, o, c.wantN, c.wantO)
		}
	}
	// a location that is only called Local falls back to TZ, then to no name
	local := time.FixedZone("Local", 3*3600)
	if n, o := serverZone(local, "Europe/Berlin", winter); n != "Europe/Berlin" || o != "UTC+3" {
		t.Errorf("Local with TZ: %q %q", n, o)
	}
	if n, o := serverZone(local, "", winter); n != "" || o != "UTC+3" {
		t.Errorf("Local without TZ: %q %q", n, o)
	}
	if n, _ := serverZone(local, "not/a-zone", winter); n != "" {
		t.Errorf("a bad TZ was taken as a name: %q", n)
	}
}

// optSavings is GET /api/admin/optimize/savings as the web app reads it.
type optSavings struct {
	Disks []struct {
		Roots []string `json:"roots"`
		Total int64    `json:"total"`
		Used  int64    `json:"used"`
		Free  int64    `json:"free"`
		Saved int64    `json:"saved"`
	} `json:"disks"`
	Saved           int64      `json:"saved"`
	Pending         int64      `json:"pending"`
	PendingDate     *time.Time `json:"pendingDate"`
	PendingLastDate *time.Time `json:"pendingLastDate"`
	Files           int        `json:"files"`
	SavedLast30Days int64      `json:"savedLast30Days"`
	Library         struct {
		Bytes  int64 `json:"bytes"`
		Kept   int64 `json:"kept"`
		Before int64 `json:"before"`
	} `json:"library"`
}

// finished stores a finished job of a new file at path: the original of
// before bytes became after bytes `ago` ago; until is when its kept original
// may go (nil: the original is gone).
func (x *optEnv) finished(path string, before, after int64, ago time.Duration, until *time.Time) {
	x.t.Helper()
	ctx := context.Background()
	res, err := x.db.Exec(`INSERT INTO items(kind, title) VALUES('movie', ?)`, path)
	if err != nil {
		x.t.Fatal(err)
	}
	item, _ := res.LastInsertId()
	res, err = x.db.Exec(`INSERT INTO files(item_id, path, size, mtime) VALUES(?,?,?,1)`, item, path, after)
	if err != nil {
		x.t.Fatal(err)
	}
	file, _ := res.LastInsertId()
	if _, err := x.svc.Store.Enqueue(ctx, []optimize.Job{{FileID: file, Source: "auto", SrcPath: path, SizeBefore: before}}); err != nil {
		x.t.Fatal(err)
	}
	jobs, err := x.svc.Store.InState(ctx, optimize.StateQueued)
	if err != nil || len(jobs) != 1 {
		x.t.Fatal(jobs, err)
	}
	j := jobs[0]
	at := time.Now().Add(-ago)
	j.State, j.OutPath, j.SizeAfter, j.FinishedAt = optimize.StateDone, path, after, &at
	if until != nil {
		j.OrigPath, j.OrigUntil = filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".vault-optimized-"+itoa(j.ID)), until
	}
	if err := x.svc.Store.Set(ctx, j); err != nil {
		x.t.Fatal(err)
	}
}

func (x *optEnv) savings() optSavings {
	x.t.Helper()
	return optJSON[optSavings](x.t, x.call("GET", "/api/admin/optimize/savings", ""), 200)
}

// Before the first compression finishes there is nothing to add up, and the
// answer says so in plain zeros and an empty list (never null).
func TestOptimizeSavingsEmpty(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	x.svc.Volumes = func() []disk.Volume { return nil }
	sv := x.savings()
	if sv.Files != 0 || sv.Saved != 0 || sv.Pending != 0 || sv.PendingDate != nil || sv.PendingLastDate != nil || sv.SavedLast30Days != 0 || sv.Disks == nil || len(sv.Disks) != 0 {
		t.Errorf("empty: %+v", sv)
	}
	if raw := x.call("GET", "/api/admin/optimize/savings", "").Body.String(); strings.Contains(raw, `"disks":null`) {
		t.Errorf("a list, not null: %s", raw)
	}
	// a job that is queued, running or failed has saved nothing either
	x.video("q.mkv", optGiB)
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`)
	if sv := x.savings(); sv.Files != 0 || sv.Saved != 0 {
		t.Errorf("queued: %+v", sv)
	}
}

func TestOptimizeSavingsOneDisk(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	x.svc.Volumes = func() []disk.Volume {
		return []disk.Volume{{Roots: []string{x.dir}, Used: 30 * optGiB, Total: 40 * optGiB}}
	}
	x.finished(filepath.Join(x.dir, "a.mkv"), 10*optGiB, 4*optGiB, 2*24*time.Hour, nil)
	x.finished(filepath.Join(x.dir, "b.mkv"), 8*optGiB, 5*optGiB, 45*24*time.Hour, nil)
	sv := x.savings()
	if sv.Saved != 9*optGiB || sv.SavedLast30Days != 6*optGiB || sv.Files != 2 || sv.Pending != 0 || sv.PendingDate != nil {
		t.Errorf("overall: %+v", sv)
	}
	if len(sv.Disks) != 1 {
		t.Fatalf("disks: %+v", sv.Disks)
	}
	if d := sv.Disks[0]; d.Total != 40*optGiB || d.Used != 30*optGiB || d.Free != 10*optGiB || d.Saved != 9*optGiB || len(d.Roots) != 1 {
		t.Errorf("disk: %+v", d)
	}
}

func TestOptimizeSavingsTwoDisks(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	a, b := filepath.Join(x.dir, "a"), filepath.Join(x.dir, "b")
	x.svc.Volumes = func() []disk.Volume {
		return []disk.Volume{{Roots: []string{a}, Used: 100 * optGiB, Total: 400 * optGiB}, {Roots: []string{b}, Used: 50 * optGiB, Total: 200 * optGiB}}
	}
	x.finished(filepath.Join(a, "1.mkv"), 10*optGiB, 4*optGiB, time.Hour, nil)
	x.finished(filepath.Join(b, "2.mkv"), 6*optGiB, 5*optGiB, time.Hour, nil)
	x.finished(filepath.Join(b, "3.mkv"), 6*optGiB, 2*optGiB, time.Hour, nil)
	// a result outside both folders is in the total, on no disk
	x.finished(filepath.Join(x.dir, "elsewhere", "4.mkv"), 3*optGiB, optGiB, time.Hour, nil)
	sv := x.savings()
	if sv.Saved != 13*optGiB || sv.Files != 4 || len(sv.Disks) != 2 {
		t.Fatalf("overall: %+v", sv)
	}
	if da, db := sv.Disks[0], sv.Disks[1]; da.Saved != 6*optGiB || da.Free != 300*optGiB || db.Saved != 5*optGiB || db.Free != 150*optGiB {
		t.Errorf("per disk: %+v %+v", da, db)
	}
}

// The numbers are the disk's true ones: when the disk would have been over
// full without compression, Used and Saved add up to more than Total, and the
// answer does not cut them (the web app draws the cap and says it).
func TestOptimizeSavingsMoreThanTheDiskHolds(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	x.svc.Volumes = func() []disk.Volume {
		return []disk.Volume{{Roots: []string{x.dir}, Used: 90 * optGiB, Total: 100 * optGiB}}
	}
	x.finished(filepath.Join(x.dir, "a.mkv"), 40*optGiB, 10*optGiB, time.Hour, nil)
	sv := x.savings()
	if d := sv.Disks[0]; d.Saved != 30*optGiB || d.Free != 10*optGiB || d.Used+d.Saved <= d.Total {
		t.Errorf("not cut: %+v", d)
	}
}

func TestOptimizeSavingsPending(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	x.svc.Volumes = func() []disk.Volume {
		return []disk.Volume{{Roots: []string{x.dir}, Used: 60 * optGiB, Total: 100 * optGiB}}
	}
	soon, later := time.Now().Add(48*time.Hour).Truncate(time.Second), time.Now().Add(96*time.Hour).Truncate(time.Second)
	x.finished(filepath.Join(x.dir, "a.mkv"), 10*optGiB, 4*optGiB, time.Hour, nil)
	x.finished(filepath.Join(x.dir, "b.mkv"), 10*optGiB, 6*optGiB, time.Hour, &later)
	x.finished(filepath.Join(x.dir, "c.mkv"), 10*optGiB, 5*optGiB, time.Hour, &soon)
	sv := x.savings()
	if sv.Saved != 6*optGiB || sv.Disks[0].Saved != 6*optGiB || sv.Files != 3 {
		t.Errorf("a kept original has freed nothing yet: %+v", sv)
	}
	if sv.Pending != 9*optGiB || sv.PendingDate == nil || !sv.PendingDate.Equal(soon) {
		t.Errorf("pending: %+v", sv)
	}
	// purges on two days: the first and the last are both answered
	if sv.PendingLastDate == nil || !sv.PendingLastDate.Equal(later) {
		t.Errorf("last purge: %+v", sv.PendingLastDate)
	}
	if raw := x.call("GET", "/api/admin/optimize/savings", "").Body.String(); !strings.Contains(raw, `"pendingDate":"`) {
		t.Errorf("the date is a time: %s", raw)
	}
	// the library: its files now (4+6+5), the two kept originals beside them (10+10), and before compression the
	// files now with every saving (6 freed, 9 still to come)
	if l := sv.Library; l.Bytes != 15*optGiB || l.Kept != 20*optGiB || l.Before != 30*optGiB {
		t.Errorf("library: %+v", l)
	}
}

// The headline is the history: a file that was deleted, or that lies under the
// folder of a disk that is away, is in it, and on no disk's bar.
func TestOptimizeSavingsDeletedFileAndAwayDisk(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	a, gone := filepath.Join(x.dir, "a"), filepath.Join(x.dir, "gone")
	x.svc.Volumes = func() []disk.Volume {
		return []disk.Volume{{Roots: []string{a}, Used: 10 * optGiB, Total: 100 * optGiB}, {Roots: []string{gone}, Away: true}}
	}
	x.finished(filepath.Join(a, "kept.mkv"), 10*optGiB, 4*optGiB, time.Hour, nil)
	x.finished(filepath.Join(a, "deleted.mkv"), 10*optGiB, 2*optGiB, time.Hour, nil)
	x.finished(filepath.Join(gone, "x.mkv"), 5*optGiB, optGiB, time.Hour, nil)
	if _, err := x.db.Exec(`DELETE FROM files WHERE path=?`, filepath.Join(a, "deleted.mkv")); err != nil {
		t.Fatal(err)
	}
	sv := x.savings()
	if sv.Saved != (6+8+4)*optGiB || sv.Files != 3 {
		t.Errorf("headline: %+v", sv)
	}
	if len(sv.Disks) != 1 || sv.Disks[0].Saved != 6*optGiB {
		t.Errorf("the bar of the disk that is there: %+v", sv.Disks)
	}
}

// «Сжимать тяжёлый звук»: off by default, saved with its track choice, its
// files offered as audio-only («тяжёлый звук») with the saving the tracks'
// sizes give; a wrong choice is refused.
func TestOptimizeSlimAudio(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	heavy, _ := x.video("heavy.mkv", optGiB)
	x.video("plain.mkv", optGiB)
	// an HEVC picture (it conforms) with a FLAC 5.1 track of 400 MB beside the AC-3 one
	if _, err := x.db.Exec(`UPDATE files SET probe_json=? WHERE id=?`,
		`{"DurationMs":600000,"Video":{"Codec":"hevc","Width":1920,"Height":1080,"BitDepth":8},
		"Audio":[{"Index":1,"Codec":"ac3","Channels":6,"Lang":"rus","BitRate":640000},{"Index":2,"Codec":"flac","Channels":6,"Lang":"eng","StatBytes":400000000}]}`, heavy); err != nil {
		t.Fatal(err)
	}
	type view struct {
		Settings optimize.Settings `json:"settings"`
	}
	v := optJSON[view](t, x.call("GET", "/api/settings/optimize", ""), 200)
	if v.Settings.Audio != (optimize.AudioRule{Slim: false, Tracks: "all"}) {
		t.Fatalf("default %+v", v.Settings.Audio)
	}
	saved := optJSON[optimize.Settings](t, x.call("PUT", "/api/settings/optimize", `{"audio":{"slim":true}}`), 200)
	if saved.Audio != (optimize.AudioRule{Slim: true, Tracks: "all"}) || !saved.AnyRule() {
		t.Fatalf("saved %+v", saved.Audio)
	}
	sg := optJSON[optimize.Suggestions](t, x.call("GET", "/api/admin/optimize/suggestions", ""), 200)
	if sg.Preview || !sg.VideoRule || len(sg.Files) != 1 || !sg.VideoParams.SlimAudio {
		t.Fatalf("suggestions %+v", sg)
	}
	f := sg.Files[0]
	want := int64(400000000 - 640000*600/8)
	if f.FileID != heavy || !f.AudioOnly || f.AudioSaving != want || f.EstBytes != optGiB-want || f.Quality != "" {
		t.Errorf("file %+v", f)
	}
	if !strings.Contains(x.call("GET", "/api/admin/optimize/suggestions", "").Body.String(), `"audioOnly":true`) {
		t.Error("audioOnly not in the answer")
	}
	saved = optJSON[optimize.Settings](t, x.call("PUT", "/api/settings/optimize", `{"audio":{"tracks":"ru_orig"}}`), 200)
	if saved.Audio != (optimize.AudioRule{Slim: true, Tracks: "ru_orig"}) {
		t.Fatalf("tracks %+v", saved.Audio)
	}
	if w := x.call("PUT", "/api/settings/optimize", `{"audio":{"tracks":"some"}}`); w.Code != 400 {
		t.Errorf("tracks some: %d", w.Code)
	}
	for _, bad := range []string{`{"kind":"video","quality":"balanced","audioTracks":"ru_orig"}`, `{"kind":"audio","mp3":"320","slimAudio":true}`,
		`{"kind":"video","quality":"balanced","slimAudio":true,"audioTracks":"x"}`} {
		if w := x.call("POST", "/api/admin/optimize/estimate", `{"scope":{"library":true},"params":`+bad+`}`); w.Code != 400 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`), 200)
	if q.Queued != 1 {
		t.Fatalf("queued %+v", q)
	}
	jobs := optJSON[optJobs](t, x.call("GET", "/api/admin/optimize/jobs", ""), 200)
	if len(jobs.Jobs) != 1 || jobs.Jobs[0].FileID != heavy {
		t.Fatalf("jobs %+v", jobs)
	}
}

// A finished job tells how well its picture was kept; the encoder the
// measurement was made on (a device path) and the worker's own bookkeeping
// stay on the server, and a job without a measurement has no "quality".
func TestOptimizeJobsCarryTheirQuality(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	ctx := context.Background()
	for _, n := range []string{"measured.mkv", "plain.mkv"} {
		x.video(n, optGiB)
	}
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`), 200); q.Queued != 2 {
		t.Fatalf("queued %+v", q)
	}
	all, err := x.svc.Store.InState(ctx, optimize.StateQueued)
	if err != nil || len(all) != 2 {
		t.Fatal(all, err)
	}
	m := all[0]
	m.State, m.SizeAfter = optimize.StateDone, optGiB/2
	m.Quality = &optimize.QualityReport{Tier: "balanced", Mode: "icq", Value: 24, SSIM: .991, WorstSSIM: .986, WorstP5: .97,
		WorstLift: .96, XPSNR: 41.5, VMAF: 95.2, WorstAtMs: 1_750_000, Windows: 5,
		Encoder: "vaapi:/dev/dri/renderD128", CropRight: 2, MaxRate: 9_000_000, SrcVideoBytes: 800 << 20, RestAfter: 1 << 20,
		LiftRefs: optimize.LiftRefs{1_750_000: .97}, ProbeWindows: []media.QWindow{{StartMs: 1_750_000, DurMs: 10_000, Bytes: 9, Kind: media.QKindDark}}}
	if err := x.svc.Store.Set(ctx, m); err != nil {
		t.Fatal(err)
	}
	// what the worker keeps for its own reuse is still stored, whole
	if got, err := x.svc.Store.Get(ctx, m.ID); err != nil || got.Quality == nil || got.Quality.Encoder == "" || got.Quality.MaxRate == 0 ||
		len(got.Quality.ProbeWindows) != 1 || len(got.Quality.LiftRefs) != 1 {
		t.Fatalf("stored report %+v %v", got.Quality, err)
	}

	for _, path := range []string{"/api/admin/optimize/jobs", "/api/admin/optimize/jobs?state=done", "/api/admin/optimize/jobs?state=active&limit=1"} {
		w := x.call("GET", path, "")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		if body := w.Body.String(); strings.Contains(strings.ToLower(body), "encoder") || strings.Contains(body, "/dev/") {
			t.Errorf("%s leaks the encoder: %s", path, body)
		}
		if body := w.Body.String(); strings.Contains(body, "probeWindows") || strings.Contains(body, "liftRefs") {
			t.Errorf("%s leaks the probes' bookkeeping: %s", path, body)
		}
	}

	type quality struct {
		Tier      string  `json:"tier"`
		Mode      string  `json:"mode"`
		Value     int     `json:"value"`
		SSIM      float64 `json:"ssim"`
		WorstSSIM float64 `json:"worstSsim"`
		WorstP5   float64 `json:"worstP5"`
		WorstLift float64 `json:"worstLift"`
		XPSNR     float64 `json:"xpsnr"`
		VMAF      float64 `json:"vmaf"`
		WorstAtMs int64   `json:"worstAtMs"`
		Windows   int     `json:"windows"`
	}
	type card struct {
		ID      int64    `json:"id"`
		Quality *quality `json:"quality"`
	}
	w := x.call("GET", "/api/admin/optimize/jobs", "")
	jobs := optJSON[struct{ Jobs []card }](t, w, 200)
	if len(jobs.Jobs) != 2 {
		t.Fatalf("jobs %s", w.Body)
	}
	by := map[int64]card{}
	for _, j := range jobs.Jobs {
		by[j.ID] = j
	}
	want := quality{Tier: "balanced", Mode: "icq", Value: 24, SSIM: .991, WorstSSIM: .986, WorstP5: .97, WorstLift: .96,
		XPSNR: 41.5, VMAF: 95.2, WorstAtMs: 1_750_000, Windows: 5}
	if q := by[m.ID].Quality; q == nil || *q != want {
		t.Errorf("measured job's quality %+v, want %+v", q, want)
	}
	if q := by[all[1].ID].Quality; q != nil {
		t.Errorf("a job that was not measured has quality %+v", q)
	}
	// exactly the documented keys, no others (the report's bookkeeping does not leak)
	var raw struct {
		Jobs []map[string]json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	withQuality := 0
	for _, j := range raw.Jobs {
		q, has := j["quality"]
		if !has {
			continue
		}
		withQuality++
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(q, &keys); err != nil || len(keys) != 11 {
			t.Errorf("quality keys %s (%v)", q, err)
		}
	}
	if withQuality != 1 {
		t.Errorf("%d jobs carry a quality, want 1: %s", withQuality, w.Body)
	}
}

// An episode's job says which show it is from and its numbers; a movie's does
// not have them.
func TestOptimizeJobsNameTheShowOfAnEpisode(t *testing.T) {
	t.Parallel()
	x := newOptimizeEnv(t)
	ctx := context.Background()
	movie, _ := x.video("movie.mkv", optGiB)
	ep, _ := x.video("ep.mkv", optGiB)
	insert := func(q string, args ...any) int64 {
		t.Helper()
		res, err := x.db.Exec(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	show := insert(`INSERT INTO items(kind, title) VALUES('series', 'The Show')`)
	season := insert(`INSERT INTO items(kind, parent_id, title, season_no) VALUES('season', ?, 'Season 2', 2)`, show)
	item := insert(`INSERT INTO items(kind, parent_id, title, season_no, episode_no) VALUES('episode', ?, 'Episode 6', 2, 6)`, season)
	insert(`UPDATE files SET item_id=? WHERE id=?`, item, ep)
	x.call("PUT", "/api/settings/optimize", `{"video":{"hevc":true,"quality":"balanced"}}`)
	if q := optJSON[struct{ Queued int }](t, x.call("POST", "/api/admin/optimize/jobs", `{"scope":{"library":true}}`), 200); q.Queued != 2 {
		t.Fatalf("queued %+v", q)
	}
	all, err := x.svc.Store.InState(ctx, optimize.StateQueued)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range all {
		j.State = optimize.StateSkipped
		if err := x.svc.Store.Set(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	type named struct {
		FileID  int64  `json:"fileId"`
		Show    string `json:"show"`
		Season  int    `json:"season"`
		Episode int    `json:"episode"`
	}
	got := optJSON[struct{ Jobs []named }](t, x.call("GET", "/api/admin/optimize/jobs?state=over", ""), 200)
	want := map[int64]named{movie: {FileID: movie}, ep: {FileID: ep, Show: "The Show", Season: 2, Episode: 6}}
	if len(got.Jobs) != 2 {
		t.Fatalf("jobs %+v", got.Jobs)
	}
	for _, j := range got.Jobs {
		if j != want[j.FileID] {
			t.Errorf("job %+v, want %+v", j, want[j.FileID])
		}
	}
}
