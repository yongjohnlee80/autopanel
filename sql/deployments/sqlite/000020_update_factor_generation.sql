-- 000020: where a second factor was enrolled, and which one a session signed in with.
--
-- app_user.totp_by: terminal, where an administrator or an operator enrols or
--   vouches for it; app, a browser session of the person's own; empty for none,
--   and for one older than this script.
-- app_user.totp_gen: the factor's generation. It goes up whenever the factor is
--   enrolled, dropped or vouched for, and is never 0 for an enrolled one: each
--   that is enrolled now gets 1.
-- web_session.totp_gen: the generation the sign-in verified a code of. 0 for a
--   session of a user without a factor, and for every session older than this
--   script: it is no proof of a factor.
ALTER TABLE app_user ADD COLUMN totp_by TEXT NOT NULL DEFAULT '' CHECK (totp_by IN ('', 'terminal', 'app'));
ALTER TABLE app_user ADD COLUMN totp_gen INTEGER NOT NULL DEFAULT 0;
UPDATE app_user SET totp_gen = 1 WHERE totp <> 0;
ALTER TABLE web_session ADD COLUMN totp_gen INTEGER NOT NULL DEFAULT 0;
