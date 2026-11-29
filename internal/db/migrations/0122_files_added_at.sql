-- When a file came into the library (RFC 3339, UTC). The background tasks
-- take new files first; a row that was here before this column has NULL and
-- counts with its item's added_at. The trigger stamps every new row; an
-- upsert of a known path keeps what it has.
ALTER TABLE files ADD COLUMN added_at TEXT;
CREATE TRIGGER files_added_at AFTER INSERT ON files WHEN new.added_at IS NULL
BEGIN UPDATE files SET added_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = new.id; END;
