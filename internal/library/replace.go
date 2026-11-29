package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrFileMoved is returned when the file row no longer points at the path a
// swap expected: someone (a rename, an organize) moved it while the new file
// was being made. Nothing is changed on disk then.
var ErrFileMoved = errors.New("library: file row moved")

// ReplaceFile puts the file tmp in the place of src for the file row id: src
// is renamed aside to orig (never overwritten or deleted), tmp becomes out,
// and the row follows, under the scan lock, so no scan sees the disk without
// the row or the row without the disk. The id survives, and with it progress,
// subtitles and the item. out may be src itself (the same format) or a
// sibling with another extension; a differing out, and orig, must not exist yet.
//
// The row's probe, duration and scan signature are reset: the content is new,
// so the next scan reads it again instead of trusting the old signature.
// When the row is no longer at src, both renames are undone and ErrFileMoved
// is returned. A nil Scanner takes no lock.
func (s *Scanner) ReplaceFile(ctx context.Context, db *sql.DB, id int64, src, tmp, out, orig string) error {
	if orig == "" {
		return errors.New("library: replace: no name for the original")
	}
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	if out != src {
		if _, err := os.Stat(out); err == nil {
			return fmt.Errorf("library: replace: %s already exists", filepath.Base(out))
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	// Lstat, so a dangling link counts too: rename would replace a kept
	// original from an earlier swap without a word
	if _, err := os.Lstat(orig); err == nil {
		return fmt.Errorf("library: replace: %s already exists", filepath.Base(orig))
	} else if !os.IsNotExist(err) {
		return err
	}
	info, err := os.Stat(tmp)
	if err != nil {
		return err
	}
	if err := os.Rename(src, orig); err != nil {
		return err
	}
	if err := os.Rename(tmp, out); err != nil {
		return errors.Join(err, os.Rename(orig, src))
	}
	res, err := db.ExecContext(ctx, `UPDATE files SET path=?, size=?, mtime=?, probe_json=NULL, duration_ms=NULL, scan_sig='' WHERE id=? AND path=?`,
		out, info.Size(), info.ModTime().Unix(), id, src)
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil && n == 0 {
			err = ErrFileMoved
		}
	}
	if err != nil {
		return errors.Join(err, os.Rename(out, tmp), os.Rename(orig, src))
	}
	return nil
}

// RestoreFile reverses ReplaceFile: the file now at cur is set aside as
// cur+".optimize-revert", the original orig goes back to back, and the row
// follows, under the scan lock. back may be cur itself or the original's
// path with its old extension; a differing back must not exist yet. When the
// row is no longer at cur everything is renamed back and ErrFileMoved is
// returned. Only once the row is updated is the set-aside file removed, so
// an error from that last step means the original is restored and only the
// hidden aside file is left behind.
func (s *Scanner) RestoreFile(ctx context.Context, db *sql.DB, id int64, cur, orig, back string) error {
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	if back != cur {
		if _, err := os.Stat(back); err == nil {
			return fmt.Errorf("library: restore: %s already exists", filepath.Base(back))
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	aside := cur + ".optimize-revert"
	if _, err := os.Stat(aside); err == nil {
		return fmt.Errorf("library: restore: %s already exists", filepath.Base(aside))
	}
	if err := os.Rename(cur, aside); err != nil {
		return err
	}
	if err := os.Rename(orig, back); err != nil {
		return errors.Join(err, os.Rename(aside, cur))
	}
	info, err := os.Stat(back)
	var res sql.Result
	if err == nil {
		res, err = db.ExecContext(ctx, `UPDATE files SET path=?, size=?, mtime=?, probe_json=NULL, duration_ms=NULL, scan_sig='' WHERE id=? AND path=?`,
			back, info.Size(), info.ModTime().Unix(), id, cur)
	}
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil && n == 0 {
			err = ErrFileMoved
		}
	}
	if err != nil {
		return errors.Join(err, os.Rename(back, orig), os.Rename(aside, cur))
	}
	return os.Remove(aside)
}

// Locked runs fn under the scan lock, as ReplaceFile does its renames: the
// optimizer's start-up recovery finishes or undoes a swap a crash
// interrupted, and no scan may see the disk halfway. A nil Scanner takes no
// lock.
func (s *Scanner) Locked(fn func() error) error {
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	return fn()
}
