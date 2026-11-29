-- The media optimizer: jobs that re-encode a library file smaller (a video
-- to HEVC and/or a lower height, lossless music to MP3), and the files it
-- decided to leave alone.
--
-- file_id has no foreign key on purpose: a job outlives its file row (the
-- library drops the row when the file's path disappears), and the purge
-- that deletes the kept original still has to find orig_path.
-- state: queued, running, swapping, done, failed, skipped, reverted,
-- cancelled. orig_until is a Unix time: the kept original may be deleted
-- from then on. encode_ms is the encode time measured when a schedule
-- window's end killed the encode (0: none measured); kills counts those.
CREATE TABLE optimize_jobs (
  id          INTEGER PRIMARY KEY,
  file_id     INTEGER NOT NULL,
  source      TEXT NOT NULL,
  params_json TEXT NOT NULL,
  now         INTEGER NOT NULL DEFAULT 0,
  priority    INTEGER NOT NULL DEFAULT 0,
  state       TEXT NOT NULL,
  reason      TEXT NOT NULL DEFAULT '',
  title       TEXT NOT NULL DEFAULT '',
  src_path    TEXT NOT NULL,
  tmp_path    TEXT NOT NULL DEFAULT '',
  out_path    TEXT NOT NULL DEFAULT '',
  orig_path   TEXT NOT NULL DEFAULT '',
  stamp       TEXT NOT NULL DEFAULT '',
  size_before INTEGER NOT NULL DEFAULT 0,
  size_after  INTEGER NOT NULL DEFAULT 0,
  est_after   INTEGER NOT NULL DEFAULT 0,
  created_at  TEXT NOT NULL,
  started_at  TEXT,
  finished_at TEXT,
  orig_until  INTEGER,
  error       TEXT NOT NULL DEFAULT '',
  encode_ms   INTEGER NOT NULL DEFAULT 0,
  kills       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX optimize_jobs_state ON optimize_jobs(state);
CREATE INDEX optimize_jobs_file ON optimize_jobs(file_id);

-- A file the optimizer judged not worth (or not able) to re-encode, with the
-- stamp (size, mtime, parameters) it was judged at: it is looked at again
-- only when the stamp changes.
CREATE TABLE optimize_skip (
  file_id INTEGER PRIMARY KEY,
  stamp   TEXT NOT NULL,
  reason  TEXT NOT NULL
);
