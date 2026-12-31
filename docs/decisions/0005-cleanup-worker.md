# 0005 — Cleanup worker

Status: built (2026-11-11); amended 2026-12-31 (built): every time-bounded delete finds its rows through an index
(part 3).

## Decision
A background worker (no endpoint) that once a day deletes rows of no further use: expired / revoked refresh
tokens, spent email tokens (0007), activity-log rows past retention (0008). It logs per-table counts, runs under
`SafeGoContext` and stops on shutdown.

## Why
Closes the *Gotcha* "`refresh_tokens` grows by one row per refresh and nothing prunes it".

## As built (part 1: background group + shutdown order)
- `utility.Group` (`Go(ctx, fn)`, recovered like `SafeGoContext` and counted done only after a panic was logged and
  reported; `Wait()`) and `utility.GoFunc` (what a service that
  works off the request path takes; main passes `bg.Go`).
- `main`: `bgCtx, stopBg := context.WithCancel(context.WithoutCancel(ctx))`; after `srv.Run` returned (requests
  drained) → `stopBackground`: `stopBg()` → `bg.Wait()` → the alert sender's own ctx and group (so an alert a job
  raises while finishing still goes out; at most 10 s, inside deploy.sh's 55 s — 0022 item 11) → the deferred DB close. A `srv.Run` error is reported only after that, so
  it never skips the flush.

- **Amended 2026-11-27: one deadline over jobs and alerts.** `bg.Wait()` had no bound, so a job that ignored its
  cancel held the process until deploy.sh's force stop (30 s after SIGTERM), and the last alerts died with it.
  `stopBackground` now runs under `backgroundStopTimeout` = 20 s from its call (server drain ≤ 5 s + 20 s, 5 s left
  to close the pools and exit): the jobs are waited for up to the deadline, then given up with warn `background:
  jobs not finished before shutdown`; the alerts get what's left, at most 10 s, then warn `notifier: alerts not
  sent before shutdown`. Adopting it: give every background job's stop path the deadline, sized to that repo's own
  force-stop budget.

## As built (part 2: the worker)
- `cleanup.Worker` in main's background group: a minute after start, then every 24 h, on every replica. In
  batches of 10,000 until a short one: refresh tokens past expiry or session cap (never a revoked-but-unexpired
  one), sessions with no token left, expired one-time tokens, activity rows past `ACTIVITY_LOG_RETENTION` (0 =
  keep). One table's error doesn't stop the others; a done ctx stops between batches.

## As built (part 3: indexes for the deletes, 2026-12-31)
Raised by the tier grade, checked with `EXPLAIN` on 1M refresh tokens (100k expired): `refresh_tokens` and
`auth_tokens` had no index on their expiry, so every batch was a sequential scan of the whole table, the dead rows
of the batches before included, and the last, short batch of every run read every row (3.1 s → 1.3 s per run with
the index; the last batch reads only the index). `login_otps`, `api_activity_logs` and `security_alerts` had theirs.
- Migration 000013: `refresh_tokens_expiry_idx` on `LEAST(expires_at, session_expires_at)` (`LEAST` skips a `NULL`
  cap: a trusted session has none), and `DeleteExpiredRefreshTokens` filters on that expression — one index for
  "past its expiry or its session's cap", which an `OR` of the two columns couldn't use. Built `CONCURRENTLY`, alone
  in its file, no transaction: `refresh_tokens` is written on every login and refresh, and a plain `CREATE INDEX`
  holds those inserts for the whole build. A failed build leaves an `INVALID` index and the version dirty: `DROP
  INDEX CONCURRENTLY IF EXISTS refresh_tokens_expiry_idx;`, `make migrate_dirty SEQ=12`, run again.
- Migration 000014: `auth_tokens_expires_at_idx` (a plain `CREATE INDEX` with `lock_timeout`: written only by
  register, the two email requests, the use of a link and this cleanup).
- Tests: `TestCleanup_DeletesUseAnIndex_I` (each of the five time-bounded deletes, read from `query/queries.sql`,
  is planned through an index with sequential scans priced out: a query rewritten to an `OR`, or a dropped index,
  fails it); `TestWorker_RunOnce_I` gained an expired token under a session cap still ahead (deleted) and a live one
  under it (kept). `TestMigrations_RoundTrip_I` covers both migrations.

Adopting: take both migrations and the query; on a big `refresh_tokens` the index build takes a while but blocks no
login. A derived table that grows and is pruned by this worker gets an index matching its delete's condition, and
a case in `TestCleanup_DeletesUseAnIndex_I`.
