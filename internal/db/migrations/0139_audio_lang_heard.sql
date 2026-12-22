-- The files the language model has listened to (internal/voclean), so that a
-- file is not listened to again while it is unchanged: what it could tell is
-- in audio_lang ('detected'). state: 'done' every track listened to got a
-- language; 'unsure' one did not (the admin's list says so); 'failed' the run
-- failed, tried again from retry_at (NULL: given up).
CREATE TABLE audio_lang_heard (
  file_id  INTEGER PRIMARY KEY REFERENCES files(id) ON DELETE CASCADE,
  size     INTEGER NOT NULL,
  mtime    INTEGER NOT NULL,
  layout   TEXT NOT NULL,  -- as audio_lang's
  state    TEXT NOT NULL CHECK (state IN ('done','unsure','failed')),
  fails    INTEGER NOT NULL DEFAULT 0,
  retry_at TEXT,
  at       TEXT NOT NULL
);
