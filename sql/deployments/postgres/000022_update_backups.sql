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
  id      text COLLATE "C" PRIMARY KEY,
  stack   text COLLATE "C" NOT NULL,
  began   bigint NOT NULL,
  ended   bigint NOT NULL,
  outcome text COLLATE "C" NOT NULL,
  why     text NOT NULL
);
CREATE INDEX backup_run_began ON backup_run(began);

CREATE TABLE backup_part (
  run      text COLLATE "C" NOT NULL REFERENCES backup_run(id) ON DELETE CASCADE,
  stack    text COLLATE "C" NOT NULL,
  ran      text COLLATE "C" NOT NULL,
  was      text COLLATE "C" NOT NULL,
  left_why text NOT NULL,
  started  bigint NOT NULL,
  outcome  text COLLATE "C" NOT NULL,
  why      text NOT NULL,
  snapshot text COLLATE "C" NOT NULL,
  at       bigint NOT NULL,
  bytes    bigint NOT NULL,
  files    bigint NOT NULL,
  down     bigint NOT NULL,
  without  text NOT NULL,
  PRIMARY KEY (run, stack)
);

CREATE TABLE backup_restore (
  id       text COLLATE "C" PRIMARY KEY,
  stack    text COLLATE "C" NOT NULL,
  stack_id text COLLATE "C" NOT NULL,
  snapshot text COLLATE "C" NOT NULL,
  files    bigint NOT NULL,
  began    bigint NOT NULL,
  ended    bigint NOT NULL,
  outcome  text COLLATE "C" NOT NULL,
  why      text NOT NULL,
  down     text NOT NULL,
  ran      text COLLATE "C" NOT NULL,
  was      text COLLATE "C" NOT NULL,
  on_stuck bigint NOT NULL,
  stopped  bigint NOT NULL,
  up       bigint NOT NULL,
  paths    text NOT NULL,
  kept     bigint NOT NULL
);
