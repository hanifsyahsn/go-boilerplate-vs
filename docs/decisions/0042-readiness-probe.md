# 0042 — A readiness probe: GET /readyz checks the database

Status: built (2026-12-31), amended 2027-01-01 (decision 0048: pgx, the retry kept) — `GET /readyz` in `server.NewRouter` (`readiness.go`), `Handlers.Ready` = `server.DBReady(conn)`
in main.

## Decision
1. **Two probes, two questions.** `GET /healthz` stays the **liveness** probe: the process answers, and with which
   build (`version`); it touches nothing else, so compose's healthcheck (0022 item 10) never marks the app unhealthy
   because the database is down — restarting it wouldn't help. `GET /readyz` is the **readiness** probe: can this
   instance serve requests now?
2. **`/readyz` runs a `SELECT 1` through the app's own pool** (`Handlers.Ready`, main passes `server.DBReady(conn)`):
   `200` `{"meta":{"status":"ready"}}`, else a JSON:API `503` `not_ready` ("The service can't reach its
   database."). The cause (a dial error, a timeout) goes to the log (`request failed`, error) and never into the body:
   the route is public. Like `/healthz` it sits outside `/api` (no content negotiation, no rate limit) and answers
   with the security headers and a request id.
   - *Amended 2027-01-01 (decision 0048): with pgx the retry stays — pgx checks a connection idle over a second
     before use, not one used within the last second. Where the paragraphs below name lib/pq's dial or cancel, pgx
     honours the context; the check still runs on its own context and one at a time (a shared check must not be
     cancelled by one caller that hangs up).*
   - **Not `db.PingContext`, and not one try** (review r1): after Postgres restarted, every idle connection in the
     pool is dead. `database/sql` retries a dead one for a query only when the driver says `driver.ErrBadConn`, which
     lib/pq doesn't for a reset socket (a `*net.OpError`: it marks the connection bad, the pool drops it after the
     call), and never for a ping. So `DBReady` tries once more per connection idle at its start: each failed try
     drops one, the last dials a new one. One try would answer not-ready once per dead connection while the
     database is back.
   - **One check at a time, on its own context** (`readiness`, review r1): the check runs on a context of its own
     (`readyTimeout`, 2 s), never the caller's — a client that hangs up mid-query would make lib/pq dial the server a
     second time to cancel it and drop the pooled connection. Every caller waiting meanwhile shares its result, and
     the result answers every probe for `readyCacheTTL` (1 s): the route is public and not rate limited, and a flood
     of it costs the database one query a second. A caller waits at most until its own 2 s: lib/pq's dial ignores
     the context (`sql.Open` with a driver that has no connector) and a half-open socket blocks its read, so a check
     can hang; its caller still gets the 503 at the deadline, and no second check starts behind it. A panic in the
     check is a failed check (logged, reported), never a probe stuck on a check that never ends.
3. **`NewRouter` refuses a nil `Handlers.Ready`**: a service can't ship with `/readyz` missing or answering ready
   without checking.
4. **Both are probes** (`middleware.isProbe`): no activity row, no count in the request metrics (a load balancer
   polling `/readyz` would dilute a quiet service's error rate like the healthcheck did, 0038), and an access log
   line only when they fail.
5. Who reads it: a load balancer or an orchestrator that takes an instance out of rotation, and a person checking a
   host (`curl -s localhost:<port>/readyz`). `deploy.sh` keeps waiting for `/healthz`'s version (0022, 0035): the
   release check is "the new build answers", and `dbrole.Guard` already stops a start whose database role is
   wrong. A probe for another dependency (Redis is not one: the limits fall back to memory or fail open) joins
   `Handlers.Ready` only if the service can't serve without it.

## Why
`/healthz` said "up" while the database was unreachable, so nothing in front of the app could tell an instance that
answers from one that can serve; every request it took then failed with a 500. A second endpoint keeps liveness
cheap and restart-safe while giving readiness its own, honest answer.

## Tests
`TestNewRouter_Readyz_U` (ready → 200 and its body; the check failing → 503 `not_ready` with the detail, the cause
only in the log; the check gets a deadline of at most `readyTimeout`; a check that runs into it → 503),
`TestReadiness_U` (callers at once share one check; a result, a failure too, answers for the TTL, then a new check;
a hanging check leaves its caller the deadline's error and starts no second one; the check's context outlives a
caller that hung up; a panic is a failed check, reported), `TestNewRouter_SecurityErrors_U` (nil `Ready` refused),
`TestRouter_Readyz_I` (real Postgres → 200; after Postgres ended every pooled connection, the first probe → 200 —
fails with `PingContext` or one try; a pool whose server refuses the connection → 503 with nothing about why),
`TestActivityLog_U` / `TestMetrics_ProbesNotCounted_U` / `TestAccessLog_Probes_U` (`/readyz` is a probe).

## Adopting it in a derivative
Add `Ready func(context.Context) error` to the router's handlers (required), the `/readyz` route next to
`/healthz` through `readiness` (copy `readiness.go`: one check at a time, 1 s cache, 2 s answer) with its 503 code,
and `Ready: server.DBReady(conn)` in main (never `PingContext`); treat `/readyz` as a probe in
the activity log, the metrics and the access log. A service that depends on another store to serve at all (not
Redis, see item 5) checks it in the same function. Point the load balancer's health check (if any) at `/readyz`,
compose's healthcheck stays on `/healthz`. Document it in the service's API doc.
