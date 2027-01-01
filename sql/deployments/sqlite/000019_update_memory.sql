-- 000019: what each part of AutoPanel, and each stack's service, held in memory.
--
-- memory_hour: a component's hour.
--   component  core, gate, site, drive, mail, or service:<stack>/<service>@<when the stack was made>
--   hour       its start, Unix seconds
--   peak       the highest charge seen; 0 with sampled: it ran, and was not read in this hour
--   sampled    1: the true peak may be higher than peak
--   working    the highest working set
--   killed     processes the kernel killed for memory; held, times held at its MemoryHigh
--
-- memory_late: an increase of those counts between two readings that are not of one hour.
--
-- memory_base: where a component's next reading counts from. boot and cgroup
-- are its identity; cgroup is a directory's inode. ceiling and high are the
-- limits it was last seen with, 0 for none.
--
-- memory_kill: systemd's word that a process of a unit was killed for memory.
--   entry  the journal's own cursor of it, so the same one is never kept twice
--
-- memory_end: a unit's end, by systemd's id of its start.
--
-- memory_gap: a time for which the journal could not be read.
CREATE TABLE memory_hour (
  component TEXT NOT NULL,
  hour      INTEGER NOT NULL,
  peak      INTEGER NOT NULL,
  sampled   INTEGER NOT NULL,
  working   INTEGER NOT NULL,
  swap      INTEGER NOT NULL,
  killed    INTEGER NOT NULL,
  held      INTEGER NOT NULL,
  PRIMARY KEY (component, hour)
);
CREATE INDEX memory_hour_hour ON memory_hour(hour);

CREATE TABLE memory_late (
  component TEXT NOT NULL,
  since     INTEGER NOT NULL,
  until     INTEGER NOT NULL,
  killed    INTEGER NOT NULL,
  held      INTEGER NOT NULL,
  PRIMARY KEY (component, since)
);

CREATE TABLE memory_base (
  component  TEXT PRIMARY KEY,
  boot       TEXT NOT NULL,
  cgroup     TEXT NOT NULL,
  invocation TEXT NOT NULL,
  began      INTEGER NOT NULL,
  at         INTEGER NOT NULL,
  peak       INTEGER NOT NULL,
  killed     INTEGER NOT NULL,
  held       INTEGER NOT NULL,
  ceiling    INTEGER NOT NULL,
  high       INTEGER NOT NULL
);

CREATE TABLE memory_kill (
  entry      TEXT PRIMARY KEY,
  component  TEXT NOT NULL,
  invocation TEXT NOT NULL,
  at         INTEGER NOT NULL
);

CREATE TABLE memory_end (
  invocation TEXT PRIMARY KEY,
  component  TEXT NOT NULL,
  began      INTEGER NOT NULL,
  ended      INTEGER NOT NULL,
  result     TEXT NOT NULL
);

CREATE TABLE memory_gap (
  since INTEGER PRIMARY KEY,
  until INTEGER NOT NULL
);
