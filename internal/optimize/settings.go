// Package optimize re-encodes library files smaller: a video to HEVC and/or
// a lower height, lossless music to MP3. The original is kept aside for a
// while and deleted only by the purge.
package optimize

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/schedule"
)

// settingsKey is the settings row that holds Settings.
const settingsKey = "optimize"

// VideoRule: what to do with videos. MaxHeight 0 means no height limit;
// HEVC re-encodes to HEVC. Both off is no rule for videos.
type VideoRule struct {
	MaxHeight int    `json:"maxHeight"` // 0|720|1080|1440|2160
	HEVC      bool   `json:"hevc"`
	Quality   string `json:"quality"` // high|balanced|compact
}

// MusicRule: what to do with music. Lossless turns lossless files into MP3
// of the chosen kind.
type MusicRule struct {
	Lossless bool   `json:"lossless"`
	MP3      string `json:"mp3"` // 320|v0|256
}

// The choices of AudioRule.Tracks.
const (
	// TracksAll keeps every audio track.
	TracksAll = "all"
	// TracksRuOrig keeps one Russian track and one in the title's original
	// language (and the original the cleaned voice-over needs), and drops
	// the rest, commentaries among them.
	TracksRuOrig = "ru_orig"
)

// AudioRule: what to do with the sound of videos. Slim re-encodes the heavy
// audio tracks (lossless, DTS at full rate) to E-AC-3; Tracks says which
// tracks the file keeps.
type AudioRule struct {
	Slim   bool   `json:"slim"`
	Tracks string `json:"tracks"` // all|ru_orig
}

// When the library's compression runs.
const (
	// WhenInherit: in the shared window of the heavy tasks.
	WhenInherit = "inherit"
	// WhenNow: any time nobody watches.
	WhenNow = "now"
	// WhenWindows: in the optimizer's own weekly windows.
	WhenWindows = "windows"
)

// When says when the optimizer's old work, the library's files that are not
// new and were not asked for, may run: in the shared window of the heavy
// tasks (the default), any time nobody watches, or in windows of its own.
// Nobody may be watching in any of them, and what a person asks for by hand
// is not held to it. Windows are kept while another mode is chosen, for the
// return to them; they are never nil (the web app reads a list).
type When struct {
	Mode    string            `json:"mode"` // inherit|now|windows
	Windows []schedule.Window `json:"windows"`
}

// Validate checks the mode and the windows (a mode windows needs one).
func (w When) Validate() error {
	switch w.Mode {
	case WhenInherit, WhenNow:
		return schedule.Schedule{Mode: "now", Windows: w.Windows}.Validate()
	case WhenWindows:
		return schedule.Schedule{Mode: "windows", Windows: w.Windows}.Validate()
	}
	return fmt.Errorf("when: mode %q is not inherit, now or windows", w.Mode)
}

// Window is the window the optimizer's old work waits for: the shared one
// (what shared says) unless the settings name another.
func (w When) Window(shared schedule.Schedule) schedule.Schedule {
	if own := w.Own(); own != nil {
		return *own
	}
	return shared
}

// Own is the optimizer's own window, nil when the shared one is its.
func (w When) Own() *schedule.Schedule {
	switch w.Mode {
	case WhenNow:
		return &schedule.Schedule{Mode: "now", Windows: []schedule.Window{}}
	case WhenWindows:
		return &schedule.Schedule{Mode: "windows", Windows: slices.Clone(w.Windows)}
	}
	return nil
}

// The paces of the compression (Settings.Pace): how much of the server one
// pass may take at once.
const (
	// PaceBackground: one file at a time, its probe windows one after another
	// (the behaviour before the setting).
	PaceBackground = "background"
	// PaceNormal: one file at a time, the probe windows of a round, the two
	// reads of the file that pick them and the check's window measurements
	// side by side (windowPar).
	PaceNormal = "normal"
	// PaceFast: PaceNormal, and Parallel files at once.
	PaceFast = "fast"
)

// The bounds of Settings.Parallel.
const (
	MinParallel     = 2
	MaxParallel     = 4
	DefaultParallel = 2
)

// Settings are the optimizer's settings, stored as one JSON settings row.
type Settings struct {
	Video VideoRule `json:"video"`
	Music MusicRule `json:"music"`
	// Audio: «Сжимать тяжёлый звук» of videos.
	Audio AudioRule `json:"audio"`
	// Auto: the worker takes files added after AutoSince by itself, without
	// anyone asking for them.
	Auto bool `json:"auto"`
	// AutoLibrary: the optimizer queues the library's suggestions itself, the
	// files a full pass («Проверить медиатеку») would queue, and checks the
	// library again at most once a day (AutoLibrary). A file already queued,
	// reverted, cancelled or failed is not queued again.
	AutoLibrary bool `json:"autoLibrary"`
	// When says when the library's work runs.
	When When `json:"when"`
	// AutoSince is a files.id watermark, set by Save and never by a client:
	// auto mode takes only files with a greater id.
	AutoSince int64 `json:"autoSince"`
	// MinSavingPct: a file is worth re-encoding when the estimate saves at
	// least this share of its size.
	MinSavingPct int `json:"minSavingPct"`
	// KeepDays: how long the original is kept after the swap; 0 deletes it
	// right away.
	KeepDays int `json:"keepDays"`
	// FreeFloorPct: the free space, as a share of the media filesystem, that
	// the encode must leave.
	FreeFloorPct int `json:"freeFloorPct"`
	// Pace is how hard the compression works: background|normal|fast; ""
	// (a row from before the setting) is normal.
	Pace string `json:"pace"`
	// Parallel is how many files PaceFast works on at once, MinParallel..
	// MaxParallel (clamped when read and saved); kept while another pace is
	// chosen.
	Parallel int `json:"parallel"`
	// Deprecated: the shared window replaced it (heavy.LoadWindow). It stays
	// in the API and is always mode now with no windows.
	Schedule schedule.Schedule `json:"schedule"`
}

// Params are the encoding parameters of one job: a copy of the rule that was
// current when it was made, so a later change of the settings leaves it as
// it was. Kind is video or audio; the fields of the other kind stay zero.
// SlimAudio and AudioTracks are a video's audio rule; they are left out of
// the JSON while off (all tracks), so the stamps of the jobs and skips made
// before the rule stay what they were.
type Params struct {
	Kind        string `json:"kind"` // video|audio
	MaxHeight   int    `json:"maxHeight"`
	HEVC        bool   `json:"hevc"`
	Quality     string `json:"quality"`
	MP3         string `json:"mp3"`
	SlimAudio   bool   `json:"slimAudio,omitempty"`
	AudioTracks string `json:"audioTracks,omitempty"` // ""|ru_orig
}

// ParamsFor copies the video and audio rules (kind "video") or the MP3
// choice of the music rule (kind "audio") out of s.
func ParamsFor(s Settings, kind string) Params {
	if kind == "audio" {
		return Params{Kind: "audio", MP3: s.Music.MP3}
	}
	p := Params{Kind: "video", MaxHeight: s.Video.MaxHeight, HEVC: s.Video.HEVC, Quality: s.Video.Quality}
	return p.WithAudio(s.Audio)
}

// WithAudio is p with the audio rule r (a video's params only): nothing
// when it is off, the track choice only when it is not «all».
func (p Params) WithAudio(r AudioRule) Params {
	p.SlimAudio, p.AudioTracks = false, ""
	if p.Kind != "video" || !r.Slim {
		return p
	}
	p.SlimAudio = true
	if r.Tracks == TracksRuOrig {
		p.AudioTracks = TracksRuOrig
	}
	return p
}

// noSchedule is what the deprecated Schedule always holds. The windows are
// an empty list, not nil: the web app reads a list, and JSON writes a nil
// slice as null.
func noSchedule() schedule.Schedule {
	return schedule.Schedule{Mode: "now", Windows: []schedule.Window{}}
}

// Defaults are the settings of an installation that never saved any: every
// rule is off, so nothing is ever re-encoded until someone asks for it.
func Defaults() Settings {
	return Settings{
		Video:        VideoRule{Quality: "balanced"},
		Music:        MusicRule{MP3: "320"},
		Audio:        AudioRule{Tracks: TracksAll},
		MinSavingPct: 15,
		KeepDays:     7,
		FreeFloorPct: 10,
		When:         When{Mode: WhenInherit, Windows: []schedule.Window{}},
		Pace:         PaceNormal,
		Parallel:     DefaultParallel,
		Schedule:     noSchedule(),
	}
}

// normalize gives an empty pace its default (normal) and clamps Parallel
// to MinParallel..MaxParallel (0, a row from before the setting: the
// default).
func (s *Settings) normalize() {
	if s.Pace == "" {
		s.Pace = PaceNormal
	}
	if s.Parallel == 0 {
		s.Parallel = DefaultParallel
	}
	s.Parallel = max(MinParallel, min(s.Parallel, MaxParallel))
}

// Files is how many files the worker works on at once: Parallel at the
// fast pace, else one.
func (s Settings) Files() int {
	if s.Pace == PaceFast {
		return max(MinParallel, min(s.Parallel, MaxParallel))
	}
	return 1
}

// AnyRule reports whether some rule is on.
func (s Settings) AnyRule() bool {
	return s.Video.MaxHeight > 0 || s.Video.HEVC || s.Music.Lossless || s.Audio.Slim
}

// Validate checks every field against what the worker understands (the
// deprecated Schedule is not looked at).
func (s Settings) Validate() error {
	if !slices.Contains([]int{0, 720, 1080, 1440, 2160}, s.Video.MaxHeight) {
		return fmt.Errorf("video: maxHeight %d is not 0, 720, 1080, 1440 or 2160", s.Video.MaxHeight)
	}
	if !slices.Contains([]string{"high", "balanced", "compact"}, s.Video.Quality) {
		return fmt.Errorf("video: quality %q is not high, balanced or compact", s.Video.Quality)
	}
	if !slices.Contains([]string{"320", "v0", "256"}, s.Music.MP3) {
		return fmt.Errorf("music: mp3 %q is not 320, v0 or 256", s.Music.MP3)
	}
	if !slices.Contains([]string{TracksAll, TracksRuOrig}, s.Audio.Tracks) {
		return fmt.Errorf("audio: tracks %q is not all or ru_orig", s.Audio.Tracks)
	}
	if s.MinSavingPct < 0 || s.MinSavingPct > 99 {
		return fmt.Errorf("minSavingPct %d is outside 0..99", s.MinSavingPct)
	}
	if s.KeepDays < 0 || s.KeepDays > 365 {
		return fmt.Errorf("keepDays %d is outside 0..365", s.KeepDays)
	}
	if s.FreeFloorPct < 1 || s.FreeFloorPct > 90 {
		return fmt.Errorf("freeFloorPct %d is outside 1..90", s.FreeFloorPct)
	}
	if !slices.Contains([]string{"", PaceBackground, PaceNormal, PaceFast}, s.Pace) {
		return fmt.Errorf("pace %q is not background, normal or fast", s.Pace)
	}
	if s.Parallel != 0 && (s.Parallel < MinParallel || s.Parallel > MaxParallel) {
		return fmt.Errorf("parallel %d is outside %d..%d", s.Parallel, MinParallel, MaxParallel)
	}
	return s.When.Validate()
}

// Load reads the settings; Defaults when none were saved. A stored row that
// lacks a field keeps the default of it.
func Load(ctx context.Context, q db.Querier) (Settings, error) {
	s := Defaults()
	if _, err := db.GetJSON(ctx, q, settingsKey, &s); err != nil {
		return Defaults(), err
	}
	s.Schedule = noSchedule()
	// a row from before the setting, or a null list, has the default's
	if s.When.Mode == "" {
		s.When.Mode = WhenInherit
	}
	if s.Audio.Tracks == "" {
		s.Audio.Tracks = TracksAll
	}
	if s.When.Windows == nil {
		s.When.Windows = []schedule.Window{}
	}
	s.normalize()
	return s, nil
}

// Save validates s and stores it. AutoSince is never taken from s: it stays
// what is stored, and moves to the newest file id whenever a rule or Auto
// goes from off to on or is widened (a lower height cap, another quality,
// MP3 or track choice while its rule is on: more of the existing files become
// eligible), so that auto mode takes only the files added after
// the switch and never the library that was already there (that is the job
// of the full pass, on command). The stored settings come back.
func Save(ctx context.Context, conn *sql.DB, s Settings) (Settings, error) {
	if err := s.Validate(); err != nil {
		return Settings{}, err
	}
	s.Schedule = noSchedule()
	if s.When.Windows == nil {
		s.When.Windows = []schedule.Window{}
	}
	s.normalize()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return Settings{}, err
	}
	defer tx.Rollback()
	prev, err := Load(ctx, tx)
	if err != nil {
		return Settings{}, err
	}
	s.AutoSince = prev.AutoSince
	switched := (s.Video.MaxHeight > 0 && (prev.Video.MaxHeight == 0 || s.Video.MaxHeight < prev.Video.MaxHeight)) ||
		(s.Video.HEVC && !prev.Video.HEVC) ||
		(s.Video.MaxHeight > 0 || s.Video.HEVC) && s.Video.Quality != prev.Video.Quality ||
		(s.Music.Lossless && (!prev.Music.Lossless || s.Music.MP3 != prev.Music.MP3)) ||
		(s.Audio.Slim && (!prev.Audio.Slim || s.Audio.Tracks != prev.Audio.Tracks)) ||
		(s.Auto && !prev.Auto)
	if switched {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM files`).Scan(&s.AutoSince); err != nil {
			return Settings{}, err
		}
	}
	if err := db.PutJSON(ctx, tx, settingsKey, s); err != nil {
		return Settings{}, err
	}
	// switched on, the library is looked at again at once, not a day after the
	// last look
	if s.AutoLibrary && !prev.AutoLibrary {
		if err := db.DeleteSetting(ctx, tx, libraryCheckKey); err != nil {
			return Settings{}, err
		}
	}
	// a film judged too long for the windows was judged by the windows of
	// that time: with others it may fit, so it is looked at again
	if !reflect.DeepEqual(s.When, prev.When) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM optimize_skip WHERE reason = ?`, reasonTooShort); err != nil {
			return Settings{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, err
	}
	return s, nil
}
