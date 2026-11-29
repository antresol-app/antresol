package optimize

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/db"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "v.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// addFile inserts a library file under a fresh item and returns its id.
func addFile(t *testing.T, d *sql.DB, path string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO items(kind, title) VALUES('movie', ?)`, path)
	if err != nil {
		t.Fatal(err)
	}
	item, _ := res.LastInsertId()
	res, err = d.Exec(`INSERT INTO files(item_id, path, size, mtime) VALUES(?, ?, 1000, 1)`, item, path)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestDefaultsAllOff(t *testing.T) {
	s := Defaults()
	if s.Video.MaxHeight != 0 || s.Video.HEVC || s.Music.Lossless || s.Auto || s.AnyRule() {
		t.Errorf("a rule is on by default: %+v", s)
	}
	if s.MinSavingPct != 15 || s.KeepDays != 7 || s.FreeFloorPct != 10 {
		t.Errorf("thresholds: %+v", s)
	}
	if s.Video.Quality != "balanced" || s.Music.MP3 != "320" || s.Schedule.Mode != "now" {
		t.Errorf("choices: %+v", s)
	}
	if err := s.Validate(); err != nil {
		t.Errorf("defaults invalid: %v", err)
	}
}

func TestLoadDefaultsWhenAbsent(t *testing.T) {
	d := openDB(t)
	s, err := Load(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if s.KeepDays != 7 || s.Video.Quality != "balanced" {
		t.Errorf("not the defaults: %+v", s)
	}
}

func TestSaveWatermarkOnEveryOffToOn(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	addFile(t, d, "/m/a.mkv")
	id2 := addFile(t, d, "/m/b.mkv")

	s := Defaults()
	s.Video.HEVC = true
	s.AutoSince = 999 // a client value is ignored
	got, err := Save(ctx, d, s)
	if err != nil {
		t.Fatal(err)
	}
	if got.AutoSince != id2 {
		t.Fatalf("enabling HEVC: AutoSince = %d, want %d", got.AutoSince, id2)
	}

	id3 := addFile(t, d, "/m/c.mkv")
	s = got
	s.AutoSince = 1 // ignored too
	s.Music.Lossless = true
	got, err = Save(ctx, d, s)
	if err != nil {
		t.Fatal(err)
	}
	if got.AutoSince != id3 {
		t.Fatalf("enabling Lossless: AutoSince = %d, want %d", got.AutoSince, id3)
	}

	addFile(t, d, "/m/d.mkv")
	got, err = Save(ctx, d, got)
	if err != nil {
		t.Fatal(err)
	}
	if got.AutoSince != id3 {
		t.Fatalf("saving unchanged: AutoSince = %d, want %d", got.AutoSince, id3)
	}
	loaded, err := Load(ctx, d)
	if err != nil || loaded.AutoSince != id3 || !loaded.Video.HEVC || !loaded.Music.Lossless {
		t.Fatalf("stored: %+v %v", loaded, err)
	}

	// Turning Auto on moves it as well; turning a rule off does not.
	id4 := addFile(t, d, "/m/e.mkv")
	s = loaded
	s.Auto = true
	got, err = Save(ctx, d, s)
	if err != nil || got.AutoSince != id4 {
		t.Fatalf("enabling Auto: %d %v, want %d", got.AutoSince, err, id4)
	}
	addFile(t, d, "/m/f.mkv")
	s = got
	s.Video.HEVC = false
	got, err = Save(ctx, d, s)
	if err != nil || got.AutoSince != id4 {
		t.Fatalf("disabling HEVC: %d %v, want %d", got.AutoSince, err, id4)
	}
	// MaxHeight 0 -> 1080 is off to on too.
	id6 := addFile(t, d, "/m/g.mkv")
	s = got
	s.Video.MaxHeight = 1080
	got, err = Save(ctx, d, s)
	if err != nil || got.AutoSince != id6 {
		t.Fatalf("enabling MaxHeight: %d %v, want %d", got.AutoSince, err, id6)
	}
	// Widening a rule that is on moves it too: a lower cap, another quality
	// (video rule on), another MP3 choice (Lossless on); a higher cap and
	// an unrelated change do not.
	for _, c := range []struct {
		name  string
		mut   func(*Settings)
		moves bool
	}{
		{"cap 1080 to 720", func(s *Settings) { s.Video.MaxHeight = 720 }, true},
		{"cap 720 to 1440", func(s *Settings) { s.Video.MaxHeight = 1440 }, false},
		{"quality", func(s *Settings) { s.Video.Quality = "compact" }, true},
		{"mp3", func(s *Settings) { s.Music.MP3 = "v0" }, true},
		{"keepDays", func(s *Settings) { s.KeepDays = 3 }, false},
	} {
		idN := addFile(t, d, "/m/n-"+c.name+".mkv")
		s = got
		s.Music.Lossless = true
		if c.name == "mp3" {
			// the MP3 choice counts only while its rule is on
			got, _ = Save(ctx, d, s)
		}
		before := got.AutoSince
		s = got
		s.Music.Lossless = true
		c.mut(&s)
		got, err = Save(ctx, d, s)
		if err != nil {
			t.Fatal(err)
		}
		if c.moves && got.AutoSince != idN || !c.moves && got.AutoSince != before {
			t.Fatalf("%s: AutoSince = %d (was %d, newest %d), moves %v", c.name, got.AutoSince, before, idN, c.moves)
		}
	}
	// A quality change with every video rule off does not move it.
	idQ := addFile(t, d, "/m/q.mkv")
	s = got
	s.Video.MaxHeight, s.Video.HEVC, s.Video.Quality = 0, false, "high"
	before := got.AutoSince
	got, err = Save(ctx, d, s)
	if err != nil || got.AutoSince != before || before == idQ {
		t.Fatalf("quality with the video rule off: %d %v", got.AutoSince, err)
	}
}

func TestSaveRejectsInvalidAndStoresNothing(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	s := Defaults()
	s.KeepDays = -1
	if _, err := Save(ctx, d, s); err == nil {
		t.Fatal("invalid settings saved")
	}
	if _, found, _ := db.GetSetting(ctx, d, "optimize"); found {
		t.Error("a row was written")
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]func(*Settings){
		"MaxHeight 900": func(s *Settings) { s.Video.MaxHeight = 900 },
		"Quality x":     func(s *Settings) { s.Video.Quality = "x" },
		"MP3 x":         func(s *Settings) { s.Music.MP3 = "x" },
		"From 25:00": func(s *Settings) {
			s.Schedule = Schedule{Mode: "windows", Windows: []Window{{Days: []int{1}, From: "25:00", To: "06:00"}}}
		},
		"To 6:00": func(s *Settings) {
			s.Schedule = Schedule{Mode: "windows", Windows: []Window{{Days: []int{1}, From: "22:00", To: "6:00"}}}
		},
		"no Days": func(s *Settings) {
			s.Schedule = Schedule{Mode: "windows", Windows: []Window{{From: "22:00", To: "06:00"}}}
		},
		"Day 7": func(s *Settings) {
			s.Schedule = Schedule{Mode: "windows", Windows: []Window{{Days: []int{7}, From: "22:00", To: "06:00"}}}
		},
		"windows, none":    func(s *Settings) { s.Schedule = Schedule{Mode: "windows"} },
		"Mode x":           func(s *Settings) { s.Schedule.Mode = "x" },
		"KeepDays -1":      func(s *Settings) { s.KeepDays = -1 },
		"FreeFloorPct 0":   func(s *Settings) { s.FreeFloorPct = 0 },
		"FreeFloorPct 100": func(s *Settings) { s.FreeFloorPct = 100 },
		"MinSavingPct -1":  func(s *Settings) { s.MinSavingPct = -1 },
		"MinSavingPct 100": func(s *Settings) { s.MinSavingPct = 100 },
	}
	for name, mut := range cases {
		s := Defaults()
		mut(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := Defaults()
	s.KeepDays = 0
	s.Video.MaxHeight = 2160
	s.Video.Quality = "compact"
	s.Music.MP3 = "v0"
	s.Schedule = Schedule{Mode: "windows", Windows: []Window{{Days: []int{0, 6}, From: "00:00", To: "23:59"}}}
	if err := s.Validate(); err != nil {
		t.Errorf("valid settings rejected: %v", err)
	}
}

func TestParamsFor(t *testing.T) {
	s := Defaults()
	s.Video = VideoRule{MaxHeight: 1080, HEVC: true, Quality: "compact"}
	s.Music.MP3 = "v0"
	if p := ParamsFor(s, "video"); p != (Params{Kind: "video", MaxHeight: 1080, HEVC: true, Quality: "compact"}) {
		t.Errorf("video: %+v", p)
	}
	if p := ParamsFor(s, "audio"); p != (Params{Kind: "audio", MP3: "v0"}) {
		t.Errorf("audio: %+v", p)
	}
}

// The windows list is never nil, so the settings read as "windows": [] and
// not null, on a fresh install, after a save that had none, and for a stored
// row written with null by an earlier build.
func TestWindowsNeverNil(t *testing.T) {
	ctx := context.Background()
	d := openDB(t)
	if s := Defaults(); s.Schedule.Windows == nil {
		t.Error("Defaults: windows is nil")
	}
	s, err := Load(ctx, d)
	if err != nil || s.Schedule.Windows == nil {
		t.Fatalf("Load of nothing: %+v %v", s.Schedule, err)
	}
	if err := db.PutJSON(ctx, d, settingsKey, map[string]any{"schedule": map[string]any{"mode": "now", "windows": nil}}); err != nil {
		t.Fatal(err)
	}
	if s, err := Load(ctx, d); err != nil || s.Schedule.Windows == nil {
		t.Fatalf("Load of a stored null: %+v %v", s.Schedule, err)
	}
	in := Defaults()
	in.Schedule.Windows = nil
	saved, err := Save(ctx, d, in)
	if err != nil || saved.Schedule.Windows == nil {
		t.Fatalf("Save of nil windows: %+v %v", saved.Schedule, err)
	}
	if b, _ := json.Marshal(saved.Schedule); !strings.Contains(string(b), `"windows":[]`) {
		t.Errorf("schedule JSON %s", b)
	}
}
