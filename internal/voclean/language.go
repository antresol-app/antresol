package voclean

// A voice-over is found by the audio streams' language tags, so a file whose
// tracks say none is silently skipped. An admin states them
// (internal/audiolang): this is what the worker and «Неподходящие дорожки»
// make of it.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/antresol-app/antresol/internal/audiolang"
	"github.com/antresol-app/antresol/internal/db"
	"github.com/antresol-app/antresol/internal/media"
	"github.com/antresol-app/antresol/internal/release"
)

// ReasonNoLanguage: the file has several audio tracks and one does not say
// its language, so the voice-over and the original cannot be told apart.
const ReasonNoLanguage = "no_language"

var (
	// ErrNoFile: no such video file in the library (now).
	ErrNoFile = errors.New("voclean: no such file")
	// ErrBadLanguage: not a language, or not an audio track of the file.
	ErrBadLanguage = errors.New("voclean: bad track language")
	// ErrChanged: the file's audio tracks are not the ones the caller was
	// shown.
	ErrChanged = errors.New("voclean: the file's tracks changed")
	// ErrBusy: the optimizer is putting another file in its place now.
	ErrBusy = errors.New("voclean: the file is being replaced")
)

// AudioTrack is one audio stream of a file, as «Указать язык» shows it.
// Lang is what the server goes by; with Stated it is an admin's word, and
// FileLang is the file's own tag.
type AudioTrack struct {
	Index    int    `json:"index"`
	Codec    string `json:"codec"`
	Channels int    `json:"channels"`
	Title    string `json:"title"`
	Lang     string `json:"lang"`
	Stated   bool   `json:"stated,omitempty"`
	FileLang string `json:"fileLang,omitempty"`
	// Detected: Lang was told by the language model, not by an admin.
	Detected bool `json:"detected,omitempty"`
}

func audioTracks(audio []media.AudioStream) []AudioTrack {
	out := make([]AudioTrack, len(audio))
	for i, a := range audio {
		out[i] = AudioTrack{Index: a.Index, Codec: a.Codec, Channels: a.Channels, Title: a.Title,
			Lang: a.Lang, Stated: a.Stated, FileLang: a.FileLang}
	}
	return out
}

// unknownTrack is the first track of audio that neither says its language
// nor is titled after a studio (voiceOvers takes such a one as Russian), in
// a file of two tracks or more: what cannot be paired without a statement.
func unknownTrack(audio []media.AudioStream) (media.AudioStream, bool) {
	if len(audio) < 2 {
		return media.AudioStream{}, false
	}
	for _, a := range audio {
		if langIs(a.Lang, "", "und") && len(release.Studios(a.Title)) == 0 {
			return a, true
		}
	}
	return media.AudioStream{}, false
}

// judgeBatch: how many probes are judged in one go (files.audio_unknown).
const judgeBatch = 500

// waitsForLanguage: the file has a track of no known language and no
// voice-over can be told without it. One that is cleaned as it is (a tagged
// pair beside an untagged commentary) does not wait.
func waitsForLanguage(p media.ProbeResult) bool {
	if p.Video == nil {
		return false
	}
	_, ok := unknownTrack(p.Audio)
	return ok && len(voiceOvers(p.Audio, nil)) == 0
}

// judge fills files.audio_unknown where it is NULL: a probe written since the
// last look (a trigger puts NULL back), and every one right after the
// migration.
func (w *Worker) judge(ctx context.Context) error {
	for {
		rows, err := w.DB.QueryContext(ctx, `SELECT id, probe_rev, probe_json FROM files
			WHERE audio_unknown IS NULL AND probe_json IS NOT NULL LIMIT ?`, judgeBatch)
		if err != nil {
			return err
		}
		type verdict struct {
			id, rev int64
			waits   bool
		}
		var list []verdict
		for rows.Next() {
			var v verdict
			var js string
			if err := rows.Scan(&v.id, &v.rev, &js); err != nil {
				rows.Close()
				return err
			}
			var p media.ProbeResult
			v.waits = json.Unmarshal([]byte(js), &p) == nil && waitsForLanguage(p)
			list = append(list, v)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(list) == 0 {
			return nil
		}
		tx, err := w.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, v := range list {
			// a probe stored meanwhile is judged by the next round
			if _, err := tx.ExecContext(ctx, `UPDATE files SET audio_unknown=? WHERE id=? AND probe_rev=?`, v.waits, v.id, v.rev); err != nil {
				tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
}

// waitingSQL: the movie and episode files on disk that wait for a language
// (CROSS JOIN: driven by the partial index, not by the items).
const waitingSQL = ` FROM files f CROSS JOIN items i ON i.id=f.item_id
	WHERE f.audio_unknown=1 AND i.kind IN ('movie','episode') AND f.missing_since IS NULL AND i.missing_since IS NULL`

// waiting counts the files that wait for a language.
func (w *Worker) waiting(ctx context.Context) (int, error) {
	if err := w.judge(ctx); err != nil {
		return 0, err
	}
	var n int
	err := w.DB.QueryRowContext(ctx, `SELECT COUNT(*)`+waitingSQL).Scan(&n)
	return n, err
}

// pickAudio reads the ids of query and each file's audio tracks.
func (w *Worker) pickAudio(ctx context.Context, query string, args ...any) ([]int64, map[int64][]media.AudioStream, error) {
	rows, err := w.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ids []int64
	audio := map[int64][]media.AudioStream{}
	for rows.Next() {
		var id int64
		var js string
		if err := rows.Scan(&id, &js); err != nil {
			return nil, nil, err
		}
		var p media.ProbeResult
		if json.Unmarshal([]byte(js), &p) != nil {
			continue
		}
		ids, audio[id] = append(ids, id), p.Audio
	}
	return ids, audio, rows.Err()
}

// fileRows are the list entries of the files ids, without their tracks:
// what names a file.
func (w *Worker) fileRows(ctx context.Context, ids []int64) ([]NotCleaned, []*int64, error) {
	var out []NotCleaned
	var parents []*int64
	for part := range slices.Chunk(ids, 500) {
		rows, err := w.DB.QueryContext(ctx, `SELECT f.id, f.path, i.kind, i.title, COALESCE(i.season_no,0), COALESCE(i.episode_no,0), i.parent_id
			FROM files f JOIN items i ON i.id=f.item_id
			WHERE f.missing_since IS NULL AND i.missing_since IS NULL AND f.id IN `+db.In(len(part)), db.Args(part)...)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var n NotCleaned
			var parent *int64
			if err := rows.Scan(&n.FileID, &n.Path, &n.Kind, &n.Title, &n.Season, &n.Episode, &parent); err != nil {
				rows.Close()
				return nil, nil, err
			}
			out, parents = append(out, n), append(parents, parent)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	return out, parents, nil
}

// noLanguage are «Неподходящие дорожки»'s files that wait for a language,
// the newest limit of them, and how many more there are. They have no
// cleaned_audio row: nothing was measured.
func (w *Worker) noLanguage(ctx context.Context, limit int) ([]NotCleaned, []*int64, int, error) {
	total, err := w.waiting(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	ids, audio, err := w.pickAudio(ctx, `SELECT f.id, f.probe_json`+waitingSQL+` ORDER BY f.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, nil, 0, err
	}
	list, parents, err := w.fileRows(ctx, ids)
	if err != nil {
		return nil, nil, 0, err
	}
	for i := range list {
		n := &list[i]
		tracks := audio[n.FileID]
		a, _ := unknownTrack(tracks)
		n.State, n.Reason = "not_eligible", ReasonNoLanguage
		if err := w.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audio_lang_heard h JOIN files f ON f.id=h.file_id
			WHERE h.file_id=? AND h.size=f.size AND h.mtime=f.mtime AND (h.state='unsure' OR (h.state='failed' AND h.retry_at IS NULL)))`,
			n.FileID).Scan(&n.Undetected); err != nil {
			return nil, nil, 0, err
		}
		n.VoIndex, n.Codec, n.Channels, n.TrackTitle = a.Index, a.Codec, a.Channels, a.Title
		n.Audio, n.Layout = audioTracks(tracks), audiolang.Token(tracks)
	}
	return list, parents, max(total-len(list), 0), nil
}

// Stated lists the files with a language set by hand or told by the language
// model, the latest limit of them (and how many more there are), so that it
// can be put right or taken back; those that still wait for a language are
// NotCleaned's.
func (w *Worker) Stated(ctx context.Context, limit int) ([]NotCleaned, int, error) {
	if w.DB == nil {
		return nil, 0, nil
	}
	if err := w.judge(ctx); err != nil {
		return nil, 0, err
	}
	const from = ` FROM (SELECT file_id, MAX(set_at) AS at FROM audio_lang GROUP BY file_id) s
		JOIN files f ON f.id=s.file_id JOIN items i ON i.id=f.item_id
		WHERE f.audio_unknown IS NOT 1 AND instr(f.probe_json, '"Stated":true')>0
		  AND f.missing_since IS NULL AND i.missing_since IS NULL`
	var total int
	if err := w.DB.QueryRowContext(ctx, `SELECT COUNT(*)`+from).Scan(&total); err != nil {
		return nil, 0, err
	}
	ids, audio, err := w.pickAudio(ctx, `SELECT f.id, f.probe_json`+from+` ORDER BY s.at DESC, f.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, 0, err
	}
	list, parents, err := w.fileRows(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	for i := range list {
		tracks := audio[list[i].FileID]
		list[i].Audio, list[i].Layout = audioTracks(tracks), audiolang.Token(tracks)
		set, err := audiolang.Load(ctx, w.DB, list[i].FileID)
		if err != nil {
			return nil, 0, err
		}
		layout := audiolang.Layout(tracks)
		for k := range list[i].Audio {
			a := &list[i].Audio[k]
			a.Detected = a.Stated && !manualFor(set[a.Index], layout)
		}
	}
	if err := w.showTitles(ctx, list, parents); err != nil {
		return nil, 0, err
	}
	sortNotCleaned(list)
	return list, max(total-len(list), 0), nil
}

// SetLanguages states the languages of a file's audio tracks, by stream
// index ("" takes back what was stated and what was detected: the file's own
// tag is restored). With
// season, the other files of the episode's season with the same audio layout
// get the same. layout is the file's audio layout as the caller was shown it
// (NotCleaned.Layout): another one now is ErrChanged, since the indices would
// name other streams. The media files are not changed. It returns how many
// files took it. All of it, the cleaned tracks' rows too, is one
// transaction.
func (w *Worker) SetLanguages(ctx context.Context, fileID int64, token string, langs map[int]string, season bool) (int, error) {
	if w.DB == nil {
		return 0, ErrNoFile
	}
	clean := map[int]string{}
	for i, l := range langs {
		if strings.TrimSpace(l) != "" {
			code, ok := audiolang.Code(l)
			if !ok {
				return 0, fmt.Errorf("%w: %q", ErrBadLanguage, l)
			}
			l = code
		} else {
			l = ""
		}
		clean[i] = l
	}
	if len(clean) == 0 {
		return 0, fmt.Errorf("%w: no track", ErrBadLanguage)
	}

	// one transaction with the probes: a rescan storing one meanwhile waits
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	read := func(id int64, js string) (media.ProbeResult, bool) {
		var p media.ProbeResult
		return p, json.Unmarshal([]byte(js), &p) == nil && len(p.Audio) > 0
	}
	var js, kind string
	var parent *int64
	var seasonNo int
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(f.probe_json,''), i.kind, i.parent_id, COALESCE(i.season_no,0)
		FROM files f JOIN items i ON i.id=f.item_id
		WHERE f.id=? AND f.missing_since IS NULL AND i.missing_since IS NULL AND i.kind IN ('movie','episode')`, fileID).
		Scan(&js, &kind, &parent, &seasonNo)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNoFile
	}
	if err != nil {
		return 0, err
	}
	first, ok := read(fileID, js)
	if !ok || audiolang.Token(first.Audio) != token {
		return 0, ErrChanged // replaced, or being probed again
	}
	for i := range clean {
		if !slices.ContainsFunc(first.Audio, func(a media.AudioStream) bool { return a.Index == i }) {
			return 0, fmt.Errorf("%w: no audio stream %d", ErrBadLanguage, i)
		}
	}
	layout := audiolang.Layout(first.Audio)
	probes := map[int64]string{fileID: js}
	ids := []int64{fileID}
	if season && kind == "episode" && parent != nil {
		rows, err := tx.QueryContext(ctx, `SELECT f.id, f.probe_json FROM files f JOIN items i ON i.id=f.item_id
			WHERE i.parent_id=? AND i.kind='episode' AND COALESCE(i.season_no,0)=? AND f.id<>?
			  AND f.missing_since IS NULL AND i.missing_since IS NULL AND f.probe_json IS NOT NULL ORDER BY f.id`,
			*parent, seasonNo, fileID)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var other string
			if err := rows.Scan(&id, &other); err != nil {
				return 0, err
			}
			if p, ok := read(id, other); ok && audiolang.Layout(p.Audio) == layout {
				probes[id], ids = other, append(ids, id)
			}
		}
		if err := rows.Close(); err != nil {
			return 0, err
		}
	}
	at := w.now()
	for _, id := range ids {
		// the optimizer marks the job before it looks at the statements and
		// renames: one saved after that look would be lost with the original
		var swapping bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM optimize_jobs WHERE file_id=? AND state='swapping')`, id).Scan(&swapping); err != nil {
			return 0, err
		}
		if swapping {
			return 0, ErrBusy
		}
		for i, l := range clean {
			if l == "" {
				_, err = tx.ExecContext(ctx, `DELETE FROM audio_lang WHERE file_id=? AND stream_index=?`, id, i)
			} else {
				err = audiolang.Put(ctx, tx, id, i, audiolang.Statement{Source: audiolang.Manual, Lang: l, Layout: layout, At: at})
			}
			if err != nil {
				return 0, err
			}
		}
		out, err := audiolang.Overlay(ctx, tx, id, probes[id])
		if err != nil {
			return 0, err
		}
		if out != probes[id] {
			if _, err := tx.ExecContext(ctx, `UPDATE files SET probe_json=? WHERE id=?`, out, id); err != nil {
				return 0, err
			}
		}
		// also when the probe says the same already: rows out of line with
		// it are put right
		was, _ := read(id, probes[id])
		now, _ := read(id, out)
		if err := w.repair(ctx, tx, id, was.Audio, now.Audio); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	w.Kick()
	return len(ids), nil
}

// repair brings a file's cleaned_audio rows in line with its tracks' languages,
// which changed from was to now (or did not): a track that is no voice-over
// any more loses its row (the pass removes the file made), one with another
// original is measured again, the others are kept as they are. A row queued
// again takes the new orig_index (-1 for an external one, picked by the next
// pass), so that a job under way, which writes to the original it measured
// (runFile), no longer matches it.
func (w *Worker) repair(ctx context.Context, tx *sql.Tx, fileID int64, was, now []media.AudioStream) error {
	rows, err := tx.QueryContext(ctx, `SELECT vo_index, orig_index, vo_path FROM cleaned_audio WHERE file_id=?`, fileID)
	if err != nil {
		return err
	}
	type row struct {
		vo, orig int
		external string
	}
	var list []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.vo, &r.orig, &r.external); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	pairs := map[int]track{}
	for _, t := range voiceOvers(now, nil) {
		pairs[t.Vo.Index] = t
	}
	for _, r := range list {
		var gone, again bool
		var lang *string
		orig := -1
		if r.external != "" {
			gone, again = externalPair(r.orig, was, now)
		} else if t, ok := pairs[r.vo]; !ok {
			gone = true
		} else {
			again, lang, orig = t.Orig.Index != r.orig, &t.Vo.Lang, t.Orig.Index
		}
		switch {
		case gone:
			_, err = tx.ExecContext(ctx, `DELETE FROM cleaned_audio WHERE file_id=? AND vo_index=?`, fileID, r.vo)
		case again:
			_, err = tx.ExecContext(ctx, `UPDATE cleaned_audio SET state='queued', orig_index=?, measure_json='', path='', fails=0, retry_at=NULL,
				error='', lang=COALESCE(?, lang), updated_at=? WHERE file_id=? AND vo_index=?`, orig, lang, w.stamp(), fileID, r.vo)
		case lang != nil:
			_, err = tx.ExecContext(ctx, `UPDATE cleaned_audio SET lang=? WHERE file_id=? AND vo_index=?`, *lang, fileID, r.vo)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// externalPair is repair's verdict on an external voice-over, whose layout
// the file's probe does not say: it is measured again when no layout it could
// have picks the original it was measured against, or one that did picks it
// no more; it goes when the file has no original left.
func externalPair(orig int, was, now []media.AudioStream) (gone, again bool) {
	gone = true
	picked := false
	for _, ch := range []int{1, 2, 6, 8} {
		vo := media.AudioStream{Channels: ch}
		a, okWas := OriginalOf(was, vo)
		b, okNow := OriginalOf(now, vo)
		if okNow {
			gone = false
			picked = picked || b.Index == orig
		}
		if okWas && a.Index == orig && (!okNow || b.Index != orig) {
			again = true
		}
	}
	return gone, again || !picked
}
