package voclean

// Dialogue tracks: «Усиление диалогов» of a stereo track. Its speech is not
// in a channel of its own, so the speech model isolates it beforehand: a 3.0
// track of what is left of the left and the right, and the speech in the
// centre. The player's session mixes them (media.Dialogue) with the gains of
// the server's settings, so a changed gain needs no new run. One is made only
// for a track somebody asked to have enhanced.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/antresol-app/antresol/internal/audioml"
	"github.com/antresol-app/antresol/internal/heavy"
	"github.com/antresol-app/antresol/internal/media"
)

// WorkDialogue is Queued.Work of a dialogue track.
const WorkDialogue = "dialogue"

// dialogueCodec: three channels, the speech among them.
var dialogueCodec = []string{"-c:a", "eac3", "-b:a", "320k"}

// dialogueName: <file id>-d<stream index>.mka, -de<−index> for a file beside
// the video (ExternalIndex).
var dialogueName = regexp.MustCompile(`^(\d+)-d(e?\d+)\.mka(\.tmp)?$`)

func dialogueOut(fileID int64, idx int) string {
	if idx < 0 {
		return fmt.Sprintf("%d-de%d.mka", fileID, -idx)
	}
	return fmt.Sprintf("%d-d%d.mka", fileID, idx)
}

// CanSplit: a dialogue track can be made of a track of ch channels.
func CanSplit(ch int) bool { return ch == 2 }

// DialogueTrack is a dialogue track ready to play.
type DialogueTrack struct {
	Path string
	// StartMs as Cleaned.StartMs; of a file beside the video its own start.
	StartMs float64
}

// OffsetMs is Cleaned.OffsetMs.
func (d DialogueTrack) OffsetMs(fileStartMs *float64) float64 {
	return Cleaned{StartMs: d.StartMs}.OffsetMs(fileStartMs)
}

// Dialogue is the dialogue track of a file's audio stream idx (or of a file
// beside it, by ExternalIndex), made from the file as it is now; nil: none.
func Dialogue(ctx context.Context, d *sql.DB, fileID int64, idx int) (*DialogueTrack, error) {
	var t DialogueTrack
	err := d.QueryRowContext(ctx, `SELECT s.path, s.start_ms FROM dialogue_speech s JOIN files f ON f.id=s.file_id
		WHERE s.file_id=? AND s.audio_index=? AND s.state='done' AND s.path<>'' AND s.file_size=f.size AND s.file_mtime=f.mtime`, fileID, idx).
		Scan(&t.Path, &t.StartMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(t.Path); err != nil {
		return nil, nil
	}
	return &t, nil
}

// CanDialogue: dialogue tracks are made here (the local audio models are on
// and downloaded).
func (w *Worker) CanDialogue() bool { return w.DB != nil && w.Models != nil && w.Models.Ready() }

// AskDialogue asks for the dialogue track of a file's audio stream idx, or
// of the file path beside it (idx its ExternalIndex). One given up on is
// tried again.
func (w *Worker) AskDialogue(ctx context.Context, fileID int64, idx int, path string) error {
	now := w.stamp()
	_, err := w.DB.ExecContext(ctx, `INSERT INTO dialogue_speech(file_id, audio_index, audio_path, file_size, file_mtime, asked_at)
		SELECT id, ?, ?, size, mtime, ? FROM files WHERE id=?
		ON CONFLICT(file_id, audio_index) DO UPDATE SET asked_at=excluded.asked_at,
		  state=CASE WHEN state='failed' AND retry_at IS NULL THEN 'queued' ELSE state END,
		  fails=CASE WHEN state='failed' AND retry_at IS NULL THEN 0 ELSE fails END`, idx, path, now, fileID)
	if err != nil {
		return err
	}
	w.Kick()
	return nil
}

// dialogueJob is what a job of a dialogue track works on.
type dialogueJob struct {
	idx  int
	path string // a file beside the video; "": the file's stream idx
}

// dialogueJobs lists the dialogue tracks due.
func (w *Worker) dialogueJobs(ctx context.Context) ([]job, error) {
	rows, err := w.DB.QueryContext(ctx, `SELECT s.audio_index, s.audio_path, s.asked_at, f.id, f.item_id, f.path, f.size, f.mtime, COALESCE(f.duration_ms,0)
		FROM dialogue_speech s JOIN files f ON f.id=s.file_id JOIN items i ON i.id=f.item_id
		WHERE (s.state='queued' OR (s.state='failed' AND s.retry_at<=?)) AND s.file_size=f.size AND s.file_mtime=f.mtime
		  AND f.missing_since IS NULL AND i.missing_since IS NULL ORDER BY s.asked_at DESC`, w.stamp())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []job
	for rows.Next() {
		j := job{dialogue: &dialogueJob{}, ml: true}
		var asked string
		if err := rows.Scan(&j.dialogue.idx, &j.dialogue.path, &asked, &j.fileID, &j.itemID, &j.path, &j.size, &j.mtime, &j.durationMs); err != nil {
			return nil, err
		}
		if j.asked, err = time.Parse(time.RFC3339, asked); err != nil {
			j.asked = time.Unix(0, 0)
		}
		j.added = j.asked
		out = append(out, j)
	}
	return out, rows.Err()
}

// makeDialogue makes a job's dialogue track in its turn.
func (w *Worker) makeDialogue(turn heavy.Turn, j job) (int, error) {
	ctx := turn.Context()
	if err := w.lackOfMemory(); err != nil {
		return 0, w.dialogueFailed(ctx, j, err)
	}
	use, done, ok := w.useModels(ctx)
	if !ok {
		return 0, nil // stays queued
	}
	defer done()
	in := Input{Path: j.path, DurationMs: j.durationMs, Limit: mlLimit(j.durationMs), StallAfter: mlStall, Busy: turn.Hold,
		OneThread: turn.OneThread(), MaxRSS: w.MaxDecoderRSS, Speech: w.Models.Speech, Progress: w.cleaned(j.durationMs)}
	src := source{idx: j.dialogue.idx, ch: 2}
	start := func(ctx context.Context) (float64, error) { return w.startOf(ctx, j.path) }
	if p := j.dialogue.path; p != "" {
		// on its own timeline: the session places it as it does the track
		in.External, src = []ExternalTrack{{Path: p}}, source{input: 1, ch: 2}
		start = func(context.Context) (float64, error) { return 0, nil }
	}
	in.SpeechKept, in.Resumed = filepath.Join(w.dir(), keptPrefix(j.fileID, j.size, j.mtime))+"d", func() {
		w.log().Info("voclean: the speech model goes on where it was", "file", j.path, "percent", w.resumed())
	}
	out, began := filepath.Join(w.dir(), dialogueOut(j.fileID, j.dialogue.idx)), time.Now()
	if err := splitSpeech(use, w.ffmpeg(), in, src, j.dialogue.idx, out); err != nil {
		_ = os.Remove(out + ".tmp")
		if use.Err() != nil && ctx.Err() == nil {
			return 0, nil // the models were switched off: it stays queued
		}
		return 0, w.dialogueFailed(ctx, j, err)
	}
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordLimit)
	defer cancel()
	at, err := start(record)
	if err != nil {
		w.log().Warn("voclean: start of the file's timeline", "file", j.path, "err", err)
	}
	w.log().Info("voclean: dialogue track made", "file", j.path, "track", j.dialogue.idx, "took", time.Since(began).Round(time.Second))
	_, err = w.DB.ExecContext(record, `UPDATE dialogue_speech SET state='done', path=?, start_ms=?, fails=0, retry_at=NULL, error=''
		WHERE file_id=? AND audio_index=? AND file_size=? AND file_mtime=?`, out, at, j.fileID, j.dialogue.idx, j.size, j.mtime)
	return 1, err
}

// dialogueFailed counts a failure as failed does.
func (w *Worker) dialogueFailed(ctx context.Context, j job, cause error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(cause, exec.ErrNotFound) {
		return cause
	}
	if !w.diskOK() {
		return errDiskFull
	}
	var fails int
	if err := w.DB.QueryRowContext(ctx, `SELECT fails FROM dialogue_speech WHERE file_id=? AND audio_index=?`, j.fileID, j.dialogue.idx).Scan(&fails); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	var retry any
	switch {
	case errors.Is(cause, ErrNoMemory):
		retry = w.now().Add(retryBase).UTC().Format(time.RFC3339)
	default:
		fails++
		if errors.Is(cause, ErrDecoderMemory) || errors.Is(cause, audioml.ErrTimeLimit) || errors.Is(cause, audioml.ErrKilled) && fails >= maxKills {
			fails = max(fails, maxFails)
		}
		if fails < maxFails {
			retry = w.now().Add(backoff(fails)).UTC().Format(time.RFC3339)
		}
	}
	w.log().Warn("voclean: dialogue track failed", "file", j.path, "track", j.dialogue.idx, "fails", fails, "err", cause)
	_, err := w.DB.ExecContext(ctx, `UPDATE dialogue_speech SET state='failed', fails=?, retry_at=?, path='', error=? WHERE file_id=? AND audio_index=?`,
		fails, retry, cause.Error(), j.fileID, j.dialogue.idx)
	return err
}

// splitSpeech writes the dialogue track of src: L − s, R − s and s, the
// speech of its mid as the model hears it.
func splitSpeech(ctx context.Context, ffmpeg string, in Input, src source, idx int, out string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := &stereoJob{split: true, tmp: out + ".tmp"}
	var err error
	if c.enc, err = startEncoder(ctx, ffmpeg, 3, dialogueCodec, "", "", c.tmp, in.OneThread); err != nil {
		return err
	}
	dec, err := startDecoder(ctx, ffmpeg, in, []source{src}, 0, 0)
	if err != nil {
		c.fail(err)
		return err
	}
	feed := &speechFeed{ctx: ctx, cancel: cancel, dec: dec, srcs: []source{src}, queue: make(chan speechBlock, speechQueue),
		jobs: []*stereoJob{c}, progress: in.Progress}
	stop := context.AfterFunc(ctx, func() {
		dec.kill()
		dec.stop()
	})
	defer stop()
	kept := in.keptPath(idx)
	err = resumable(in.Speech, kept, in.Resumed)(ctx, feed, feed, audioml.Options{OneThread: in.OneThread, Busy: in.Busy, Limit: in.Limit})
	if err != nil {
		cancel()
	}
	feed.mu.Lock()
	feed.closed = true
	noJobs := feed.noJobs
	feed.mu.Unlock()
	if err != nil {
		dec.abort()
		if noJobs && c.err != nil {
			return c.err
		}
		if de := feed.decErr.Load(); de != nil {
			err = *de
		}
		c.fail(err)
		return err
	}
	if err = dec.wait(); err == nil && (!feed.ended.Load() || len(feed.queue) > 0 || feed.cur != nil) {
		err = errors.New("voclean: the speech model ended before the audio")
	}
	if err == nil {
		err = c.err
	}
	if err != nil {
		c.fail(err)
		return err
	}
	if err := c.enc.close(); err != nil {
		_ = os.Remove(c.tmp)
		return err
	}
	if err := os.Rename(c.tmp, out); err != nil {
		return err
	}
	_ = os.Remove(kept)
	return nil
}

// stepSplit writes a block of the track lr with its speech apart.
func (c *stereoJob) stepSplit(lr, sp []float32) error {
	c.out = c.out[:0]
	for i, s := range sp {
		var l, r float32
		if 2*i+1 < len(lr) {
			l, r = lr[2*i], lr[2*i+1]
		}
		c.out = append(c.out, min(max(l-s, -1), 1), min(max(r-s, -1), 1), min(max(s, -1), 1))
	}
	return c.enc.write(c.out)
}

// collectDialogue removes the dialogue tracks of files replaced or missing
// for a week, and returns those of names no row wants.
func (w *Worker) collectDialogue(ctx context.Context, names []string) ([]string, error) {
	cutoff := w.now().Add(-missingKeep).UTC().Format(time.RFC3339)
	if _, err := w.DB.ExecContext(ctx, `DELETE FROM dialogue_speech WHERE EXISTS (
		SELECT 1 FROM files f JOIN items i ON i.id=f.item_id WHERE f.id=file_id
		 AND (f.size<>file_size OR f.mtime<>file_mtime OR f.missing_since<=? OR i.missing_since<=?))`, cutoff, cutoff); err != nil {
		return nil, err
	}
	rows, err := w.DB.QueryContext(ctx, `SELECT path FROM dialogue_speech WHERE state='done'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keep := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		keep[filepath.Clean(p)] = true
	}
	return slices.DeleteFunc(names, func(n string) bool { return keep[filepath.Join(w.dir(), n)] }), rows.Err()
}

// askNextDialogues asks for the dialogue tracks of the episodes about to be
// watched, in a series whose episode before had one asked for: the same
// voice, where it is stereo. (A profile that enhances one episode finds the
// next one ready.)
func (w *Worker) askNextDialogues(ctx context.Context, watched map[int64]watch) error {
	for id, e := range watched {
		if e.series == 0 || e.begun {
			continue
		}
		var idx int
		var beforeJSON string
		err := w.DB.QueryRowContext(ctx, `SELECT s.audio_index, f.probe_json FROM dialogue_speech s JOIN files f ON f.id=s.file_id
			JOIN items ep ON ep.id=f.item_id JOIN items se ON se.id=ep.parent_id
			WHERE se.parent_id=? AND s.audio_index>=0 AND ep.id<>? AND f.probe_json IS NOT NULL ORDER BY s.asked_at DESC LIMIT 1`, e.series, id).Scan(&idx, &beforeJSON)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		var before media.ProbeResult
		if json.Unmarshal([]byte(beforeJSON), &before) != nil {
			continue
		}
		k := slices.IndexFunc(before.Audio, func(a media.AudioStream) bool { return a.Index == idx })
		if k < 0 {
			continue
		}
		was := before.Audio[k]
		type next struct {
			id    int64
			probe media.ProbeResult
		}
		var files []next
		rows, err := w.DB.QueryContext(ctx, `SELECT id, probe_json FROM files WHERE item_id=? AND probe_json IS NOT NULL AND missing_since IS NULL`, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var n next
			var js string
			if err := rows.Scan(&n.id, &js); err != nil {
				rows.Close()
				return err
			}
			if json.Unmarshal([]byte(js), &n.probe) == nil {
				files = append(files, n)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, n := range files {
			for _, a := range n.probe.Audio {
				if a.Lang != was.Lang || a.Title != was.Title || !CanSplit(a.Channels) {
					continue
				}
				if _, err := w.DB.ExecContext(ctx, `INSERT OR IGNORE INTO dialogue_speech(file_id, audio_index, file_size, file_mtime, asked_at)
					SELECT id, ?, size, mtime, ? FROM files WHERE id=?`, a.Index, w.stamp(), n.id); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}
