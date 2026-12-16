package db

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

// TestMigration0132_UnreachableReprobe: every skip the probes decided goes,
// quality_unreachable and not_worth_probed (the QSV probes that judged them
// measured misaligned frames, and a skip row has no time to pick the suspect
// ones by); every other skip stays.
func TestMigration0132_UnreachableReprobe(t *testing.T) {
	raw, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TABLE optimize_skip (file_id INTEGER PRIMARY KEY, stamp TEXT NOT NULL, reason TEXT NOT NULL);
		INSERT INTO optimize_skip VALUES (1, 's1', 'quality_unreachable'), (2, 's2', 'not_worth'), (3, 's3', 'quality'),
			(4, 's4', 'quality_unreachable'), (5, 's5', 'not_worth_probed'), (6, 's6', 'verify')`); err != nil {
		t.Fatal(err)
	}
	body, err := migrationsFS.ReadFile("migrations/0132_optimize_unreachable_reprobe.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(string(body)); err != nil {
		t.Fatal(err)
	}
	rows, err := raw.Query(`SELECT stamp, reason FROM optimize_skip ORDER BY file_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var stamp, reason string
		if err := rows.Scan(&stamp, &reason); err != nil {
			t.Fatal(err)
		}
		got = append(got, stamp+":"+reason)
	}
	if want := []string{"s2:not_worth", "s3:quality", "s6:verify"}; !slices.Equal(got, want) {
		t.Fatalf("left %v, want %v", got, want)
	}
}
