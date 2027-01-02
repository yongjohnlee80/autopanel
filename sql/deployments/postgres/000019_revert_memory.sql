-- 000019, undone. What was kept is gone; an earlier AutoPanel keeps none.
DROP TABLE memory_gap;
DROP TABLE memory_end;
DROP TABLE memory_kill;
DROP TABLE memory_base;
DROP TABLE memory_late;
DROP TABLE memory_hour;
DELETE FROM setting WHERE key IN ('memory.round', 'memory.cursor', 'memory.read');
