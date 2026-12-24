package voclean

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// move brings the tracks made in DataDir/audio to Dir, when that is another
// folder: they are as large as the films' own sound, and DataDir belongs on
// the small fast disk with the database. A track is put in the new folder
// whole, then its row names it there; the old file goes with the next pass, so
// that a player that has just been told the old path still finds it. It stands
// while someone watches, and an interrupted move goes on with the next pass.
func (w *Worker) move(ctx context.Context) error {
	from, to := w.oldDir(), w.dir()
	if filepath.Clean(from) == filepath.Clean(to) {
		return nil
	}
	entries, err := os.ReadDir(from)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	moved := 0
	defer func() {
		if moved > 0 {
			w.log().Info("voclean: tracks moved", "to", to, "tracks", moved)
		}
	}()
	for _, e := range entries {
		track, kept := fileName.MatchString(e.Name()), keptName.MatchString(e.Name())
		if !e.Type().IsRegular() || !track && !kept {
			continue
		}
		if err := w.quiet(ctx); err != nil {
			return err
		}
		if !w.diskOK() {
			return nil
		}
		old, now := filepath.Join(from, e.Name()), filepath.Join(to, e.Name())
		named := kept // the speech kept for the next run has no row
		if track {
			if err := w.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM cleaned_audio WHERE state='done' AND path=?)`, old).Scan(&named); err != nil {
				return err
			}
		}
		if named {
			if err := place(ctx, old, now); err != nil {
				return fmt.Errorf("voclean: move %s: %w", e.Name(), err)
			}
		}
		if named && track {
			if _, err := w.DB.ExecContext(ctx, `UPDATE cleaned_audio SET path=? WHERE state='done' AND path=?`, now, old); err != nil {
				return err
			}
			moved++
			continue
		}
		if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
			w.log().Warn("voclean: remove", "path", old, "err", err)
		}
	}
	return nil
}

// quiet waits until nobody watches.
func (w *Worker) quiet(ctx context.Context) error {
	for w.Busy != nil && w.Busy() {
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
		if ctx.Err() != nil {
			break
		}
	}
	return ctx.Err()
}

// place puts the file old at path as well: a second name on one disk, else a
// copy that has its name only once it is whole and on the disk.
func place(ctx context.Context, old, path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if os.Link(old, path) == nil {
		return nil
	}
	return copyFile(ctx, old, path)
}

func copyFile(ctx context.Context, old, path string) error {
	in, err := os.Open(old)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := path + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, ctxReader{ctx, in})
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// ctxReader ends a long copy when ctx does.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
