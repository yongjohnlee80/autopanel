-- 000021, undone. The sessions stay; an earlier core asks for no fresh code.
ALTER TABLE web_session DROP COLUMN fresh_gen;
ALTER TABLE web_session DROP COLUMN fresh_at;
