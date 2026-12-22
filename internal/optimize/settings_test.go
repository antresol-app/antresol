package optimize

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/db/dbtest"
	"github.com/antresol-app/antresol/internal/schedule"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := dbtest.Open(filepath.Join(t.TempDir(), "v.db"))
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	cases := map[string]func(*Settings){
		"MaxHeight 900":    func(s *Settings) { s.Video.MaxHeight = 900 },
		"Quality x":        func(s *Settings) { s.Video.Quality = "x" },
		"MP3 x":            func(s *Settings) { s.Music.MP3 = "x" },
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
	if err := s.Validate(); err != nil {
		t.Errorf("valid settings rejected: %v", err)
	}
}

func TestParamsFor(t *testing.T) {
	t.Parallel()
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

// The optimizer has no schedule of its own: whatever is stored or sent, the
// field reads as mode now with an empty list of windows (the web app reads a
// list, never null), and it is not checked.
func TestScheduleIsAlwaysNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openDB(t)
	check := func(what string, s Settings) {
		t.Helper()
		if b, _ := json.Marshal(s.Schedule); string(b) != `{"mode":"now","windows":[]}` {
			t.Errorf("%s: schedule %s", what, b)
		}
	}
	check("Defaults", Defaults())
	s, err := Load(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	check("Load of nothing", s)
	windows := schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{1}, From: "22:00", To: "06:00"}}}
	for what, stored := range map[string]any{
		"stored windows": windows,
		"a stored null":  map[string]any{"mode": "now", "windows": nil},
	} {
		if err := db.PutJSON(ctx, d, settingsKey, map[string]any{"keepDays": 3, "schedule": stored}); err != nil {
			t.Fatal(err)
		}
		s, err = Load(ctx, d)
		if err != nil || s.KeepDays != 3 {
			t.Fatalf("%s: %+v %v", what, s, err)
		}
		check(what, s)
	}
	for what, sent := range map[string]schedule.Schedule{
		"sent windows":    windows,
		"windows, none":   {Mode: "windows"},
		"a broken window": {Mode: "x", Windows: []schedule.Window{{From: "25:00"}}},
		"nothing":         {},
	} {
		in := Defaults()
		in.Schedule = sent
		saved, err := Save(ctx, d, in)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		check(what+", saved", saved)
		raw, _, err := db.GetSetting(ctx, d, settingsKey)
		if err != nil || !strings.Contains(raw, `"schedule":{"mode":"now","windows":[]}`) {
			t.Errorf("%s: stored %s %v", what, raw, err)
		}
	}
}

// «Когда» is the shared window until it is chosen: a row from before the
// setting, and one with a null list, read as that.
func TestWhenDefaultsAndLoad(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openDB(t)
	check := func(what string, s Settings, mode string) {
		t.Helper()
		if s.When.Mode != mode || s.When.Windows == nil || s.AutoLibrary {
			t.Errorf("%s: when %+v, autoLibrary %v", what, s.When, s.AutoLibrary)
		}
		if b, _ := json.Marshal(s.When); !strings.Contains(string(b), `"windows":[`) {
			t.Errorf("%s: %s: the windows are a list", what, b)
		}
	}
	check("defaults", Defaults(), WhenInherit)
	s, err := Load(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	check("nothing stored", s, WhenInherit)
	for what, stored := range map[string]any{
		"a row from before": map[string]any{"keepDays": 3},
		"a null list":       map[string]any{"keepDays": 3, "when": map[string]any{"mode": "now", "windows": nil}},
	} {
		if err := db.PutJSON(ctx, d, settingsKey, stored); err != nil {
			t.Fatal(err)
		}
		s, err = Load(ctx, d)
		if err != nil || s.KeepDays != 3 {
			t.Fatalf("%s: %+v %v", what, s, err)
		}
		mode := WhenInherit
		if what == "a null list" {
			mode = WhenNow
		}
		check(what, s, mode)
	}
}

func TestWhenValidates(t *testing.T) {
	t.Parallel()
	win := []schedule.Window{{Days: []int{1, 2}, From: "22:00", To: "06:00"}}
	for what, w := range map[string]When{
		"inherit":                       {Mode: WhenInherit, Windows: []schedule.Window{}},
		"now":                           {Mode: WhenNow},
		"windows":                       {Mode: WhenWindows, Windows: win},
		"windows kept while not in use": {Mode: WhenNow, Windows: win},
	} {
		if err := w.Validate(); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	for what, w := range map[string]When{
		"no mode":              {},
		"an unknown mode":      {Mode: "always"},
		"windows with none":    {Mode: WhenWindows},
		"a window with no day": {Mode: WhenWindows, Windows: []schedule.Window{{From: "22:00", To: "06:00"}}},
		"a broken time":        {Mode: WhenNow, Windows: []schedule.Window{{Days: []int{1}, From: "25:00", To: "06:00"}}},
	} {
		if err := w.Validate(); err == nil {
			t.Errorf("%s: accepted", what)
		}
		s := Defaults()
		s.When = w
		if _, err := Save(context.Background(), openDB(t), s); err == nil {
			t.Errorf("%s: saved", what)
		}
	}
}

// The window the optimizer's old work waits for.
func TestWhenWindow(t *testing.T) {
	t.Parallel()
	shared := schedule.Schedule{Mode: "windows", Windows: []schedule.Window{{Days: []int{0}, From: "01:00", To: "05:00"}}}
	own := []schedule.Window{{Days: []int{1}, From: "22:00", To: "06:00"}}
	if got := (When{Mode: WhenInherit, Windows: own}).Window(shared); got.Mode != "windows" || got.Windows[0].From != "01:00" {
		t.Errorf("inherit: %+v", got)
	}
	if (When{Mode: WhenInherit}).Own() != nil {
		t.Error("inherit has no window of its own")
	}
	if got := (When{Mode: WhenNow, Windows: own}).Window(shared); got.Mode != "now" || got.Windows == nil {
		t.Errorf("now: %+v", got)
	}
	if got := (When{Mode: WhenWindows, Windows: own}).Window(shared); got.Mode != "windows" || got.Windows[0].From != "22:00" {
		t.Errorf("windows: %+v", got)
	}
}

func TestSaveKeepsWhatWhenWasChosen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openDB(t)
	s := Defaults()
	s.AutoLibrary = true
	s.When = When{Mode: WhenWindows, Windows: []schedule.Window{{Days: []int{6, 0}, From: "01:00", To: "07:00"}}}
	if _, err := Save(ctx, d, s); err != nil {
		t.Fatal(err)
	}
	got, err := Load(ctx, d)
	if err != nil || !got.AutoLibrary || got.When.Mode != WhenWindows || len(got.When.Windows) != 1 || got.When.Windows[0].To != "07:00" {
		t.Errorf("%+v %v", got, err)
	}
}

// A film judged too long for the windows of that time is looked at again when
// «Когда» changes, and left alone while it does not.
func TestSaveForgetsFilmsTooLongForTheWindowsWhenTheyChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openDB(t)
	st := Defaults()
	st.Video.HEVC = true
	st.When = When{Mode: WhenWindows, Windows: []schedule.Window{{Days: []int{0, 1, 2, 3, 4, 5, 6}, From: "01:00", To: "01:10"}}}
	if _, err := Save(ctx, d, st); err != nil {
		t.Fatal(err)
	}
	s := Store{DB: d}
	long, other := addFile(t, d, "/m/long.mkv"), addFile(t, d, "/m/other.mkv")
	if err := s.Skip(ctx, long, "stamp", reasonTooShort); err != nil {
		t.Fatal(err)
	}
	if err := s.Skip(ctx, other, "stamp", "failed"); err != nil {
		t.Fatal(err)
	}
	reasons := func() map[int64]string {
		r, err := s.SkipReasons(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// another setting: the verdict stands
	st.Auto = true
	if _, err := Save(ctx, d, st); err != nil {
		t.Fatal(err)
	}
	if r := reasons(); r[long] != reasonTooShort || r[other] != "failed" {
		t.Fatalf("an unrelated change: %v", r)
	}
	// another mode: the long film comes back, a failure does not
	st.When = When{Mode: WhenNow, Windows: []schedule.Window{}}
	if _, err := Save(ctx, d, st); err != nil {
		t.Fatal(err)
	}
	if r := reasons(); r[long] != "" || r[other] != "failed" {
		t.Fatalf("after the mode changed: %v", r)
	}
}

// The audio rule: off by default with every track kept; switched on, or its
// track choice changed while on, it moves the watermark like any rule; a
// choice the worker does not know is refused.
func TestAudioRuleSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openDB(t)
	addFile(t, d, "/m/a.mkv")
	s := Defaults()
	if s.Audio != (AudioRule{Tracks: TracksAll}) {
		t.Fatalf("default %+v", s.Audio)
	}
	s.Audio.Tracks = "some"
	if err := s.Validate(); err == nil {
		t.Fatal("tracks some accepted")
	}
	s.Audio = AudioRule{Slim: true, Tracks: TracksAll}
	got, err := Save(ctx, d, s)
	if err != nil || got.AutoSince != 1 || !got.AnyRule() || !ruleOn(got, "video") || ruleOn(got, "audio") {
		t.Fatalf("on: %+v %v", got, err)
	}
	id2 := addFile(t, d, "/m/b.mkv")
	got.Audio.Tracks = TracksRuOrig
	if got, err = Save(ctx, d, got); err != nil || got.AutoSince != id2 {
		t.Fatalf("tracks changed: %d %v, want %d", got.AutoSince, err, id2)
	}
	if p := ParamsFor(got, "video"); p != (Params{Kind: "video", Quality: "balanced", SlimAudio: true, AudioTracks: TracksRuOrig}) {
		t.Fatalf("params %+v", p)
	}
	// a row from before the rule reads as off, with every track kept
	if _, err := d.Exec(`UPDATE settings SET value=json_remove(value, '$.audio') WHERE key='optimize'`); err != nil {
		t.Fatal(err)
	}
	if l, err := Load(ctx, d); err != nil || l.Audio != (AudioRule{Tracks: TracksAll}) {
		t.Fatalf("old row: %+v %v", l.Audio, err)
	}
}
