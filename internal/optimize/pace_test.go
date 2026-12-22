package optimize

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/heavy"
)

// The pace is normal and two files at once by default, for a new install
// and for a row saved before the setting; a stored parallel out of range is
// clamped, a client's is refused.
func TestPaceSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if s := Defaults(); s.Pace != PaceNormal || s.Parallel != DefaultParallel || s.Files() != 1 {
		t.Errorf("defaults: %q %d %d", s.Pace, s.Parallel, s.Files())
	}
	d := openDB(t)
	// a row from before the setting
	if _, err := d.Exec(`INSERT INTO settings(key, value) VALUES('optimize', '{"video":{"hevc":true,"quality":"balanced"},"music":{"mp3":"320"},"minSavingPct":15,"keepDays":7,"freeFloorPct":10}')`); err != nil {
		t.Fatal(err)
	}
	s, err := Load(ctx, d)
	if err != nil || s.Pace != PaceNormal || s.Parallel != DefaultParallel {
		t.Fatalf("old row: %q %d %v", s.Pace, s.Parallel, err)
	}
	// an empty pace and a parallel out of range in the row
	if _, err := d.Exec(`UPDATE settings SET value='{"pace":"","parallel":9}' WHERE key='optimize'`); err != nil {
		t.Fatal(err)
	}
	if s, _ := Load(ctx, d); s.Pace != PaceNormal || s.Parallel != MaxParallel {
		t.Errorf("clamped: %q %d", s.Pace, s.Parallel)
	}
	for _, tc := range []struct {
		pace     string
		parallel int
		ok       bool
		files    int
	}{
		{PaceBackground, 2, true, 1}, {PaceNormal, 3, true, 1}, {PaceFast, 3, true, 3}, {PaceFast, 4, true, 4},
		{"", 0, true, 1}, {"turbo", 2, false, 0}, {PaceFast, 1, false, 0}, {PaceFast, 5, false, 0},
	} {
		in := Defaults()
		in.Pace, in.Parallel = tc.pace, tc.parallel
		if err := in.Validate(); (err == nil) != tc.ok {
			t.Errorf("%q %d: %v", tc.pace, tc.parallel, err)
			continue
		}
		if !tc.ok {
			continue
		}
		out, err := Save(ctx, d, in)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := Load(ctx, d); got.Pace != out.Pace || got.Parallel != out.Parallel || got.Files() != tc.files || got.Pace == "" {
			t.Errorf("%q %d: saved %q %d, loaded %+v", tc.pace, tc.parallel, out.Pace, out.Parallel, got)
		}
	}
	// the JSON names
	b, _ := json.Marshal(Defaults())
	if !strings.Contains(string(b), `"pace":"normal"`) || !strings.Contains(string(b), `"parallel":2`) {
		t.Errorf("json %s", b)
	}
	if windowsAtOnce(PaceBackground) != 1 || windowsAtOnce(PaceNormal) < 2 || windowsAtOnce(PaceFast) > maxProbeEncodes {
		t.Errorf("windows at once: %d %d %d", windowsAtOnce(PaceBackground), windowsAtOnce(PaceNormal), windowsAtOnce(PaceFast))
	}
}

// eachWindow runs par at a time and ends as one after another would: the
// results by index, the error of the lowest index that failed, every index
// before it run and none after it started once it failed.
func TestEachWindow(t *testing.T) {
	t.Parallel()
	for _, par := range []int{1, 2, 4} {
		var now, top atomic.Int32
		var mu sync.Mutex
		ran := map[int]bool{}
		got := make([]int, 8)
		err := eachWindow(par, 8, func(i int) (int, error) {
			n := now.Add(1)
			defer now.Add(-1)
			for {
				old := top.Load()
				if n <= old || top.CompareAndSwap(old, n) {
					break
				}
			}
			mu.Lock()
			ran[i] = true
			mu.Unlock()
			time.Sleep(time.Duration(8-i) * 5 * time.Millisecond)
			return i * i, nil
		}, func(i, r int) { got[i] = r })
		if err != nil || int(top.Load()) > par || par > 1 && top.Load() < 2 {
			t.Errorf("par %d: %v, %d at once", par, err, top.Load())
		}
		for i, r := range got {
			if r != i*i || !ran[i] {
				t.Errorf("par %d: result %d = %d", par, i, r)
			}
		}

		// windows 3 and 5 fail, 5 first: the error is 3's
		var started sync.Map
		err = eachWindow(par, 8, func(i int) (int, error) {
			started.Store(i, true)
			switch i {
			case 3:
				time.Sleep(60 * time.Millisecond)
				return 0, errors.New("three")
			case 5:
				return 0, errors.New("five")
			}
			time.Sleep(10 * time.Millisecond)
			return i, nil
		}, func(int, int) {})
		if err == nil || err.Error() != "three" {
			t.Errorf("par %d: %v", par, err)
		}
		for i := 0; i <= 3; i++ {
			if _, ok := started.Load(i); !ok {
				t.Errorf("par %d: window %d before the failure did not run", par, i)
			}
		}
		if _, ok := started.Load(7); ok && par < 4 {
			t.Errorf("par %d: a window after the failure started", par)
		}
	}
}

// paceRun probes and encodes one film with several probe windows at the
// pace and returns the job, its probe rounds as logged (the time left out)
// and how many probe encodes ran at once at most. setup, when given, readies
// the worker before.
func paceRun(t *testing.T, pace string, setup ...func(*wfx)) (Job, []string, int) {
	x := newProbeFx(t)
	x.vaapi()
	x.settings(func(s *Settings) { s.Pace = pace })
	for _, f := range setup {
		f(x)
	}
	x.scores(26, valueRange(14, 36)...)
	// seven heavy stretches of the two-hour film: the probes pick four
	var src, part strings.Builder
	for i, at := range []int{300, 1000, 2000, 3000, 4000, 5000, 6000} {
		fmt.Fprintf(&src, "%d.000000,%d.000000,%d,\n", at, at, 300_000_000+i*10_000_000)
		fmt.Fprintf(&part, "%d.000000,%d.000000,%d,\n", at, at, 100_000_000)
	}
	src.WriteString("0.000000\n")
	part.WriteString("0.000000\n")
	x.fakeFile("packets-q.txt", src.String())
	x.fakeFile("packets-q-part.txt", part.String())
	x.fakeFile("probe-sleep", "150")
	_, _, j := x.film("pass")
	x.cycle()
	var rounds []string
	strip := regexp.MustCompile(`^time=\S+ `)
	for _, l := range strings.Split(x.log.String(), "\n") {
		if strings.Contains(l, `msg="optimize: probe round"`) {
			rounds = append(rounds, strip.ReplaceAllString(l, ""))
		}
	}
	top := 0
	b, _ := os.ReadFile(x.fakePath("concurrent"))
	for _, l := range strings.Fields(string(b)) {
		n, _ := strconv.Atoi(l)
		top = max(top, n)
	}
	x.noProbeFiles()
	return x.job(j.ID), rounds, top
}

// The probe windows of a round side by side choose what one after another
// chooses: the same value, report, estimate and rounds.
func TestParallelProbesChooseAsSequential(t *testing.T) {
	t.Parallel()
	seq, seqRounds, seqTop := paceRun(t, PaceBackground)
	par, parRounds, parTop := paceRun(t, PaceNormal)
	if seq.State != StateDone || par.State != StateDone {
		t.Fatalf("background %+v, normal %+v", seq, par)
	}
	if seq.Quality == nil || seq.Quality.Windows < 3 {
		t.Fatalf("too few windows probed: %+v", seq.Quality)
	}
	if !reflect.DeepEqual(seq.Quality, par.Quality) || seq.EstAfter != par.EstAfter || seq.SizeAfter != par.SizeAfter {
		t.Errorf("background %+v est %d, normal %+v est %d", seq.Quality, seq.EstAfter, par.Quality, par.EstAfter)
	}
	if len(seqRounds) == 0 || !reflect.DeepEqual(seqRounds, parRounds) {
		t.Errorf("rounds\n%s\nvs\n%s", strings.Join(seqRounds, "\n"), strings.Join(parRounds, "\n"))
	}
	if seqTop != 1 || parTop < 2 || parTop > maxProbeEncodes {
		t.Errorf("probe encodes at once: background %d, normal %d", seqTop, parTop)
	}
}

// The fast pace runs two files at once in one turn, each with its stage;
// aborting one cancels it alone, the other is done.
func TestFastPaceTwoFilesAbortOne(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(func(s *Settings) { s.Pace, s.Parallel = PaceFast, 2 })
	x.encode(gib, 3*time.Second, false)
	_, a := x.add("A.mp4", "manual", 0, 2*time.Hour, false)
	bFile, b := x.add("B.mp4", "manual", 0, 2*time.Hour, false)
	q := x.queue(heavy.Free(nil))
	_, done := x.start()
	waitFor(t, "both jobs running", func() bool {
		return x.job(a.ID).State == StateRunning && x.job(b.ID).State == StateRunning && len(x.w.Runs()) == 2
	})
	if granted, _ := q.turns(); granted != 1 {
		t.Errorf("%d turns for the two, want one", granted)
	}
	waitFor(t, "a stage of each", func() bool {
		r := x.w.Runs()
		return len(r) == 2 && r[0].Phase != "" && r[1].Phase != ""
	})
	x.w.Abort(a.ID)
	ended(t, done)
	if got := x.job(a.ID); got.State != StateCancelled {
		t.Errorf("aborted %+v", got)
	}
	if got := x.job(b.ID); got.State != StateDone {
		t.Errorf("beside it %+v; log %s", got, x.log)
	}
	if r := x.skipReason(bFile); r != "" {
		t.Errorf("skip %q", r)
	}
	if len(x.w.Runs()) != 0 {
		t.Errorf("runs left %+v", x.w.Runs())
	}
	released(t, q)
	x.noTemp()
}

// At the normal pace the files go one at a time, a turn each.
func TestNormalPaceOneFileAtATime(t *testing.T) {
	t.Parallel()
	x := newWfx(t)
	x.settings(nil)
	x.encode(gib, 500*time.Millisecond, false)
	_, a := x.add("A.mp4", "manual", 0, 2*time.Hour, false)
	_, b := x.add("B.mp4", "manual", 0, 2*time.Hour, false)
	q := x.queue(heavy.Free(nil))
	most := 0
	stop := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
				most = max(most, len(x.w.Runs()))
			}
		}
	}()
	x.cycle()
	close(stop)
	<-watched
	if x.job(a.ID).State != StateDone || x.job(b.ID).State != StateDone {
		t.Fatalf("%+v %+v", x.job(a.ID), x.job(b.ID))
	}
	if granted, _ := q.turns(); most != 1 || granted != 2 {
		t.Errorf("%d at once, %d turns", most, granted)
	}
}
