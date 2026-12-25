package voclean

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/antresol-app/antresol/internal/audioml"
)

// splitModels are models whose Speech is fakeSpeech.
type splitModels struct {
	*fakeModels
	err error
}

func (m splitModels) Speech(ctx context.Context, in io.Reader, out io.Writer, o audioml.Options) error {
	if m.err != nil {
		return m.err
	}
	return fakeSpeech(5000)(ctx, in, out, o)
}

func (fx *wfix) dialogueState(name string, idx int) (state string) {
	_ = fx.d.QueryRow(`SELECT state FROM dialogue_speech WHERE file_id=? AND audio_index=?`, fx.files[name], idx).Scan(&state)
	return
}

// The dialogue track of a stereo stream: asked for, made in a pass, its
// speech in the centre and the rest beside it, together the track itself;
// gone with its file.
func TestDialogueTrack(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	ctx := context.Background()
	orig := originalStereo(12*sr, 7)
	fx := newWFix(t)
	fx.w.FFmpeg = ff
	fx.w.Models = splitModels{fakeModels: newFakeModels(true)}
	id := fx.file("film", fx.item("movie", 0, "Film", 20, 0, 0), probeOf("eng::2"))
	path := muxTracks(t, ff, orig, orig)
	fx.exec(`UPDATE files SET path=?, duration_ms=12000 WHERE id=?`, path, id)

	fx.pass()
	if s := fx.dialogueState("film", 1); s != "" {
		t.Fatalf("made unasked: %q", s)
	}
	if err := fx.w.AskDialogue(ctx, id, 1, ""); err != nil {
		t.Fatal(err)
	}
	if d, err := Dialogue(ctx, fx.d, id, 1); d != nil || err != nil {
		t.Fatalf("before it is made: %+v %v", d, err)
	}
	fx.pass()
	d, err := Dialogue(ctx, fx.d, id, 1)
	if err != nil || d == nil || d.StartMs != 21 {
		t.Fatalf("%+v %v (state %q)", d, err, fx.dialogueState("film", 1))
	}
	// (as it is: three channels asked for with -ac would be a 2.1)
	raw, err := exec.Command(ff, "-v", "error", "-i", d.Path, "-f", "f32le", "-ch_layout", "3.0", "-ar", "48000", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	got := make([][]float32, 3)
	for i := 0; i+4 <= len(raw); i += 4 {
		got[i/4%3] = append(got[i/4%3], math.Float32frombits(binary.LittleEndian.Uint32(raw[i:])))
	}
	n := len(orig[0])
	if len(got[0]) < n-sr/10 {
		t.Fatalf("%d frames of %d", len(got[0]), n)
	}
	// ffmpeg 7 decodes the encoder's 256 samples before the start too, 9 drops
	// them: 5 ms, the same for the speech and the rest.
	errs := func(lag int) (float64, float64) {
		var speech, errSpeech, whole, errWhole float64
		for i := sr; i < n-sr; i++ {
			s := float64(english(i))
			speech, errSpeech = speech+s*s, errSpeech+math.Pow(float64(got[2][i+lag])-s, 2)
			l := float64(orig[0][i])
			whole, errWhole = whole+l*l, errWhole+math.Pow(float64(got[0][i+lag]+got[2][i+lag])-l, 2)
		}
		return errSpeech / speech, errWhole / whole
	}
	speech, whole := errs(0)
	if s, w := errs(256); w < whole {
		speech, whole = s, w
	}
	if speech > 0.05 {
		t.Errorf("the centre is not the speech: error %.3f", speech)
	}
	if whole > 0.05 {
		t.Errorf("left and centre are not the left of the track: error %.3f", whole)
	}
	// a pass more keeps it; a new file in its place drops it
	fx.pass()
	if _, err := os.Stat(d.Path); err != nil {
		t.Fatal(err)
	}
	fx.exec(`UPDATE files SET size=size+1 WHERE id=?`, id)
	fx.pass()
	if _, err := os.Stat(d.Path); !errors.Is(err, os.ErrNotExist) || fx.dialogueState("film", 1) != "" {
		t.Fatalf("a replaced file's track stays: %v %q", err, fx.dialogueState("film", 1))
	}
	if left, _ := filepath.Glob(filepath.Join(fx.w.dir(), "*")); len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestDialogueTrackFails(t *testing.T) {
	t.Parallel()
	ff := ffmpegPath(t)
	fx := newWFix(t)
	fx.w.FFmpeg = ff
	fx.w.Models = splitModels{newFakeModels(true), errors.New("broken")}
	id := fx.file("film", fx.item("movie", 0, "Film", 20, 0, 0), probeOf("eng::2"))
	orig := originalStereo(2*sr, 7)
	fx.exec(`UPDATE files SET path=? WHERE id=?`, muxTracks(t, ff, orig, orig), id)
	if err := fx.w.AskDialogue(context.Background(), id, 1, ""); err != nil {
		t.Fatal(err)
	}
	fx.pass()
	if s := fx.dialogueState("film", 1); s != "failed" {
		t.Fatalf("state %q", s)
	}
}

// The next episode of a series whose last one was enhanced is asked for by
// itself, in the same voice.
func TestDialogueNextEpisode(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	fx.w.Models = newFakeModels(true)
	show := fx.item("series", 0, "Show", 1, 0, 0)
	season := fx.item("season", show, "S1", 1, 1, 0)
	e1, e2 := fx.item("episode", season, "E1", 1, 1, 1), fx.item("episode", season, "E2", 1, 1, 2)
	f1, f2 := fx.file("e1", e1, probeOf("rus:LostFilm:2", "eng::2")), fx.file("e2", e2, probeOf("eng::2", "rus:LostFilm:2"))
	fx.exec(`INSERT INTO dialogue_speech(file_id, audio_index, state) VALUES(?,1,'done')`, f1)
	if err := fx.w.askNextDialogues(context.Background(), map[int64]watch{e1: {series: show, begun: true}, e2: {series: show, rank: 1}}); err != nil {
		t.Fatal(err)
	}
	var idx int
	if err := fx.d.QueryRow(`SELECT audio_index FROM dialogue_speech WHERE file_id=?`, f2).Scan(&idx); err != nil || idx != 2 {
		t.Fatalf("index %d %v", idx, err)
	}
}
