-- CONCURRENTLY like the up file (refresh_tokens is written on every login and refresh).
DROP INDEX CONCURRENTLY IF EXISTS refresh_tokens_expiry_idx;
