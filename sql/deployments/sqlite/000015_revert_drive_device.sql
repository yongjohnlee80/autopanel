-- 000015, undone. Every device is forgotten. What a device uploaded stays: its
-- contents get a session that no cookie has. One that was not whole yet is made
-- dead, as an upload given up is, and its room is given back: nothing would end
-- it otherwise while its sender renews.
UPDATE drive_quota SET reserved = reserved - (SELECT COALESCE(SUM(size), 0) FROM drive_content c WHERE c.owner_id = drive_quota.owner_id AND c.device_id > 0 AND c.state IN ('pending', 'sending'))
WHERE owner_id IN (SELECT owner_id FROM drive_content WHERE device_id > 0 AND state IN ('pending', 'sending'));
UPDATE drive_content SET state = 'dead', owner_id = NULL, died_at = CAST(strftime('%s', 'now') AS INTEGER) WHERE device_id > 0 AND state IN ('pending', 'sending');
CREATE TABLE drive_content_old (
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
  attempt      BLOB NOT NULL DEFAULT x'',
  lease_until  INTEGER NOT NULL DEFAULT 0,
  begun_at     INTEGER NOT NULL,
  committed_at INTEGER NOT NULL DEFAULT 0,
  kept_at      INTEGER NOT NULL DEFAULT 0,
  died_at      INTEGER NOT NULL DEFAULT 0,
  CHECK (state IN ('pending', 'sending', 'whole', 'kept', 'dead')),
  CHECK (object <> '' AND format > 0 AND size >= 0 AND chunk > 0),
  CHECK (length(ticket) = 32 AND length(session) = 32 AND length(attempt) IN (0, 16)),
  -- what each state holds, and nothing else does
  CHECK ((state = 'dead') = (owner_id IS NULL)),
  CHECK ((state = 'dead') = (died_at > 0)),
  CHECK ((state IN ('whole', 'kept')) = (node_id IS NOT NULL)),
  CHECK ((state IN ('whole', 'kept')) = (length(wrapped_key) > 0)),
  CHECK ((state IN ('whole', 'kept')) = (committed_as <> '')),
  CHECK (state = 'dead' OR (state = 'pending') = (length(attempt) = 0)),
  CHECK (state = 'dead' OR (state = 'kept') = (kept_at > 0))
);

INSERT INTO drive_content_old(id, owner_id, by_id, node_id, object, wrapped_key, key_gen, format, size, chunk, state, for_parent, for_name, for_file, committed_as, ticket, session, attempt, lease_until, begun_at, committed_at, kept_at, died_at) SELECT id, owner_id, by_id, node_id, object, wrapped_key, key_gen, format, size, chunk, state, for_parent, for_name, for_file, committed_as, ticket, CASE WHEN device_id > 0 THEN zeroblob(32) ELSE session END, attempt, lease_until, begun_at, committed_at, kept_at, died_at FROM drive_content;
-- an id is never given twice: the count goes on where it was
DELETE FROM sqlite_sequence WHERE name = 'drive_content_old';
INSERT INTO sqlite_sequence(name, seq) SELECT 'drive_content_old', seq FROM sqlite_sequence WHERE name = 'drive_content';
DROP TABLE drive_content;
ALTER TABLE drive_content_old RENAME TO drive_content;
-- a file has one content
CREATE UNIQUE INDEX IF NOT EXISTS drive_content_whole ON drive_content(node_id) WHERE state = 'whole';
CREATE INDEX IF NOT EXISTS drive_content_node ON drive_content(node_id);
CREATE INDEX IF NOT EXISTS drive_content_owner ON drive_content(owner_id, state);
CREATE INDEX IF NOT EXISTS drive_content_state ON drive_content(state, id);
DROP TABLE IF EXISTS drive_device;
