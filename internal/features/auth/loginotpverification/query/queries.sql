-- name: LockLoginChallenge :one
-- Locks a challenge by its token's hash for the rest of the verification, so
-- two codes sent at once are judged one after the other (one wins, the other
-- finds it ended). Zero rows = unknown token.
SELECT id, user_id, code_hash, trust_device, expires_at, ended_at
FROM login_otps
WHERE challenge_token_hash = $1
FOR UPDATE;

-- name: CountWrongLoginCode :one
-- Counts a wrong code; the max_attempts-th one ends the challenge
-- ('too_many_attempts' = authshared.ChallengeEndTooManyAttempts). Run after
-- LockLoginChallenge, on a live challenge. Returns whether it ended.
UPDATE login_otps
SET attempts   = attempts + 1,
    ended_at   = CASE WHEN attempts + 1 >= sqlc.arg(max_attempts)::int THEN now() ELSE ended_at END,
    end_reason = CASE WHEN attempts + 1 >= sqlc.arg(max_attempts)::int THEN 'too_many_attempts' ELSE end_reason END
WHERE id = sqlc.arg(id)::uuid
RETURNING (ended_at IS NOT NULL)::boolean AS ended;

-- name: EndLoginChallenge :exec
-- Ends a challenge with a reason (authshared.ChallengeEnd*). Run after
-- LockLoginChallenge.
UPDATE login_otps
SET ended_at   = now(),
    end_reason = sqlc.arg(reason)::varchar
WHERE id = sqlc.arg(id)::uuid;

-- name: GetUserForSession :one
-- The account a verified challenge signs in.
SELECT id, name, email, role, is_active
FROM users
WHERE id = $1;

-- name: MarkEmailVerified :exec
-- A verified code proves the inbox. Only an unverified row is updated (and
-- locked).
UPDATE users
SET email_verified_at = now()
WHERE id = $1
  AND email_verified_at IS NULL;
