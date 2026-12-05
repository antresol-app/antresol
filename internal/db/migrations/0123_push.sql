-- Push notifications as a third channel of «Уведомления» (internal/notify):
-- the server tells the relay, the relay tells Apple or Google, the app
-- shows what only it can decrypt.

-- push_devices: one row per app session that registered for push. The row
-- is the session's: it goes when the session does (signing out, signing in
-- again on the same app, a profile deleted). kid: 16 random bytes in hex,
-- what the app and the server both know the key by (the associated data of
-- the encryption); key: the 32 bytes the app made. platform: apns |
-- apns-sandbox | fcm | poll (an Android without Google services: no token,
-- nothing goes to the relay, the messages wait in push_outbox for the app to
-- fetch). token: the platform's address of the install ('' for poll). A
-- token belongs to one session at a time (a profile switched on the same
-- install takes it over). lang: the language the app speaks. badge_sent:
-- the last badge number sent to the device (-1: none), badge_sent_at when.
CREATE TABLE push_devices (
  session_token TEXT PRIMARY KEY REFERENCES sessions(token) ON DELETE CASCADE,
  user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kid           TEXT NOT NULL UNIQUE,
  platform      TEXT NOT NULL,
  token         TEXT NOT NULL,
  key           BLOB NOT NULL,
  lang          TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  badge_sent    INTEGER NOT NULL DEFAULT -1,
  badge_sent_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX push_devices_token ON push_devices(platform, token);
CREATE INDEX push_devices_user ON push_devices(user_id);

-- notify_events: sent_at and sending_at belong to the mail channel, the tg_
-- ones to Telegram, these to push. push_sent_at: NULL while the event waits
-- for its push; push_tries, push_next_at (Unix seconds) and push_first_try_at
-- the relay's failures and the wait after them; seen_at: when the profile
-- opened it in an app (NULL: not yet), what the badge counts; push_on: 1
-- when the profile had a push device and the topic on as the event was
-- queued, so only those wait. What was queued before is done for push.
ALTER TABLE notify_events ADD COLUMN push_sent_at INTEGER NULL;
ALTER TABLE notify_events ADD COLUMN push_tries INTEGER NOT NULL DEFAULT 0;
ALTER TABLE notify_events ADD COLUMN push_next_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE notify_events ADD COLUMN push_first_try_at INTEGER NULL;
ALTER TABLE notify_events ADD COLUMN seen_at INTEGER NULL;
ALTER TABLE notify_events ADD COLUMN push_on INTEGER NOT NULL DEFAULT 0;
UPDATE notify_events SET push_sent_at = COALESCE(sent_at, created_at);
CREATE INDEX notify_events_push_pending ON notify_events(user_id) WHERE push_on=1 AND push_sent_at IS NULL;

-- notify_push_prefs: a profile's choice for each push topic (a topic with no
-- row takes its default, so a row is written only when the profile chooses).
-- on_at: when the topic was last turned on (Unix seconds): what happened
-- before is no news.
CREATE TABLE notify_push_prefs (
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  topic   TEXT NOT NULL,
  enabled INTEGER NOT NULL,
  on_at   INTEGER NOT NULL,
  PRIMARY KEY (user_id, topic)
);

-- push_log: when a profile's alert pushes went, what the limit of a few an
-- hour counts.
CREATE TABLE push_log (
  user_id INTEGER NOT NULL,
  sent_at INTEGER NOT NULL
);
CREATE INDEX push_log_user ON push_log(user_id, sent_at);

-- push_outbox: the messages of poll devices, as the JSON the app would have
-- decrypted, until the app fetches them.
CREATE TABLE push_outbox (
  id         INTEGER PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  json       TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
