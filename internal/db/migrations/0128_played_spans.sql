-- played_spans: played time a player measured itself and sends with its
-- progress reports (PUT /api/progress/{itemId} "played"), one row per
-- sitting the client names (key). ms is the most of it credited to
-- watch_time so far and to_at (server time) where that credit ended, so a
-- report sent again, or a later one of the same sitting that has grown,
-- credits only what is new. Rows older than the oldest report a client
-- still sends are pruned as new ones come.
CREATE TABLE IF NOT EXISTS played_spans (
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  key     TEXT NOT NULL,
  item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  ms      INTEGER NOT NULL DEFAULT 0,
  to_at   TEXT NOT NULL,
  PRIMARY KEY (user_id, key)
);
-- an item's removal cascades here
CREATE INDEX played_spans_item ON played_spans(item_id);

CREATE TRIGGER played_spans_service_silent BEFORE INSERT ON played_spans
  WHEN (SELECT service FROM users WHERE id = NEW.user_id) = 1
BEGIN SELECT RAISE(IGNORE); END;
