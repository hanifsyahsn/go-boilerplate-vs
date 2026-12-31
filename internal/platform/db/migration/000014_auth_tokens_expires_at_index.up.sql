-- The cleanup worker (decision 0005) deletes one-time email tokens past their expiry, 10,000 a batch: without an
-- index every batch, and the last one of every run in full, was a sequential scan of the table. auth_tokens is
-- written only by register, the two email requests, the use of a link (used_at) and this cleanup, so a plain
-- CREATE INDEX (a short SHARE lock) is enough; lock_timeout so it gives up rather than queue those writes behind it.
BEGIN;
SET LOCAL lock_timeout = '5s';
CREATE INDEX auth_tokens_expires_at_idx ON auth_tokens (expires_at);
COMMIT;
