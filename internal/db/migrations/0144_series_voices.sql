-- The voice-over a profile goes on with in a series, whatever plays it (a
-- library file or an addon's stream). The series is named by its TMDB id.
-- series_voices: the voice the profile last stayed in; dub is its kind (dub,
-- multi, single, original), options the names there were to choose from (a
-- JSON list), source «library» or the addon's id.
CREATE TABLE series_voices (
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  tmdb_id    INTEGER NOT NULL,
  voice      TEXT NOT NULL,
  lang       TEXT NOT NULL DEFAULT '',
  dub        TEXT NOT NULL DEFAULT '',
  by_hand    INTEGER NOT NULL DEFAULT 0,
  options    TEXT NOT NULL DEFAULT '[]',
  source     TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
  PRIMARY KEY (user_id, tmdb_id)
);

-- series_voice_picks: the last picks of the voice per profile and series (at
-- most 50), for ranking voices by comparisons later.
CREATE TABLE series_voice_picks (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  tmdb_id    INTEGER NOT NULL,
  season     INTEGER NOT NULL DEFAULT 0,
  episode    INTEGER NOT NULL DEFAULT 0,
  voice      TEXT NOT NULL,
  lang       TEXT NOT NULL DEFAULT '',
  dub        TEXT NOT NULL DEFAULT '',
  by_hand    INTEGER NOT NULL DEFAULT 0,
  options    TEXT NOT NULL DEFAULT '[]',
  source     TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
CREATE INDEX series_voice_picks_series ON series_voice_picks(user_id, tmdb_id);

-- A service profile writes nothing of what it watched (see 0119).
CREATE TRIGGER series_voices_service_silent BEFORE INSERT ON series_voices
  WHEN (SELECT service FROM users WHERE id = NEW.user_id) = 1
BEGIN SELECT RAISE(IGNORE); END;

CREATE TRIGGER series_voice_picks_service_silent BEFORE INSERT ON series_voice_picks
  WHEN (SELECT service FROM users WHERE id = NEW.user_id) = 1
BEGIN SELECT RAISE(IGNORE); END;
