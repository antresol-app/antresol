package optimize

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/library"
	"github.com/antresol-app/antresol/internal/media"
)

// statedFilm is a film whose Russian track says no language, stated by an
// admin, queued for a re-encode. The source says nothing of the language;
// the fake result says part.
func statedFilm(x *wfx, part string) (int64, string, Job) {
	x.settings(nil)
	x.probe.Audio = []media.AudioStream{{Index: 1, Codec: "aac", Channels: 2}}
	x.fakeFile("probe-src.json", `{"format":{"duration":"7200.000"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"h264","height":1080},
		{"index":1,"codec_type":"audio","codec_name":"aac"},
		{"index":2,"codec_type":"subtitle","codec_name":"mov_text","tags":{"language":"eng"}},
		{"index":3,"codec_type":"data","codec_name":"bin_data"}]}`)
	x.fakeFile("probe-part.json", strings.Replace(`{"format":{"duration":"7200.400"},"streams":[
		{"index":0,"codec_type":"video","codec_name":"hevc","height":1080},
		{"index":1,"codec_type":"audio","codec_name":"aac"%s},
		{"index":2,"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}}]}`, "%s", part, 1))
	id, src, j := x.film("pass")
	x.state(id, "rus")
	return id, src, j
}

func (x *wfx) state(fileID int64, lang string) {
	x.t.Helper()
	if _, err := x.svc.DB.Exec(`INSERT INTO audio_lang(file_id, stream_index, source, lang, layout, set_at) VALUES(?,1,'manual',?,?,?)
		ON CONFLICT(file_id, stream_index, source) DO UPDATE SET lang=excluded.lang`, fileID, lang, audiolang.Layout(x.probe.Audio),
		t0.Add(-time.Hour).Format(time.RFC3339)); err != nil {
		x.t.Fatal(err)
	}
}

// The result replaces the file, so it says the stated language itself.
func TestWorkerWritesStatedLanguages(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	_, _, j := statedFilm(x, `,"tags":{"language":"rus"}`)
	x.cycle()
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	if runs := strings.Join(x.runs(), "\n"); !strings.Contains(runs, "-metadata:s:1 language=rus") {
		t.Errorf("runs %s", runs)
	}
}

// A result that lost it does not take the file's place.
func TestWorkerStatedLanguageLost(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	id, src, j := statedFilm(x, "")
	x.cycle()
	if got := x.job(j.ID); got.State != StateFailed || got.Reason != reasonVerify {
		t.Fatalf("job %+v", got)
	}
	x.untouched(id, src, j.ID)
}

// A language stated while the encode ran is not in it: the file is left and
// the job runs again.
func TestWorkerStatedDuringEncode(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	id, src, j := statedFilm(x, `,"tags":{"language":"rus"}`)
	changed := false
	x.onBusy = func() {
		// asked before the swap; the encode has written its file by then
		if !changed && x.encodes() > 0 {
			changed = true
			x.state(id, "ukr")
		}
	}
	x.w.init()
	q := x.w.gate()
	turn, err := q.Acquire(t.Context(), Pending{Job: j}.ask(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release()
	st, _ := Load(t.Context(), x.svc.DB)
	if out := x.w.run(t.Context(), turn, j, st); out != jobEnded {
		t.Log(out)
	}
	if got := x.job(j.ID); !changed || got.State != StateQueued {
		t.Fatalf("changed %v, job %+v; log %s", changed, got, x.log)
	}
	x.untouched(id, src, j.ID)
}

// The replacement says the language itself, so the statement no longer lays
// over it; the row goes with the original, not before (a Revert needs it), and
// one stated on the new file stays.
func TestWorkerStatedRowsGoWithTheOriginal(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	id, _, j := statedFilm(x, `,"tags":{"language":"rus"}`)
	x.cycle()
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	// the scan's probe of the new file
	after := media.ProbeResult{Audio: []media.AudioStream{{Index: 1, Codec: "aac", Channels: 2, Lang: "rus"}}}
	b, _ := json.Marshal(after)
	if err := library.NewRepo(x.svc.DB).SetProbe(t.Context(), id, string(b), 0); err != nil {
		t.Fatal(err)
	}
	var js string
	if err := x.svc.DB.QueryRow(`SELECT probe_json FROM files WHERE id=?`, id).Scan(&js); err != nil || strings.Contains(js, "Stated") || !strings.Contains(js, `"Lang":"rus"`) {
		t.Fatalf("%s %v", js, err)
	}
	rows := func() (n int) {
		if err := x.svc.DB.QueryRow(`SELECT COUNT(*) FROM audio_lang WHERE file_id=?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := x.svc.Purge(t.Context()); err != nil || rows() != 1 {
		t.Fatalf("before its time: %d rows %v", rows(), err)
	}
	if err := audiolang.Put(t.Context(), x.svc.DB, id, 2, audiolang.Statement{Source: audiolang.Manual, Lang: "eng", Layout: "new", At: x.clock().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	x.setNow(t0.AddDate(0, 0, 30))
	if _, err := x.svc.DeleteOriginals(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := rows(); n != 1 {
		t.Fatalf("%d rows, want the new file's one", n)
	}
}

// A statement that lands as the swap starts is not lost with the original:
// the job runs again. (The trigger is the statement, saved at the last moment
// one can be: when the job is marked swapping.)
func TestWorkerStatedAtTheSwap(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	id, src, j := statedFilm(x, `,"tags":{"language":"rus"}`)
	if _, err := x.svc.DB.Exec(`CREATE TRIGGER late AFTER UPDATE OF state ON optimize_jobs WHEN new.state='swapping'
		BEGIN UPDATE audio_lang SET lang='ukr'; END`); err != nil {
		t.Fatal(err)
	}
	x.w.init()
	turn, err := x.w.gate().Acquire(t.Context(), Pending{Job: j}.ask(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release()
	st, _ := Load(t.Context(), x.svc.DB)
	x.w.run(t.Context(), turn, j, st)
	if got := x.job(j.ID); got.State != StateQueued {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	x.untouched(id, src, j.ID)
}
