-- 000016, undone. A deploy that was under way is forgotten: the next apply of
-- its stack writes the units again.
DROP INDEX IF EXISTS service_id;
ALTER TABLE service DROP COLUMN deploying;
ALTER TABLE service DROP COLUMN id;
