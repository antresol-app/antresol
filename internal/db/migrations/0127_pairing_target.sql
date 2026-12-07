-- the profile a TV asks to sign in to (a profile switch on the TV); NULL: whoever approves picks
ALTER TABLE device_pairings ADD COLUMN target_user_id INTEGER REFERENCES users(id) ON DELETE CASCADE;
-- the approve screen's one-time «create a Family» hint was shown to this profile
ALTER TABLE users ADD COLUMN family_hint_seen INTEGER NOT NULL DEFAULT 0;
