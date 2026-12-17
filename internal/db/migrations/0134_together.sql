-- «Смотреть вместе»: a session of up to four profiles watching one title in
-- step, and who is in it. state_json is the last position anyone put (a late
-- comer or a client that reconnects starts from it). Times are Unix ms.
CREATE TABLE together_sessions (
  id         INTEGER PRIMARY KEY AUTOINCREMENT, -- never reused: a stale link cannot open a newer session
  host_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  item_id    INTEGER NOT NULL,                  -- the title now playing (follows the next episode)
  state_json TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  ended_at   INTEGER                            -- NULL while it lives
);
CREATE TABLE together_members (
  session_id INTEGER NOT NULL REFERENCES together_sessions(id) ON DELETE CASCADE,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  status     TEXT NOT NULL CHECK (status IN ('invited','joined','left','declined')),
  invited_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
  invited_at INTEGER NOT NULL,
  joined_at  INTEGER,
  PRIMARY KEY (session_id, user_id)
);
CREATE INDEX together_members_user ON together_members(user_id, status);
-- the sweep looks at the invitations by their age, at the live sessions by
-- when they were last touched and at the ended ones by when they ended
CREATE INDEX together_members_invited ON together_members(invited_at) WHERE status='invited';
CREATE INDEX together_sessions_live ON together_sessions(updated_at) WHERE ended_at IS NULL;
CREATE INDEX together_sessions_ended ON together_sessions(ended_at) WHERE ended_at IS NOT NULL;
