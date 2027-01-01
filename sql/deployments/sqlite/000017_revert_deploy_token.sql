-- 000017, undone. A token that may deploy one stack goes: an earlier core has no
-- such role.
CREATE TABLE api_token_old (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id      INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  name         TEXT NOT NULL,
  hash         BLOB NOT NULL UNIQUE,
  role         TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL,
  last_used_at INTEGER NOT NULL DEFAULT 0,
  revoked_at   INTEGER NOT NULL DEFAULT 0,
  CHECK (name <> ''),
  CHECK (role IN ('admin', 'operator', 'mail', 'viewer'))
);
INSERT INTO api_token_old(id, user_id, name, hash, role, created_at, expires_at, last_used_at, revoked_at)
  SELECT id, user_id, name, hash, role, created_at, expires_at, last_used_at, revoked_at FROM api_token WHERE role <> 'deployer';
DELETE FROM sqlite_sequence WHERE name = 'api_token_old';
INSERT INTO sqlite_sequence(name, seq) SELECT 'api_token_old', seq FROM sqlite_sequence WHERE name = 'api_token';
DROP TABLE api_token;
ALTER TABLE api_token_old RENAME TO api_token;
