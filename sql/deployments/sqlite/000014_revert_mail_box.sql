-- 000014, undone. Every join is forgotten. The app passwords the joins made
-- stay at the mail server until they end by themselves, and their sealed
-- secrets stay in the vault: neither is this script's to reach.
DROP TABLE IF EXISTS mail_box;
