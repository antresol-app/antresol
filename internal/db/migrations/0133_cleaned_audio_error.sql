-- «Неподходящие дорожки»: a failed track keeps what went wrong (the error of
-- its last try, ffmpeg's words often), shown in the admin's list of the
-- tracks not cleaned. '' for the tracks not failed, and for the ones that
-- failed before it was kept.
ALTER TABLE cleaned_audio ADD COLUMN error TEXT NOT NULL DEFAULT '';
