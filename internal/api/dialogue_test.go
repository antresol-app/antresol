package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/media"
)

type fakeDialogues struct {
	can   bool
	asked []int
}

func (f *fakeDialogues) CanDialogue() bool { return f.can }
func (f *fakeDialogues) AskDialogue(_ context.Context, _ int64, idx int, _ string) error {
	f.asked = append(f.asked, idx)
	return nil
}

func TestEnhanceDialogue(t *testing.T) {
	fake := &fakeDialogues{can: true}
	hls := &fakeHLS{dir: t.TempDir()}
	x := newLibEnvWith(t, func(d *Deps, db *sql.DB) { d.DB, d.Dialogues, d.HLS = db, fake, hls })
	_, file := x.movie("Брат", "16+", "0123456789")
	x.probeJSON(file, `{"Container":"mp4","DurationMs":60000,"StartMs":21,"Video":{"Codec":"h264","Height":720,"BitDepth":8},
		"Audio":[{"Index":1,"Codec":"aac","Lang":"eng","Channels":6,"Default":true},{"Index":2,"Codec":"aac","Lang":"rus","Channels":2}]}`)
	const caps = `"caps":{"containers":["mp4"],"videoCodecs":["h264"],"audioCodecs":["aac"]}`
	type answer struct {
		Mode       string
		AudioIndex int
		Dialogue   *dialogueView
	}
	play := func(rest string) (a answer) {
		t.Helper()
		w := x.do("POST", "/api/play/"+itoa(file), `{`+caps+rest+`}`, x.admin)
		if w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	last := func() media.Decision { return hls.started[len(hls.started)-1] }

	if a := play(``); a.Mode != "direct" || a.Dialogue != nil {
		t.Fatalf("a client without the switch: %+v", a)
	}
	if a := play(`,"enhanceDialogue":"auto"`); a.Mode != "direct" || a.Dialogue == nil || a.Dialogue.On {
		t.Fatalf("off by default: %+v", a)
	}
	if a := play(`,"enhanceDialogue":"on"`); a.Mode != "remux" || a.AudioIndex != 1 || !a.Dialogue.On || a.Dialogue.State != "ready" {
		t.Fatalf("5.1: %+v", a)
	}
	if b := last().Dialogue; b == nil || *b != (media.Dialogue{Channels: 6, SpeechDB: 6, OtherDB: -6}) {
		t.Fatalf("gains %+v", b)
	}
	// kept for the profile; an old client still gets the track as it is
	if a := play(`,"enhanceDialogue":"auto"`); a.Mode != "remux" || !a.Dialogue.On {
		t.Fatalf("not kept: %+v", a)
	}
	if a := play(``); a.Mode != "direct" {
		t.Fatalf("an old client: %+v", a)
	}
	// new gains are heard from the next play
	if w := x.do("PUT", "/api/settings/dialogue", `{"surround":{"speech":9,"other":-12}}`, x.admin); w.Code != 200 || !strings.Contains(w.Body.String(), `"stereo":{"speech":4,"other":-9}`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := x.do("PUT", "/api/settings/dialogue", `{"surround":{"speech":40,"other":0}}`, x.admin); w.Code != 400 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	play(`,"enhanceDialogue":"auto"`)
	if b := last().Dialogue; b.SpeechDB != 9 || b.OtherDB != -12 {
		t.Fatalf("gains %+v", b)
	}
	// stereo: asked for, and played once made
	if a := play(`,"audioIndex":2,"enhanceDialogue":"auto"`); a.Dialogue == nil || a.Dialogue.State != "preparing" || len(fake.asked) != 1 || fake.asked[0] != 2 || last().Dialogue != nil {
		t.Fatalf("%+v asked %v", a, fake.asked)
	}
	path := filepath.Join(t.TempDir(), "1-d2.mka")
	if err := os.WriteFile(path, []byte("mka"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := x.db.Exec(`INSERT INTO dialogue_speech(file_id, audio_index, state, path, file_size, file_mtime, start_ms) SELECT id, 2, 'done', ?, size, mtime, 41 FROM files WHERE id=?`, path, file); err != nil {
		t.Fatal(err)
	}
	a := play(`,"audioIndex":2,"enhanceDialogue":"auto"`)
	if d := last(); a.AudioIndex != 2 || a.Dialogue.State != "ready" || d.AudioInput != path || d.AudioInputOffsetMs != 20 || *d.Dialogue != (media.Dialogue{Channels: 3, SpeechDB: 4, OtherDB: -9}) {
		t.Fatalf("%+v %+v", a, d)
	}
	// no models: a stereo track without one has no switch
	fake.can = false
	x.db.Exec(`DELETE FROM dialogue_speech`)
	if a := play(`,"audioIndex":2,"enhanceDialogue":"auto"`); a.Dialogue != nil {
		t.Fatalf("%+v", a.Dialogue)
	}
	if a := play(`,"enhanceDialogue":"off"`); a.Mode != "direct" || a.Dialogue.On {
		t.Fatalf("%+v", a)
	}
}
