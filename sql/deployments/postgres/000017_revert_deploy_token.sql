-- 000017, undone. A token that may deploy one stack goes: an earlier core has no
-- such role.
DELETE FROM api_token WHERE role = 'deployer';
ALTER TABLE api_token DROP CONSTRAINT api_token_stack;
ALTER TABLE api_token DROP COLUMN stack_id;
ALTER TABLE api_token DROP CONSTRAINT api_token_role_check;
ALTER TABLE api_token ADD CONSTRAINT api_token_role_check CHECK (role IN ('admin', 'operator', 'mail', 'viewer'));
