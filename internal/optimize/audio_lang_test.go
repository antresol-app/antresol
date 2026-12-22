package optimize

import (
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/audiolang"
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
	if _, err := x.svc.DB.Exec(`INSERT INTO audio_lang(file_id, stream_index, source, lang, layout, set_at) VALUES(?,1,'manual',?,?,'2026-12-22T00:00:00Z')
		ON CONFLICT(file_id, stream_index, source) DO UPDATE SET lang=excluded.lang`, fileID, lang, audiolang.Layout(x.probe.Audio)); err != nil {
		x.t.Fatal(err)
	}
}

// The result replaces the file, so it says the stated language itself.
func TestWorkerWritesStatedLanguages(t *testing.T) {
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
