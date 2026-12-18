package db

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

// TestMigration0135_WindowSlack: the skips the quality rule decided go
// (quality_unreachable, quality, not_worth_probed, scene_over_source), every
// other skip stays; a queued job forgets the choice its probes made under the
// old rule; the daily library pass forgets when it last ran, so it looks at
// the freed files in the next window.
func TestMigration0135_WindowSlack(t *testing.T) {
	raw, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TABLE optimize_skip (file_id INTEGER PRIMARY KEY, stamp TEXT NOT NULL, reason TEXT NOT NULL);
		INSERT INTO optimize_skip VALUES (1, 's1', 'quality_unreachable'), (2, 's2', 'not_worth'), (3, 's3', 'quality'),
			(4, 's4', 'scene_over_source'), (5, 's5', 'not_worth_probed'), (6, 's6', 'verify'), (7, 's7', 'interlaced'),
			(8, 's8', 'cancelled');
		CREATE TABLE optimize_jobs (id INTEGER PRIMARY KEY, state TEXT NOT NULL, quality_json TEXT NOT NULL DEFAULT '');
		INSERT INTO optimize_jobs VALUES (1, 'queued', '{"value":20}'), (2, 'done', '{"value":21}'), (3, 'skipped', '{"value":14}'),
			(4, 'queued', '');
		CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO settings VALUES ('optimize_library_check', '{"at":"2026-12-18T01:12:00Z"}'), ('optimize', '{}')`); err != nil {
		t.Fatal(err)
	}
	body, err := migrationsFS.ReadFile("migrations/0135_optimize_window_slack.sql")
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
			var a, b string
			if err := rows.Scan(&a, &b); err != nil {
				t.Fatal(err)
			}
			got = append(got, a+":"+b)
		}
		return got
	}
	if got, want := col(`SELECT stamp, reason FROM optimize_skip ORDER BY file_id`), []string{"s2:not_worth", "s6:verify", "s7:interlaced", "s8:cancelled"}; !slices.Equal(got, want) {
		t.Errorf("skips left %v, want %v", got, want)
	}
	if got, want := col(`SELECT state, quality_json FROM optimize_jobs ORDER BY id`), []string{"queued:", `done:{"value":21}`, `skipped:{"value":14}`, "queued:"}; !slices.Equal(got, want) {
		t.Errorf("jobs %v, want %v", got, want)
	}
	if got, want := col(`SELECT key, value FROM settings ORDER BY key`), []string{"optimize:{}"}; !slices.Equal(got, want) {
		t.Errorf("settings %v, want %v", got, want)
	}
}
