-- A tracked episode's overview (the metadata language) and length in minutes
-- (TMDB's; 0 = unknown), for the episode list. Filled by the next refresh.
ALTER TABLE title_episodes ADD COLUMN overview TEXT NOT NULL DEFAULT '';
ALTER TABLE title_episodes ADD COLUMN runtime INTEGER NOT NULL DEFAULT 0;
