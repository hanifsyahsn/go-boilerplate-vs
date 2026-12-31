BEGIN;
SET LOCAL lock_timeout = '5s';
DROP INDEX IF EXISTS auth_tokens_expires_at_idx;
COMMIT;
