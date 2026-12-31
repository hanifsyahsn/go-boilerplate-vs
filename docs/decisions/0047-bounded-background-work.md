# 0047 — Background work runs on bounded pools

Status: **built** (2027-01-01). Decided by the owner on 2026-12-31 (the tier grade's plan toward S: "a fixed worker
pool + a bounded queue; a full queue answers 503 + `Retry-After` before any work, the same for a new and a taken
email; the login code: 503 and the send token given back; metrics for the queue length and the refusals").

## Context
Register and the password reset request answer `202` before any work (decision 0033, Q16) and hand the rest — a
bcrypt hash, a lookup, a token, an email — to main's background group; every auth email (the login code, the
notices, a verification link) went out the same way, one goroutine per send (`utility.Group.Go`, through the
`utility.GoFunc` a service took). Nothing bounded them. Behind the per-IP limits a flood from many addresses still
started one goroutine per request: each register a bcrypt (CPU), each email a connection to the mail server that
can hang for its 15 s timeout. Memory and goroutines grew with the flood, the CPU went to hashing passwords nobody
would use, and a shutdown had to wait for all of it.

## Decision
1. **`internal/platform/workpool`**: a `Pool` is a fixed number of workers and a bounded queue (`New(name,
   workers, queue)`). Its `Run` is started in main's background group; when that ctx is done the pool stops taking
   jobs onto the queue, the workers run what is queued (so a request's work is never lost at a deploy) and `Run`
   returns, inside main's 20 s stop deadline. A job runs recovered (`utility.RunRecovered`: a panic is logged and
   alerted, the worker goes on).
2. **A place is reserved before any work.** `Pool.Reserve(feature)` gives a `*Slot` or, when every place is taken,
   the **`503` `server_busy`** with `Retry-After: 5` (`workpool.CodeBusy`, `BusyMessage`, `RetryAfter`; `ErrBusy`
   inside for `errors.Is`). The service reserves first and returns that error as it is; it then hands the job over
   with `slot.Go(ctx, fn)` (the ctx detached with `requestid.Detach` inside: the request id and the caller stay,
   the cancel doesn't) or gives the place back with `defer slot.Release()` (a no-op after `Go`). A place is freed
   when a worker picks the job up, so the queue never blocks a `Go`. Reserving first is what keeps a refusal
   clean — no work done whose email is then dropped:
   - **register, the password reset request**: reserve, then hand the whole job over — the 503 is the same for a
     new and a taken email (neither is looked at);
   - **login**: after the right password and the code-send token, before the challenge is opened: a full queue is
     the 503, the send token is given back, no challenge is opened (so none of the user's live ones is
     superseded). A test account (decision 0023) sends nothing and reserves nothing;
   - **code resend**: before the new code is stored, inside the transaction: the 503 rolls it back and gives the
     send token back; the code already sent keeps working;
   - **password reset**: before the token is consumed (the link still works on the retry); **password change**:
     before the failure limit is taken; **a new verification link**: after the "already verified" check, before
     the per-user limit and the token.
3. **Two pools** (constants in `main.go`): `jobs` (4 workers — a bcrypt each, a whole CPU — and 500 queued) runs
   register, the reset request and every auth email but the login codes; `login_codes` (8 workers, mostly waiting
   on SMTP, 200 queued) runs only the login codes, so a flood of registrations fills `jobs` and never the queue a
   sign-in waits on. A job already running in a pool sends its email inline (`Emailer.Deliver`), never through a
   second place.
4. **`authshared.Emailer`** takes the two pools (`Jobs`, `Codes`) instead of a `GoFunc`; `Send` / `SendAlerting`
   take the reserved slot. `utility.GoFunc` is gone. Tests use `workpool.Inline()` (every place given, the job run
   before `Go` returns) and `workpool.Busy()` (every `Reserve` the 503).
5. **Metrics** (decision 0038): `background_jobs_refused_total{pool}` (served at 0 for both pools) and
   `background_queue_jobs{pool}` (read at scrape, registered by main); a dashboard panel *Background pools* and the
   alert `BackgroundJobsRefused` (any refusal in 10 minutes, with its promtool tests).

## Why not
- **Block until a place is free**: the request would wait behind a hanging mail server, holding its connection and
  goroutine — the unbounded growth again, one level up.
- **Drop the job when the queue is full and still answer 202**: a login would open a challenge whose code is never
  sent, a reset would spend its link with no notice; the client can't tell, and retries make it worse.
- **One pool**: a register flood (bcrypt, cheap to send) would hold up every sign-in code.
- **Sizes in config**: a fixed default that fits a 1-CPU container is enough for the boilerplate; a service that
  needs others changes the constants (one place, reviewed), like its rate limits.

## Tests
`internal/platform/workpool` (100 %): places up to the queue size then the 503 (counted), a released place given
again, a queued job keeps its place until picked up, a slot used twice panics, never more jobs at once than workers,
the queue drained at shutdown and `Run` returning after it, a job handed over after the stop run in the caller's
goroutine, the detached ctx, a recovered panic, `Inline` / `Busy`. Per slice, the queue-full 503 with nothing done:
`TestService_Register_QueueFull_U`, `TestService_Request_QueueFull_U` (reset request; and the verification link),
`TestService_Reset_QueueFull_U`, `TestService_Change_QueueFull_U`, the busy cases of `TestService_Login_SendLimit_U`
/ `TestService_Login_TestAccount_U` / `TestService_Resend_U`; an error after the reservation gives the place back;
`TestHandler_Request_U` writes the 503 with `Retry-After`. The shutdown drain with a real pool:
`TestService_Register_BackgroundGroup_I`, `TestService_Request_BackgroundGroup_I`. Metrics:
`TestRegisterPoolMetrics_U`, `TestKnownLabelsServedFromStart_U`, the dashboard / alert tests of
`deploy/observability`.

## Adopting
Copy `internal/platform/workpool`, the metrics (`PoolJobs`, `PoolLoginCodes`, `BackgroundRefused`,
`RegisterPoolQueue`), the panel and the alert. In each service that hands work to the background: reserve first,
before its first side effect, return the 503 as it is, `defer slot.Release()`, `slot.Go` at the end; a job already
in a pool does its sends inline. API docs: the `503` `server_busy` on each such endpoint; clients retry after
`Retry-After`.
