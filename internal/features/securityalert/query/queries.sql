-- The securityalert worker's reads over the activity log (decision 0029). Each returns the subjects (an IP, a
-- login key, a user id) with at least min_hits matching rows since `since`, the most hits first, at most lim:
-- hits, and spread = how many different routes / paths / IPs those hits came on (for the alert's text). Every
-- one is a range on occurred_at (api_activity_logs_occurred_at_idx): a few minutes of rows.

-- name: UnauthorizedByIP :many
-- 401s from one client IP: a token or password guesser.
SELECT a.client_ip::text                    AS subject,
       count(*)::bigint                     AS hits,
       count(DISTINCT a.route)::bigint      AS spread
FROM api_activity_logs a
WHERE a.occurred_at >= sqlc.arg(since)::timestamptz
  AND a.status = 401
  AND a.client_ip <> ''
GROUP BY a.client_ip
HAVING count(*) >= sqlc.arg(min_hits)::bigint
ORDER BY hits DESC, subject
LIMIT sqlc.arg(lim)::int;

-- name: LoginFailuresByKey :many
-- Failed logins (401) and refused ones (429, the email's limit) on one account, by its login key; spread = IPs.
SELECT a.login_key::text                    AS subject,
       count(*)::bigint                     AS hits,
       count(DISTINCT a.client_ip)::bigint  AS spread
FROM api_activity_logs a
WHERE a.occurred_at >= sqlc.arg(since)::timestamptz
  AND a.login_key <> ''
  AND a.status IN (401, 429)
GROUP BY a.login_key
HAVING count(*) >= sqlc.arg(min_hits)::bigint
ORDER BY hits DESC, subject
LIMIT sqlc.arg(lim)::int;

-- name: NotFoundByUser :many
-- 404s on a resource-by-id route (a matched route with a :param) from one signed-in user: id enumeration.
SELECT a.user_id::text                      AS subject,
       count(*)::bigint                     AS hits,
       count(DISTINCT a.path)::bigint       AS spread
FROM api_activity_logs a
WHERE a.occurred_at >= sqlc.arg(since)::timestamptz
  AND a.status = 404
  AND a.user_id IS NOT NULL
  AND a.route LIKE '%/:%'
GROUP BY a.user_id
HAVING count(*) >= sqlc.arg(min_hits)::bigint
ORDER BY hits DESC, subject
LIMIT sqlc.arg(lim)::int;

-- name: AdminWritesByUser :many
-- Writes (any method but GET / HEAD / OPTIONS, any status) on an admin route from one user.
SELECT a.user_id::text                      AS subject,
       count(*)::bigint                     AS hits,
       count(DISTINCT a.path)::bigint       AS spread
FROM api_activity_logs a
WHERE a.occurred_at >= sqlc.arg(since)::timestamptz
  AND a.user_id IS NOT NULL
  AND a.route LIKE '/api/admin/%'
  AND a.method NOT IN ('GET', 'HEAD', 'OPTIONS')
GROUP BY a.user_id
HAVING count(*) >= sqlc.arg(min_hits)::bigint
ORDER BY hits DESC, subject
LIMIT sqlc.arg(lim)::int;

-- name: ClaimAlert :execrows
-- Claims the right to alert on a rule + subject: 1 when no alert went out for it after not_after (a new row, or
-- an old one moved to now), 0 when one did. The upsert locks the row, so of two replicas claiming at once one
-- wins and the other sees its new alerted_at and gets 0.
INSERT INTO security_alerts (rule, subject, alerted_at)
VALUES (sqlc.arg(rule), sqlc.arg(subject), sqlc.arg(now)::timestamptz)
ON CONFLICT (rule, subject) DO UPDATE SET alerted_at = EXCLUDED.alerted_at
WHERE security_alerts.alerted_at <= sqlc.arg(not_after)::timestamptz;
