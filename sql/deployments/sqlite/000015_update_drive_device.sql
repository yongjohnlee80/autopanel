-- 000015: a member's devices. A device opens its member's drive by itself,
-- over WebDAV, with a secret of its own in place of a browser session.
--
-- drive_device: one device a row, gone when it is revoked.
--   member_id    whose it is; it goes with the member
--   name         what the member called it
--   secret_hash  SHA-256 of its secret: 32 random bytes, which need no slow
--                hash. The secret itself is kept nowhere
--   folder_id    the one folder it may open, and it goes with that folder;
--                NULL: all its member may
--   can_write    whether it may change anything
--   seen_at      when it was last used; ends_at when it stops working, 0: when
--                it is revoked
--
-- drive_content is begun by a browser session or by a device, exactly one:
--   session      as before, and empty for a device's
--   device_id    the device's row, 0 for a session's. A plain number: what a
--                device uploaded stays when the device is revoked, and an id is
--                never given twice
--
-- SQLite can't change a table's CHECK, so the table is made anew, with its
-- rows. Nothing refers to it.
CREATE TABLE IF NOT EXISTS drive_device (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  member_id   INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  name        TEXT NOT NULL,
  secret_hash BLOB NOT NULL UNIQUE,
  folder_id   INTEGER REFERENCES drive_node(id) ON DELETE CASCADE,
  can_write   INTEGER NOT NULL DEFAULT 0,
  made_at     INTEGER NOT NULL,
  seen_at     INTEGER NOT NULL DEFAULT 0,
  ends_at     INTEGER NOT NULL DEFAULT 0,
  CHECK (name <> '' AND length(secret_hash) = 32),
  CHECK (can_write IN (0, 1)),
  CHECK (made_at >= 0 AND seen_at >= 0 AND ends_at >= 0)
);
CREATE INDEX IF NOT EXISTS drive_device_member ON drive_device(member_id, id);
CREATE INDEX IF NOT EXISTS drive_device_folder ON drive_device(folder_id);

CREATE TABLE drive_content_new (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  owner_id     INTEGER REFERENCES app_user(id) ON DELETE RESTRICT,
  by_id        INTEGER REFERENCES app_user(id) ON DELETE SET NULL,
  node_id      INTEGER REFERENCES drive_node(id),
  object       TEXT NOT NULL UNIQUE,
  wrapped_key  BLOB NOT NULL DEFAULT x'',
  key_gen      INTEGER NOT NULL DEFAULT 0,
  format       INTEGER NOT NULL,
  size         INTEGER NOT NULL,
  chunk        INTEGER NOT NULL,
  state        TEXT NOT NULL,
  for_parent   INTEGER NOT NULL DEFAULT 0,
  for_name     TEXT NOT NULL DEFAULT '',
  for_file     INTEGER NOT NULL DEFAULT 0,
  committed_as TEXT NOT NULL DEFAULT '',
  ticket       BLOB NOT NULL UNIQUE,
  session      BLOB NOT NULL,
  device_id    INTEGER NOT NULL DEFAULT 0,
  attempt      BLOB NOT NULL DEFAULT x'',
  lease_until  INTEGER NOT NULL DEFAULT 0,
  begun_at     INTEGER NOT NULL,
  committed_at INTEGER NOT NULL DEFAULT 0,
  kept_at      INTEGER NOT NULL DEFAULT 0,
  died_at      INTEGER NOT NULL DEFAULT 0,
  CHECK (state IN ('pending', 'sending', 'whole', 'kept', 'dead')),
  CHECK (object <> '' AND format > 0 AND size >= 0 AND chunk > 0),
  CHECK (length(ticket) = 32 AND length(attempt) IN (0, 16)),
  -- one of the two began it
  CHECK ((length(session) = 32 AND device_id = 0) OR (length(session) = 0 AND device_id > 0)),
  -- what each state holds, and nothing else does
  CHECK ((state = 'dead') = (owner_id IS NULL)),
  CHECK ((state = 'dead') = (died_at > 0)),
  CHECK ((state IN ('whole', 'kept')) = (node_id IS NOT NULL)),
  CHECK ((state IN ('whole', 'kept')) = (length(wrapped_key) > 0)),
  CHECK ((state IN ('whole', 'kept')) = (committed_as <> '')),
  CHECK (state = 'dead' OR (state = 'pending') = (length(attempt) = 0)),
  CHECK (state = 'dead' OR (state = 'kept') = (kept_at > 0))
);

INSERT INTO drive_content_new(id, owner_id, by_id, node_id, object, wrapped_key, key_gen, format, size, chunk, state, for_parent, for_name, for_file, committed_as, ticket, session, attempt, lease_until, begun_at, committed_at, kept_at, died_at) SELECT id, owner_id, by_id, node_id, object, wrapped_key, key_gen, format, size, chunk, state, for_parent, for_name, for_file, committed_as, ticket, session, attempt, lease_until, begun_at, committed_at, kept_at, died_at FROM drive_content;
-- an id is never given twice: the count goes on where it was
DELETE FROM sqlite_sequence WHERE name = 'drive_content_new';
INSERT INTO sqlite_sequence(name, seq) SELECT 'drive_content_new', seq FROM sqlite_sequence WHERE name = 'drive_content';
DROP TABLE drive_content;
ALTER TABLE drive_content_new RENAME TO drive_content;
-- a file has one content
CREATE UNIQUE INDEX IF NOT EXISTS drive_content_whole ON drive_content(node_id) WHERE state = 'whole';
CREATE INDEX IF NOT EXISTS drive_content_node ON drive_content(node_id);
CREATE INDEX IF NOT EXISTS drive_content_owner ON drive_content(owner_id, state);
CREATE INDEX IF NOT EXISTS drive_content_state ON drive_content(state, id);
