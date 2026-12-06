ALTER TABLE sessions ADD COLUMN platform TEXT NOT NULL DEFAULT '';
ALTER TABLE device_pairings ADD COLUMN platform TEXT NOT NULL DEFAULT '';
CREATE TABLE sendto_offers (
  id           INTEGER PRIMARY KEY AUTOINCREMENT, -- never reused: a stale accept cannot take a newer offer
  device_id    TEXT NOT NULL UNIQUE,      -- one offer per TV
  from_user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  payload      TEXT NOT NULL,             -- JSON: {"item":{"id"}} | {"online":{...}}
  position_ms  INTEGER NOT NULL,
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL
);
CREATE TABLE sendto_recent (
  user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device_id TEXT NOT NULL,
  used_at   INTEGER NOT NULL,
  PRIMARY KEY (user_id, device_id)
);
