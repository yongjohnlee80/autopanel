-- 000017: a token that may deploy one stack.
--
-- api_token.stack_id: the stack a token of the role deployer is limited to, by
--   the stack's own id: another stack added later under its name is not it.
--   The token goes with the stack. A token of any other role has none.
ALTER TABLE api_token ADD COLUMN stack_id text REFERENCES service(id) ON DELETE CASCADE;
ALTER TABLE api_token DROP CONSTRAINT api_token_role_check;
ALTER TABLE api_token ADD CONSTRAINT api_token_role_check CHECK (role IN ('admin', 'operator', 'mail', 'viewer', 'deployer'));
ALTER TABLE api_token ADD CONSTRAINT api_token_stack CHECK ((role = 'deployer') = (stack_id IS NOT NULL));
CREATE INDEX api_token_stack_id ON api_token(stack_id);
