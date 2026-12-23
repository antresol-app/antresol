package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/voclean"
)

type fakeVoclean struct {
	cur      *voclean.Working
	next     []voclean.Queued
	st       voclean.Status
	kicks    int
	checked  time.Time
	rechecks int
	list     []voclean.NotCleaned
	retried  [][2]int64
	set      []string
	setErr   error
	limit    int
	more     int
}

func (f *fakeVoclean) Status(context.Context) (voclean.Status, error) { return f.st, nil }
func (f *fakeVoclean) Recheck(context.Context) (int, error) {
	f.rechecks++
	f.st.Queued += f.st.NotEligible
	f.st.NotEligible = 0
	return 0, nil
}
func (f *fakeVoclean) Kick() { f.kicks++ }
func (f *fakeVoclean) Stated(context.Context, int) ([]voclean.NotCleaned, int, error) {
	return nil, 0, nil
}
func (f *fakeVoclean) SetLanguages(_ context.Context, file int64, layout string, langs map[int]string, season bool) (int, error) {
	f.set = append(f.set, fmt.Sprint(file, layout, langs, season))
	return 1, f.setErr
}
func (f *fakeVoclean) NotCleaned(_ context.Context, limit int) ([]voclean.NotCleaned, int, error) {
	f.limit = limit
	return f.list, f.more, nil
}
func (f *fakeVoclean) Retry(_ context.Context, file int64, vo int) (bool, error) {
	for _, n := range f.list {
		if n.FileID == file && n.VoIndex == vo && n.State == "failed" {
			f.retried = append(f.retried, [2]int64{file, int64(vo)})
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeVoclean) RetryFailed(context.Context) (int, error) {
	n := 0
	for _, t := range f.list {
		if t.State == "failed" {
			n++
		}
	}
	return n, nil
}

func TestVocleanAdmin(t *testing.T) {
	t.Parallel()
	f := &fakeVoclean{st: voclean.Status{Done: 7, Queued: 3, Failed: 1, NotEligible: 2}}
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.DB = db; d.Voclean = f })
	ctx := context.Background()
	read := func(body string) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	w := e.do("GET", "/api/admin/voclean", "", e.admin)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := w.Body.String(); got != `{"done":7,"queued":3,"failed":1,"notEligible":2,"backfill":false}`+"\n" {
		t.Fatalf("%q", got)
	}
	if LoadVocleanBackfill(ctx, e.db) {
		t.Fatal("on before anything was saved")
	}
	w = e.do("POST", "/api/admin/voclean/backfill", `{"on":true,"recheck":true}`, e.admin)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	out := read(w.Body.String())
	if out["backfill"] != true || out["queued"] != float64(5) || out["notEligible"] != float64(0) || f.rechecks != 1 || f.kicks != 1 {
		t.Fatalf("%v rechecks %d kicks %d", out, f.rechecks, f.kicks)
	}
	if !LoadVocleanBackfill(ctx, e.db) {
		t.Fatal("not stored")
	}
	w = e.do("POST", "/api/admin/voclean/backfill", `{"on":false}`, e.admin)
	if w.Code != 200 || read(w.Body.String())["backfill"] != false || f.rechecks != 1 || LoadVocleanBackfill(ctx, e.db) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	// admins only
	kid := e.kid("")
	if w := e.do("GET", "/api/admin/voclean", "", kid); w.Code != 403 {
		t.Fatalf("kid: %d", w.Code)
	}
	if w := e.do("POST", "/api/admin/voclean/backfill", `{"on":true}`, kid); w.Code != 403 {
		t.Fatalf("kid post: %d", w.Code)
	}
	if LoadVocleanBackfill(ctx, e.db) {
		t.Fatal("a kid turned it on")
	}
}

// «Неподходящие дорожки»: the list with each track's reason, «Повторить» on
// a failed one (409 on one that is not failed), «Повторить все
// неудавшиеся»; admins only.
func TestVocleanAdminTracks(t *testing.T) {
	t.Parallel()
	f := &fakeVoclean{}
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.DB = db; d.Voclean = f })
	if w := e.do("GET", "/api/admin/voclean/tracks", "", e.admin); w.Code != 200 || w.Body.String() != `{"tracks":[]}`+"\n" {
		t.Fatalf("empty: %d %s", w.Code, w.Body)
	}
	f.list = []voclean.NotCleaned{
		{FileID: 4, VoIndex: 1, State: "failed", Reason: voclean.ReasonFailed, Detail: "ffmpeg: exit status 1", Kind: "movie", Title: "Брат", Lang: "rus", Codec: "eac3", Channels: 6, Fails: 2, RetryAt: "2026-12-17T10:00:00Z"},
		{FileID: 5, VoIndex: 2, State: "not_eligible", Reason: voclean.ReasonMono, Detail: "1 channels: only 5.1 and 7.1", Kind: "episode", Title: "Цикл", Show: "Тьма", Season: 2, Episode: 6, Channels: 1},
	}
	w := e.do("GET", "/api/admin/voclean/tracks", "", e.admin)
	var out struct {
		Tracks []map[string]any `json:"tracks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || len(out.Tracks) != 2 {
		t.Fatalf("%d %s %v", w.Code, w.Body, err)
	}
	if tr := out.Tracks[1]; tr["reason"] != "mono" || tr["show"] != "Тьма" || tr["season"] != float64(2) || tr["state"] != "not_eligible" {
		t.Fatalf("%v", tr)
	}
	if tr := out.Tracks[0]; tr["detail"] != "ffmpeg: exit status 1" || tr["retryAt"] != "2026-12-17T10:00:00Z" || tr["codec"] != "eac3" {
		t.Fatalf("%v", tr)
	}
	if w := e.do("POST", "/api/admin/voclean/tracks/4/1/retry", "", e.admin); w.Code != 204 || len(f.retried) != 1 {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/admin/voclean/tracks/5/2/retry", "", e.admin); w.Code != 409 {
		t.Fatalf("retry not eligible: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/api/admin/voclean/tracks/x/2/retry", "", e.admin); w.Code != 400 {
		t.Fatalf("bad id: %d", w.Code)
	}
	if w := e.do("POST", "/api/admin/voclean/retry-failed", "", e.admin); w.Code != 200 || w.Body.String() != `{"retried":1}`+"\n" {
		t.Fatalf("retry all: %d %s", w.Code, w.Body)
	}
	kid := e.kid("")
	for _, c := range [][2]string{{"GET", "/api/admin/voclean/tracks"}, {"POST", "/api/admin/voclean/tracks/4/1/retry"}, {"POST", "/api/admin/voclean/retry-failed"}} {
		if w := e.do(c[0], c[1], "", kid); w.Code != 403 {
			t.Fatalf("kid %s: %d", c[1], w.Code)
		}
	}
	if len(f.retried) != 1 {
		t.Fatalf("a kid retried: %v", f.retried)
	}
}

// «Указать язык»: admins only, the tracks handed on by index, the worker's
// refusals answered as they are.
func TestVocleanLanguages(t *testing.T) {
	t.Parallel()
	f := &fakeVoclean{}
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.DB = db; d.Voclean = f })
	const path = "/api/admin/voclean/files/7/languages"
	body := `{"layout":"abc","tracks":[{"index":1,"lang":"rus"},{"index":2,"lang":""}],"season":true}`
	if w := e.do("POST", path, body, e.kid("")); w.Code != 403 {
		t.Fatalf("kid: %d", w.Code)
	}
	if w := e.do("POST", path, body, nil); w.Code != 401 {
		t.Fatalf("anonymous: %d", w.Code)
	}
	if len(f.set) != 0 {
		t.Fatalf("set by no admin: %v", f.set)
	}
	w := e.do("POST", path, body, e.admin)
	if w.Code != 200 || w.Body.String() != `{"files":1}`+"\n" {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if want := "7abcmap[1:rus 2:] true"; len(f.set) != 1 || f.set[0] != want {
		t.Fatalf("%q", f.set)
	}
	for err, code := range map[error]int{voclean.ErrNoFile: 404, voclean.ErrBadLanguage: 400, voclean.ErrChanged: 409, voclean.ErrBusy: 409} {
		f.setErr = err
		if w := e.do("POST", path, body, e.admin); w.Code != code {
			t.Errorf("%v: %d", err, w.Code)
		}
	}
	if w := e.do("POST", path, `{"layout":"abc","tracks":[{"index":1,"lang":"rus"},{"index":1,"lang":"eng"}]}`, e.admin); w.Code != 400 {
		t.Errorf("a track twice: %d", w.Code)
	}
	if w := e.do("GET", "/api/admin/voclean/tracks", "", e.admin); w.Code != 200 || w.Body.String() != `{"tracks":[]}`+"\n" {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
}

// The lists are capped: ?limit= is handed on, and what is left out is said.
func TestVocleanTracksLimit(t *testing.T) {
	t.Parallel()
	f := &fakeVoclean{}
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.DB = db; d.Voclean = f })
	for query, want := range map[string]int{"": voclean.ListLimit, "?limit=400": 400, "?limit=-1": voclean.ListLimit, "?limit=999999": vocleanMaxLimit} {
		if w := e.do("GET", "/api/admin/voclean/tracks"+query, "", e.admin); w.Code != 200 || f.limit != want {
			t.Errorf("%q: %d, limit %d, want %d", query, w.Code, f.limit, want)
		}
	}
	f.more = 3
	if w := e.do("GET", "/api/admin/voclean/tracks", "", e.admin); w.Body.String() != `{"more":3,"tracks":[]}`+"\n" {
		t.Fatalf("%q", w.Body)
	}
	if w := e.do("POST", "/api/admin/voclean/files/7/languages", `{"tracks":[{"index":1,"lang":"rus"}]}`, e.admin); w.Code != 400 || len(f.set) != 0 {
		t.Fatalf("no layout: %d %v", w.Code, f.set)
	}
}

// A file probed when it is first played gets the stated languages in that
// very answer, not only from the next read of the cache.
func TestFirstProbeHasStatedLanguages(t *testing.T) {
	t.Parallel()
	probe := media.ProbeResult{Container: "mkv", Video: &media.VideoStream{Codec: "h264"},
		Audio: []media.AudioStream{{Index: 1, Codec: "aac", Channels: 2}}}
	e := newLibEnv(t)
	_, fileID := e.movie("Film", "", "x")
	if _, err := e.db.Exec(`INSERT INTO audio_lang(file_id, stream_index, source, lang, layout, set_at) VALUES(?,1,'manual','rus',?,'2026-12-22T00:00:00Z')`,
		fileID, audiolang.Layout(probe.Audio)); err != nil {
		t.Fatal(err)
	}
	f, err := e.repo.FileByPath(context.Background(), filepath.Join(e.media, "Film.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	h := &lib{Deps: Deps{Library: e.repo, Probe: func(context.Context, string) (media.ProbeResult, error) {
		p := probe
		p.Audio = slices.Clone(probe.Audio)
		return p, nil
	}}}
	p, err := h.probe(context.Background(), f)
	if err != nil || p.Audio[0].Lang != "rus" {
		t.Fatalf("%+v %v", p.Audio, err)
	}
	if f, err = e.repo.FileByPath(context.Background(), filepath.Join(e.media, "Film.mkv")); err != nil || !strings.Contains(f.ProbeJSON, `"Lang":"rus"`) {
		t.Fatalf("stored: %s %v", f.ProbeJSON, err)
	}
}

func (f *fakeVoclean) Line() (*voclean.Working, []voclean.Queued) { return f.cur, f.next }
func (f *fakeVoclean) Checked() time.Time                         { return f.checked }

// «Проверить сейчас» asks for a pass; the queue says when the library was
// last looked through, so the page knows its press was answered.
func TestVocleanCheckNow(t *testing.T) {
	t.Parallel()
	f := &fakeVoclean{}
	e := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.DB = db; d.Voclean = f })
	before := time.Now().UnixMilli()
	w := e.do("POST", "/api/admin/voclean/check", "", e.admin)
	var got struct{ After int64 }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 202 || f.kicks != 1 || got.After < before {
		t.Fatalf("%d %s, %d kicks: %v", w.Code, w.Body, f.kicks, err)
	}
	line := func() string { return e.do("GET", "/api/admin/voclean/queue", "", e.admin).Body.String() }
	if s := line(); strings.Contains(s, "checkedAt") {
		t.Fatalf("never checked: %s", s)
	}
	f.checked = time.UnixMilli(1766522040000)
	if s := line(); !strings.Contains(s, `"checkedAt":1766522040000`) {
		t.Fatalf("checked: %s", s)
	}
}

// The queue names the file being cleaned with how far it is and what waits in
// order; a turn held for a viewer says so, and «Сейчас» has the same percent.
func TestVocleanQueue(t *testing.T) {
	t.Parallel()
	q := func(id int64) voclean.Queued { return voclean.Queued{FileID: id, ItemID: id, Work: voclean.WorkModel} }
	f := &fakeVoclean{cur: &voclean.Working{Queued: q(1), Known: true, Percent: 41.5, Left: 10 * time.Minute}}
	for i := range int64(vocleanQueueMax + 3) {
		f.next = append(f.next, q(2+i))
	}
	h := &fakeRunningHeavy{}
	get := func() (v vocleanLineView) {
		w := httptest.NewRecorder()
		vocleanQueue(w, httptest.NewRequest("GET", "/api/admin/voclean/queue", nil), Deps{Voclean: f, Heavy: h})
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := get()
	if v.Now == nil || v.Now.State != "held" || v.Now.EtaSec != 0 || *v.Now.Percent != 41.5 {
		t.Fatalf("held: %+v", v.Now)
	}
	h.runs = []heavy.Running{{Task: heavy.Voclean, Item: 1}}
	v = get()
	if v.Now.State != "" || v.Now.EtaSec != 600 || v.Now.Mode != voclean.WorkModel || len(v.Queue) != vocleanQueueMax || v.More != 3 || v.Queue[0].ID != "voclean:2:model" {
		t.Fatalf("%+v, %d waiting, %d more", v.Now, len(v.Queue), v.More)
	}
	s := &runningSources{heavy: h, voclean: f.Line}
	if jobs := s.workerJobs(t.Context()); len(jobs) != 1 || jobs[0].Percent == nil || *jobs[0].Percent != 41.5 || jobs[0].Link != "/manage/processing/voclean" {
		t.Fatalf("now: %+v", jobs)
	}
	f.cur, f.next = nil, nil
	if v := get(); v.Now != nil || v.Queue == nil {
		t.Fatalf("empty: %+v", v)
	}
}

type fakeRunningHeavy struct {
	HeavyQueue
	runs []heavy.Running
}

func (f *fakeRunningHeavy) Running() []heavy.Running { return f.runs }
