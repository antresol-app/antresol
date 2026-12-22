-- files.audio_unknown: whether the file has an audio track of no known
-- language that stands in the way of its voice-over (1) or not (0), so the
-- admin's page and its counts do not parse every probe on each poll.
-- NULL: not judged yet. A trigger puts it back to NULL whenever probe_json is
-- written, by whatever writes it; internal/voclean judges the NULL ones (the
-- existing rows too, a batch at a time). A change of the judging code needs a
-- migration that sets the column NULL again.
ALTER TABLE files ADD COLUMN audio_unknown INTEGER;
CREATE TRIGGER files_audio_unknown AFTER UPDATE OF probe_json ON files BEGIN
  UPDATE files SET audio_unknown=NULL WHERE id=new.id;
END;
CREATE INDEX files_audio_unknown ON files(id) WHERE audio_unknown=1;
CREATE INDEX files_audio_pending ON files(id) WHERE audio_unknown IS NULL AND probe_json IS NOT NULL;
