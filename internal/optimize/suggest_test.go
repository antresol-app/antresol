package optimize

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/schedule"
)

func (x *svcFx) suggest() Suggestions {
	x.t.Helper()
	out, err := x.svc.Suggest(context.Background())
	if err != nil {
		x.t.Fatal(err)
	}
	return out
}

// setProbe replaces a file's cached probe.
func (x *svcFx) setProbe(id int64, pr media.ProbeResult) {
	x.t.Helper()
	raw, _ := json.Marshal(pr)
	x.exec(`UPDATE files SET probe_json=? WHERE id=?`, string(raw), id)
}

func suggestedIDs(s Suggestions) []int64 {
	out := []int64{}
	for _, f := range s.Files {
		out = append(out, f.FileID)
	}
	return out
}

func TestSuggestListsWhatTheRulesTakeBiggestSavingFirst(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	small, _ := x.video("small.mkv", 2*gib, 40*time.Minute)
	big, _ := x.video("big.mkv", 12*gib, 2*time.Hour)
	mid, _ := x.video("mid.mkv", 6*gib, 90*time.Minute)

	got := x.suggest()
	if ids := suggestedIDs(got); len(ids) != 3 || ids[0] != big || ids[1] != mid || ids[2] != small {
		t.Fatalf("order %v, want [big mid small] = [%d %d %d]", ids, big, mid, small)
	}
	f := got.Files[0]
	if f.Title != "movie" || f.Kind != "video" || f.Size != 12*gib || f.Codec != "h264" || f.Width != 1920 || f.Height != 1080 {
		t.Errorf("file %+v", f)
	}
	if f.Quality != "balanced" || f.OutHeight != 1080 || f.OutBitrate != 0 || f.EstBytes <= 0 || f.EstBytes >= f.Size {
		t.Errorf("what it becomes: %+v", f)
	}
	if got.Preview {
		t.Error("the video rule is on: not a preview")
	}
	var bytes, est int64
	for _, f := range got.Files {
		bytes += f.Size
		est += f.EstBytes
	}
	if got.Bytes != bytes || got.EstBytes != est {
		t.Errorf("totals %d -> %d, want %d -> %d", got.Bytes, got.EstBytes, bytes, est)
	}
}

// The suggestions are what Estimate says the library pass takes: the same
// rules, not a second copy of them.
func TestSuggestAgreesWithTheLibraryEstimate(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	x.video("a.mkv", 8*gib, 2*time.Hour)
	x.video("b.mkv", 5*gib, 100*time.Minute)
	hevc, _ := x.video("c.mkv", 3*gib, time.Hour)
	x.setProbe(hevc, media.ProbeResult{DurationMs: time.Hour.Milliseconds(), Video: &media.VideoStream{Codec: "hevc", Width: 1920, Height: 1080}, Audio: []media.AudioStream{{Codec: "ac3", Channels: 2}}})

	est, err := x.svc.Estimate(context.Background(), Scope{Library: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := x.suggest()
	if len(got.Files) != est.Files || got.Bytes != est.Bytes || got.EstBytes != est.EstBytes {
		t.Errorf("suggest %d files %d -> %d, estimate %d files %d -> %d", len(got.Files), got.Bytes, got.EstBytes, est.Files, est.Bytes, est.EstBytes)
	}
	if got.Skipped["conforms"] != est.Skipped["conforms"] || got.Skipped["conforms"] != 1 {
		t.Errorf("skipped %v, estimate %v", got.Skipped, est.Skipped)
	}
}

func TestSuggestCountsWhyTheOthersAreLeftOut(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	ok, _ := x.video("ok.mkv", 8*gib, 2*time.Hour)
	addon, _ := x.video("addon.mkv", 8*gib, 2*time.Hour)
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, addon)
	_, linked := x.video("linked.mkv", 8*gib, 2*time.Hour)
	if err := os.Link(linked, filepath.Join(x.dir, "other-name.mkv")); err != nil {
		t.Fatal(err)
	}
	dv, _ := x.video("dv.mkv", 8*gib, 2*time.Hour)
	x.setProbe(dv, media.ProbeResult{DurationMs: 2 * time.Hour.Milliseconds(), Video: &media.VideoStream{Codec: "hevc", Width: 3840, Height: 2160, DolbyVision: true}})
	tiny, _ := x.video("tiny.mkv", 300<<20, 30*time.Minute) // already about 1 Mbit/s: nothing to win
	_ = tiny
	noProbe, _ := x.movie("unprobed.mkv")
	_ = noProbe

	got := x.suggest()
	if ids := suggestedIDs(got); len(ids) != 1 || ids[0] != ok {
		t.Fatalf("suggested %v, want [%d]", ids, ok)
	}
	for code, n := range map[string]int{"addon": 1, "hardlink": 1, "dolby_vision": 1, "not_worth": 1, "no_probe": 1} {
		if got.Skipped[code] != n {
			t.Errorf("skipped[%s] = %d, want %d (all %v)", code, got.Skipped[code], n, got.Skipped)
		}
	}
}

// A file a job made what it is counts as compressed, not as one that never
// needed it, and is listed so; the sizes are the disk's, or the last scan's
// for a file the disk is not asked about.
func TestSuggestCountsCompressedAndSizes(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	hevc := media.ProbeResult{DurationMs: 2 * time.Hour.Milliseconds(), Video: &media.VideoStream{Codec: "hevc", Width: 1920, Height: 1080}, Audio: []media.AudioStream{{Codec: "ac3", Channels: 2}}}
	ours, oursPath := x.video("ours.mkv", 3*gib, 2*time.Hour)
	theirs, _ := x.video("theirs.mkv", 2*gib, 2*time.Hour)
	x.setProbe(ours, hevc)
	x.setProbe(theirs, hevc)
	undone, undonePath := x.video("undone.mkv", gib, 2*time.Hour)
	x.setProbe(undone, hevc)
	x.exec(`INSERT INTO optimize_jobs(file_id, source, params_json, state, src_path, out_path, size_before, size_after, created_at, finished_at)
		VALUES(?, 'pass', '{}', 'done', ?, ?, 9, 3, 'x', 'x'), (?, 'pass', '{}', 'reverted', ?, ?, 9, 3, 'x', 'x')`,
		ours, oursPath, oursPath, undone, undonePath, undonePath)
	held, _ := x.video("held.mkv", 8*gib, 2*time.Hour)
	x.exec(`UPDATE files SET size=? WHERE id=?`, 7*gib, held)
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, held)

	got := x.suggest()
	if got.Skipped["compressed"] != 1 || got.Skipped["conforms"] != 2 || got.Skipped["addon"] != 1 {
		t.Errorf("skipped %v", got.Skipped)
	}
	if b := got.SkippedBytes; b["compressed"] != 3*gib || b["conforms"] != 3*gib || b["addon"] != 7*gib {
		t.Errorf("bytes %v", b)
	}
	if l := x.skipped([]string{"compressed"}, 0); l.Total != 1 || l.Files[0].FileID != ours {
		t.Errorf("listed %+v", l)
	}
}

// Next is when the window opens for a library compressed by itself, or with
// jobs waiting; nothing while it is open, or when nothing would run.
func TestSuggestNextRun(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	night := schedule.Schedule{Mode: "windows", Windows: []schedule.Window{nightly("01:00", "07:00")}}
	x.svc.Window = func() schedule.Schedule { return night }
	at := func(h int) {
		now := time.Date(2026, 12, 23, h, 0, 0, 0, time.Local) // a Wednesday
		x.svc.Now = func() time.Time { return now }
	}
	at(21)
	x.settings(func(s *Settings) { s.AutoLibrary = false })
	if n := x.suggest().Next; n != nil {
		t.Errorf("nothing to do by itself, yet next %+v", n)
	}
	id, _ := x.video("a.mkv", 8*gib, 2*time.Hour)
	if _, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{id}}, nil, "manual", false); err != nil {
		t.Fatal(err)
	}
	if n := x.suggest().Next; n == nil || n.At != "01:00" || n.Day != nil {
		t.Errorf("a job waits: next %+v", n)
	}
	x.exec(`DELETE FROM optimize_jobs`)
	x.settings(func(s *Settings) { s.AutoLibrary = true })
	if n := x.suggest().Next; n == nil || n.At != "01:00" {
		t.Errorf("the library by itself: next %+v", n)
	}
	at(2)
	if n := x.suggest().Next; n != nil {
		t.Errorf("the window is open: next %+v", n)
	}
	at(21)
	night.Windows[0].Days = []int{0}
	if n := x.suggest().Next; n == nil || n.Day == nil || *n.Day != 0 {
		t.Errorf("on Sunday: next %+v", n)
	}
}

func TestSuggestVideoRuleOffShowsWhatHEVCWouldGive(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(func(s *Settings) { s.Video.HEVC = false; s.Video.Quality = "compact" })
	id, _ := x.video("a.mkv", 8*gib, 2*time.Hour)
	got := x.suggest()
	if !got.Preview || got.VideoRule {
		t.Errorf("preview %v rule %v: the rule is off, the list is an assumption", got.Preview, got.VideoRule)
	}
	if ids := suggestedIDs(got); len(ids) != 1 || ids[0] != id {
		t.Fatalf("suggested %v", ids)
	}
	if p := got.VideoParams; p.Kind != "video" || !p.HEVC || p.Quality != "compact" || got.MinSavingPct != 15 {
		t.Errorf("params %+v, threshold %d", p, got.MinSavingPct)
	}
	if got.Files[0].Quality != "compact" {
		t.Errorf("quality %q, want the settings' own", got.Files[0].Quality)
	}
	if got.Skipped["rule_off"] != 0 {
		t.Errorf("the rule being off is not a reason to list: %v", got.Skipped)
	}
}

func TestSuggestMusicOnlyWhenItsRuleIsOn(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	item := x.item("track", 0)
	id, path := x.file(item, "a.flac")
	x.track(item, id, 0)
	if err := os.Truncate(path, 40<<20); err != nil {
		t.Fatal(err)
	}
	x.setProbe(id, media.ProbeResult{DurationMs: 4 * time.Minute.Milliseconds(), Audio: []media.AudioStream{{Codec: "flac", Channels: 2}}})

	if got := x.suggest(); len(got.Files) != 0 || got.MusicRule || got.Skipped["rule_off"] != 0 {
		t.Fatalf("music rule off: %+v", got)
	}
	x.settings(func(s *Settings) { s.Music.Lossless = true; s.Music.MP3 = "v0" })
	got := x.suggest()
	if len(got.Files) != 1 || !got.MusicRule {
		t.Fatalf("music rule on: %+v", got)
	}
	if f := got.Files[0]; f.Kind != "audio" || f.Codec != "flac" || f.Quality != "v0" || f.EstBytes <= 0 || f.EstBytes >= f.Size {
		t.Errorf("track %+v", f)
	}
}

// A file whose job failed stays out, told by why it failed (the skip row
// keeps the job's reason); an old row that only says "failed" still does.
func TestSuggestLeavesOutWhatFailed(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	st, _ := Load(context.Background(), x.db)
	want := map[int64]string{}
	for _, reason := range []string{"verify", "ffmpeg", "hdr_lost", "recover", "failed"} {
		id, p := x.video(reason+".mkv", 8*gib, 2*time.Hour)
		fi, _ := os.Stat(p)
		if err := x.svc.Store.Skip(context.Background(), id, Stamp(fi.Size(), fi.ModTime(), ParamsFor(st, "video")), reason); err != nil {
			t.Fatal(err)
		}
		want[id] = reason
	}
	if got := x.suggest(); len(got.Files) != 0 || got.Skipped["tried"] != len(want) {
		t.Fatalf("files %d, skipped %v", len(got.Files), got.Skipped)
	}
	for _, f := range x.skipped(nil, 0).Files {
		if f.Reason != "tried" || f.Detail != want[f.FileID] {
			t.Errorf("file %d: %s/%s, want tried/%s", f.FileID, f.Reason, f.Detail, want[f.FileID])
		}
	}
}

func TestSuggestLeavesOutWhatWasRevertedOrCancelled(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	reverted, p1 := x.video("reverted.mkv", 8*gib, 2*time.Hour)
	cancelled, p2 := x.video("cancelled.mkv", 8*gib, 2*time.Hour)
	x.video("fresh.mkv", 8*gib, 2*time.Hour)
	st, _ := Load(context.Background(), x.db)
	for id, path := range map[int64]string{reverted: p1, cancelled: p2} {
		fi, _ := os.Stat(path)
		reason := "reverted"
		if id == cancelled {
			reason = "cancelled"
		}
		if err := x.svc.Store.Skip(context.Background(), id, Stamp(fi.Size(), fi.ModTime(), ParamsFor(st, "video")), reason); err != nil {
			t.Fatal(err)
		}
	}
	got := x.suggest()
	if len(got.Files) != 1 || got.Skipped["tried"] != 2 {
		t.Errorf("files %d, skipped %v", len(got.Files), got.Skipped)
	}
	// a file the rules judged not worth stays counted under that reason, and the
	// rule changing offers it again
	nw, p3 := x.video("small.mkv", 200<<20, 30*time.Minute)
	fi, _ := os.Stat(p3)
	if err := x.svc.Store.Skip(context.Background(), nw, Stamp(fi.Size(), fi.ModTime(), ParamsFor(st, "video")), "not_worth"); err != nil {
		t.Fatal(err)
	}
	if got := x.suggest(); got.Skipped["not_worth"] != 1 || got.Skipped["tried"] != 2 {
		t.Errorf("skipped %v", got.Skipped)
	}
	// one the probes found not worth was tried: not offered again with the
	// prior's estimate
	probed, p4 := x.video("probed.mkv", 8*gib, 2*time.Hour)
	fi, _ = os.Stat(p4)
	if err := x.svc.Store.Skip(context.Background(), probed, Stamp(fi.Size(), fi.ModTime(), ParamsFor(st, "video")), reasonNotWorthProbed); err != nil {
		t.Fatal(err)
	}
	if got := x.suggest(); len(got.Files) != 1 || got.Skipped["tried"] != 3 || got.Skipped["not_worth"] != 1 {
		t.Errorf("files %d, skipped %v", len(got.Files), got.Skipped)
	}
}

func TestSuggestNamesEpisodesAfterTheirShow(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	show := x.exec(`INSERT INTO items(kind, title) VALUES('series', 'Tiny World')`)
	season := x.exec(`INSERT INTO items(kind, parent_id, title, season_no) VALUES('season', ?, 'Season 2', 2)`, show)
	ep := x.exec(`INSERT INTO items(kind, parent_id, title, season_no, episode_no) VALUES('episode', ?, 'The Hive', 2, 6)`, season)
	id, path := x.file(ep, "e.mkv")
	if err := os.Truncate(path, 4*gib); err != nil {
		t.Fatal(err)
	}
	x.setProbe(id, media.ProbeResult{DurationMs: time.Hour.Milliseconds(), Video: &media.VideoStream{Codec: "h264", Width: 1920, Height: 1080}, Audio: []media.AudioStream{{Codec: "ac3", Channels: 2}}})
	got := x.suggest()
	if len(got.Files) != 1 {
		t.Fatalf("%+v", got)
	}
	if f := got.Files[0]; f.Title != "The Hive" || f.Show != "Tiny World" || f.Season != 2 || f.Episode != 6 {
		t.Errorf("episode %+v", f)
	}
}

func TestSuggestEmptyLibrary(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	got := x.suggest()
	if got.Files == nil || len(got.Files) != 0 || got.Skipped == nil {
		t.Errorf("an empty library answers empty lists, not null: %+v", got)
	}
}

// A library of thousands of files is answered from the database and the
// disk's sizes alone.
func TestSuggestThousandsOfFiles(t *testing.T) {
	x := newSvcFx(t)
	x.settings(nil)
	for i := range 3000 {
		x.video(fmt.Sprintf("f%d.mkv", i), int64(2+i%9)*gib, 100*time.Minute)
	}
	start := time.Now()
	got := x.suggest()
	if len(got.Files) != 3000 {
		t.Fatalf("%d files", len(got.Files))
	}
	t.Logf("3000 files suggested in %v", time.Since(start))
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestSuggestLeavesOutWhatIsAlreadyQueued(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	queued, _ := x.video("queued.mkv", 8*gib, 2*time.Hour)
	other, _ := x.video("other.mkv", 8*gib, 2*time.Hour)
	if n, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{queued}}, nil, "manual", false); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	got := x.suggest()
	if ids := suggestedIDs(got); len(ids) != 1 || ids[0] != other || got.Skipped["queued"] != 1 {
		t.Errorf("suggested %v, skipped %v", ids, got.Skipped)
	}
}

func (x *svcFx) skipped(reasons []string, limit int) SkippedList {
	x.t.Helper()
	out, err := x.svc.Skipped(context.Background(), reasons, limit)
	if err != nil {
		x.t.Fatal(err)
	}
	return out
}

// libraryOfReasons is a library with a file for every reason Suggest counts:
// the ids by the reason each is left out for, and the one that is offered.
func (x *svcFx) libraryOfReasons() (why map[string]int64, offered int64) {
	x.t.Helper()
	why = map[string]int64{}
	offered, _ = x.video("ok.mkv", 8*gib, 2*time.Hour)
	why["addon"], _ = x.video("addon.mkv", 9*gib, 2*time.Hour)
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, why["addon"])
	var linked string
	why["hardlink"], linked = x.video("linked.mkv", 7*gib, 2*time.Hour)
	if err := os.Link(linked, filepath.Join(x.dir, "other-name.mkv")); err != nil {
		x.t.Fatal(err)
	}
	why["conforms"], _ = x.video("hevc.mkv", 6*gib, 2*time.Hour)
	x.setProbe(why["conforms"], media.ProbeResult{DurationMs: 2 * time.Hour.Milliseconds(), Video: &media.VideoStream{Codec: "hevc", Width: 1920, Height: 1080}, Audio: []media.AudioStream{{Codec: "ac3", Channels: 2}}})
	why["dolby_vision"], _ = x.video("dv.mkv", 5*gib, 2*time.Hour)
	x.setProbe(why["dolby_vision"], media.ProbeResult{DurationMs: 2 * time.Hour.Milliseconds(), Video: &media.VideoStream{Codec: "h264", Width: 3840, Height: 2160, DolbyVision: true}})
	why["not_worth"], _ = x.video("tiny.mkv", 300<<20, 30*time.Minute)
	why["no_probe"], _ = x.movie("unprobed.mkv")
	var rev string
	why["tried"], rev = x.video("reverted.mkv", 4*gib, 2*time.Hour)
	st, _ := Load(context.Background(), x.db)
	fi, _ := os.Stat(rev)
	if err := x.svc.Store.Skip(context.Background(), why["tried"], Stamp(fi.Size(), fi.ModTime(), ParamsFor(st, "video")), "reverted"); err != nil {
		x.t.Fatal(err)
	}
	why["queued"], _ = x.video("queued.mkv", 3*gib, 2*time.Hour)
	if n, err := x.svc.Enqueue(context.Background(), Scope{FileIDs: []int64{why["queued"]}}, nil, "manual", false); err != nil || n != 1 {
		x.t.Fatal(n, err)
	}
	return why, offered
}

// Every file Suggest counts as left out is listed, under the reason it is
// counted under: the list is the counts' own judgement, not a second one.
func TestSkippedListsEveryFileTheCountsSay(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	why, offered := x.libraryOfReasons()

	got := x.suggest()
	all := x.skipped(nil, 0)
	byReason := map[string][]SkippedFile{}
	for _, f := range all.Files {
		byReason[f.Reason] = append(byReason[f.Reason], f)
		if f.FileID == offered {
			t.Errorf("the offered file %d is listed as left out: %+v", offered, f)
		}
	}
	if all.Total != len(all.Files) || len(all.Files) == 0 {
		t.Fatalf("total %d, files %d", all.Total, len(all.Files))
	}
	for code, n := range got.Skipped {
		if len(byReason[code]) != n {
			t.Errorf("%s: %d files listed, %d counted", code, len(byReason[code]), n)
		}
	}
	for code, id := range why {
		if fs := byReason[code]; len(fs) != 1 || fs[0].FileID != id {
			t.Errorf("%s: listed %+v, want file %d", code, fs, id)
		}
	}
	// a file is told by what it is and its reason, a tried one by how it ended
	if f := byReason["tried"][0]; f.Detail != "reverted" || f.Title != "movie" || f.Kind != "video" || f.Size != 4*gib || f.Codec != "h264" || f.Height != 1080 {
		t.Errorf("the tried file: %+v", f)
	}
	if f := byReason["addon"][0]; f.Detail != "" || f.Size != 9*gib || f.Codec != "h264" {
		t.Errorf("the file of an addon: %+v", f)
	}
	if f := byReason["no_probe"][0]; f.Codec != "" || f.Height != 0 {
		t.Errorf("a file nobody probed has nothing to say of itself: %+v", f)
	}
	// the biggest first
	for i := 1; i < len(all.Files); i++ {
		if all.Files[i-1].Size < all.Files[i].Size {
			t.Fatalf("not the biggest first: %d (%d) before %d (%d)", all.Files[i-1].FileID, all.Files[i-1].Size, all.Files[i].FileID, all.Files[i].Size)
		}
	}
}

func TestSkippedFiltersByReasonAndCaps(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	why, _ := x.libraryOfReasons()

	held := x.skipped([]string{"addon", "hardlink"}, 0)
	if held.Total != 2 || len(held.Files) != 2 || held.Files[0].FileID != why["addon"] || held.Files[1].FileID != why["hardlink"] || held.Bytes != 16*gib {
		t.Errorf("addon and hardlink: %+v", held)
	}
	if none := x.skipped([]string{"no_such_reason"}, 0); none.Files == nil || len(none.Files) != 0 || none.Total != 0 {
		t.Errorf("an unknown reason lists nothing, as an empty list: %+v", none)
	}
	// cut to the limit: the biggest stay, the total still says how many there are
	cut := x.skipped([]string{"addon", "hardlink", "conforms"}, 2)
	if cut.Total != 3 || len(cut.Files) != 2 || cut.Files[0].FileID != why["addon"] || cut.Files[1].FileID != why["hardlink"] || cut.Bytes != 22*gib {
		t.Errorf("limit 2: %+v", cut)
	}
}

func TestSkippedCapsAtTheMaximum(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	for i := range MaxSkippedList + 20 {
		id, _ := x.movie(fmt.Sprintf("n%d.mkv", i))
		_ = id // nothing probed: no_probe
	}
	got := x.skipped([]string{"no_probe"}, 100000)
	if got.Total != MaxSkippedList+20 || len(got.Files) != MaxSkippedList {
		t.Errorf("total %d, listed %d, want %d of %d", got.Total, len(got.Files), MaxSkippedList, MaxSkippedList+20)
	}
}

func TestSkippedNamesEpisodesAfterTheirShow(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	show := x.exec(`INSERT INTO items(kind, title) VALUES('series', 'Tiny World')`)
	season := x.exec(`INSERT INTO items(kind, parent_id, title, season_no) VALUES('season', ?, 'Season 2', 2)`, show)
	ep := x.exec(`INSERT INTO items(kind, parent_id, title, season_no, episode_no) VALUES('episode', ?, 'The Hive', 2, 6)`, season)
	id, _ := x.file(ep, "e.mkv")
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, id)
	got := x.skipped([]string{"addon"}, 0)
	if len(got.Files) != 1 {
		t.Fatalf("%+v", got)
	}
	if f := got.Files[0]; f.Title != "The Hive" || f.Show != "Tiny World" || f.Season != 2 || f.Episode != 6 || f.Reason != "addon" {
		t.Errorf("episode %+v", f)
	}
}

// What the rule being off leaves alone is not listed: it is not counted either.
func TestSkippedLeavesOutWhatTheRuleBeingOffKeepsBack(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	item := x.item("track", 0)
	id, path := x.file(item, "a.flac")
	x.track(item, id, 0)
	if err := os.Truncate(path, 40<<20); err != nil {
		t.Fatal(err)
	}
	x.setProbe(id, media.ProbeResult{DurationMs: 4 * time.Minute.Milliseconds(), Audio: []media.AudioStream{{Codec: "flac", Channels: 2}}})
	if got := x.skipped(nil, 0); got.Total != 0 {
		t.Errorf("music with its rule off is listed: %+v", got)
	}
}

// A queued job is told as a suggestion is: its file's codec and picture, what
// the job's own parameters make of it, and the sizes it was queued with.
func TestDescribeJobsAsSuggestions(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	ctx := context.Background()
	show := x.exec(`INSERT INTO items(kind, title) VALUES('series', 'Tiny World')`)
	season := x.exec(`INSERT INTO items(kind, parent_id, title, season_no) VALUES('season', ?, 'Season 2', 2)`, show)
	ep := x.exec(`INSERT INTO items(kind, parent_id, title, season_no, episode_no) VALUES('episode', ?, 'The Hive', 2, 6)`, season)
	epFile, epPath := x.file(ep, "e.mkv")
	if err := os.Truncate(epPath, 4*gib); err != nil {
		t.Fatal(err)
	}
	x.setProbe(epFile, media.ProbeResult{DurationMs: time.Hour.Milliseconds(), Video: &media.VideoStream{Codec: "h264", Width: 3840, Height: 2160, BitRate: 20_000_000}, Audio: []media.AudioStream{{Codec: "ac3", Channels: 2}}})
	movie, _ := x.video("m.mkv", 8*gib, 2*time.Hour)
	// the episode is queued with a choice of its own (a smaller picture, compact), the movie as the settings have it
	p := Params{Kind: "video", MaxHeight: 1080, HEVC: true, Quality: "compact"}
	if n, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{epFile}}, &p, "manual", false); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{movie}}, nil, "manual", false); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	jobs, err := x.svc.Active(ctx, 0, 0)
	if err != nil || len(jobs) != 2 {
		t.Fatal(jobs, err)
	}
	got, err := x.svc.Describe(ctx, jobs)
	if err != nil {
		t.Fatal(err)
	}
	e := got[jobs[0].ID]
	if e.FileID != epFile || e.Title != "The Hive" || e.Show != "Tiny World" || e.Season != 2 || e.Episode != 6 || e.Kind != "video" {
		t.Errorf("episode %+v", e)
	}
	if e.Codec != "h264" || e.Width != 3840 || e.Height != 2160 || e.Bitrate != 20_000_000 || e.OutHeight != 1080 || e.Quality != "compact" || e.OutBitrate != 0 {
		t.Errorf("what it is and becomes %+v", e)
	}
	if e.Size != 4*gib || e.EstBytes != jobs[0].EstAfter || e.EstBytes <= 0 {
		t.Errorf("sizes %+v, job %+v", e, jobs[0])
	}
	if m := got[jobs[1].ID]; m.FileID != movie || m.Show != "" || m.Quality != "balanced" || m.OutHeight != 1080 || m.Height != 1080 {
		t.Errorf("movie %+v", m)
	}
	if none, err := x.svc.Describe(ctx, nil); err != nil || len(none) != 0 {
		t.Errorf("no jobs: %v %v", none, err)
	}
	// a file nobody probed any more is told by what the job knows
	x.exec(`UPDATE files SET probe_json=NULL WHERE id=?`, movie)
	got, err = x.svc.Describe(ctx, jobs[1:])
	if err != nil || got[jobs[1].ID].Size != 8*gib || got[jobs[1].ID].Codec != "" {
		t.Errorf("no probe: %+v %v", got, err)
	}
}

// A pass never looks at the disk for a file the database already objects to:
// its size is the list's business (Skipped), not that of the passes (the
// suggestions, the estimate, the queueing), which may run over a library of
// thousands such files, some on a mount that hangs.
func TestJudgedLeavesTheDiskAloneForWhatTheDatabaseRejects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x := newSvcFx(t)
	x.settings(nil)
	id, path := x.video("owned.mkv", 9*gib, time.Hour)
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, id)
	_, left, err := x.svc.Checker.Judged(ctx, Scope{Library: true}, anyParams)
	if err != nil || len(left) != 1 || left[0].Reason != skipAddon || left[0].Size != 0 {
		t.Fatalf("judged: %+v %v", left, err)
	}
	// Suggest is a pass too
	if got := x.suggest(); got.Skipped[skipAddon] != 1 {
		t.Errorf("suggest: %+v", got.Skipped)
	}
	// the list of the files left out is where the disk is looked at
	if got := x.skipped([]string{skipAddon}, 0); len(got.Files) != 1 || got.Files[0].Size != 9*gib || got.Bytes != 9*gib {
		t.Errorf("the list: %+v (%s)", got, path)
	}
}

// The list of the files left out is a full pass: one runs at a time, however
// many callers come, and its result is kept for a minute, unless the queue
// changes under it.
func TestSkippedIsOnePassAtATimeAndKeptForAMinute(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x := newSvcFx(t)
	x.settings(nil)
	now := t0
	x.svc.Now = func() time.Time { return now }
	var passes atomic.Int32
	x.svc.Checker.Held = func(string) bool { passes.Add(1); return false } // asked once of the offered file in each pass
	offered, _ := x.video("a.mkv", 4*gib, time.Hour)
	owned, _ := x.video("owned.mkv", 9*gib, time.Hour)
	x.exec(`INSERT INTO addon_file_refs(file_id, addon_id, ref) VALUES(?, 'a', 'r')`, owned)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := x.svc.Skipped(ctx, nil, 0); err != nil || got.Total != 1 || got.Files[0].FileID != owned {
				t.Errorf("a caller of eight: %+v %v", got, err)
			}
		}()
	}
	wg.Wait()
	if n := passes.Load(); n != 1 {
		t.Fatalf("%d passes for eight callers at once", n)
	}
	now = t0.Add(59 * time.Second)
	x.skipped(nil, 0)
	x.skipped([]string{skipAddon}, 1) // another group of the same pass
	if n := passes.Load(); n != 1 {
		t.Fatalf("%d passes within the minute", n)
	}
	now = t0.Add(61 * time.Second)
	x.skipped(nil, 0)
	if n := passes.Load(); n != 2 {
		t.Fatalf("%d passes after the minute", n)
	}
	// a job queued: the file moves to "queued", and the list says so at once
	if n, err := x.svc.Enqueue(ctx, Scope{FileIDs: []int64{offered}}, nil, "manual", false); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	passes.Store(0)
	got := x.skipped([]string{skipQueued}, 0)
	if passes.Load() != 1 || len(got.Files) != 1 || got.Files[0].FileID != offered {
		t.Errorf("after queueing: %d passes, %+v", passes.Load(), got)
	}
	// the answer is a copy: naming a page leaves the kept list alone
	got.Files[0].Title = "changed"
	if again := x.skipped([]string{skipQueued}, 0); again.Files[0].Title == "changed" || passes.Load() != 1 {
		t.Errorf("the kept list was written to: %+v", again.Files[0])
	}
}

// A file the worker skipped as interlaced on its own fresh probe, while the
// cached probe has no field order (rows made before it was recorded), is
// tried: Decide on the cache would take it, and it was offered again and
// again. Once the cache knows the order, Decide says interlaced itself.
func TestSuggestInterlacedFromAFreshProbeIsTried(t *testing.T) {
	t.Parallel()
	x := newSvcFx(t)
	x.settings(nil)
	st, _ := Load(context.Background(), x.db)
	id, p := x.video("fields.mkv", 8*gib, time.Hour)
	fi, _ := os.Stat(p)
	if err := x.svc.Store.Skip(context.Background(), id, Stamp(fi.Size(), fi.ModTime(), ParamsFor(st, "video")), "interlaced"); err != nil {
		t.Fatal(err)
	}
	got := x.suggest()
	if len(got.Files) != 0 || got.Skipped["tried"] != 1 {
		t.Fatalf("files %v, skipped %v; want it tried", suggestedIDs(got), got.Skipped)
	}
	if f := x.skipped(nil, 0).Files; len(f) != 1 || f[0].Detail != "interlaced" {
		t.Errorf("skipped %+v", f)
	}
	// the cache says progressive now: the old verdict is no longer the file's
	x.setProbe(id, media.ProbeResult{DurationMs: time.Hour.Milliseconds(),
		Video: &media.VideoStream{Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8, FieldOrder: "progressive"},
		Audio: []media.AudioStream{{Codec: "ac3", Channels: 2}}})
	x.svc.forgetSkipped()
	if got := x.suggest(); len(got.Files) != 1 {
		t.Errorf("progressive in the cache: files %v, skipped %v", suggestedIDs(got), got.Skipped)
	}
}
