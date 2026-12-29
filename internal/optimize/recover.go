package optimize

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
)

// Recover puts the jobs a crash or a stop interrupted in order, at start-up,
// before any job runs. A running job's encode is lost: its temp file, its
// probe encodes and their measurement logs go and the job is queued again. A swapping job is finished or undone from
// what is on the disk, where ReplaceFile's two renames (the original aside,
// then the encode in) may have stopped:
//
//   - the original aside, the encode in its place: done (the row follows
//     when its update was lost);
//   - the original aside, the encode still at its temp name and the
//     source's name free: the encode is moved in and the row follows, done;
//   - the original aside, no encode anywhere: the original goes back,
//     queued;
//   - the original never moved: the temp file goes, queued.
//
// Anything else is a state it cannot tell apart: the job fails with reason
// "recover" and a log line, and nothing is renamed or deleted. A swap whose
// disk is away waits for it (recoverSwaps).
func (w *Worker) Recover(ctx context.Context) error {
	w.init()
	svc := w.Svc
	running, err := svc.Store.InState(ctx, StateRunning)
	if err != nil {
		return err
	}
	var errs []error
	for _, j := range running {
		w.removeTemp(j.TmpPath)
		if j.TmpPath != "" {
			w.removeTemp(headerFixName(j.TmpPath))
		}
		// the probe encodes beside the source and the measurement logs
		w.removeProbes(j.SrcPath, j.ID)
		w.removeStats(j.ID)
		w.Log.Info("optimize: an interrupted encode is queued again", "job", j.ID)
		// the probes' choice (Quality) is kept: the next run encodes at it
		// when the file did not change
		j.State, j.TmpPath, j.OutPath, j.OrigPath, j.StartedAt = StateQueued, "", "", "", nil
		if err := svc.Store.Set(ctx, j); err != nil {
			errs = append(errs, err)
		}
	}
	if err := w.recoverSwaps(ctx, false); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// recoverSwaps settles the swapping jobs; again: only those an earlier call
// left. One whose disk is away, where every name would look absent, or that
// the database failed on is left for upkeep to try again (w.unsettled).
func (w *Worker) recoverSwaps(ctx context.Context, again bool) error {
	svc := w.Svc
	swapping, err := svc.Store.InState(ctx, StateSwapping)
	if err != nil {
		return err
	}
	st, err := Load(ctx, svc.DB)
	if err != nil {
		return err
	}
	var errs []error
	left := map[int64]bool{}
	// the same order as a swap and a Revert: the swap lock, then the scan
	// lock
	svc.swapMu.Lock()
	defer svc.swapMu.Unlock()
	for _, j := range swapping {
		if again && !w.unsettled[j.ID] {
			continue
		}
		err := svc.Scanner.Locked(func() error {
			if svc.away(j.SrcPath) {
				left[j.ID] = true
				if !again {
					w.Log.Info("optimize: an interrupted swap waits for its disk", "job", j.ID, "file", j.SrcPath)
				}
				return nil
			}
			return w.recoverSwap(ctx, j, st)
		})
		if err != nil {
			left[j.ID] = true
			errs = append(errs, fmt.Errorf("optimize job %d: %w", j.ID, err))
		}
	}
	w.unsettled = left
	return errors.Join(errs...)
}

// recoverSwap settles one swapping job, under the scan lock.
func (w *Worker) recoverSwap(ctx context.Context, j Job, st Settings) error {
	svc := w.Svc
	src, tmp, out, orig := j.SrcPath, j.TmpPath, j.OutPath, j.OrigPath
	fail := func(why string, args ...any) error {
		w.Log.Error("optimize: recovery cannot tell what an interrupted swap left; nothing is changed",
			append([]any{"job", j.ID, "why", why, "src", src, "out", out, "orig", orig, "tmp", tmp}, args...)...)
		now := w.Now()
		j.State, j.Reason, j.Error, j.FinishedAt = StateFailed, reasonRecover, why, &now
		if err := svc.Store.Set(ctx, j); err != nil {
			return err
		}
		// the leftovers stay as they are: no new job may take the file
		// until somebody asks for it by hand
		return svc.Store.Skip(ctx, j.FileID, j.Stamp, reasonRecover)
	}
	if src == "" || out == "" || orig == "" || tmp == "" {
		return fail("a name is missing")
	}
	var rowPath string
	if err := svc.DB.QueryRowContext(ctx, `SELECT path FROM files WHERE id=?`, j.FileID).Scan(&rowPath); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var S, T, O, G bool
	for _, c := range []struct {
		p   string
		has *bool
	}{{src, &S}, {tmp, &T}, {out, &O}, {orig, &G}} {
		has, err := present(c.p)
		if err != nil {
			return fail("cannot look at a name", "err", err)
		}
		*c.has = has
	}
	// the source's name is free once the original went aside; when out is
	// src, out's presence says whether the encode took it
	srcFree := !S || out == src
	switch {
	case G && !T && O && srcFree && (rowPath == out || rowPath == src):
		// both renames done; the row's update may be lost
		if err := w.recoverRow(ctx, j, rowPath, out); err != nil {
			return fail("row update", "err", err)
		}
		return w.recoverDone(ctx, j, st, out)
	case G && T && !O && !S && rowPath == src:
		// the original went aside, the encode never came in: bring it in
		if err := os.Rename(tmp, out); err != nil {
			return fail("rename the encode in", "err", err)
		}
		if err := w.recoverRow(ctx, j, src, out); err != nil {
			if rerr := os.Rename(out, tmp); rerr != nil {
				w.Log.Error("optimize: recovery could not undo its rename", "job", j.ID, "err", rerr)
			}
			return fail("row update", "err", err)
		}
		return w.recoverDone(ctx, j, st, out)
	case G && !T && !O && !S && (rowPath == src || rowPath == out):
		// the encode is gone: the original goes back to its name
		if err := os.Rename(orig, src); err != nil {
			return fail("rename the original back", "err", err)
		}
		if rowPath != src {
			if _, err := svc.DB.ExecContext(ctx, `UPDATE files SET path=? WHERE id=? AND path=?`, src, j.FileID, rowPath); err != nil {
				return fail("row update", "err", err)
			}
		}
		w.Log.Info("optimize: an interrupted swap was undone, job queued again", "job", j.ID)
		w.requeue(ctx, j)
		return nil
	case !G && S && (out == src || !O) && rowPath == src:
		// the original never moved
		w.removeTemp(tmp)
		w.Log.Info("optimize: a swap that never began, job queued again", "job", j.ID)
		w.requeue(ctx, j)
		return nil
	}
	return fail("unexpected files", "srcExists", S, "tmpExists", T, "outExists", O, "origExists", G, "row", rowPath)
}

// recoverRow points the file row at out, with out's size, as ReplaceFile's
// lost update would have; the probe is read again.
func (w *Worker) recoverRow(ctx context.Context, j Job, rowPath, out string) error {
	fi, err := os.Stat(out)
	if err != nil {
		return err
	}
	res, err := w.Svc.DB.ExecContext(ctx, `UPDATE files SET path=?, size=?, mtime=?, probe_json=NULL, duration_ms=NULL, scan_sig=''
		WHERE id=? AND path=? AND (path<>? OR size<>? OR mtime<>?)`,
		out, fi.Size(), fi.ModTime().Unix(), j.FileID, rowPath, out, fi.Size(), fi.ModTime().Unix())
	if err != nil {
		return err
	}
	_, err = res.RowsAffected()
	return err
}

func (w *Worker) recoverDone(ctx context.Context, j Job, st Settings, out string) error {
	now := w.Now()
	fi, err := os.Stat(out)
	if err != nil {
		return err
	}
	// the purge removes the original when it is due; with KeepDays 0 that
	// is its next run, right after this
	until := now.AddDate(0, 0, st.KeepDays)
	j.State, j.Reason, j.Error, j.SizeAfter, j.FinishedAt, j.OrigUntil, j.TmpPath = StateDone, "", "", fi.Size(), &now, &until, ""
	w.Log.Info("optimize: an interrupted swap was finished", "job", j.ID, "file", out)
	return w.Svc.Store.Set(ctx, j)
}
