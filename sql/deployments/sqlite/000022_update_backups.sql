-- 000022: the backups' runs, and each stack's part in them.
--
-- backup_run: one night's, or one that somebody asked for. ended 0 and outcome
--   '' while it goes on, or when the core stopped in it. stack is the one it
--   was asked for, '' for all.
--
-- backup_restore: a stack put back from a copy. ended 0 while it goes on.
--   stack_id  the stack's own id: one made again under the name is another
--   down      why it did not come up, though it has its own data again
--   ran, was  the services that are to be up again, and those that are waited for
--   on_stuck  1: the stack was stuck before it, and is again when it is taken back
--   stopped   1: they were stopped for it, and a start of the core settles paths
--   up        1: the stack was seen up on the copy
--   paths     each of its data with how far it came, as JSON; a row is written
--             before the step it tells of
--   kept      1: what it replaced is still there
--
-- backup_part: one stack's in a run; '.host' is AutoPanel itself.
--   ran       the services that were stopped for the copy, with a space between,
--             written before they are; '' for none. was, those of them that were up
--   started   1: ran was started, and was is up again; left_why, why it is not
--   snapshot  the copy in the repository, '' for none; at, bytes and files are its
--   down      for how many seconds the stack was stopped
--   without   its volumes that were not there to be copied, with a space between
CREATE TABLE backup_run (
  id      TEXT PRIMARY KEY,
  stack   TEXT NOT NULL,
  began   INTEGER NOT NULL,
  ended   INTEGER NOT NULL,
  outcome TEXT NOT NULL,
  why     TEXT NOT NULL
);
CREATE INDEX backup_run_began ON backup_run(began);

CREATE TABLE backup_part (
  run      TEXT NOT NULL REFERENCES backup_run(id) ON DELETE CASCADE,
  stack    TEXT NOT NULL,
  ran      TEXT NOT NULL,
  was      TEXT NOT NULL,
  left_why TEXT NOT NULL,
  started  INTEGER NOT NULL,
  outcome  TEXT NOT NULL,
  why      TEXT NOT NULL,
  snapshot TEXT NOT NULL,
  at       INTEGER NOT NULL,
  bytes    INTEGER NOT NULL,
  files    INTEGER NOT NULL,
  down     INTEGER NOT NULL,
  without  TEXT NOT NULL,
  PRIMARY KEY (run, stack)
);

CREATE TABLE backup_restore (
  id       TEXT PRIMARY KEY,
  stack    TEXT NOT NULL,
  stack_id TEXT NOT NULL,
  snapshot TEXT NOT NULL,
  files    INTEGER NOT NULL,
  began    INTEGER NOT NULL,
  ended    INTEGER NOT NULL,
  outcome  TEXT NOT NULL,
  why      TEXT NOT NULL,
  down     TEXT NOT NULL,
  ran      TEXT NOT NULL,
  was      TEXT NOT NULL,
  on_stuck INTEGER NOT NULL,
  stopped  INTEGER NOT NULL,
  up       INTEGER NOT NULL,
  paths    TEXT NOT NULL,
  kept     INTEGER NOT NULL
);
