-- 000015, undone. Every device is forgotten. What a device uploaded stays: its
-- contents get a session that no cookie has. One that was not whole yet is made
-- dead, as an upload given up is, and its room is given back: nothing would end
-- it otherwise while its sender renews.
UPDATE drive_quota SET reserved = reserved - (SELECT COALESCE(SUM(size), 0) FROM drive_content c WHERE c.owner_id = drive_quota.owner_id AND c.device_id > 0 AND c.state IN ('pending', 'sending'))
WHERE owner_id IN (SELECT owner_id FROM drive_content WHERE device_id > 0 AND state IN ('pending', 'sending'));
UPDATE drive_content SET state = 'dead', owner_id = NULL, died_at = EXTRACT(EPOCH FROM now())::bigint WHERE device_id > 0 AND state IN ('pending', 'sending');
ALTER TABLE drive_content DROP CONSTRAINT drive_content_began;
UPDATE drive_content SET session = decode(repeat('00', 32), 'hex') WHERE device_id > 0;
ALTER TABLE drive_content DROP CONSTRAINT drive_content_check1;
ALTER TABLE drive_content ADD CONSTRAINT drive_content_check1 CHECK (length(ticket) = 32 AND length(session) = 32 AND length(attempt) IN (0, 16));
ALTER TABLE drive_content DROP COLUMN device_id;
DROP TABLE IF EXISTS drive_device;
