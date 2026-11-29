// Package optimize re-encodes library files smaller: a video to HEVC and/or
// a lower height, lossless music to MP3. The original is kept aside for a
// while and deleted only by the purge.
package optimize

import (
	"context"
	"database/sql"
	"fmt"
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

// Settings are the optimizer's settings, stored as one JSON settings row.
type Settings struct {
	Video VideoRule `json:"video"`
	Music MusicRule `json:"music"`
	// Auto: the worker takes files added after AutoSince by itself, without
	// anyone asking for them.
	Auto bool `json:"auto"`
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
	// Deprecated: the shared window replaced it (heavy.LoadWindow). It stays
	// in the API and is always mode now with no windows.
	Schedule schedule.Schedule `json:"schedule"`
}

// Params are the encoding parameters of one job: a copy of the rule that was
// current when it was made, so a later change of the settings leaves it as
// it was. Kind is video or audio; the fields of the other kind stay zero.
type Params struct {
	Kind      string `json:"kind"` // video|audio
	MaxHeight int    `json:"maxHeight"`
	HEVC      bool   `json:"hevc"`
	Quality   string `json:"quality"`
	MP3       string `json:"mp3"`
}

// ParamsFor copies the video rule (kind "video") or the MP3 choice of the
// music rule (kind "audio") out of s.
func ParamsFor(s Settings, kind string) Params {
	if kind == "audio" {
		return Params{Kind: "audio", MP3: s.Music.MP3}
	}
	return Params{Kind: "video", MaxHeight: s.Video.MaxHeight, HEVC: s.Video.HEVC, Quality: s.Video.Quality}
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
		MinSavingPct: 15,
		KeepDays:     7,
		FreeFloorPct: 10,
		Schedule:     noSchedule(),
	}
}

// AnyRule reports whether some rule is on.
func (s Settings) AnyRule() bool {
	return s.Video.MaxHeight > 0 || s.Video.HEVC || s.Music.Lossless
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
	if s.MinSavingPct < 0 || s.MinSavingPct > 99 {
		return fmt.Errorf("minSavingPct %d is outside 0..99", s.MinSavingPct)
	}
	if s.KeepDays < 0 || s.KeepDays > 365 {
		return fmt.Errorf("keepDays %d is outside 0..365", s.KeepDays)
	}
	if s.FreeFloorPct < 1 || s.FreeFloorPct > 90 {
		return fmt.Errorf("freeFloorPct %d is outside 1..90", s.FreeFloorPct)
	}
	return nil
}

// Load reads the settings; Defaults when none were saved. A stored row that
// lacks a field keeps the default of it.
func Load(ctx context.Context, q db.Querier) (Settings, error) {
	s := Defaults()
	if _, err := db.GetJSON(ctx, q, settingsKey, &s); err != nil {
		return Defaults(), err
	}
	s.Schedule = noSchedule()
	return s, nil
}

// Save validates s and stores it. AutoSince is never taken from s: it stays
// what is stored, and moves to the newest file id whenever a rule or Auto
// goes from off to on or is widened (a lower height cap, another quality
// or MP3 choice while its rule is on: more of the existing files become
// eligible), so that auto mode takes only the files added after
// the switch and never the library that was already there (that is the job
// of the full pass, on command). The stored settings come back.
func Save(ctx context.Context, conn *sql.DB, s Settings) (Settings, error) {
	if err := s.Validate(); err != nil {
		return Settings{}, err
	}
	s.Schedule = noSchedule()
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
		(s.Auto && !prev.Auto)
	if switched {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM files`).Scan(&s.AutoSince); err != nil {
			return Settings{}, err
		}
	}
	if err := db.PutJSON(ctx, tx, settingsKey, s); err != nil {
		return Settings{}, err
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, err
	}
	return s, nil
}
