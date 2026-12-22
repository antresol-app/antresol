package dbtest

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"github.com/antresol-app/antresol/internal/db"
)

// A copy of the template must be the database migrating from scratch gives.
func TestCopyMatchesFreshDatabase(t *testing.T) {
	dump := func(d *sql.DB, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		rows, err := d.Query(`SELECT type || ' ' || name || ' ' || COALESCE(sql, '') FROM sqlite_master
			UNION ALL SELECT 'version ' || version FROM schema_migrations
			UNION ALL SELECT 'pragma ' || journal_mode FROM pragma_journal_mode`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return out
	}
	fresh := dump(db.Open(filepath.Join(t.TempDir(), "fresh.db")))
	copied := dump(Open(filepath.Join(t.TempDir(), "copy.db")))
	if !slices.Equal(fresh, copied) {
		t.Fatalf("the copy differs from a fresh database:\n%q\n%q", copied, fresh)
	}
}
