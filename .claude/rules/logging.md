---
paths:
  - "cmd/api/**"
  - "internal/platform/logging/**"
  - "internal/features/activitylog/**"
  - "internal/features/cleanup/**"
  - "internal/features/securityalert/**"
  - "internal/platform/notifier/**"
  - "internal/platform/metrics/**"
  - "internal/platform/tracing/**"
  - "internal/platform/db/pgdriver/**"
  - "internal/platform/workpool/**"
  - "internal/platform/ratelimit/observe*"
  - "internal/features/auth/shared/metrics*"
  - "deploy/observability/**"
  - "internal/platform/middleware/**"
  - "internal/platform/server/**"
  - "internal/shared/requestid/**"
  - "internal/shared/requestuser/**"
  - "internal/shared/utility/goroutine*"
  - "internal/shared/jsonapi/**"
  - "internal/shared/handlerutil/**"
  - "internal/features/**/service.go"
---
# Logging (log/slog)

Moved verbatim from CLAUDE.md on 2026-11-04. Related rules: jsonapi.md (*Request flow*: `AccessLog`, how
`WriteErrorsContext` logs). What applies everywhere is in the root CLAUDE.md.

### Logging

- `log/slog` only. `logging.Setup(conf.LogFormat, conf.LogLevel)` in `main` makes the default logger (stdout;
  `LOG_FORMAT` text / json, `LOG_LEVEL`); its handler adds `request_id` (`requestid.FromContext`) and the
  caller's `user_id` (`requestuser.FromContext`) to every record; both also read a `*gin.Context` (services get
  one as their ctx).
- **Use the `*Context` variant whenever a ctx is in scope** — that's where `request_id` comes from. Short
  lowercase message + key/value attributes, never a formatted string:
  `slog.ErrorContext(ctx, "notify: get note failed", "note_id", id, "err", err)`. **`user_id` always means the
  caller and comes from ctx** — never add it by hand on the request path; name another user for what it is
  (`target_user_id`, `recipient_id`). Background workers use `worker run failed` / `worker job failed` /
  `worker stopped` with a `worker` attribute, and (no request ctx) may log `user_id` for the user they process.
- Writing an error from a handler / middleware: pass the **request's** context —
  `jsonapi.WriteErrorsContext(handlerutil.RequestContext(c), c.Writer, ...)` (`handlerutil.WriteError`,
  `ParseQuery`, `ParamID`, `AccessTokenMiddleware`, `RequireRole`, `JSONAPIMediaType` and the router's 404 / 405 do;
  `TestMiddleware_ErrorLogContext_U`): that ctx says whether the client left, which decides
  `request cancelled` + `499` against `request failed` + 5xx (decision 0046; jsonapi.md *Request flow* step 4). `RequestContext` falls back to `context.Background()` when
  `c.Request` is nil (`gin.CreateTestContext`).
- Startup failures: `logging.Fatal("load config failed", "err", err)`. A `TestMain` may use `log.Fatalf`.
- **Work that must finish before shutdown** (a worker, an email send, the activity recorder) runs in main's
  `utility.Group` (`bg.Go(ctx, fn)` — recovered like `SafeGoContext`, counted done only **after** a panic was
  logged and reported, so `Wait` never returns ahead of that record), never a bare `SafeGoContext`. `main` cancels
  `bgCtx` only **after** `srv.Run` returned (requests drained), then `bg.Wait()`, then stops the **alert sender**
  (its own ctx and group, `stopBackground` in `main.go`: a job finishing late can still alert), then the DB pool
  closes — so the last requests' work is flushed, not lost (`TestStopBackground_U`, `TestGroup_U`).
  **One deadline over both** (`backgroundStopTimeout` = 20 s: deploy.sh's 55 s (and compose's `stop_grace_period`) −
  the 30 s server drain (`server.ShutdownTimeout` = the write timeout) − 5 s: the span flush (`tracing.FlushTimeout`, 2 s, decision 0049) and 3 s to close and exit; decision 0022 item 11,
  `TestShutdownBudget_U`): a job that ignores its cancel is given up at it (warn `background: jobs not finished before
  shutdown`), the alerts get what's left, at most `alertDrainTimeout` = 10 s (warn `notifier: alerts not sent
  before shutdown`); nothing is waited for past it but `minWait` (50 ms) (`TestStopBackground_Deadline_U`). A new
  job still returns on its ctx — the deadline is the safety net, not the way to stop it. A worker returns when its
  ctx is done, after flushing.
- **A request's work off the request path goes through a bounded pool** (`internal/platform/workpool`, decision
  0047), never one goroutine per request: the service **reserves a place first**, before its first side effect
  (`slot, err := pool.Reserve(feature)` — a full queue is the `503` `server_busy` with `Retry-After`, returned as it
  is), `defer slot.Release()`, and hands the job over at the end with `slot.Go(ctx, fn)` (it detaches the ctx:
  request id and caller kept, the cancel dropped). main runs each pool in the background group (`bg.Go(bgCtx,
  pool.Run)`): at shutdown it runs what is queued, then returns. A job already running in a pool does its sends
  inline (`Emailer.Deliver`), never through a second place. Pools: `jobs` (register, reset request, the auth
  emails) and `login_codes`; tests use `workpool.Inline()` / `workpool.Busy()`; metrics
  `background_jobs_refused_total{pool}` and `background_queue_jobs{pool}`.
- A goroutine that outlives the request: `utility.SafeGoContext(requestid.Detach(ctx), fn)` — `Detach` keeps
  the request id and the caller, so its logs (and a recovered panic) carry both. **Never `context.WithoutCancel(c)` on a `*gin.Context`**: gin reuses it for the next
  request. Anything async (an emailer, …) takes a ctx for the same reason.
- Tests that assert on logs swap the default: `prev := slog.Default(); slog.SetDefault(l); defer
  slog.SetDefault(prev)` with `l, _ := logging.New(&buf, logging.FormatJSON, "debug")`.

### Activity log

- **API activity log** (decision 0008, migration 000008, table `api_activity_logs`, package
  `internal/features/activitylog`): one row per request — when, `request_id`, user and session (NULL = not
  signed in; no FK on purpose), method, the matched **route** pattern (`c.FullPath()`, empty for 404 / 405),
  path **without** the query string, status, latency, response size, client IP, User-Agent, `api_client` (migration 000009: `middleware.APIKey`'s
  client name, `''` = not a machine call, never the key), `login_key` (migration 000011, decision 0029: a login
  attempt's `middleware.LoginKey` — 16 hex characters of the SHA-256 of the email as Postgres folds it — set by
  the login service through `middleware.NoteLoginIdentifier(ctx, folded)` on the `*ActivityNote` that `ActivityLog`
  leaves under `ActivityNoteKey`; `''` = none, never the email). **No body or query
  string** (they can hold passwords and tokens). `middleware.ActivityLog` runs on the engine right after
  `AccessLog`, outside recovery (404 / 405 / panics recorded too), skips the probes (`/healthz`, `/readyz`), cuts values to the column
  sizes in runes.
- `activitylog.Recorder`: `Record` never blocks (a 4096 queue; full → dropped, counted, logged as `activity log:
  queue full, rows dropped` at the next write); `Run` (in main's background group) writes batches of 200 or every
  2 s in **one** `INSERT … SELECT unnest(…)` per batch; a failed write → `activity log: write failed` with `rows`,
  dropped (no retry). On shutdown it drains what is queued and writes it on `context.WithoutCancel` + 5 s —
  main cancels it only after the server drained its requests (*Logging* above). Rows older than
  `ACTIVITY_LOG_RETENTION` (default `17520h`, `0` = forever) are deleted by the cleanup worker (decision 0005).
- Tests: `TestActivityLog_U`, `TestRecorder_U` / `_QueueFull_U` / `_Drain_U`, `TestRecorder_ShutdownFlush_I`
  (500 rows, cancel, all 500 in the table), `-race` in Docker.

### Ops alerts

- **`internal/platform/notifier`** (decision 0011): `Notifier.Notify(ctx, Alert{Level, Title, Text, RequestID})`
  never blocks and never errors. `NewTelegram(token, chatID, environment, service)` when `TELEGRAM_BOT_TOKEN` +
  `TELEGRAM_CHAT_ID` are set (both or neither), else `NewNoop()`. Telegram: a 100-alert queue sent by `Run` on its own ctx + group in
  main, stopped after the background group so a job's last alert still goes out (full → dropped, warn `notifier: queue full, alert dropped`); **one alert per `Title`
  per 5 min**, the held-back ones counted into the next ("(N more since)"); every minute `Run` forgets a title
  last sent 5 min ago or more (so subject titles don't pile up), queuing first, if any were held back, one
  closing alert with the count ("(N more in the 5 min after the last one)", same title, the latest level) on the
  same queue — behind the waiting alerts, under its cap — and none once shutdown has started (decision 0011,
  amended 2026-12-26); plain text `"[env] service — LEVEL:
  Title\nText"` (+ `request_id`), no link preview, 5 s timeout. **The bot token never reaches a log**: a send
  failure is `notifier: send failed` with `status` and the error with the token replaced by `***` (a
  `*url.Error` carries the URL, which carries the token).
- What alerts: every recovered panic (`utility.SetPanicHook`, called by `SafeGoContext`'s recover and the
  router's recovery — main sets it to `Alert{error, "panic", …, request id}`), `cleanup failed: <table>`,
  `activity log: write failed` (the worker and the recorder take it through `SetNotifier`), `send email failed:
  LOGIN_CODE` (`authshared.Emailer.SendAlerting`, `Emailer.Alerts`: without SMTP nobody signs in; its text is
  fixed, the error stays in the log). **A mailer error never quotes the recipient**: `mailer.SMTP.Send` replaces
  the address in its error text with `[recipient]` (decision 0007, amended 2026-11-30), so `send email failed`
  can log `err` as it is. A `Title` is short
  and stable (it is the dedupe key); a `Text` never holds a body, token, password or email address.

### Security alerts

- **`securityalert.Worker`** (decision 0029, in main's background group, every replica): every minute it reads
  `api_activity_logs` per rule — 401s per client IP, failed logins (401 / 429) per `login_key`, 404s on a matched
  route with a `:param` per signed-in user, writes (not GET / HEAD / OPTIONS) on `/api/admin/*` per user — over
  the rule's window (`SECURITY_ALERT_*` = `count/window`, `0` = off, see CLAUDE.md *Config*). A subject at or over
  the count is **claimed** in `security_alerts` (upsert on `rule, subject` that only wins when the last alert is a
  window old: one alert per window across replicas), then logged (`security alert`, `rule`, `subject`, `hits`,
  `window`) and sent as `Alert{warn, "security: <rule> <subject>", …}`. At most `MaxAlertsPerRule` (5) per rule and
  run, then one `security: <rule> more` summary. A failed query → `worker run failed` (`worker=securityalert`,
  `rule`) + an error alert `security alert failed: <rule>`; the other rules run; a done ctx is quiet.
- A new rule: one query in `securityalert/query` (subject, hits, spread, `HAVING count(*) >= min_hits`, a range on
  `occurred_at`), one `check` in `NewWorker`, one `SECURITY_ALERT_*` key in config with its default, `.env.example`,
  and its unit + integration cases. A value only the handler knows (like the login identifier) goes onto the row
  through `ActivityNote`, a hash or an id, never personal data in clear.

### Metrics

Decision 0038. `internal/platform/metrics` holds every collector on its own `Registry` (never Prometheus' default
one); `GET /metrics` is served only on `METRICS_ADDRESS` (a listener of its own, 127.0.0.1 in compose, no auth).

- The probes are not counted (`middleware.isProbe`: `/healthz`, polled by compose's healthcheck every 10 s, decision
  0022 item 10; `/readyz`, decision 0042): their instant 200s would dilute a quiet service's error rate and p95 below
  the alert thresholds. A new probe endpoint joins `isProbe` (activity log, metrics and access log skip it alike).
- **A label takes a bounded set of values only**: a route template (`c.FullPath()`, `unmatched` when none), a
  method, a status, a limiter / rule / table / reason name from a constant. Never a user id, email, IP, path,
  request id or error text — each value is a series forever, and the port has no auth. A per-user question goes to
  the activity log.
- **Count next to the log line of the same event** (`cleanup done` → `cleanup_runs_total`, `notifier: send failed` →
  `notifier_send_failures_total`, …), so the log says what happened and the metric how often. A counter of a
  background run skips a run a shutdown cut short, like its log.
- A new counter: a package-level var in `metrics.go` (`factory.New…`, name `<area>_<what>_total`, `Help` in one
  sentence), its label values as constants there, listed in decision 0038 and in the dashboard
  (`deploy/observability`). A value only main knows (the pool, a queue length) is registered from main
  (`RegisterDB`, `RegisterQueue`).
- **A count of something a transaction did is added after it committed** (`authshared.CountSessionsRevoked` after
  `RunInTx` returned nil): a rolled-back write happened nowhere. An attempt's result comes from the error the service
  returned (`authshared.Outcome`: ok / limited (429) / failed (other 4xx) / error), counted once in the exported
  method (`Login` → `login`).
- **A known label value is served at 0 from the start** (`WithLabelValues(v)` with no `Inc`, in an `init` or where the
  value is set up: `metrics`' init, `authshared`, `securityalert`, `ratelimit.Observe`): a series that first appears
  at 1 is no increase to Prometheus, so an alert on `increase()` would miss the first event. A new label value from a
  constant joins its list; a test checks it is served (`metricstest.RequireSeries`).
- **The host stack reads the metrics by name** (`deploy/observability`, its `README.md`): a renamed metric is changed
  in the dashboard and the alert rules in the same change; `TestObservabilityStack_*_U` fails otherwise, and also
  when a declared metric has no panel or an alert rule no `promtool` test. A new alert rule gets a firing and a
  quiet case in `prometheus/tests/app_test.yml`; `make obs_check` runs them. **A firing rule reaches Telegram**
  through the stack's Alertmanager (decision 0038 item 4; one message per rule and service): its `summary` and
  `description` are the message, so they say what is wrong and where to look, with labels only, never user data.
- **Tests read the delta**, not the value: the registry is the package's and other tests add to it —
  `before := testutil.ToFloat64(c)`, act, `require.InDelta(t, before+n, testutil.ToFloat64(c), 0)`.

### Tracing

Decision 0049. `internal/platform/tracing`; off unless `OTEL_EXPORTER_OTLP_ENDPOINT` is set (then OTLP over HTTP,
the stack's Tempo).

- **A span never carries what a log line wouldn't**: no query string, header, body, query argument, Redis key or
  argument, error text from Postgres or Redis (a failure is its SQLSTATE or a kind: `canceled`,
  `deadline_exceeded`, `network`, `other`). A new attribute comes from a bounded, non-personal value, like a metric's
  label (route template, method, status, a name from a constant), or an id the access log already has.
- The three instrumentations are ours, not contrib's: `middleware.Tracing` (server span per request, mounted only
  when tracing is on), `pgdriver`'s `queryTracer` (a span per query, named after sqlc's `-- name:`), `tracing.RedisHook`
  (a span per command). A new client (an outbound HTTP call, a queue) gets its own small hook with the same rules.
- **Sampling is ours** (`tracing.Sampler`): parent-based, the ratio (`OTEL_TRACES_SAMPLER_ARG`, 10%) for new traces
  and for a client's `traceparent` alike — never obey a client's sampled flag.
- A log record inside a **sampled** trace carries `trace_id` / `span_id` (the logging handler); `requestid.Detach`
  keeps the span context, so a background job joins its request's trace. A new span starts from the ctx in scope
  (`tracing.Tracer().Start(ctx, name)`), never `context.Background()` when a request's ctx exists.
- Tests record spans with `tracetest.NewSpanRecorder()` on a provider of their own (middleware, router) or on otel's
  global provider, reset to `noop.NewTracerProvider()` after (pgdriver, the Redis hook): assert the name, the
  attributes, and that a secret put into the input is in no attribute.
