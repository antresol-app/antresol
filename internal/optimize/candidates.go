package optimize

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/media"
)

// Scope says which files a request is about. Library is every file; FileIDs
// and ItemIDs name some (an item stands for the files of itself and of all
// the items below it: a series for its episodes, an album for its tracks).
// Auto marks the scope of the auto mode: it keeps the files added after the
// watermark AutoSince only (a watermark of 0 is a library that was empty
// when the rule went on, so every file is after it). Without Auto the
// watermark is not looked at. Manual marks a pick somebody made by hand: the
// files it names are offered even if they were judged and left alone before
// ("tried"), since a person asking again means to have another look.
type Scope struct {
	Library   bool    `json:"library"`
	FileIDs   []int64 `json:"fileIds"`
	ItemIDs   []int64 `json:"itemIds"`
	Auto      bool    `json:"-"`
	AutoSince int64   `json:"-"`
	Manual    bool    `json:"-"`
	// Untouched leaves out every file that has, or ever had, a job reverted,
	// cancelled or failed, whatever parameters the job had (the "tried" rule
	// only knows the parameters it was judged under). The automatic library
	// pass asks for it.
	Untouched bool `json:"-"`
}

// Candidate is a library file the optimizer may take. Probe is the cached
// one (a row written before the optimizer lacks the stream index and the
// Dolby Vision flag: the worker probes again before it encodes). Size and
// MTime are the file's on disk, the same the skip stamp is made of.
type Candidate struct {
	FileID   int64
	Path     string
	Title    string
	Kind     string // video|audio
	Size     int64
	MTime    time.Time
	Probe    media.ProbeResult
	CueSplit bool
	// OrigLang is the title's original language (the movie's, or the
	// series' of an episode; ISO 639-1), "" when the metadata do not say.
	OrigLang string
	// Stored is the size the library's last scan saw: what a file is
	// counted with when the disk was not looked at for it (Size 0).
	Stored int64
}

// Skipped counts the files that were left out, by reason (the codes of
// skipReasons).
type Skipped map[string]int

// The reasons a file is left out, in the order they are looked for. They are
// safety rules, not judgements of worth (Decide does that): a file somebody
// else owns must never be touched, and an optimizer that only looks at it
// is a cheap way to be sure of that.
const (
	skipAddon     = "addon"            // an addon brought the file in and keeps a reference
	skipHeld      = "held"             // an addon holds the path
	skipMissing   = "missing"          // gone from the library or from the disk
	skipHardlink  = "hardlink"         // another name links the file: a copy would double the space
	skipTransport = "transport_stream" // the Repacker turns it into Matroska first
	skipRepack    = "repack_pending"   // a Repacker original still lies beside it
	skipTried     = "tried"            // judged before and neither file nor rule changed since; for the automatic pass also: a job of it was reverted, cancelled or failed
)

// repackOriginalsKey and repackOriginalSuffix are the Repacker's (internal/
// library/repack.go): its settings map of kept originals, and the end of
// their names (".<name>.vault-original").
const (
	repackOriginalsKey   = "repack_originals"
	repackOriginalSuffix = ".vault-original"
)

var transportExt = map[string]bool{".ts": true, ".m2ts": true, ".mts": true}

// Checker finds the files the optimizer may take. Held says whether a core
// addon hold covers the path (nil: none does).
type Checker struct {
	DB   *sql.DB
	Held func(path string) bool
}

// row is a file as the database has it, with what the rules ask of it.
type row struct {
	id       int64
	path     string
	title    string
	kind     string
	probe    string
	missing  bool
	addon    bool
	cueSplit bool
	origLang string
	size     int64
}

// fileSelect reads the files the optimizer may consider at all: those of a
// movie or an episode (video) and those a track stands on (audio). The
// books, comics and the like never are.
const fileSelect = `SELECT f.id, f.path, i.title, COALESCE(f.probe_json, ''),
	CASE WHEN EXISTS(SELECT 1 FROM tracks t WHERE t.file_id = f.id) THEN 'audio' ELSE 'video' END,
	f.missing_since IS NOT NULL,
	EXISTS(SELECT 1 FROM addon_file_refs r WHERE r.file_id = f.id),
	EXISTS(SELECT 1 FROM tracks t WHERE t.file_id = f.id AND t.start_ms > 0),
	COALESCE(NULLIF(json_extract(i.meta_json, '$.orig_lang'), ''),
		(SELECT COALESCE(NULLIF(json_extract(p.meta_json, '$.orig_lang'), ''),
			(SELECT json_extract(g.meta_json, '$.orig_lang') FROM items g WHERE g.id = p.parent_id))
		FROM items p WHERE p.id = i.parent_id), ''),
	COALESCE(f.size, 0)
FROM files f JOIN items i ON i.id = f.item_id
WHERE (i.kind IN ('movie', 'episode') OR EXISTS(SELECT 1 FROM tracks t WHERE t.file_id = f.id))`

func (c Checker) rows(ctx context.Context, where string, args ...any) ([]row, error) {
	rs, err := c.DB.QueryContext(ctx, fileSelect+where+` ORDER BY f.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		if err := rs.Scan(&r.id, &r.path, &r.title, &r.probe, &r.kind, &r.missing, &r.addon, &r.cueSplit, &r.origLang, &r.size); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

func jsonIDs(ids []int64) string {
	if ids == nil {
		ids = []int64{}
	}
	b, _ := json.Marshal(ids)
	return string(b)
}

// Left is a file the safety rules leave out of the optimizer's reach, with
// the first rule that did (the codes of skipReasons, or skipTried). Candidate
// is what could be read of it: the probe when the database has one, the size
// when the disk was looked at (a file the database already objects to is not
// looked at: a pass never touches the disk for it).
type Left struct {
	Candidate
	Reason string
}

// Candidates returns the files of the scope the optimizer may take, and
// counts the ones it must leave alone by reason. p gives the parameters a
// file of the kind would be encoded with: a file judged and skipped before
// under the same parameters (its stamp is unchanged) is not offered again.
func (c Checker) Candidates(ctx context.Context, sc Scope, p func(kind string) Params) ([]Candidate, Skipped, error) {
	out, left, err := c.Judged(ctx, sc, p)
	if err != nil {
		return nil, nil, err
	}
	skipped := Skipped{}
	for _, l := range left {
		skipped[l.Reason]++
	}
	return out, skipped, nil
}

// Judged is Candidates with the left-out files themselves, not only their
// counts: what a list of them (and the reason of each) is made of.
func (c Checker) Judged(ctx context.Context, sc Scope, p func(kind string) Params) ([]Candidate, []Left, error) {
	where, args := scopeWhere(sc)
	if where == "" {
		return nil, nil, nil
	}
	// a file the library forgot (deleted in the app, or gone at a scan) is
	// no file of it any more: it is neither offered nor listed as left out
	rows, err := c.rows(ctx, where+` AND f.missing_since IS NULL`, args...)
	if err != nil {
		return nil, nil, err
	}
	originals, err := c.repackOriginals(ctx)
	if err != nil {
		return nil, nil, err
	}
	tried, err := Store{DB: c.DB}.Skipped(ctx)
	if err != nil {
		return nil, nil, err
	}
	var undone map[int64]bool
	if sc.Untouched && !sc.Manual {
		if undone, err = (Store{DB: c.DB}).UndoneFiles(ctx); err != nil {
			return nil, nil, err
		}
	}
	var out []Candidate
	var left []Left
	for _, r := range rows {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		cand, reason := c.judge(r, originals)
		if reason == "" && undone[r.id] {
			reason = skipTried
		}
		if reason == "" && !sc.Manual && tried[r.id] == Stamp(cand.Size, cand.MTime, p(cand.Kind)) {
			reason = skipTried
		}
		if reason != "" {
			left = append(left, Left{Candidate: cand, Reason: reason})
			continue
		}
		out = append(out, cand)
	}
	return out, left, nil
}

// scopeWhere is the condition that picks the scope's files; "" when the
// scope names nothing.
func scopeWhere(sc Scope) (string, []any) {
	var where string
	var args []any
	if !sc.Library {
		if len(sc.FileIDs) == 0 && len(sc.ItemIDs) == 0 {
			return "", nil
		}
		// ids go in as one JSON array: a pass may name thousands, more than
		// SQLite takes as parameters
		where = ` AND (f.id IN (SELECT value FROM json_each(?))
			OR f.item_id IN (WITH RECURSIVE d(id) AS (SELECT value FROM json_each(?)
				UNION SELECT c.id FROM items c JOIN d ON c.parent_id = d.id) SELECT id FROM d)
			OR f.id IN (SELECT t.file_id FROM tracks t WHERE t.item_id IN
				(WITH RECURSIVE d(id) AS (SELECT value FROM json_each(?)
				UNION SELECT c.id FROM items c JOIN d ON c.parent_id = d.id) SELECT id FROM d)))`
		items := jsonIDs(sc.ItemIDs)
		args = append(args, jsonIDs(sc.FileIDs), items, items)
	}
	if sc.Auto {
		where += ` AND f.id > ?`
		args = append(args, sc.AutoSince)
	}
	if where == "" {
		where = " " // the whole library: a non-empty condition tells "something to read"
	}
	return where, args
}

// Check looks at the file once more, as the database and the disk have it
// now: the worker asks before it encodes and again before it swaps, because
// an addon may have bound the file, a download started or a Repacker
// original appeared since the job was queued. reason "" says the file is
// still eligible. A file the library no longer has is "missing". The
// "tried" rule is left out: it belongs to what is offered, not to what is
// already queued.
func (c Checker) Check(ctx context.Context, fileID int64) (Candidate, string, error) {
	rows, err := c.rows(ctx, ` AND f.id = ?`, fileID)
	if err != nil {
		return Candidate{}, "", err
	}
	if len(rows) == 0 {
		return Candidate{}, skipMissing, nil
	}
	originals, err := c.repackOriginals(ctx)
	if err != nil {
		return Candidate{}, "", err
	}
	cand, reason := c.judge(rows[0], originals)
	return cand, reason, nil
}

// judge applies the rules to a file, cheapest first (the disk is looked at
// only when the database has no objection), and returns the candidate it
// makes of it together with the first reason it is not one.
func (c Checker) judge(r row, originals map[string]string) (Candidate, string) {
	cand := Candidate{FileID: r.id, Path: r.path, Title: r.title, Kind: r.kind, CueSplit: r.cueSplit, OrigLang: r.origLang, Stored: r.size}
	if r.probe != "" {
		// an unreadable probe is as good as none: Decide turns it down
		_ = json.Unmarshal([]byte(r.probe), &cand.Probe)
	}
	switch {
	case r.addon:
		return cand, skipAddon
	case c.Held != nil && c.Held(r.path):
		return cand, skipHeld
	case r.missing:
		return cand, skipMissing
	}
	fi, err := os.Stat(r.path)
	if err != nil || !fi.Mode().IsRegular() {
		return cand, skipMissing
	}
	cand.Size, cand.MTime = fi.Size(), fi.ModTime()
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && uint64(st.Nlink) > 1 {
		return cand, skipHardlink
	}
	if transportExt[strings.ToLower(filepath.Ext(r.path))] {
		return cand, skipTransport
	}
	if repackPending(r.path, originals) {
		return cand, skipRepack
	}
	return cand, ""
}

// repackOriginals loads the Repacker's map of the originals it still keeps
// (their paths are the keys).
func (c Checker) repackOriginals(ctx context.Context) (map[string]string, error) {
	m := map[string]string{}
	if _, err := db.GetJSON(ctx, c.DB, repackOriginalsKey, &m); err != nil {
		return nil, fmt.Errorf("optimize: %w", err)
	}
	return m, nil
}

// repackPending says whether a kept Repacker original lies beside the file.
// The original of a.ts is ".a.ts.vault-original" while the file that took
// its place is a.mkv, so besides the file's own name the original is
// matched by the name without its extension, with a transport stream's one
// in its place. Until the Repacker's purge removes it, the folder holds
// the only copy of the source: the optimizer leaves the pair alone.
func repackPending(path string, originals map[string]string) bool {
	if len(originals) == 0 {
		return false
	}
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	stem := "." + strings.TrimSuffix(base, filepath.Ext(base)) + "."
	for orig := range originals {
		if filepath.Dir(orig) != dir {
			continue
		}
		name := filepath.Base(orig)
		if name == "."+base+repackOriginalSuffix {
			return true
		}
		if src, ok := strings.CutSuffix(name, repackOriginalSuffix); ok && strings.HasPrefix(src, stem) &&
			transportExt["."+strings.ToLower(src[len(stem):])] {
			return true
		}
	}
	return false
}
