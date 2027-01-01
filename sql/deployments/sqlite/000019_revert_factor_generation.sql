-- 000019, undone. The factors and the sessions stay; an earlier core reads
-- neither where a factor was enrolled nor its generation.
ALTER TABLE web_session DROP COLUMN totp_gen;
ALTER TABLE app_user DROP COLUMN totp_gen;
ALTER TABLE app_user DROP COLUMN totp_by;
