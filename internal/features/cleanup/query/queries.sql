-- Each delete takes at most batch_size rows, so one run never holds a long
-- lock; the worker repeats a delete until a batch comes back short.

-- name: DeleteExpiredRefreshTokens :execrows
-- Refresh tokens past their own expiry or their session's cap. A revoked
-- token that hasn't expired is kept: reuse detection needs its row (a spent
-- token presented again must still be found). LEAST skips a NULL session cap
-- (a trusted session), and is the expression of refresh_tokens_expiry_idx
-- (migration 000013): written any other way, the delete scans the table.
DELETE FROM refresh_tokens
WHERE jti IN (SELECT rt.jti
              FROM refresh_tokens rt
              WHERE LEAST(rt.expires_at, rt.session_expires_at) < now()
              LIMIT sqlc.arg(batch_size)::int);

-- name: DeleteOrphanSessions :execrows
-- Sessions whose family has no refresh token left (all expired and deleted).
-- Login inserts a session with its first token in one statement, so a live
-- login is never caught between the two.
DELETE FROM auth_sessions
WHERE family_id IN (SELECT s.family_id
                    FROM auth_sessions s
                    WHERE NOT EXISTS (SELECT 1 FROM refresh_tokens rt WHERE rt.family_id = s.family_id)
                    LIMIT sqlc.arg(batch_size)::int);

-- name: DeleteExpiredAuthTokens :execrows
-- One-time email tokens past their expiry (used or not).
DELETE FROM auth_tokens
WHERE id IN (SELECT t.id
             FROM auth_tokens t
             WHERE t.expires_at < now()
             LIMIT sqlc.arg(batch_size)::int);

-- name: DeleteOldActivityLogs :execrows
-- Activity rows older than the retention.
DELETE FROM api_activity_logs
WHERE id IN (SELECT a.id
             FROM api_activity_logs a
             WHERE a.occurred_at < sqlc.arg(before)::timestamptz
             LIMIT sqlc.arg(batch_size)::int);

-- name: DeleteExpiredLoginChallenges :execrows
-- Login challenges past their expiry (decision 0023), ended or not: an
-- expired one can't take a code any more.
DELETE FROM login_otps
WHERE id IN (SELECT c.id
             FROM login_otps c
             WHERE c.expires_at < now()
             LIMIT sqlc.arg(batch_size)::int);

-- name: DeleteOldSecurityAlerts :execrows
-- Security alert claims (decision 0029) older than the longest window: they no longer hold anything back.
-- The age is checked again outside the subquery: the securityalert worker renews a stale claim in place, and
-- when that happens while this DELETE waits on the row, Postgres re-checks only the outer WHERE on the renewed
-- row — without it the live claim would be deleted and its subject could alert twice in one window.
DELETE FROM security_alerts
WHERE alerted_at < sqlc.arg(before)::timestamptz
  AND (rule, subject) IN (SELECT s.rule, s.subject
                          FROM security_alerts s
                          WHERE s.alerted_at < sqlc.arg(before)::timestamptz
                          LIMIT sqlc.arg(batch_size)::int);
