package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/media"
)

// subMKV makes a 25-minute MKV with one SRT track per name (stream 2, 3,
// ...): a cue every ten seconds, "<name> cue at <second>". The bytes are
// what a library file holds.
func subMKV(t *testing.T, names ...string) []byte {
	t.Helper()
	if _, err := lookFFmpeg(); err != nil {
		t.Skip("ffmpeg not on PATH")
	}
	dir := t.TempDir()
	args := []string{"-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "color=c=black:s=64x64:r=5", "-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono"}
	for _, n := range names {
		var b strings.Builder
		for i, s := 0, 5; s < 1500; i, s = i+1, s+10 {
			fmt.Fprintf(&b, "%d\n%02d:%02d:%02d,000 --> %02d:%02d:%02d,000\n%s cue at %d\n\n", i+1,
				s/3600, s%3600/60, s%60, (s+3)/3600, (s+3)%3600/60, (s+3)%60, n, s)
		}
		p := filepath.Join(dir, n+".srt")
		if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, "-i", p)
	}
	args = append(args, "-t", "1500", "-map", "0:v", "-map", "1:a")
	for i := range names {
		args = append(args, "-map", strconv.Itoa(i+2))
	}
	args = append(args, "-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-c:a", "aac", "-b:a", "16k", "-c:s", "srt", filepath.Join(dir, "v.mkv"))
	if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(dir, "v.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// held is the gate a test shuts the subtitle extraction's whole-file pass
// behind (nil: none). The hook is installed once, so a pass that outlives
// its test reads no variable the next test writes.
var held atomic.Pointer[chan struct{}]

func init() {
	runYielding = func(cmd *exec.Cmd, busy func() bool, every time.Duration) error {
		seeks := false
		for _, a := range cmd.Args {
			seeks = seeks || a == "-ss"
		}
		if g := held.Load(); g != nil && !seeks {
			<-*g
		}
		return media.RunYielding(cmd, busy, every)
	}
}

// holdFullPass makes the subtitle extraction's whole-file pass wait for the
// returned release (a slow disk, a transcode reading next to it): the
// passes that seek (-ss) run at once. The test's end releases it.
func holdFullPass(t *testing.T) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	held.Store(&gate)
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(func() {
		release()
		held.CompareAndSwap(&gate, nil)
	})
	return release
}

// The viewer jumps ahead while a file's subtitles are being extracted for
// the first time: the cues around where they are come first, whatever the
// whole-file pass has reached.
func TestSubtitlesFollowThePlayhead(t *testing.T) {
	prevWait := subtitleWait
	subtitleWait = 300 * time.Millisecond
	t.Cleanup(func() { subtitleWait = prevWait })
	release := holdFullPass(t)

	var dataDir string
	e := newLibEnvWith(t, func(d *Deps, _ *sql.DB) { dataDir = d.DataDir })
	item, f := e.movie("Фильм", "16+", string(subMKV(t, "rus", "eng")))
	e.probeJSON(f, `{"Container":"matroska","DurationMs":1500000,"Video":{"Codec":"h264","Height":720,"BitDepth":8},
 "Audio":[{"Index":1,"Codec":"aac","Default":true}],
 "Subs":[{"Index":2,"Codec":"subrip","Lang":"rus"},{"Index":3,"Codec":"subrip","Lang":"eng"}]}`)
	// it starts at the beginning: no quick pass of its own
	w := e.do("POST", "/api/play/"+itoa(f), `{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["matroska"]}}`, e.admin)
	if w.Code != 200 {
		t.Fatalf("play %d %s", w.Code, w.Body)
	}
	url := "/api/subs/" + itoa(f) + "/2.vtt"
	if w := e.do("GET", url, "", e.admin); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("nothing is extracted yet: %d %s", w.Code, w.Body)
	}

	// the player reports it is at 12:00
	if w := e.do("PUT", "/api/progress/"+itoa(item), `{"positionMs":720000,"durationMs":1500000}`, e.admin); w.Code != 204 {
		t.Fatalf("progress %d %s", w.Code, w.Body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		w := e.do("GET", url, "", e.admin)
		if w.Code == 200 && strings.Contains(w.Body.String(), "rus cue at 725") {
			if w.Header().Get("X-Vault-Partial") != "1" {
				t.Fatalf("the whole-file pass is held: the answer is partial: %v", w.Header())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no cue around 12:00 while the whole file is being read: %d %q", w.Code, w.Body)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// the whole pass ends: the answer is the whole track
	release()
	for deadline := time.Now().Add(10 * time.Second); ; {
		w := e.do("GET", url, "", e.admin)
		if w.Code == 200 && w.Header().Get("X-Vault-Partial") == "" {
			if !strings.Contains(w.Body.String(), "rus cue at 5\n") || !strings.Contains(w.Body.String(), "rus cue at 1495") {
				t.Fatalf("the whole track: %q", w.Body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never whole: %d", w.Code)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if ents, _ := os.ReadDir(filepath.Join(dataDir, "subs")); len(ents) != 2 {
		var names []string
		for _, en := range ents {
			names = append(names, en.Name())
		}
		t.Fatalf("what is left in subs/: %v", names)
	}
}

// followEnv is a movie of two subtitle tracks (rus 2, eng 3), played from
// the start: its subtitles are being extracted, the whole-file pass held.
func followEnv(t *testing.T, startSec int) (e *libEnv, item, file int64, dataDir string) {
	t.Helper()
	prevWait := subtitleWait
	subtitleWait = 300 * time.Millisecond
	t.Cleanup(func() { subtitleWait = prevWait })
	holdFullPass(t)
	e = newLibEnvWith(t, func(d *Deps, _ *sql.DB) { dataDir = d.DataDir })
	item, file = e.movie("Фильм", "16+", string(subMKV(t, "rus", "eng")))
	e.probeJSON(file, `{"Container":"matroska","DurationMs":1500000,"Video":{"Codec":"h264","Height":720,"BitDepth":8},
 "Audio":[{"Index":1,"Codec":"aac","Default":true}],
 "Subs":[{"Index":2,"Codec":"subrip","Lang":"rus"},{"Index":3,"Codec":"subrip","Lang":"eng"}]}`)
	w := e.do("POST", "/api/play/"+itoa(file), `{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["matroska"]},"startSec":`+itoa(int64(startSec))+`}`, e.admin)
	if w.Code != 200 {
		t.Fatalf("play %d %s", w.Code, w.Body)
	}
	return e, item, file, dataDir
}

// waitPartial asks for track idx until the answer holds want.
func (e *libEnv) waitPartial(t *testing.T, file int64, idx int, want string) {
	t.Helper()
	url := "/api/subs/" + itoa(file) + "/" + itoa(int64(idx)) + ".vtt"
	deadline := time.Now().Add(10 * time.Second)
	for {
		w := e.do("GET", url, "", e.admin)
		if w.Code == 200 && strings.Contains(w.Body.String(), want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: no %q: %d %q", url, want, w.Code, w.Body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// A resume plays from where it left: the cues there come first (as before
// the viewer's position is followed).
func TestSubtitlesOfAResumeComeFirst(t *testing.T) {
	e, _, f, _ := followEnv(t, 720)
	e.waitPartial(t, f, 2, "rus cue at 725")
	e.waitPartial(t, f, 3, "eng cue at 725")
}

// A seek made through a new session (the player asks to play from there)
// while the extraction runs.
func TestSubtitlesFollowANewSession(t *testing.T) {
	e, _, f, _ := followEnv(t, 0)
	e.do("POST", "/api/play/"+itoa(f), `{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["matroska"]},"startSec":1000}`, e.admin)
	e.waitPartial(t, f, 2, "rus cue at 1005")
}

// The viewer walks on past the end of what a quick pass read: another one.
func TestSubtitlesFollowTheViewerOnward(t *testing.T) {
	e, item, f, _ := followEnv(t, 0)
	report := func(sec int) {
		t.Helper()
		if w := e.do("PUT", "/api/progress/"+itoa(item), `{"positionMs":`+itoa(int64(sec)*1000)+`,"durationMs":1500000}`, e.admin); w.Code != 204 {
			t.Fatalf("progress %d %s", w.Code, w.Body)
		}
	}
	report(100)
	e.waitPartial(t, f, 2, "rus cue at 105")
	report(1000) // [70, 670) is read: 1000 is beyond it
	e.waitPartial(t, f, 2, "rus cue at 1005")
	// what was read before is still there while the full pass is held: the
	// answer holds the latest stretch only
	report(1010)
	e.waitPartial(t, f, 2, "rus cue at 1015")
}

// A report that is not live (an offline queue replayed later) says where
// the viewer was, not where they are.
func TestSubtitlesIgnoreAStaleReport(t *testing.T) {
	e, item, f, dataDir := followEnv(t, 0)
	old := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	if w := e.do("PUT", "/api/progress/"+itoa(item), `{"positionMs":720000,"durationMs":1500000,"updatedAt":"`+old+`"}`, e.admin); w.Code != 204 {
		t.Fatalf("progress %d %s", w.Code, w.Body)
	}
	time.Sleep(500 * time.Millisecond)
	ents, _ := os.ReadDir(filepath.Join(dataDir, "subs"))
	if len(ents) != 0 {
		t.Fatalf("a pass ran for a stale report: %v", ents)
	}
	if w := e.do("GET", "/api/subs/"+itoa(f)+"/2.vtt", "", e.admin); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestFollowedSubsCoverage(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "7-2.vtt")
	f := followedSubs{tracks: []subTrack{{2, out}}, from: 600, to: 1200}
	for at, want := range map[float64]bool{599: false, 600: true, 1000: true, 1079: true, 1080: false, 1500: false} {
		if got := f.covers(at); got != want {
			t.Errorf("covers(%v) = %v, want %v", at, got, want)
		}
	}
	if (followedSubs{}).covers(0) {
		t.Error("no quick pass yet covers nothing")
	}
	if f.reached(30) {
		t.Error("nothing written: the full pass has reached nothing")
	}
	os.WriteFile(out+".tmp", []byte("WEBVTT\n\n00:10.000 --> 00:12.000\nA\n\n01:00.000 --> 01:02.000\nB\n\n01:30.000 --> 01:3"), 0o644)
	if !f.reached(60) || f.reached(61) {
		t.Error("the full pass has written cues up to 01:00 (the unfinished one is not counted)")
	}
}

func TestDetachedWakeEndsTheWait(t *testing.T) {
	var d detached[int]
	release, wake := make(chan struct{}), make(chan struct{})
	started := time.Now()
	go func() { time.Sleep(50 * time.Millisecond); close(wake) }()
	_, err := d.doWake(context.Background(), "k", time.Minute, time.Minute, wake, func(context.Context) (int, error) {
		<-release
		return 1, nil
	})
	if err != errStillWorking || time.Since(started) > 10*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(started))
	}
	if !d.running("k") {
		t.Fatal("the job goes on")
	}
	close(release)
	v, err := d.do(context.Background(), "k", time.Minute, time.Minute, nil)
	if v != 1 || err != nil {
		t.Fatalf("%d %v", v, err)
	}
}
