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
	"sync"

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

// untagged remembers which files have an unknown track: the admin's page and
// its counts are read every few seconds, and a probe is parsed once, again
// only after it changed (files.probe_rev).
type untagged struct {
	mu    sync.Mutex
	files map[int64]untaggedFile
}

type untaggedFile struct {
	// rev, size, mtime: what the verdict was read from (a reused row id
	// differs in the last two)
	rev, size, mtime int64
	audio            []media.AudioStream // nil: every track is known
}

// untaggedFiles are the movie and episode files on disk with an unknown
// track, their audio streams by file id.
func (w *Worker) untaggedFiles(ctx context.Context) (map[int64][]media.AudioStream, error) {
	c := &w.untagged
	c.mu.Lock()
	defer c.mu.Unlock()
	rows, err := w.DB.QueryContext(ctx, `SELECT f.id, f.probe_rev, f.size, f.mtime FROM files f JOIN items i ON i.id=f.item_id
		WHERE i.kind IN ('movie','episode') AND f.missing_since IS NULL AND i.missing_since IS NULL`)
	if err != nil {
		return nil, err
	}
	next := make(map[int64]untaggedFile, len(c.files))
	var stale []int64
	for rows.Next() {
		var id int64
		var f untaggedFile
		if err := rows.Scan(&id, &f.rev, &f.size, &f.mtime); err != nil {
			rows.Close()
			return nil, err
		}
		if old, ok := c.files[id]; ok && old.rev == f.rev && old.size == f.size && old.mtime == f.mtime {
			f = old
		} else {
			stale = append(stale, id)
		}
		next[id] = f
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for part := range slices.Chunk(stale, 500) {
		rows, err := w.DB.QueryContext(ctx, `SELECT id, COALESCE(probe_json,'') FROM files WHERE id IN `+db.In(len(part)), db.Args(part)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var js string
			if err := rows.Scan(&id, &js); err != nil {
				rows.Close()
				return nil, err
			}
			var p media.ProbeResult
			if json.Unmarshal([]byte(js), &p) != nil || p.Video == nil {
				continue
			}
			if _, ok := unknownTrack(p.Audio); ok {
				f := next[id]
				f.audio = p.Audio
				next[id] = f
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	c.files = next
	out := map[int64][]media.AudioStream{}
	for id, f := range next {
		if f.audio != nil {
			out[id] = f.audio
		}
	}
	return out, nil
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

// noLanguage are «Неподходящие дорожки»'s files with an unknown track. They
// have no cleaned_audio row: nothing was measured.
func (w *Worker) noLanguage(ctx context.Context) ([]NotCleaned, []*int64, error) {
	files, err := w.untaggedFiles(ctx)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]int64, 0, len(files))
	for id := range files {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	list, parents, err := w.fileRows(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	for i := range list {
		n := &list[i]
		a, _ := unknownTrack(files[n.FileID])
		n.State, n.Reason = "not_eligible", ReasonNoLanguage
		n.VoIndex, n.Codec, n.Channels, n.TrackTitle = a.Index, a.Codec, a.Channels, a.Title
		n.Audio = audioTracks(files[n.FileID])
	}
	return list, parents, nil
}

// Stated lists the files with a language stated for a track, so that it can
// be put right or taken back; those still in NotCleaned are left to it.
func (w *Worker) Stated(ctx context.Context) ([]NotCleaned, error) {
	if w.DB == nil {
		return nil, nil
	}
	unknown, err := w.untaggedFiles(ctx)
	if err != nil {
		return nil, err
	}
	audio := map[int64][]media.AudioStream{}
	var ids []int64
	rows, err := w.DB.QueryContext(ctx, `SELECT id, COALESCE(probe_json,'') FROM files
		WHERE id IN (SELECT file_id FROM audio_lang WHERE source=?) ORDER BY id`, audiolang.Manual)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var js string
		if err := rows.Scan(&id, &js); err != nil {
			return nil, err
		}
		var p media.ProbeResult
		if _, ok := unknown[id]; ok || json.Unmarshal([]byte(js), &p) != nil ||
			!slices.ContainsFunc(p.Audio, func(a media.AudioStream) bool { return a.Stated }) {
			continue
		}
		audio[id], ids = p.Audio, append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	list, parents, err := w.fileRows(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Audio = audioTracks(audio[list[i].FileID])
	}
	if err := w.showTitles(ctx, list, parents); err != nil {
		return nil, err
	}
	sortNotCleaned(list)
	return list, nil
}

// SetLanguages states the languages of a file's audio tracks, by stream
// index ("" takes the statement back: what was detected, else the file's own
// tag, is restored). With
// season, the other files of the episode's season with the same audio layout
// get the same. The media files are not changed. It returns how many files
// took it.
func (w *Worker) SetLanguages(ctx context.Context, fileID int64, langs map[int]string, season bool) (int, error) {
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

	type change struct {
		id       int64
		was, now []media.AudioStream
	}
	var changes []change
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
	if !ok {
		return 0, ErrNoFile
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
		for i, l := range clean {
			if l == "" {
				err = audiolang.ClearManual(ctx, tx, id, i)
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
		if out == probes[id] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE files SET probe_json=? WHERE id=?`, out, id); err != nil {
			return 0, err
		}
		was, _ := read(id, probes[id])
		now, _ := read(id, out)
		changes = append(changes, change{id, was.Audio, now.Audio})
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	for _, c := range changes {
		if err := w.repair(ctx, c.id, c.was, c.now); err != nil {
			return 0, err
		}
	}
	w.Kick()
	return len(ids), nil
}

// repair brings a file's cleaned_audio rows in line after its tracks'
// languages changed from was to now: a track that is no voice-over any more
// loses its row (the pass removes the file made), one with another original
// is measured again, the others are kept as they are.
func (w *Worker) repair(ctx context.Context, fileID int64, was, now []media.AudioStream) error {
	rows, err := w.DB.QueryContext(ctx, `SELECT vo_index, orig_index, vo_path FROM cleaned_audio WHERE file_id=?`, fileID)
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
		if r.external != "" {
			gone, again = externalPair(r.orig, was, now)
		} else if t, ok := pairs[r.vo]; !ok {
			gone = true
		} else {
			again, lang = t.Orig.Index != r.orig, &t.Vo.Lang
		}
		switch {
		case gone:
			_, err = w.DB.ExecContext(ctx, `DELETE FROM cleaned_audio WHERE file_id=? AND vo_index=?`, fileID, r.vo)
		case again:
			_, err = w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET state='queued', measure_json='', path='', fails=0, retry_at=NULL, error='',
				lang=COALESCE(?, lang), updated_at=? WHERE file_id=? AND vo_index=?`, lang, w.stamp(), fileID, r.vo)
		case lang != nil:
			_, err = w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET lang=? WHERE file_id=? AND vo_index=?`, *lang, fileID, r.vo)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// externalPair is repair's verdict on an external voice-over, whose layout
// the file's probe does not say: it is measured again when, for any layout it
// could have, the original it was measured against is picked no more, and
// goes when the file has no original left.
func externalPair(orig int, was, now []media.AudioStream) (gone, again bool) {
	gone = true
	for _, ch := range []int{1, 2, 6, 8} {
		vo := media.AudioStream{Channels: ch}
		a, okWas := OriginalOf(was, vo)
		b, okNow := OriginalOf(now, vo)
		if okNow {
			gone = false
		}
		if okWas && a.Index == orig && (!okNow || b.Index != orig) {
			again = true
		}
	}
	return gone, again
}
