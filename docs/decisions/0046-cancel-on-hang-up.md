# 0046 — A client that hangs up cancels its request's work

Status: **built** (2026-12-31; proposed and accepted the same day). Replaces the 2026-12-27 choice to keep
gin's `ContextWithFallback` off (accepted then as a low residual risk). The owner's answers are in *Decided* at the end. Amended 2026-12-31 (built): the last
error writers on `context.Background()` — `RequireRole`, `JSONAPIMediaType`, the router's 404 / 405 — write on the
request's context too (*Built*, last item).

## Context
A service gets the `*gin.Context` as its ctx. With gin's `ContextWithFallback` off (the default), its `Done()` is
`nil` and its `Err()` always `nil`: a client that hangs up cancels nothing. Its queries run to the end or to the
service role's 20 s `statement_timeout` (0025 item 5), a Redis limiter call and a transaction too. net/http does
cancel the request's own context (`c.Request.Context()`) on a hang-up; gin just doesn't pass it on.

What that costs:
- **Load that nobody waits for.** A slow list or search a client gave up on (a mobile app timing out at 10 s and
  retrying) keeps a pool connection busy for up to 20 s; retries stack on top. With 25 connections in the pool, a
  handful of impatient clients can starve everyone else — and a caller can do it on purpose (start, drop, repeat).
- **Work committed for nobody.** A refresh whose client left before the answer still rotates: the new pair is
  committed, never delivered, and the client retries with the old token. Within 10 s that is `refresh_superseded`;
  later it is reuse — the whole session is revoked and the user is signed out.

## Proposal
1. **`ContextWithFallback` on** (`server.NewRouter`): `c.Done()` / `c.Err()` / `c.Deadline()` / `c.Value()` fall back
   to the request's context, so a hang-up cancels every query, Redis call and transaction made on the service's
   ctx. A transaction cancelled before its `COMMIT` rolls back **whole** (`database/sql` rolls back a transaction
   whose ctx ends; once `Commit` has started it finishes) — never half a write.
2. **A cancelled request is recorded as `499`, not `500`.** Today a cancelled 5xx is logged `request cancelled`
   (warn) but counted as a 500. With cancellation on, every hang-up mid-query becomes one, and the example alert
   "more than 5% of answers were 5xx" (`deploy/observability/prometheus/rules/app.yml`) would fire on a bad mobile
   network. `handlerutil.WriteError` writes status `499` (nginx's "client closed request") when the request's ctx
   is cancelled; nobody receives it, but the access log, the activity row and `http_requests_total` say what
   happened, and the 5xx alert stays about the server. `context.DeadlineExceeded` (our own timeout) stays a 5xx.
3. **What must finish even if the caller leaves runs on `context.WithoutCancel`** (already so for every limiter
   give-back, the legacy rehash, the activity-log flush and the emails, which go through `requestid.Detach`):
   - refresh's **reuse response** (revoking the session of a token presented twice): a security response, not the
     caller's work — a hang-up must not undo it. The refresh transaction learns of the reuse only inside, so it
     stays on the request ctx (a rotation for a client that left should roll back, see *Context*); when a reuse
     was found and that transaction didn't commit, refresh ends the session again through `authshared.EndSession`
     on `context.WithoutCancel`;
   - the login code's **verification transaction** (`LockLoginChallenge` … `CountWrongLoginCode` / the session) runs
     on `context.WithoutCancel` as a whole: it is short (no slow query to save) and today a judged code that didn't
     commit gives the limiter token back, so a hang-up timed between the comparison and the commit would be a
     free, uncounted guess (blind — the answer never arrives — but uncounted all the same).
   Everything else is the caller's work and may stop with it.
4. **Background work is untouched**: register, the reset request and the emails already run on a detached ctx
   (`requestid.Detach`); `/readyz` runs its check on its own ctx (0042).
5. **Tests** (behaviour): a request whose client hangs up during a slow query (`pg_sleep`) → the query is gone from
   `pg_stat_activity` within a second, its transaction rolled back (nothing written), recorded `499` (metric, access
   log, activity row); a refresh cancelled before its commit → the old refresh token still works, no reuse; a reuse
   revocation whose caller hangs up → the session is still revoked; a wrong code whose caller hangs up → still
   counted; a give-back after a cancelled lookup still returns the token (the existing `…OutlivesRequest_U` tests,
   now on a real cancelled ctx).

## Why
The 2026-12-27 reasoning was that a write a client walks away from is more predictable when it finishes. With
`database/sql`'s whole-transaction rollback, the outcome is just as predictable — committed whole or not at all —
and the two things that really must finish (security responses, counts that guard against guessing) are named and
detached explicitly instead of relying on nothing ever being cancelled. In exchange, the server stops working for
clients that are gone, and a lost refresh no longer turns into a sign-out as often.

## Risks
- A code path that does work *after* a commit on the request ctx (a read-back after a create) fails for a client
  that is gone: answered `499`, data already committed — the same as a response lost on the wire today.
- A future slice that does a security-relevant write on the request ctx could be undone by a hang-up. The rule in
  item 3 goes into `auth.md` / `slice-patterns.md`, and its tests are the examples.
- Log volume: each hang-up mid-query adds a `request cancelled` warn line (already the case for those that end in
  a 5xx today).

## Adopting
The same three steps: the switch, `499` for a cancelled request, the security writes on `WithoutCancel` — in that
service's own slices that do security-relevant writes.

## Open points for the owner
1. On, with items 2 and 3 (recommended) — or keep it off (the 2026-12-27 choice).
2. `499` for a cancelled request (recommended, nginx's convention) — or keep `500` and exclude `request cancelled`
   from the alert some other way.
3. The list in item 3 (refresh's reuse revocation redone detached, the whole login-code verification detached):
   complete, or something to add (e.g. the login-code resend, also short).

## Decided (owner, 2026-12-31)
The three proposed answers, as written above:
1. **On**, with items 2 and 3.
2. A request whose ctx is cancelled is recorded as **`499`** (nginx's "client closed request"); `DeadlineExceeded`
   stays a 5xx, and a request that finished before the client left keeps its own status.
3. The detached list is complete as proposed: refresh's reuse revocation, redone through `authshared.EndSession` on
   `context.WithoutCancel` when its transaction didn't commit; the whole login-code verification transaction on
   `context.WithoutCancel`. A later security-relevant write follows the same rule.

## Built
- `server.NewRouter` sets `ContextWithFallback = true`.
- `jsonapi.WriteErrorsContext`: a 5xx whose ctx is cancelled (or whose chain holds `context.Canceled`) is answered
  `jsonapi.StatusClientClosedRequest` (`499`), and so is each 5xx error object of it; a 4xx keeps its status, a real 5xx
  next to a cancelled one keeps the document a 5xx; the log line keeps the error's own status. Since `AccessLog`,
  `Metrics` and `ActivityLog` read the written status, all three say `499`.
- Refresh: the transaction stays on the request's ctx; once it has found a reuse, a failure to commit it (a hang-up, a
  DB error) is followed by `authshared.EndSession(token_reused)` in a transaction of its own on
  `context.WithoutCancel` — counted once, 401 `session_expired`; if that fails too, error `refresh: revoke of a reused
  session failed` and a 500 (written as `499` when the caller is gone, like any 5xx of a hung-up request).
- Login-code verification: the whole transaction (lock, the limiter's `Take`, the judgement, the count or the session)
  on `context.WithoutCancel`.
- Found in review (round 1): `ratelimit.WithFallback` / `FailOpen` took a hung-up `Take`'s `context.Canceled` for
  Redis being down and charged the memory bucket (or let the request through); the give-back, on
  `context.WithoutCancel` to both stores, then added to Redis a token Redis never took — a hang-up per guess would
  refill a login limit. A `Take` whose ctx is done now returns the error (`TestWithFallback_U`, `TestFailOpen_U`,
  `TestWithFallback_CallerGone_I` on a real Redis). And `middleware.Recovery` writes its 500 on
  `context.WithoutCancel`: a panic is the server's bug, a 500 even when the client hung up (`TestRecovery_U`).
- Tests: `TestRouter_ClientHangUp_I` (a real client hangs up during `pg_sleep`: the query leaves `pg_stat_activity`
  within 1 s, the write is rolled back, `499` in the access log, `http_requests_total` and the activity row);
  `TestWriteErrorsContext_ClientClosedRequest_U`; `TestService_Refresh_U` (the redo cases) and
  `TestService_Refresh_CallerGone_I` (a rotation cancelled before commit: the old token still refreshes; a reuse
  cancelled before commit: the session revoked); `TestService_Verify_CallerGone_U` and the hang-up cases of
  `TestService_Verify_I` (a wrong code still counted, the limiter token kept; the right code still signs in). The
  existing `…OutlivesRequest_U` give-back tests already ran on a cancelled ctx.
- Changed with it: `TestWriteError_LogContext_U` and `TestAccessTokenMiddleware_LogContext_U` (their cancelled case
  now expects `499`), `TestTx_Exec_Panic_I` (its `*gin.Context` has the fallback on, as the router sets it).
- Amended 2026-12-31 (raised by the tier grade): `middleware.RequireRole` (403), `middleware.JSONAPIMediaType` (406 /
  415) and the router's `NoRoute` / `NoMethod` (404 / 405) still wrote with `jsonapi.WriteError` /
  `WriteAppError` on `context.Background()`: a refused `/api/admin` call logged `request rejected` without the
  caller's `user_id`, so the log didn't say who was refused. All four now use
  `jsonapi.WriteErrorsContext(handlerutil.RequestContext(c), …)`, like every other writer; no status changes (each is
  a 4xx, which keeps its own status when the client is gone). `TestMiddleware_ErrorLogContext_U`: each refusal's
  record carries the request id and the caller from the request's context (no response header to fall back to);
  both middlewares mutation-checked back to `context.Background()`. No error writer outside tests calls
  `WriteError` / `WriteAppError` / `WriteErrors` any more but `WriteValidationErrors` (a 422 with no cause: it logs
  nothing and never becomes `499`).
