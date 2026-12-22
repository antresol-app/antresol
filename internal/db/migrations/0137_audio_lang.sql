-- An audio track's language where the file says none (or says it wrong):
-- stated by an admin ('manual') or found by listening ('detected'). The media
-- file is not touched: the row is laid over files.probe_json wherever a probe
-- is stored (internal/audiolang). A manual row wins over a detected one, which
-- only ever fills a stream the file leaves untagged.
-- layout is the file's audio streams (index, codec, channels, title) as they
-- were then: a file replaced by one with other tracks does not take it.
CREATE TABLE audio_lang (
  file_id      INTEGER NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  stream_index INTEGER NOT NULL, -- ffprobe's
  source       TEXT NOT NULL CHECK (source IN ('manual','detected')),
  lang         TEXT NOT NULL,    -- ISO 639-2 ("rus", "eng")
  layout       TEXT NOT NULL,
  set_at       TEXT NOT NULL,    -- RFC3339
  PRIMARY KEY (file_id, stream_index, source)
);
