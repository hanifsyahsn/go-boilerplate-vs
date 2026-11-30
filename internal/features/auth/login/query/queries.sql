-- name: GetUserForLogin :one
-- The account behind a login attempt, matched on email ignoring case.
SELECT id, name, email, password_hash, role, is_active
FROM users
WHERE lower(email) = lower(sqlc.arg(email)::varchar);

-- name: RehashPassword :execrows
-- Replaces a hash made before passwords were NFC-normalized (decision 0019)
-- with the NFC one, only if it is still the hash the login checked: a password
-- changed in between is never overwritten (0 rows).
UPDATE users
SET password_hash = sqlc.arg(new_hash)
WHERE id = sqlc.arg(id)
  AND password_hash = sqlc.arg(old_hash);

-- name: StartLoginChallenge :execrows
-- Opens the second step of a login (decision 0023): ends the user's live
-- challenges ('superseded' = authshared.ChallengeEndSuperseded: only the
-- latest code works) and records the new one, in one statement — only while
-- the stored password hash is still the one the login checked (checked_hash).
-- 0 rows = the password was reset / changed after the check: no challenge is
-- opened, and the reset's ended challenges stay ended. The users row is read,
-- not locked: locking it here would deadlock with a reset (it ends the
-- challenges, then writes users).
WITH current_user_row AS (
    SELECT id
    FROM users
    WHERE id = sqlc.arg(user_id)::bigint
      AND password_hash = sqlc.arg(checked_hash)::varchar
),
ended AS (
    UPDATE login_otps
    SET ended_at   = now(),
        end_reason = 'superseded'
    WHERE user_id IN (SELECT id FROM current_user_row)
      AND ended_at IS NULL
)
INSERT INTO login_otps (id, user_id, challenge_token_hash, code_hash, trust_device, last_sent_at, expires_at)
SELECT sqlc.arg(id)::uuid, c.id, sqlc.arg(challenge_token_hash)::varchar,
       sqlc.arg(code_hash)::varchar, sqlc.arg(trust_device)::boolean, sqlc.arg(sent_at)::timestamptz,
       sqlc.arg(expires_at)::timestamptz
FROM current_user_row c;
