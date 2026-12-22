package voclean

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/media"
)

func (fx *wfix) audio(name string) []media.AudioStream {
	fx.t.Helper()
	var js string
	if err := fx.d.QueryRow(`SELECT probe_json FROM files WHERE id=?`, fx.files[name]).Scan(&js); err != nil {
		fx.t.Fatal(err)
	}
	var p media.ProbeResult
	if err := json.Unmarshal([]byte(js), &p); err != nil {
		fx.t.Fatal(err)
	}
	return p.Audio
}

// token is the layout the admin's page would have been shown.
func (fx *wfix) token(name string) string {
	fx.t.Helper()
	return audiolang.Token(fx.audio(name))
}

func (fx *wfix) say(name string, season bool, langs map[int]string) int {
	fx.t.Helper()
	n, err := fx.w.SetLanguages(context.Background(), fx.files[name], fx.token(name), langs, season)
	if err != nil {
		fx.t.Fatal(err)
	}
	return n
}

// Untagged tracks are skipped but listed and counted; once stated the
// worker cleans the file as asked for, and it leaves the list.
func TestStatedLanguagesAreCleaned(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	// an old file: only a person's asking takes it out of the old library
	fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("::6", "und::6"))
	fx.file("one", fx.item("movie", 0, "One Track", 1, 0, 0), probeOf("::6"))
	fx.file("studio", fx.item("movie", 0, "Studio", 1, 0, 0), probeOf(":LostFilm", "eng:"))
	fx.file("tagged", fx.item("movie", 0, "Tagged", 1, 0, 0), probeOf(lfEng, "eng:"))
	gone := fx.file("gone", fx.item("movie", 0, "Gone", 1, 0, 0), probeOf("::6", "::6"))
	fx.exec(`UPDATE files SET missing_since=? WHERE id=?`, fx.now.Format(time.RFC3339), gone)

	check := func(titles ...string) {
		t.Helper()
		list, _, err := fx.w.NotCleaned(ctx, ListLimit)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, n := range list {
			if n.Reason == ReasonNoLanguage {
				got = append(got, n.Title)
			}
		}
		st, err := fx.w.Status(ctx)
		if err != nil || !slices.Equal(got, titles) || st.NoLanguage != len(titles) || st.NotEligible != len(list) {
			t.Fatalf("list %v, status %+v %v, want %v", got, st, err, titles)
		}
	}
	check("Film")
	list, _, _ := fx.w.NotCleaned(ctx, ListLimit)
	if n := list[0]; n.State != "not_eligible" || n.VoIndex != 1 || len(n.Audio) != 2 || n.Audio[1].Index != 2 || n.Channels != 6 {
		t.Fatalf("%+v", n)
	}
	fx.pass()
	if s, _, _ := fx.state("film", 1); s != "" {
		t.Fatalf("cleaned without a language: %s", s)
	}
	fx.takeCalls()
	select { // the passes' own kicks
	case <-fx.w.kick:
	default:
	}

	if n := fx.say("film", false, map[int]string{1: "RUS", 2: "eng"}); n != 1 {
		t.Fatalf("files %d", n)
	}
	select {
	case <-fx.w.kick:
	default:
		t.Fatal("no kick")
	}
	check()
	jobs, err := fx.w.jobs(ctx, nil, nil, nil)
	if err != nil || len(jobs) != 1 || !jobs[0].asked.Equal(fx.now) {
		t.Fatalf("jobs %+v %v", jobs, err)
	}
	fx.pass()
	if s, _, _ := fx.state("film", 1); s != "done" {
		t.Fatalf("film: %q", s)
	}
	stated, _, err := fx.w.Stated(ctx, ListLimit)
	if err != nil || len(stated) != 1 || stated[0].Title != "Film" || !stated[0].Audio[0].Stated || stated[0].Audio[0].FileLang != "" {
		t.Fatalf("stated %+v %v", stated, err)
	}
	// a week later it is the old library again
	fx.now = fx.now.Add(7 * 24 * time.Hour)
	fx.exec(`DELETE FROM cleaned_audio`)
	if jobs, err = fx.w.jobs(ctx, nil, nil, nil); err != nil || len(jobs) < 1 {
		t.Fatal(jobs, err)
	}
	for _, j := range jobs {
		if !j.asked.IsZero() {
			t.Fatalf("still asked: %+v", j)
		}
	}
}

// Taking a statement back restores the file's own tag and drops the track
// made from it; a new original measures it again, the same pair is kept.
func TestStatedLanguageChanges(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("und::6", "::6", "::6"))
	fx.say("film", false, map[int]string{1: "rus", 2: "eng", 3: "ger"})
	fx.pass()
	if s, _, _ := fx.state("film", 1); s != "done" {
		t.Fatalf("%q", s)
	}
	fx.takeCalls()

	// the other foreign track renamed: the same original, nothing again
	fx.say("film", false, map[int]string{3: "fre"})
	fx.pass()
	if c := fx.takeCalls(); len(c) != 0 {
		t.Fatalf("measured again: %v", c)
	}
	if s, _, _ := fx.state("film", 1); s != "done" {
		t.Fatalf("%q", s)
	}
	// English moves to the third track: measured against it
	fx.say("film", false, map[int]string{2: "fre", 3: "eng"})
	if s, _, _ := fx.state("film", 1); s != "queued" {
		t.Fatalf("new original: %q", s)
	}
	fx.pass()
	var orig int
	if err := fx.d.QueryRow(`SELECT orig_index FROM cleaned_audio`).Scan(&orig); err != nil || orig != 3 {
		t.Fatal(orig, err)
	}
	// taken back
	fx.say("film", false, map[int]string{1: "", 2: "", 3: ""})
	if a := fx.audio("film"); a[0].Lang != "und" || a[0].Stated || a[1].Lang != "" || a[1].FileLang != "" {
		t.Fatalf("restored: %+v", a)
	}
	if s, _, _ := fx.state("film", 1); s != "" {
		t.Fatalf("row kept: %q", s)
	}
}

// A detected language is cleaned like any other but is nobody's asking; a
// manual one over it is, and taking it back returns to the file's own.
func TestDetectedLanguages(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	id := fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("::6", "und::6"))
	layout := audiolang.Layout(fx.audio("film"))
	for i, l := range map[int]string{1: "rus", 2: "eng"} {
		if err := audiolang.Put(ctx, fx.d, id, i, audiolang.Statement{Source: audiolang.Detected, Lang: l, Layout: layout, At: fx.now}); err != nil {
			t.Fatal(err)
		}
	}
	var js string
	if err := fx.d.QueryRow(`SELECT probe_json FROM files WHERE id=?`, id).Scan(&js); err != nil {
		t.Fatal(err)
	}
	js, err := audiolang.Overlay(ctx, fx.d, id, js)
	if err != nil {
		t.Fatal(err)
	}
	fx.exec(`UPDATE files SET probe_json=? WHERE id=?`, js, id)
	jobs, err := fx.w.jobs(ctx, nil, nil, nil)
	if err != nil || len(jobs) != 1 || !jobs[0].asked.IsZero() {
		t.Fatalf("detected: %+v %v", jobs, err)
	}
	// listed beside the ones stated by hand, labelled as heard
	if list, _, err := fx.w.Stated(ctx, ListLimit); err != nil || len(list) != 1 || !list[0].Audio[0].Detected || !list[0].Audio[1].Detected {
		t.Fatalf("detected not listed: %+v %v", list, err)
	}
	fx.say("film", false, map[int]string{2: "ger"})
	if a := fx.audio("film"); a[0].Lang != "rus" || a[1].Lang != "ger" {
		t.Fatalf("manual over detected: %+v", a)
	}
	if jobs, err = fx.w.jobs(ctx, nil, nil, nil); err != nil || jobs[0].asked.IsZero() {
		t.Fatalf("manual: %+v %v", jobs, err)
	}
	fx.say("film", false, map[int]string{1: "", 2: ""})
	// «not stated» takes the heard one back too: the file's own tags again
	if a := fx.audio("film"); a[0].Lang != "" || a[0].Stated || a[1].Lang != "und" || a[1].Stated {
		t.Fatalf("back to the file's: %+v", a)
	}
}

// «Весь сезон»: the episodes of the season with the same audio layout.
func TestStatedLanguagesForASeason(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	show := fx.item("series", 0, "Show", 1, 0, 0)
	s1, s2 := fx.item("season", show, "Season 1", 1, 1, 0), fx.item("season", show, "Season 2", 1, 2, 0)
	ep := func(name string, season int64, no, e int, tracks ...string) {
		fx.file(name, fx.item("episode", season, name, 1, no, e), probeOf(tracks...))
	}
	ep("e1", s1, 1, 1, "::2", "::2")
	ep("e2", s1, 1, 2, "::2", "::2")
	ep("other", s1, 1, 3, "::6", "::6")
	ep("next", s2, 2, 1, "::2", "::2")
	if n := fx.say("e1", true, map[int]string{1: "rus", 2: "eng"}); n != 2 {
		t.Fatalf("files %d", n)
	}
	for name, want := range map[string][]string{"e1": {"rus", "eng"}, "e2": {"rus", "eng"}, "other": {"", ""}, "next": {"", ""}} {
		a := fx.audio(name)
		if got := []string{a[0].Lang, a[1].Lang}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

func TestStatedLanguagesRefused(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	id := fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("::6", "::6"))
	for _, langs := range []map[int]string{{1: "xx"}, {1: "und"}, {9: "rus"}, {}} {
		if _, err := fx.w.SetLanguages(ctx, id, fx.token("film"), langs, false); !errors.Is(err, ErrBadLanguage) {
			t.Errorf("%v: %v", langs, err)
		}
	}
	if _, err := fx.w.SetLanguages(ctx, id+100, fx.token("film"), map[int]string{1: "rus"}, false); !errors.Is(err, ErrNoFile) {
		t.Errorf("no file: %v", err)
	}
	var n int
	if err := fx.d.QueryRow(`SELECT COUNT(*) FROM audio_lang`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

// A language stated while the file is cleaned: what was measured was the
// wrong pair, and is done again.
func TestStatedWhileCleaning(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("rus:", "eng:", "ger:"))
	fx.onClean = func() {
		fx.onClean = nil
		fx.say("film", false, map[int]string{2: "fre", 3: "eng"})
	}
	fx.pass()
	var state string
	var orig int
	if err := fx.d.QueryRow(`SELECT state, orig_index FROM cleaned_audio`).Scan(&state, &orig); err != nil || state != "done" || orig != 3 {
		t.Fatal(state, orig, err)
	}
	// the verdict of the old pair was not stored over the queued row: the
	// track was made again
	cleans := 0
	for _, c := range fx.takeCalls() {
		if c == "clean film/1" {
			cleans++
		}
	}
	if cleans != 2 {
		t.Fatalf("cleaned %d times, want 2", cleans)
	}
}

func TestExternalPair(t *testing.T) {
	t.Parallel()
	audio := func(langs ...string) []media.AudioStream {
		var a []media.AudioStream
		for i, l := range langs {
			a = append(a, media.AudioStream{Index: i + 1, Lang: l, Channels: 6})
		}
		return a
	}
	for _, c := range []struct {
		was, now    []media.AudioStream
		gone, again bool
	}{
		{audio("eng", ""), audio("eng", "rus"), false, false},
		{audio("eng", ""), audio("ger", "eng"), false, true},
		{audio("eng", ""), audio("rus", "rus"), true, true},
	} {
		if gone, again := externalPair(1, c.was, c.now); gone != c.gone || again != c.again {
			t.Errorf("%+v → %+v: %v %v", c.was, c.now, gone, again)
		}
	}
}

// «Весь сезон» leaves an episode that names its languages itself.
func TestSeasonLeavesTaggedEpisodes(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	season := fx.item("season", fx.item("series", 0, "Show", 1, 0, 0), "Season 1", 1, 1, 0)
	for i, tracks := range [][]string{{"::2", "::2"}, {"jpn::2", "eng::2"}, {"und::2", "::2"}} {
		name := fmt.Sprint("e", i+1)
		fx.file(name, fx.item("episode", season, name, 1, 1, i+1), probeOf(tracks...))
	}
	if n := fx.say("e1", true, map[int]string{1: "rus", 2: "eng"}); n != 2 {
		t.Fatalf("files %d", n)
	}
	if a := fx.audio("e2"); a[0].Lang != "jpn" || a[0].Stated {
		t.Fatalf("tagged episode: %+v", a)
	}
}

// A file cleaned as it is does not wait for a language because of an
// untagged commentary.
func TestCleanableFileDoesNotWait(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("rus:", "eng:", "::2"))
	list, _, err := fx.w.NotCleaned(ctx, ListLimit)
	st, serr := fx.w.Status(ctx)
	if err != nil || serr != nil || len(list) != 0 || st.NoLanguage != 0 || st.NotEligible != 0 {
		t.Fatalf("%+v %+v %v %v", list, st, err, serr)
	}
}

// The count is kept per file and follows every write of a probe; the list is
// capped and says how many are left out.
func TestWaitingIsKeptAndCapped(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	for _, name := range []string{"a", "b", "c"} {
		fx.file(name, fx.item("movie", 0, name, 1, 0, 0), probeOf("::6", "::6"))
	}
	count := func(want int) {
		t.Helper()
		st, err := fx.w.Status(ctx)
		var pending int
		qerr := fx.d.QueryRow(`SELECT COUNT(*) FROM files WHERE audio_unknown IS NULL AND probe_json IS NOT NULL`).Scan(&pending)
		if err != nil || qerr != nil || st.NoLanguage != want || pending != 0 {
			t.Fatalf("count %d (%d not judged) %v %v, want %d", st.NoLanguage, pending, err, qerr, want)
		}
	}
	count(3)
	list, more, err := fx.w.NotCleaned(ctx, 2)
	if err != nil || len(list) != 2 || more != 1 || list[0].Layout == "" {
		t.Fatalf("%+v %d %v", list, more, err)
	}
	fx.exec(`UPDATE files SET probe_json=? WHERE id=?`, probeOf("rus:", "eng:"), fx.files["a"])
	count(2)
	fx.exec(`UPDATE files SET probe_json=NULL WHERE id=?`, fx.files["b"])
	count(1)
	fx.say("c", false, map[int]string{1: "rus", 2: "eng"})
	count(0)
	if stated, more, err := fx.w.Stated(ctx, 0); err != nil || len(stated) != 0 || more != 1 {
		t.Fatalf("stated capped: %+v %d %v", stated, more, err)
	}
}

// A sheet read before the file changed names other streams: refused. So is a
// statement while the optimizer swaps the file.
func TestStatedLanguagesStaleOrBusy(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	id := fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("::6", "::6"))
	shown := fx.token("film")
	fx.exec(`UPDATE files SET probe_json=? WHERE id=?`, probeOf("::2", "::6"), id)
	if _, err := fx.w.SetLanguages(ctx, id, shown, map[int]string{1: "rus"}, false); !errors.Is(err, ErrChanged) {
		t.Fatalf("stale: %v", err)
	}
	fx.exec(`INSERT INTO optimize_jobs(file_id, source, params_json, state, src_path, created_at) VALUES(?,'manual','{}','swapping','/x','2026-01-01T00:00:00Z')`, id)
	if _, err := fx.w.SetLanguages(ctx, id, fx.token("film"), map[int]string{1: "rus"}, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("swapping: %v", err)
	}
	var n int
	if err := fx.d.QueryRow(`SELECT COUNT(*) FROM audio_lang`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

// The rows are put right in the statement's own transaction: when that fails
// nothing is saved, and saying it again does it. Rows out of line with an
// unchanged probe are put right too.
func TestRepairWithTheStatement(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	id := fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("rus:", "eng:", "ger:"))
	fx.pass()
	fx.exec(`CREATE TRIGGER boom BEFORE UPDATE ON cleaned_audio BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	langs := map[int]string{2: "fre", 3: "eng"}
	if _, err := fx.w.SetLanguages(ctx, id, fx.token("film"), langs, false); err == nil {
		t.Fatal("no error")
	}
	if a := fx.audio("film"); a[1].Lang != "eng" {
		t.Fatalf("saved without its rows: %+v", a)
	}
	fx.exec(`DROP TRIGGER boom`)
	fx.say("film", false, langs)
	if s, _, _ := fx.state("film", 1); s != "queued" {
		t.Fatalf("%q", s)
	}
	fx.pass()
	fx.exec(`UPDATE cleaned_audio SET orig_index=2`) // out of line
	fx.say("film", false, langs)
	if s, _, _ := fx.state("film", 1); s != "queued" {
		t.Fatalf("unchanged probe: %q", s)
	}
}

// A statement between the read of the queue and the job's first write: the
// job does not go on with the pair it was queued with.
func TestStatedAfterQueued(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	fx.file("film", fx.item("movie", 0, "Film", 1, 0, 0), probeOf("rus:", "eng:", "ger:"))
	jobs, err := fx.w.jobs(ctx, nil, nil, nil)
	if err != nil || len(jobs) != 1 {
		t.Fatal(jobs, err)
	}
	fx.say("film", false, map[int]string{2: "fre", 3: "eng"})
	turn, err := fx.w.gate().Acquire(ctx, jobs[0].job())
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release()
	if _, err := fx.w.runFile(turn, jobs[0]); err != nil {
		t.Fatal(err)
	}
	if c := fx.takeCalls(); len(c) != 0 {
		t.Fatalf("ran with the old pair: %v", c)
	}
}
