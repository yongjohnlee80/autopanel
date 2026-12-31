-- 000017: a token that may deploy one stack.
--
-- api_token.stack_id: the stack a token of the role deployer is limited to, by
--   the stack's own id: another stack added later under its name is not it.
--   The token goes with the stack. A token of any other role has none.
--
-- SQLite can't change a table's CHECK, so the table is made anew, with its
-- rows and the ids it gave. Nothing refers to it.
CREATE TABLE api_token_new (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id      INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  name         TEXT NOT NULL,
  hash         BLOB NOT NULL UNIQUE,
  role         TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL,
  last_used_at INTEGER NOT NULL DEFAULT 0,
  revoked_at   INTEGER NOT NULL DEFAULT 0,
  stack_id     TEXT REFERENCES service(id) ON DELETE CASCADE,
  CHECK (name <> ''),
  CHECK (role IN ('admin', 'operator', 'mail', 'viewer', 'deployer')),
  CHECK ((role = 'deployer') = (stack_id IS NOT NULL))
);
INSERT INTO api_token_new(id, user_id, name, hash, role, created_at, expires_at, last_used_at, revoked_at)
  SELECT id, user_id, name, hash, role, created_at, expires_at, last_used_at, revoked_at FROM api_token;
DELETE FROM sqlite_sequence WHERE name = 'api_token_new';
INSERT INTO sqlite_sequence(name, seq) SELECT 'api_token_new', seq FROM sqlite_sequence WHERE name = 'api_token';
DROP TABLE api_token;
ALTER TABLE api_token_new RENAME TO api_token;
CREATE INDEX api_token_stack ON api_token(stack_id);
