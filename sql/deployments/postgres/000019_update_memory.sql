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
  component text COLLATE "C" NOT NULL,
  hour      bigint NOT NULL,
  peak      bigint NOT NULL,
  sampled   bigint NOT NULL,
  working   bigint NOT NULL,
  swap      bigint NOT NULL,
  killed    bigint NOT NULL,
  held      bigint NOT NULL,
  PRIMARY KEY (component, hour)
);
CREATE INDEX memory_hour_hour ON memory_hour(hour);

CREATE TABLE memory_late (
  component text COLLATE "C" NOT NULL,
  since     bigint NOT NULL,
  until     bigint NOT NULL,
  killed    bigint NOT NULL,
  held      bigint NOT NULL,
  PRIMARY KEY (component, since)
);

CREATE TABLE memory_base (
  component  text COLLATE "C" PRIMARY KEY,
  boot       text COLLATE "C" NOT NULL,
  cgroup     text COLLATE "C" NOT NULL,
  invocation text COLLATE "C" NOT NULL,
  began      bigint NOT NULL,
  at         bigint NOT NULL,
  peak       bigint NOT NULL,
  killed     bigint NOT NULL,
  held       bigint NOT NULL,
  ceiling    bigint NOT NULL,
  high       bigint NOT NULL
);

CREATE TABLE memory_kill (
  entry      text COLLATE "C" PRIMARY KEY,
  component  text COLLATE "C" NOT NULL,
  invocation text COLLATE "C" NOT NULL,
  at         bigint NOT NULL
);

CREATE TABLE memory_end (
  invocation text COLLATE "C" PRIMARY KEY,
  component  text COLLATE "C" NOT NULL,
  began      bigint NOT NULL,
  ended      bigint NOT NULL,
  result     text COLLATE "C" NOT NULL
);

CREATE TABLE memory_gap (
  since bigint PRIMARY KEY,
  until bigint NOT NULL
);
