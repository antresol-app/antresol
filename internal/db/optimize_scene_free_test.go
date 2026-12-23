package db

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

// TestMigration0141_SceneFree: a file whose latest job was refused for a
// stretch that grew by less than 1 MiB is looked at again; a bigger growth, a
// later job with another verdict and an error without the sizes keep the row.
func TestMigration0141_SceneFree(t *testing.T) {
	raw, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TABLE optimize_skip (file_id INTEGER PRIMARY KEY, stamp TEXT NOT NULL, reason TEXT NOT NULL);
		CREATE TABLE optimize_jobs (id INTEGER PRIMARY KEY, file_id INTEGER NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL, error TEXT NOT NULL);
		CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO settings VALUES ('optimize_library_check', '{}'), ('optimize', '{}')`); err != nil {
		t.Fatal(err)
	}
	const (
		titles = "1 stretches of 30 s are bigger than the source's by more than 15 %, the largest from 3050 s: 410476 bytes, the source's 345557 (+18.8 %); the result is 2993867427 bytes (video 2733535135), the source 4420868104 (67.7 %)"
		film   = "21 stretches of 30 s are bigger than the source's by more than 15 %, the largest from 2410 s: 185851953 bytes, the source's 119332434 (+55.7 %); the result is 13834553392 bytes (video 10254036592), the source 18056443418 (76.6 %)"
	)
	for i, j := range []struct {
		file          int
		reason, error string
	}{
		{1, "scene_over_source", titles},
		{2, "scene_over_source", film},
		{3, "scene_over_source", film},
		{3, "scene_over_source", titles},
		{4, "scene_over_source", titles},
		{4, "scene_over_source", film},
		{5, "scene_over_source", titles},
		{5, "quality", "under the floor"},
		{6, "scene_over_source", ""},
	} {
		if _, err := raw.Exec(`INSERT INTO optimize_jobs VALUES (?,?,'skipped',?,?)`, i+1, j.file, j.reason, j.error); err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`INSERT OR REPLACE INTO optimize_skip VALUES (?, 's', ?)`, j.file, j.reason); err != nil {
			t.Fatal(err)
		}
	}
	body, err := migrationsFS.ReadFile("migrations/0141_optimize_scene_free.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(string(body)); err != nil {
		t.Fatal(err)
	}
	col := func(q string) []string {
		t.Helper()
		rows, err := raw.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				t.Fatal(err)
			}
			got = append(got, a)
		}
		return got
	}
	if got, want := col(`SELECT CAST(file_id AS TEXT) FROM optimize_skip ORDER BY file_id`), []string{"2", "4", "5", "6"}; !slices.Equal(got, want) {
		t.Errorf("skip rows left %v, want %v", got, want)
	}
	if got, want := col(`SELECT key FROM settings ORDER BY key`), []string{"optimize"}; !slices.Equal(got, want) {
		t.Errorf("settings left %v, want %v", got, want)
	}
}
