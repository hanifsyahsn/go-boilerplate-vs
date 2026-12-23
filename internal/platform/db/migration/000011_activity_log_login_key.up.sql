-- The login attempt's identifier, so a burst of failed logins on one account can be seen (decision 0029): the
-- first 16 hex characters of the SHA-256 of the email as Postgres folds it (middleware.LoginKey), set by the login
-- slice. Never the email itself (the activity log keeps no body). '' = not a login attempt, or one refused
-- before the email was read.
-- api_activity_logs is written on every request: give up after 5 s rather than wait behind a running write
-- (a cleanup DELETE) while every recorder INSERT queues behind this ALTER. Re-run it if it timed out.
-- SET LOCAL inside its own transaction: migrate runs a whole run on one connection, and a session SET would
-- reach the later migrations too.
BEGIN;
SET LOCAL lock_timeout = '5s';
ALTER TABLE api_activity_logs ADD COLUMN login_key varchar(16) NOT NULL DEFAULT '';
COMMIT;
