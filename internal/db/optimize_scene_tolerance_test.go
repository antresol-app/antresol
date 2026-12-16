package db

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// TestMigration0131_SceneTolerance: the skips judged by the strict stretch
// rule (scene_over_source) go, so those files are looked at again; every
// other skip stays with its stamp.
func TestMigration0131_SceneTolerance(t *testing.T) {
	raw, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TABLE optimize_skip (file_id INTEGER PRIMARY KEY, stamp TEXT NOT NULL, reason TEXT NOT NULL);
		INSERT INTO optimize_skip VALUES (1, 's1', 'scene_over_source'), (2, 's2', 'not_worth'), (3, 's3', 'quality'),
			(4, 's4', 'scene_over_source'), (5, 's5', 'not_worth_probed')`); err != nil {
		t.Fatal(err)
	}
	body, err := migrationsFS.ReadFile("migrations/0131_optimize_scene_tolerance.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(string(body)); err != nil {
		t.Fatal(err)
	}
	rows, err := raw.Query(`SELECT file_id, stamp, reason FROM optimize_skip ORDER BY file_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id int
		var stamp, reason string
		if err := rows.Scan(&id, &stamp, &reason); err != nil {
			t.Fatal(err)
		}
		got = append(got, stamp+":"+reason)
	}
	want := []string{"s2:not_worth", "s3:quality", "s5:not_worth_probed"}
	if len(got) != len(want) {
		t.Fatalf("left %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("left %v, want %v", got, want)
		}
	}
}
