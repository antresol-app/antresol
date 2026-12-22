// Package dbtest opens a migrated database for tests of other packages.
// Running every migration takes tens of milliseconds, and seconds under the
// race detector, so it happens once per test process and each new database
// starts as a copy of the result. The tests of package db run the
// migrations themselves.
package dbtest

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/antresol-app/antresol/internal/db"
)

var template = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "dbtemplate")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "template.db")
	d, err := db.Open(file)
	if err != nil {
		return nil, err
	}
	// everything into the main file, which alone is copied
	if _, err := d.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		d.Close()
		return nil, err
	}
	if err := d.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(file)
})

// Open is db.Open for a test. A file that does not exist yet starts as a copy
// of the migrated template; an existing one is opened as it is.
func Open(file string) (*sql.DB, error) {
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		b, err := template()
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(file, b, 0o644); err != nil {
			return nil, err
		}
	}
	return db.Open(file)
}
