-- 000016: a stack's deploy: a new image brought up, watched, and taken back.
--
-- service.id: the stack's own name, random, made with the row and never given
--   twice. A stack removed and another added under its name are two ids, so a
--   write meant for the first changes nothing of the second.
-- service.deploying: the deploy under way, as JSON: who asked, the units that
--   ran before it, and, once they are known, the units it writes. It is written
--   before the first unit is, and goes with the write of the deploy's end: a
--   core stopped between the two finds it. '' while there is none.
ALTER TABLE service ADD COLUMN id TEXT NOT NULL DEFAULT '';
ALTER TABLE service ADD COLUMN deploying TEXT NOT NULL DEFAULT '';
UPDATE service SET id = replace(gen_random_uuid()::text, '-', '') WHERE id = '';
CREATE UNIQUE INDEX IF NOT EXISTS service_id ON service(id) WHERE id <> '';
