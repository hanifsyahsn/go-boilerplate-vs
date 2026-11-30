-- name: GetUserForResend :one
-- The account of a challenge whose code is sent again.
SELECT id, email, is_active
FROM users
WHERE id = $1;

-- name: ResendLoginChallenge :exec
-- A new code for a live challenge (decision 0023): the old code dies with its
-- hash, the wait and the expiry start over, the resends are counted. The
-- wrong-code count is kept (a resend never resets it). Run after
-- LockLoginChallenge.
UPDATE login_otps
SET code_hash    = sqlc.arg(code_hash)::varchar,
    resend_count = resend_count + 1,
    last_sent_at = sqlc.arg(sent_at)::timestamptz,
    expires_at   = sqlc.arg(expires_at)::timestamptz
WHERE id = sqlc.arg(id)::uuid;
