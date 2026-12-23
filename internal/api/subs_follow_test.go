package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/library"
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

// nearPasses counts the quick (seeking) passes that ran, fullPasses the
// whole-file ones that started; failNear makes the quick ones fail.
var (
	nearPasses atomic.Int32
	fullPasses atomic.Int32
	failNear   atomic.Bool
)

func init() {
	runYielding = func(cmd *exec.Cmd, busy func() bool, every time.Duration) error {
		seeks := false
		for _, a := range cmd.Args {
			seeks = seeks || a == "-ss"
		}
		if seeks {
			nearPasses.Add(1)
			if failNear.Load() {
				return errors.New("quick pass failed (test)")
			}
		} else {
			fullPasses.Add(1)
			if g := held.Load(); g != nil {
				<-*g
			}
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
	nearPasses.Store(0)
	fullPasses.Store(0)
	failNear.Store(false)
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(func() {
		release()
		failNear.Store(false)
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
	e, item, file, dataDir, _ = followEnvHeld(t, startSec)
	return
}

// followEnvHeld is followEnv that also returns the release of the held pass.
func followEnvHeld(t *testing.T, startSec int) (e *libEnv, item, file int64, dataDir string, release func()) {
	t.Helper()
	prevWait := subtitleWait
	subtitleWait = 300 * time.Millisecond
	t.Cleanup(func() { subtitleWait = prevWait })
	release = holdFullPass(t)
	e = newLibEnvWith(t, func(d *Deps, _ *sql.DB) { dataDir = d.DataDir })
	item, file = e.movie("Фильм", "16+", string(subMKV(t, "rus", "eng")))
	e.probeJSON(file, `{"Container":"matroska","DurationMs":1500000,"Video":{"Codec":"h264","Height":720,"BitDepth":8},
 "Audio":[{"Index":1,"Codec":"aac","Default":true}],
 "Subs":[{"Index":2,"Codec":"subrip","Lang":"rus"},{"Index":3,"Codec":"subrip","Lang":"eng"}]}`)
	w := e.do("POST", "/api/play/"+itoa(file), `{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["matroska"]},"startSec":`+itoa(int64(startSec))+`}`, e.admin)
	if w.Code != 200 {
		t.Fatalf("play %d %s", w.Code, w.Body)
	}
	return e, item, file, dataDir, release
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

// A subtitle file next to the video does not wait for the extraction of the
// embedded tracks, which never makes it.
func TestExternalSubtitlesDoNotWaitForTheEmbedded(t *testing.T) {
	e, _, f, _ := followEnv(t, 0)
	e.writeNextTo(f, "Фильм.ru.srt", []byte("1\n00:00:01,000 --> 00:00:02,000\nПривет\n"))
	subtitleWait = 10 * time.Second // the conversion's own time
	w := e.do("GET", "/api/subs/"+itoa(f)+"/1000.vtt", "", e.admin)
	if w.Code != 200 || w.Header().Get("X-Vault-Partial") != "" || !strings.Contains(w.Body.String(), "Привет") {
		t.Fatalf("%d %v %q", w.Code, w.Header(), w.Body)
	}
}

// A seek made through a new session (the player asks to play from there)
// while the extraction runs.
func TestSubtitlesFollowANewSession(t *testing.T) {
	e, _, f, _ := followEnv(t, 0)
	e.do("POST", "/api/play/"+itoa(f), `{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["matroska"]},"startSec":1000}`, e.admin)
	e.waitPartial(t, f, 2, "rus cue at 1005")
}

// reportAt is the player's progress report: item is at sec.
func (e *libEnv) reportAt(t *testing.T, item int64, sec int) {
	t.Helper()
	if w := e.do("PUT", "/api/progress/"+itoa(item), `{"positionMs":`+itoa(int64(sec)*1000)+`,"durationMs":1500000}`, e.admin); w.Code != 204 {
		t.Fatalf("progress %d %s", w.Code, w.Body)
	}
}

// waitNearPasses waits until n quick passes have started.
func waitNearPasses(t *testing.T, n int32) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); nearPasses.Load() < n; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d quick passes, want %d", nearPasses.Load(), n)
		}
	}
}

// A film opened while another one's subtitles are being extracted: its own
// whole-file pass waits, its cues come from quick passes meanwhile, from the
// very start too.
func TestOneWholeFilePassAtATime(t *testing.T) {
	e, _, first, _, release := followEnvHeld(t, 0)
	for deadline := time.Now().Add(10 * time.Second); fullPasses.Load() < 1; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first film's pass did not start")
		}
	}
	fl, err := e.repo.FileByID(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(fl.Path)
	if err != nil {
		t.Fatal(err)
	}
	const probe = `{"Container":"matroska","DurationMs":1500000,"Video":{"Codec":"h264","Height":720,"BitDepth":8},
 "Audio":[{"Index":1,"Codec":"aac","Default":true}],"Subs":[{"Index":2,"Codec":"subrip","Lang":"rus"}]}`
	item, f := e.movie("Второй", "16+", string(b))
	e.probeJSON(f, probe)
	e.do("POST", "/api/play/"+itoa(f), `{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["matroska"]},"startSec":900}`, e.admin)
	e.waitPartial(t, f, 2, "rus cue at 905")
	e.do("POST", "/api/play/"+itoa(f), `{"caps":{"videoCodecs":["h264"],"audioCodecs":["aac"],"containers":["matroska"]}}`, e.admin)
	e.waitPartial(t, f, 2, "rus cue at 5\n")
	e.reportAt(t, item, 700)
	e.waitPartial(t, f, 2, "rus cue at 705")
	if n := fullPasses.Load(); n != 1 {
		t.Fatalf("%d whole-file passes at a time", n)
	}
	// a track asked for without a play (the Jellyfin API) has nothing else to
	// bring its cues: it does not wait for the first film
	_, third := e.movie("Третий", "16+", string(b))
	e.probeJSON(third, probe)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		w := e.do("GET", "/api/subs/"+itoa(third)+"/2.vtt", "", e.admin)
		if w.Code == 200 && strings.Contains(w.Body.String(), "rus cue at 1495") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a track asked for by itself waits for another film: %d", w.Code)
		}
	}
	release()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		w := e.do("GET", "/api/subs/"+itoa(f)+"/2.vtt", "", e.admin)
		if w.Code == 200 && w.Header().Get("X-Vault-Partial") == "" {
			if !strings.Contains(w.Body.String(), "rus cue at 1495") {
				t.Fatalf("the whole track: %q", w.Body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the track is never whole: %d", w.Code)
		}
	}
}

// The extraction asked for last goes next; one asked for again moves up; one
// that gave up does not take a turn.
func TestSubQueueNewestFirst(t *testing.T) {
	t.Parallel()
	var q subQueue
	on := func(x *subTurn) bool {
		select {
		case <-x.start:
			return true
		default:
			return false
		}
	}
	running := q.ask("running")
	a, b, c, d := q.ask("a"), q.ask("b"), q.ask("c"), q.ask("d")
	if !on(running) || q.waits("running") || on(a) || on(b) || on(c) || on(d) || !q.waits("a") {
		t.Fatal("one at a time")
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.wait(gone); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	q.done(d)
	if on(c) {
		t.Fatal("one that gave up waiting ended the running one's turn")
	}
	q.again("a")
	q.again("running") // not waiting: nothing to move
	last := running
	for i, x := range []*subTurn{a, c, b} {
		q.done(last)
		if !on(x) || q.waits(x.key) {
			t.Fatalf("turn %d is not %s's", i, x.key)
		}
		last = x
	}
	q.done(last)
	if x := q.ask("x"); !on(x) {
		t.Fatal("the queue is empty: a turn at once")
	}
}

// The viewer walks on past the end of what a quick pass read: another one.
// What was read before stays in the answer (two viewers of one cold file,
// a seek back), and a place already read starts no pass.
func TestSubtitlesFollowTheViewerOnward(t *testing.T) {
	e, item, f, _ := followEnv(t, 0)
	e.reportAt(t, item, 100)
	e.waitPartial(t, f, 2, "rus cue at 105")
	e.reportAt(t, item, 1000) // [70, 670) is read: 1000 is beyond it
	e.waitPartial(t, f, 2, "rus cue at 1005")
	w := e.do("GET", "/api/subs/"+itoa(f)+"/2.vtt", "", e.admin)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "rus cue at 105\n") || !strings.Contains(w.Body.String(), "rus cue at 1005\n") {
		t.Fatalf("both stretches are in the answer: %d %q", w.Code, w.Body)
	}
	// the viewer is back where the first one was, then moves a little: no pass
	e.reportAt(t, item, 100)
	e.reportAt(t, item, 1010)
	time.Sleep(300 * time.Millisecond)
	if n := nearPasses.Load(); n != 2 {
		t.Fatalf("%d quick passes, want 2", n)
	}
}

// A quick pass that fails (the disk is busy, the file is on a share that
// went away) is not started again by every report, and is tried again
// later: its stretch was not recorded as read.
func TestAFailedQuickPassWaitsBeforeAnother(t *testing.T) {
	prev := subNearRetry
	subNearRetry = 600 * time.Millisecond
	t.Cleanup(func() { subNearRetry = prev })
	e, item, f, _ := followEnv(t, 0)
	failNear.Store(true)
	e.reportAt(t, item, 100)
	waitNearPasses(t, 1)
	for i := 0; i < 5; i++ {
		e.reportAt(t, item, 100+i)
		time.Sleep(40 * time.Millisecond)
	}
	if n := nearPasses.Load(); n != 1 {
		t.Fatalf("%d quick passes while the retry time had not come, want 1", n)
	}
	failNear.Store(false)
	time.Sleep(700 * time.Millisecond)
	e.reportAt(t, item, 101)
	e.waitPartial(t, f, 2, "rus cue at 105")
	if n := nearPasses.Load(); n != 2 {
		t.Fatalf("%d quick passes, want 2 (the second succeeded)", n)
	}
}

// A client that says it re-asks partial answers ("subs-partial" in
// X-Vault-Caps) gets the cues there are at once when the whole track does
// not come within a moment (a player's own timeout is shorter than the wait
// for a track that takes minutes).
func TestSubtitleRequestAnswersAtOnceWhenThereAreCues(t *testing.T) {
	e, _, f, _ := followEnv(t, 720)
	e.waitPartial(t, f, 2, "rus cue at 725")
	subtitleWait, subtitleGrace = 5*time.Second, 100*time.Millisecond
	t.Cleanup(func() { subtitleWait, subtitleGrace = 300*time.Millisecond, 1500*time.Millisecond })
	started := time.Now()
	w := e.do("GET", "/api/subs/"+itoa(f)+"/2.vtt", "", e.admin, "X-Vault-Caps", "external-audio, subs-partial")
	if w.Code != 200 || w.Header().Get("X-Vault-Partial") != "1" || time.Since(started) > 2*time.Second {
		t.Fatalf("%d %v after %v", w.Code, w.Header(), time.Since(started))
	}
}

// Any other client (the Jellyfin API, an old app build) takes the first 200
// for the whole track: its request is held for the whole wait, and answers
// whole when the extraction ends within it.
func TestSubtitleRequestWithoutTheCapIsHeldAndAnsweredWhole(t *testing.T) {
	e, _, f, _, release := followEnvHeld(t, 720)
	e.waitPartial(t, f, 2, "rus cue at 725")
	subtitleWait, subtitleGrace = 8*time.Second, 100*time.Millisecond
	t.Cleanup(func() { subtitleWait, subtitleGrace = 300*time.Millisecond, 1500*time.Millisecond })
	go func() { time.Sleep(700 * time.Millisecond); release() }()
	started := time.Now()
	w := e.do("GET", "/api/subs/"+itoa(f)+"/2.vtt", "", e.admin)
	took := time.Since(started)
	if w.Code != 200 || w.Header().Get("X-Vault-Partial") != "" || took < 600*time.Millisecond {
		t.Fatalf("%d %v after %v", w.Code, w.Header(), took)
	}
	if !strings.Contains(w.Body.String(), "rus cue at 5\n") || !strings.Contains(w.Body.String(), "rus cue at 1495") {
		t.Fatalf("the whole track: %q", w.Body)
	}
}

// Without the cap the cues so far come only after the whole wait.
func TestSubtitleRequestWithoutTheCapGetsTheCuesAfterTheWait(t *testing.T) {
	e, _, f, _ := followEnv(t, 720)
	e.waitPartial(t, f, 2, "rus cue at 725")
	subtitleWait, subtitleGrace = 700*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { subtitleWait, subtitleGrace = 300*time.Millisecond, 1500*time.Millisecond })
	started := time.Now()
	w := e.do("GET", "/api/subs/"+itoa(f)+"/2.vtt", "", e.admin)
	if w.Code != 200 || w.Header().Get("X-Vault-Partial") != "1" || time.Since(started) < 600*time.Millisecond {
		t.Fatalf("%d %v after %v", w.Code, w.Header(), time.Since(started))
	}
}

// The capability list is split on commas with spaces around.
func TestClientCapsAreTrimmed(t *testing.T) {
	t.Parallel()
	var partial bool
	h := clientCaps(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		partial = subsPartialClient(r.Context())
	}))
	for hdr, want := range map[string]bool{"": false, "subs-partial": true, "external-audio, subs-partial": true, "external-audio ,subs-partial ": true, "subs-partial-x": false} {
		r := httptest.NewRequest("GET", "/", nil)
		if hdr != "" {
			r.Header.Set("X-Vault-Caps", hdr)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		if partial != want {
			t.Errorf("%q: subs-partial %v, want %v", hdr, partial, want)
		}
	}
}

func TestSubtitleRequestWaitsWhenThereAreNoCues(t *testing.T) {
	e, _, f, _ := followEnv(t, 0)
	subtitleWait, subtitleGrace = 600*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { subtitleWait, subtitleGrace = 300*time.Millisecond, 1500*time.Millisecond })
	started := time.Now()
	w := e.do("GET", "/api/subs/"+itoa(f)+"/2.vtt", "", e.admin, "X-Vault-Caps", "subs-partial")
	if w.Code != http.StatusServiceUnavailable || time.Since(started) < 500*time.Millisecond {
		t.Fatalf("%d after %v", w.Code, time.Since(started))
	}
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
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "7-2.vtt")
	f := followedSubs{tracks: []subTrack{{2, out}}, windows: []subWindow{{from: 600, to: 1200}, {from: 3000, to: 3600, slot: 1}}}
	for at, want := range map[float64]bool{599: false, 600: true, 1000: true, 1079: true, 1080: false, 1500: false, 3000: true, 3479: true, 3480: false} {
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

// Only the track with the most written is read to tell how far the full
// pass is.
func TestReachedReadsTheLargestTrackOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	small, big := filepath.Join(dir, "7-2.vtt"), filepath.Join(dir, "7-3.vtt")
	os.WriteFile(small+".tmp", []byte("WEBVTT\n\n10:00.000 --> 10:01.000\nA\n\n"), 0o644)
	os.WriteFile(big+".tmp", []byte("WEBVTT\n\n00:10.000 --> 00:12.000\nB\n\n00:20.000 --> 00:22.000\nC\n\n00:30.000 --> 00:32.000\nD\n\n"), 0o644)
	f := followedSubs{tracks: []subTrack{{2, small}, {3, big}}}
	if !f.reached(30) || f.reached(31) {
		t.Error("the larger file says the pass is at 00:30, the smaller one is not asked")
	}
}

// A new stretch takes a free slot, then the oldest one's.
func TestQuickSlotsAreReusedOldestFirst(t *testing.T) {
	t.Parallel()
	var s subFollowers
	s.add(&followedSubs{file: library.File{ID: 4}})
	var got []int
	for i := 0; i < 5; i++ {
		slot := s.nextSlot(4)
		got = append(got, slot)
		s.setWindow(4, slot, float64(i*1000), float64(i*1000+600))
	}
	if fmt.Sprint(got) != "[0 1 2 0 1]" {
		t.Fatalf("slots %v", got)
	}
	fl, _ := s.get(4)
	if len(fl.windows) != 3 || !fl.covers(4100) || !fl.covers(3100) || !fl.covers(2100) || fl.covers(100) || fl.covers(1100) {
		t.Fatalf("windows %+v", fl.windows)
	}
}

func TestSweepSubsRemovesWhatAKilledPassLeft(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	subs := filepath.Join(dir, "subs")
	os.MkdirAll(filepath.Join(subs, "ext"), 0o755)
	keep := []string{"7-2-aa-10-20.vtt", "i-ab.vtt", "ext/x.srt"}
	drop := []string{"7-2-aa-10-20.vtt.tmp", "7-2-aa-10-20.vtt.from", "7-2-aa-10-20.vtt.from1", "7-2-aa-10-20.vtt.from.tmp", "i-cd.vtt.tmp"}
	for _, n := range append(append([]string{}, keep...), drop...) {
		os.WriteFile(filepath.Join(subs, n), []byte("x"), 0o644)
	}
	sweepSubs(dir)
	for _, n := range keep {
		if _, err := os.Stat(filepath.Join(subs, n)); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	for _, n := range drop {
		if _, err := os.Stat(filepath.Join(subs, n)); err == nil {
			t.Errorf("%s is still there", n)
		}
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
	// joins the job, or (when it has ended already) runs this one: 1 either way
	v, err := d.do(context.Background(), "k", time.Minute, time.Minute, func(context.Context) (int, error) { return 1, nil })
	if v != 1 || err != nil {
		t.Fatalf("%d %v", v, err)
	}
}
