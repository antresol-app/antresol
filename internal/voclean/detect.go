package voclean

// Languages told by listening (the local language model): for the files that
// wait for one (language.go), each track that says none is heard in a few
// excerpts from different places, and what the model is sure of is stored as
// a 'detected' statement (internal/audiolang), under any manual one. It is a
// job of the queue like a cleaning, a cheap one, and a file it helps is due
// at the pass's next read of the queue. A file is heard once while it is
// unchanged (audio_lang_heard).

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"time"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/audioml"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/media"
)

const (
	excerptMs = 30_000
	// excerpts: heard per track at a time, the silent places skipped;
	// excerptsNeeded: the answers (excerpts with speech) looked for.
	excerpts, excerptsNeeded = 5, 3
	// excerptSkipMs: the start (logos, the opening music) is passed over,
	// unless the file is short.
	excerptSkipMs = 180_000
	// excerptQuiet: an excerpt of a lower RMS is silence (−46 dBFS).
	excerptQuiet = 5e-3
	// excerptLimit: ffmpeg's running time for one excerpt.
	excerptLimit = 5 * time.Minute
)

// excerptAt: where excerpts are taken, as shares of the file; the later
// ones stand in for silent ones.
var excerptAt = []float64{0.12, 0.28, 0.44, 0.60, 0.76, 0.20, 0.36, 0.52, 0.68, 0.84}

// hearJobs are the files waiting for a language that the model has not heard
// as they are now (of items only, when any are given).
func (w *Worker) hearJobs(ctx context.Context, items []int64) ([]job, error) {
	query := `SELECT f.id, f.item_id, f.path, f.size, f.mtime, COALESCE(f.duration_ms,0), f.probe_json,
		  COALESCE(f.added_at, i.added_at, ''), h.size, h.mtime, h.layout, h.state, h.retry_at
		FROM files f CROSS JOIN items i ON i.id=f.item_id LEFT JOIN audio_lang_heard h ON h.file_id=f.id
		WHERE f.audio_unknown=1 AND i.kind IN ('movie','episode') AND f.missing_since IS NULL AND i.missing_since IS NULL`
	var args []any
	if len(items) > 0 {
		query += ` AND f.item_id IN ` + db.In(len(items))
		args = db.Args(items)
	}
	rows, err := w.DB.QueryContext(ctx, query+` ORDER BY i.added_at DESC, f.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := w.now().UTC().Format(time.RFC3339)
	var out []job
	for rows.Next() {
		j := job{detect: true}
		var js, added string
		var size, mtime sql.NullInt64
		var layout, state, retry sql.NullString
		if err := rows.Scan(&j.fileID, &j.itemID, &j.path, &j.size, &j.mtime, &j.durationMs, &js, &added,
			&size, &mtime, &layout, &state, &retry); err != nil {
			return nil, err
		}
		var p media.ProbeResult
		if json.Unmarshal([]byte(js), &p) != nil {
			continue
		}
		if state.Valid && size.Int64 == j.size && mtime.Int64 == j.mtime && layout.String == audiolang.Layout(p.Audio) &&
			!(state.String == "failed" && retry.Valid && retry.String <= now) {
			continue
		}
		if j.durationMs <= 0 {
			j.durationMs = p.DurationMs
		}
		j.added, _ = time.Parse(time.RFC3339, added)
		out = append(out, j)
	}
	return out, rows.Err()
}

// ownTag is what the file itself says of a track.
func ownTag(a media.AudioStream) string {
	if a.Stated {
		return a.FileLang
	}
	return a.Lang
}

// hear listens to a file's tracks that say no language and stores what the
// model is sure of. A turn that ends stores nothing.
func (w *Worker) hear(turn heavy.Turn, j job) error {
	ctx, done, ok := w.Models.Use(turn.Context())
	if !ok {
		return nil
	}
	defer done()
	var js string
	err := w.DB.QueryRowContext(ctx, `SELECT probe_json FROM files WHERE id=?`, j.fileID).Scan(&js)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return w.stillOn(turn, ctx, err)
	}
	var p media.ProbeResult
	if json.Unmarshal([]byte(js), &p) != nil {
		return nil
	}
	set, err := audiolang.Load(ctx, w.DB, j.fileID)
	if err != nil {
		return w.stillOn(turn, ctx, err)
	}
	layout := audiolang.Layout(p.Audio)
	found := map[int]string{}
	unsure := false
	for _, a := range p.Audio {
		if !audiolang.Untagged(ownTag(a)) || manualFor(set[a.Index], layout) {
			continue
		}
		lang, err := w.hearTrack(ctx, turn, j, a.Index)
		if err != nil {
			if ctx.Err() != nil {
				return w.stillOn(turn, ctx, err)
			}
			return w.hearFailed(turn, j, layout, err)
		}
		found[a.Index] = lang
		unsure = unsure || lang == ""
	}
	if err := w.storeHeard(turn.Context(), j, layout, found, unsure); err != nil && !errors.Is(err, ErrBusy) {
		return err
	}
	return nil
}

// stillOn: an error of a run the models' switching off ended is nobody's.
func (w *Worker) stillOn(turn heavy.Turn, use context.Context, err error) error {
	if use.Err() != nil && turn.Context().Err() == nil {
		return nil
	}
	return err
}

func manualFor(st []audiolang.Statement, layout string) bool {
	for _, s := range st {
		if s.Source == audiolang.Manual && s.Layout == layout {
			return true
		}
	}
	return false
}

// hearTrack is the language of the file's audio stream idx, "" when the
// model is not sure of one. Excerpts with sound are sent; one the model finds
// no speech in comes back Silent, which is no answer, so further places are
// tried until enough have answered or none is left.
func (w *Worker) hearTrack(ctx context.Context, turn heavy.Turn, j job, idx int) (string, error) {
	places := excerptAt
	if j.durationMs <= excerptMs {
		places = []float64{0}
	}
	seen := map[int64]bool{}
	var guesses []audioml.Guess
	answered := 0
	for len(places) > 0 && answered < excerptsNeeded {
		var heard [][]float32
		for len(places) > 0 && len(heard) < excerpts-answered {
			at := places[0]
			places = places[1:]
			start := max(int64(at*float64(j.durationMs)), min(excerptSkipMs, j.durationMs/4))
			start = max(min(start, j.durationMs-excerptMs), 0)
			if seen[start] {
				continue
			}
			seen[start] = true
			x, err := w.excerpt(ctx, turn, j.path, idx, start)
			if err != nil {
				return "", err
			}
			if len(x) > 0 && math.Sqrt(energy(x)/float64(len(x))) >= excerptQuiet {
				heard = append(heard, x)
			}
		}
		if len(heard) == 0 {
			break
		}
		if err := turn.Wait(ctx); err != nil {
			return "", err
		}
		got, err := w.Models.Languages(ctx, heard, audioml.Options{OneThread: turn.OneThread(), Busy: turn.Hold, Limit: time.Hour})
		if err != nil {
			return "", err
		}
		for _, g := range got {
			if !g.Silent {
				answered++
			}
		}
		guesses = append(guesses, got...)
	}
	lang, ok := audioml.Decide(guesses)
	if !ok {
		return "", nil
	}
	code, ok := audiolang.Code(lang)
	if !ok {
		return "", nil
	}
	return code, nil
}

// excerpt decodes excerptMs of a track from startMs, mono at the language
// model's rate.
func (w *Worker) excerpt(ctx context.Context, turn heavy.Turn, path string, idx int, startMs int64) ([]float32, error) {
	args := inputArgs(Input{Path: path}, startMs, excerptMs)
	args = append(args, "-map", "0:"+strconv.Itoa(idx), "-vn", "-sn", "-dn", "-ac", "1",
		"-ar", strconv.Itoa(audioml.LanguageRate), "-f", "f32le", "pipe:1")
	cmd := exec.CommandContext(ctx, w.ffmpeg(), args...)
	out := &capped{max: 4 * audioml.LanguageRate * (excerptMs/1000 + 1)}
	stderr := &tailBuffer{max: 8 << 10}
	cmd.Stdout, cmd.Stderr = out, stderr
	media.LowPriority(cmd)
	if err := heavy.Run(turn, cmd, yieldEvery, excerptLimit); err != nil {
		return nil, fmt.Errorf("ffmpeg excerpt: %w: %s", err, stderr.last())
	}
	x := make([]float32, len(out.b)/4)
	for i := range x {
		x[i] = math.Float32frombits(binary.LittleEndian.Uint32(out.b[4*i:]))
	}
	return x, nil
}

// capped keeps the first max bytes written.
type capped struct {
	b   []byte
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	c.b = append(c.b, p[:min(len(p), c.max-len(c.b))]...)
	return len(p), nil
}

// storeHeard writes what was heard of the file's tracks (found: by stream,
// "" unsure) and lays it over its probe, in one transaction; ErrBusy while
// the optimizer swaps the file, which is heard at another pass.
func (w *Worker) storeHeard(ctx context.Context, j job, layout string, found map[int]string, unsure bool) error {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var js string
	var size, mtime int64
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(probe_json,''), size, mtime FROM files WHERE id=?`, j.fileID).Scan(&js, &size, &mtime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var p media.ProbeResult
	if json.Unmarshal([]byte(js), &p) != nil || audiolang.Layout(p.Audio) != layout || size != j.size || mtime != j.mtime {
		return nil // replaced meanwhile
	}
	var swapping bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM optimize_jobs WHERE file_id=? AND state='swapping')`, j.fileID).Scan(&swapping); err != nil {
		return err
	}
	if swapping {
		return ErrBusy
	}
	at := w.now()
	for i, lang := range found {
		if lang == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM audio_lang WHERE file_id=? AND stream_index=? AND source=?`, j.fileID, i, audiolang.Detected)
		} else {
			w.log().Info("voclean: language heard", "file", j.path, "track", i, "lang", lang)
			err = audiolang.Put(ctx, tx, j.fileID, i, audiolang.Statement{Source: audiolang.Detected, Lang: lang, Layout: layout, At: at})
		}
		if err != nil {
			return err
		}
	}
	out, err := audiolang.Overlay(ctx, tx, j.fileID, js)
	if err != nil {
		return err
	}
	if out != js {
		if _, err := tx.ExecContext(ctx, `UPDATE files SET probe_json=? WHERE id=?`, out, j.fileID); err != nil {
			return err
		}
		var now media.ProbeResult
		if json.Unmarshal([]byte(out), &now) == nil {
			if err := w.repair(ctx, tx, j.fileID, p.Audio, now.Audio); err != nil {
				return err
			}
		}
	}
	state := "done"
	if unsure {
		state = "unsure"
	}
	if err := putHeard(ctx, tx, j, layout, state, 0, nil, at); err != nil {
		return err
	}
	return tx.Commit()
}

func putHeard(ctx context.Context, x audiolang.Execer, j job, layout, state string, fails int, retry any, at time.Time) error {
	_, err := x.ExecContext(ctx, `INSERT INTO audio_lang_heard(file_id, size, mtime, layout, state, fails, retry_at, at) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(file_id) DO UPDATE SET size=excluded.size, mtime=excluded.mtime, layout=excluded.layout, state=excluded.state,
		  fails=excluded.fails, retry_at=excluded.retry_at, at=excluded.at`,
		j.fileID, j.size, j.mtime, layout, state, fails, retry, at.UTC().Format(time.RFC3339))
	return err
}

// hearFailed counts a failed listening: tried again with a growing delay,
// given up on after maxFails, at once after maxKills for a helper killed.
func (w *Worker) hearFailed(turn heavy.Turn, j job, layout string, cause error) error {
	ctx := turn.Context()
	if errors.Is(cause, exec.ErrNotFound) || !w.diskOK() {
		return cause
	}
	var fails int
	err := w.DB.QueryRowContext(ctx, `SELECT fails FROM audio_lang_heard WHERE file_id=? AND state='failed' AND size=? AND mtime=?`,
		j.fileID, j.size, j.mtime).Scan(&fails)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	fails++
	if errors.Is(cause, audioml.ErrKilled) && fails >= maxKills {
		fails = maxFails
	}
	var retry any
	if fails < maxFails {
		retry = w.now().Add(backoff(fails)).UTC().Format(time.RFC3339)
	}
	w.log().Warn("voclean: listening failed", "file", j.path, "fails", fails, "err", cause)
	return putHeard(ctx, w.DB, j, layout, "failed", fails, retry, w.now())
}
