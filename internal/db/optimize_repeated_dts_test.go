package db

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

// TestMigration0140_RepeatedDTS: a job that failed its decode check on
// nothing but "Last message repeated N times" no longer counts as failed and
// its file's skip row goes; any other error, and a skip row a later failure
// wrote, stays; the daily library pass forgets when it last ran.
func TestMigration0140_RepeatedDTS(t *testing.T) {
	raw, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "old.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	const once = "decode at 10%: Last message repeated 3 times"
	if _, err := raw.Exec(`CREATE TABLE optimize_skip (file_id INTEGER PRIMARY KEY, stamp TEXT NOT NULL, reason TEXT NOT NULL);
		CREATE TABLE optimize_jobs (id INTEGER PRIMARY KEY, file_id INTEGER NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL, error TEXT NOT NULL);
		CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO settings VALUES ('optimize_library_check', '{}'), ('optimize', '{}')`); err != nil {
		t.Fatal(err)
	}
	const dts = "[null @ 0x5cc87e402f00] Application provided invalid, non monotonically increasing dts to muxer in stream 0: 4 >= 4"
	for i, j := range []struct {
		file                 int
		state, reason, error string
	}{
		{1, "failed", "verify", once},
		{2, "failed", "verify", "decode at 50%: Last message repeated 1 times\n    Last message repeated 12 times"},
		{3, "failed", "verify", "decode at 50%: Last message repeated 3 times\n[hevc @ 0x1] Invalid NAL unit size\n    Last message repeated 2 times"},
		{4, "failed", "verify", "decode at 90%: " + dts + "\n    Last message repeated 3 times"},
		{5, "failed", "verify", "decode at 90%: exit status 1: Last message repeated 3 times"},
		{6, "failed", "verify", once},
		{6, "failed", "verify", "duration 10.0 s, source 20.0 s"},
		{7, "failed", "verify", "duration 10.0 s, source 20.0 s"},
		{7, "failed", "verify", once},
		{8, "failed", "ffmpeg", "boom"},
		{9, "done", "", ""},
	} {
		if _, err := raw.Exec(`INSERT INTO optimize_jobs VALUES (?,?,?,?,?)`, i+1, j.file, j.state, j.reason, j.error); err != nil {
			t.Fatal(err)
		}
		if j.reason != "" {
			if _, err := raw.Exec(`INSERT OR REPLACE INTO optimize_skip VALUES (?, 's', ?)`, j.file, j.reason); err != nil {
				t.Fatal(err)
			}
		}
	}
	body, err := migrationsFS.ReadFile("migrations/0140_optimize_repeated_dts.sql")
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
	if got, want := col(`SELECT id FROM optimize_jobs WHERE state='skipped' ORDER BY id`), []string{"1", "2", "6", "9"}; !slices.Equal(got, want) {
		t.Errorf("jobs no longer failed %v, want %v", got, want)
	}
	if got, want := col(`SELECT file_id FROM optimize_skip ORDER BY file_id`), []string{"3", "4", "5", "6", "8"}; !slices.Equal(got, want) {
		t.Errorf("files still left out %v, want %v", got, want)
	}
	if got, want := col(`SELECT key FROM settings`), []string{"optimize"}; !slices.Equal(got, want) {
		t.Errorf("settings %v, want %v", got, want)
	}
}
