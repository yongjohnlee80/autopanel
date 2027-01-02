-- 000021: when a code was last given in a session, beside its sign-in's.
--
-- web_session.fresh_at: that time, in Unix seconds; 0 for never, and so for
--   every session older than this script.
-- web_session.fresh_gen: the generation of the factor the code was of. A mark
--   stands for 15 minutes, and only while this is its user's generation.
ALTER TABLE web_session ADD COLUMN fresh_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE web_session ADD COLUMN fresh_gen INTEGER NOT NULL DEFAULT 0;
