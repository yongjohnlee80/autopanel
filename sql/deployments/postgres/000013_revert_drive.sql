-- 000013, undone. Every drive's folders, files, shares and quotas are
-- forgotten, and with them every content's key: the objects left in the
-- bucket can no longer be opened, and are the host's to remove.
DROP TABLE IF EXISTS drive_content;
DROP TABLE IF EXISTS drive_share;
DROP TABLE IF EXISTS drive_node;
DROP TABLE IF EXISTS drive_quota;
