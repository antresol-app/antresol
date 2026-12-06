-- «Семья»: a profile (users.family = 1) that the household shares, and the
-- profiles it is written into (family_members, set by an admin). What the
-- Family profile watches is carried to every member's own progress row
-- (progress.via_family names the Family that wrote it), and the member's own
-- last place in an item is kept apart (progress_own, progress_own_last) so
-- that it can be returned to. A Family profile is neither an administrator
-- nor a kid's profile, has no managed accounts and no separate history.
ALTER TABLE users ADD COLUMN family INTEGER NOT NULL DEFAULT 0;
CREATE TABLE family_members (
  family_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  PRIMARY KEY (family_id, user_id)
);
CREATE INDEX family_members_user ON family_members(user_id);
-- via_family: the Family profile whose watching wrote this row (0: the profile's own)
ALTER TABLE progress ADD COLUMN via_family INTEGER NOT NULL DEFAULT 0;
-- a Family's «unwatched» and its deletion look its rows up by it
CREATE INDEX progress_via_family ON progress(via_family);
-- a member's own latest place in an item, from their own watching only
CREATE TABLE progress_own (
  user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  item_id     INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  position_ms INTEGER NOT NULL,
  duration_ms INTEGER NOT NULL,
  locator     TEXT NOT NULL DEFAULT '',
  played      INTEGER NOT NULL DEFAULT 0,
  updated_at  TEXT NOT NULL,
  PRIMARY KEY (user_id, item_id)
);
-- a member's own last episode (or volume) of a series (or comic)
CREATE TABLE progress_own_last (
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  series_id  INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  item_id    INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (user_id, series_id)
);

-- The two tables of own places hold what a profile watched: a service
-- profile writes none of it (see 0119).
CREATE TRIGGER progress_own_service_silent BEFORE INSERT ON progress_own
  WHEN (SELECT service FROM users WHERE id = NEW.user_id) = 1
BEGIN SELECT RAISE(IGNORE); END;

CREATE TRIGGER progress_own_last_service_silent BEFORE INSERT ON progress_own_last
  WHEN (SELECT service FROM users WHERE id = NEW.user_id) = 1
BEGIN SELECT RAISE(IGNORE); END;
