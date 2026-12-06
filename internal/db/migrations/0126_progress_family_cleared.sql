-- A member's tombstone against the Family's writes only: the Family's
-- «unwatched» took back the row it wrote into the member's progress, or the
-- member went back to its own place (which deleted a row the Family wrote).
-- A Family's write carried to the member is refused unless it is newer than
-- cleared_at, so a late report of the Family (an offline queue) does not
-- bring the row back. The member's own writes are not refused by it.
CREATE TABLE progress_family_cleared (
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  item_id    INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  cleared_at TEXT NOT NULL,
  PRIMARY KEY (user_id, item_id)
);

-- What a profile watched: a service profile writes none of it (see 0119).
CREATE TRIGGER progress_family_cleared_service_silent BEFORE INSERT ON progress_family_cleared
  WHEN (SELECT service FROM users WHERE id = NEW.user_id) = 1
BEGIN SELECT RAISE(IGNORE); END;
