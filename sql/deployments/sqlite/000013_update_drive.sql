-- 000013: the drive. Each member has a drive of folders and files, shared
-- with other members by name. The structure is rows here. A file's content is
-- one encrypted object in a bucket, under a random name: no byte of it, and
-- no key in the clear, is in the store.
--
-- drive_quota: a row a member, made when their drive is first changed. It is
-- also the drive's lock: every transaction that changes a drive writes this
-- row first, so a drive has one writer at a time.
--   allowed   bytes the drive may hold
--   used      the sizes of its whole and kept contents
--   reserved  the sizes of its pending and sending contents
--   nodes     how many folders and files it holds, the trash included
-- used plus reserved is never above allowed.
--
-- drive_node: a folder or a file. parent_id is NULL at the drive's root. A
-- node stays in its owner's drive for good (owner_id never changes), under a
-- folder of the same drive, and goes with that folder.
--   name        as the member typed it
--   name_fold   case-folded: unique in its folder among nodes not in the trash
--   added_by    who made it: a writer of a shared folder adds to its owner's drive
--   trashed_at  when it was put in the trash; 0: not. What is under a folder
--               in the trash is in the trash with it
-- A file has no size here: its size is its whole content's.
--
-- drive_share: a member a node is shared with, to read or to change. A
-- folder's share covers what is under it.
--
-- drive_content: one upload: one key, one object, written once.
--   state        pending   asked for; its ticket not yet used
--                sending   claimed by its one sender, whose lease is kept
--                whole     a file's content
--                kept      the content a file had before it was replaced
--                dead      nothing may read it; its key is erased; its object
--                          is owed a delete. The row stays as a marker
--   owner_id     the drive whose quota it counts against; none once dead
--   by_id        the member who began it
--   node_id      the file it is, or was, the content of: whole and kept
--   object       the bucket's key: random, nothing of the name
--   wrapped_key  the content's key, wrapped by the drive's key; empty until
--                the commit, and erased when dead
--   key_gen      which drive key wrapped it
--   format       the encryption format; chunk its plaintext bytes a chunk
--   size         plaintext bytes
--   for_parent   the folder it was asked for (0: the root), for_name the name,
--                for_file the file it replaces when begun as a replacement.
--                Plain numbers: the commit reads what is there then
--   ticket       SHA-256 of its ticket; the ticket itself is kept nowhere
--   committed_as the name its file had at the commit: what the commit answered,
--                and answers again whatever the file is called since; whole
--                and kept only
--   session      SHA-256 of the cookie of the session that began it
--   attempt      random, set when its one sender claims it
--   lease_until  until when its sender is taken to be alive
--   died_at      when it became dead; its row stays for a grace after
CREATE TABLE IF NOT EXISTS drive_quota (
  owner_id INTEGER PRIMARY KEY REFERENCES app_user(id) ON DELETE CASCADE,
  allowed  INTEGER NOT NULL,
  used     INTEGER NOT NULL DEFAULT 0,
  reserved INTEGER NOT NULL DEFAULT 0,
  nodes    INTEGER NOT NULL DEFAULT 0,
  CHECK (allowed >= 0 AND used >= 0 AND reserved >= 0 AND nodes >= 0),
  CHECK (used + reserved <= allowed)
);

CREATE TABLE IF NOT EXISTS drive_node (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  owner_id   INTEGER NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
  parent_id  INTEGER,
  kind       TEXT NOT NULL,
  name       TEXT NOT NULL,
  name_fold  TEXT NOT NULL,
  added_by   INTEGER REFERENCES app_user(id) ON DELETE SET NULL,
  trashed_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  changed_at INTEGER NOT NULL,
  UNIQUE (owner_id, id),
  -- its folder is a node of the same drive
  FOREIGN KEY (owner_id, parent_id) REFERENCES drive_node(owner_id, id) ON DELETE CASCADE,
  CHECK (kind IN ('folder', 'file')),
  CHECK (name <> '' AND name_fold <> ''),
  CHECK (parent_id IS NULL OR parent_id <> id),
  CHECK (trashed_at >= 0)
);
CREATE UNIQUE INDEX IF NOT EXISTS drive_node_name ON drive_node(owner_id, COALESCE(parent_id, 0), name_fold) WHERE trashed_at = 0;
CREATE INDEX IF NOT EXISTS drive_node_parent ON drive_node(parent_id);
CREATE INDEX IF NOT EXISTS drive_node_trash ON drive_node(owner_id, id) WHERE trashed_at <> 0;

CREATE TABLE IF NOT EXISTS drive_share (
  node_id   INTEGER NOT NULL REFERENCES drive_node(id) ON DELETE CASCADE,
  member_id INTEGER NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  can_write INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (node_id, member_id),
  CHECK (can_write IN (0, 1))
);
CREATE INDEX IF NOT EXISTS drive_share_member ON drive_share(member_id, node_id);

CREATE TABLE IF NOT EXISTS drive_content (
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
-- a file has one content
CREATE UNIQUE INDEX IF NOT EXISTS drive_content_whole ON drive_content(node_id) WHERE state = 'whole';
CREATE INDEX IF NOT EXISTS drive_content_node ON drive_content(node_id);
CREATE INDEX IF NOT EXISTS drive_content_owner ON drive_content(owner_id, state);
CREATE INDEX IF NOT EXISTS drive_content_state ON drive_content(state, id);
