-- 000015, undone. Every device is forgotten. What a device uploaded stays: its
-- contents get a session that no cookie has, so one that is still being sent
-- is refused at its next step.
ALTER TABLE drive_content DROP CONSTRAINT drive_content_began;
UPDATE drive_content SET session = decode(repeat('00', 32), 'hex') WHERE device_id > 0;
ALTER TABLE drive_content DROP CONSTRAINT drive_content_check1;
ALTER TABLE drive_content ADD CONSTRAINT drive_content_check1 CHECK (length(ticket) = 32 AND length(session) = 32 AND length(attempt) IN (0, 16));
ALTER TABLE drive_content DROP COLUMN device_id;
DROP TABLE IF EXISTS drive_device;
