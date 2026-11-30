package optimize

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/media"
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
	if f.Quality != "balanced" || f.OutHeight != 1080 || f.OutBitrate <= 0 || f.EstBytes <= 0 || f.EstBytes >= f.Size {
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

func TestSuggestVideoRuleOffShowsWhatHEVCWouldGive(t *testing.T) {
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

func TestSuggestLeavesOutWhatWasRevertedOrCancelled(t *testing.T) {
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
}

func TestSuggestNamesEpisodesAfterTheirShow(t *testing.T) {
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
