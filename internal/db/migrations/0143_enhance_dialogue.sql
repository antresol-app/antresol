-- «Усиление диалогов»: a profile's switch (playback_flags), and the speech
-- the model isolated from a stereo track (internal/voclean dialogue.go),
-- mixed louder while it plays.
--
-- One row per track asked for: audio_index is its ffprobe stream index, or
-- voclean.ExternalIndex of audio_path for a file beside the video. state:
-- queued, done (path is the speech), failed (retried at retry_at; NULL:
-- given up). file_size/file_mtime: the file as it was; one replaced since is
-- made again. start_ms: where the speech starts on the file's timestamps.
ALTER TABLE playback_flags ADD COLUMN enhance_dialogue INTEGER NOT NULL DEFAULT 0;

CREATE TABLE dialogue_speech (
  file_id     INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  audio_index INTEGER NOT NULL,
  audio_path  TEXT NOT NULL DEFAULT '',
  state       TEXT NOT NULL DEFAULT 'queued',
  path        TEXT NOT NULL DEFAULT '',
  file_size   INTEGER NOT NULL DEFAULT 0,
  file_mtime  INTEGER NOT NULL DEFAULT 0,
  start_ms    REAL NOT NULL DEFAULT 0,
  fails       INTEGER NOT NULL DEFAULT 0,
  retry_at    TEXT NULL,
  error       TEXT NOT NULL DEFAULT '',
  asked_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  PRIMARY KEY (file_id, audio_index)
);
