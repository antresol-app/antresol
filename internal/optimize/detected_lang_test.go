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

// heard lays statements of source over a file whose tracks say nothing (tags:
// the file's own, by position).
func heard(source string, tags []string, said map[int]string) []media.AudioStream {
	p := media.ProbeResult{}
	for i, l := range tags {
		p.Audio = append(p.Audio, media.AudioStream{Index: i + 1, Codec: "ac3", Channels: 2, Lang: l})
	}
	set := audiolang.Set{}
	layout := audiolang.Layout(p.Audio)
	for i, l := range said {
		set[i] = []audiolang.Statement{{Source: source, Lang: l, Layout: layout}}
	}
	set.Apply(&p)
	// as stored in files.probe_json and read back
	b, _ := json.Marshal(p)
	var out media.ProbeResult
	_ = json.Unmarshal(b, &out)
	return out.Audio
}

// A guess by the language model never drops a track, and a language stated by
// hand for one track does not leave the unnamed ones to be dropped.
func TestKeptTracksAndStatedLanguages(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		audio []media.AudioStream
	}{
		{"original heard, voice-over unsure", heard(audiolang.Detected, []string{"", ""}, map[int]string{2: "eng"})},
		{"original heard, voice-over misheard", heard(audiolang.Detected, []string{"", ""}, map[int]string{1: "ukr", 2: "eng"})},
		{"original stated, voice-over still unnamed", heard(audiolang.Manual, []string{"", ""}, map[int]string{2: "eng"})},
		{"one stated, two unnamed", heard(audiolang.Manual, []string{"", "und", ""}, map[int]string{3: "eng"})},
	} {
		keep := keptTracks(c.audio, TracksRuOrig, "en", nil)
		for _, a := range c.audio {
			if !keep[a.Index] {
				t.Errorf("%s: track %d dropped (%v)", c.name, a.Index, keep)
			}
		}
	}
	// stated in full, the rule works as for tagged tracks
	keep := keptTracks(heard(audiolang.Manual, []string{"", "", ""}, map[int]string{1: "rus", 2: "eng", 3: "ger"}), TracksRuOrig, "en", nil)
	if !keep[1] || !keep[2] || keep[3] {
		t.Errorf("all stated: %v", keep)
	}
}

// heardFilm is statedFilm with the language only heard.
func heardFilm(x *wfx) (int64, Job) {
	id, _, j := statedFilm(x, "")
	if _, err := x.svc.DB.Exec(`UPDATE audio_lang SET source='detected' WHERE file_id=?`, id); err != nil {
		x.t.Fatal(err)
	}
	return id, j
}

// A heard language is not written into the new file, and the encode without it
// takes the source's place; the guess is kept for the file in its place.
func TestWorkerHeardLanguageNotWritten(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	id, j := heardFilm(x)
	x.cycle()
	if got := x.job(j.ID); got.State != StateDone {
		t.Fatalf("job %+v; log %s", got, x.log)
	}
	if runs := strings.Join(x.runs(), "\n"); strings.Contains(runs, "language=") {
		t.Errorf("runs %s", runs)
	}
	// the streams map one to one: the guess lies over the new file too, and
	// stays when the original goes
	after := media.ProbeResult{Audio: []media.AudioStream{{Index: 1, Codec: "aac", Channels: 2}}}
	b, _ := json.Marshal(after)
	if err := library.NewRepo(x.svc.DB).SetProbe(t.Context(), id, string(b), 0); err != nil {
		t.Fatal(err)
	}
	x.setNow(t0.AddDate(0, 0, 30))
	if _, err := x.svc.DeleteOriginals(t.Context()); err != nil {
		t.Fatal(err)
	}
	var js string
	var rows int
	if err := x.svc.DB.QueryRow(`SELECT f.probe_json, (SELECT COUNT(*) FROM audio_lang WHERE file_id=f.id) FROM files f WHERE id=?`, id).Scan(&js, &rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || !strings.Contains(js, `"Detected":true`) {
		t.Fatalf("%d rows, %s", rows, js)
	}
}

// A language heard while the encode ran does not throw the encode away.
func TestWorkerHeardDuringEncode(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	id, j := heardFilm(x)
	changed := false
	x.onBusy = func() {
		if !changed && x.encodes() > 0 {
			changed = true
			if err := audiolang.Put(t.Context(), x.svc.DB, id, 1, audiolang.Statement{Source: audiolang.Detected, Lang: "ukr",
				Layout: audiolang.Layout(x.probe.Audio), At: t0.Add(time.Minute)}); err != nil {
				t.Error(err)
			}
		}
	}
	x.w.init()
	turn, err := x.w.gate().Acquire(t.Context(), Pending{Job: j}.ask(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release()
	st, _ := Load(t.Context(), x.svc.DB)
	x.w.run(t.Context(), turn, j, st)
	if got := x.job(j.ID); !changed || got.State != StateDone {
		t.Fatalf("changed %v, job %+v; log %s", changed, got, x.log)
	}
}
