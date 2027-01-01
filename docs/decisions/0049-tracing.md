# 0049 — OpenTelemetry tracing, off unless an OTLP endpoint is set

Status: **building** (2027-01-01) — piece 1 (the service: spans, logs, config) built; piece 2 (Tempo in the
observability stack, Grafana's links) next. Decided by the owner on 2026-12-31 (the tier grade's plan toward S: "on
only with `OTEL_EXPORTER_OTLP_ENDPOINT`, default off; HTTP / DB / Redis spans; `trace_id` in each log record; Tempo in
the stack with limits; a parent-based ratio sampler, 10%").

## Context
The logs say what happened to one request (`request_id`), the metrics how often (decision 0038). Neither says where a
slow request spent its time: which query, which Redis call, how long the wait for a pool connection or a dial was. A
p95 alert that fires has no way to the request that made it.

## Decision
1. **`internal/platform/tracing`**: `Setup(ctx, Config)` installs otel's global tracer provider and the W3C
   trace-context propagator when `OTEL_EXPORTER_OTLP_ENDPOINT` is set, and does nothing otherwise (otel's globals stay
   no-op: a span costs nothing and has no trace id). Spans go by **OTLP over HTTP** to `<endpoint>/v1/traces`,
   batched (the SDK's bounded queue of 2048: past it spans are dropped, never memory spent), with the resource
   `service.name` (main's `serviceName`, the alerts' name too), `service.version` (the build's) and
   `deployment.environment.name` (`ENVIRONMENT`), and no panic recording (a panic through a span would put its text
   on it). The other `OTEL_EXPORTER_OTLP_*` variables (headers, timeout,
   certificate) apply as the SDK reads them. A failed export is logged at most once a minute (warn `tracing: export
   failed`, `not_logged_since`). At shutdown the queued spans are flushed within `tracing.FlushTimeout` (2 s), taken
   from the 5 s the stop budget left for closing (`TestShutdownBudget_U`: 30 s drain + 20 s background + 2 s flush +
   3 s exit ≤ 55 s).
2. **Config**: `OTEL_EXPORTER_OTLP_ENDPOINT` (optional, `http(s)://host[:port]` — no user or password, no path, query
   or fragment; a credential goes in `OTEL_EXPORTER_OTLP_HEADERS`; the refusal never echoes the value) and
   `OTEL_TRACES_SAMPLER_ARG` (optional, 0 to 1, default `0.1`).
3. **Sampling: parent-based, 10% of new traces** (`tracing.Sampler`). A span whose parent is in this process follows
   it (a kept request is kept whole). **A client's parent is not obeyed**: an incoming `traceparent` continues its
   trace (the span keeps the client's trace id), but a **random draw** at the ratio decides whether it is kept (from
   crypto/rand, never from the trace id: the id-based ratio reads the id's low bits, which the client chose, so an id
   ending in zeros would be kept every time) — a client that sends "sampled" on every request can't have all of them
   traced (a flood of spans on a public API), and one that sends "not sampled" can't keep its requests out. A new
   trace is decided by its id (the SDK made it at random). Neither the client's `tracestate` (up to 32 entries of its
   own data) nor its baggage reaches a span.
4. **HTTP spans** (`middleware.Tracing`, right after `RequestID`, before the access log; mounted only when tracing is
   on — with no provider, reading a client's traceparent would put the client's trace id into our logs): one server
   span per request, named `<METHOD> <route template>` (`GET /api/notes/:id`; the method alone for an unmatched path),
   with the method (unknown ones as `OTHER`), the route, the path **without its query string** (cut to 2048 runes,
   like the activity log's), the status and the
   request id. Never a query string, a header or a body. A 5xx is an error, a `499` (the client left, decision 0046)
   is not. The probes (`/healthz`, `/readyz`) are not traced (`isProbe`, like the metrics).
5. **DB spans** (`pgdriver`'s `queryTracer`, pgx's tracer interface, under database/sql): one client span per query,
   named after sqlc's query (`GetNoteByID`, from its `-- name:` line) or the statement's first word (`begin`,
   `commit`), with the SQL text (sqlc's, `$n` placeholders; cut to 2048 runes) and the rows affected; a span per new
   connection (`db connect`: dial, TLS, login). **Never an argument**; a failure keeps its SQLSTATE
   (`db.response.status_code`) or its kind (`canceled`, `deadline_exceeded`, `other`), never Postgres' message or
   detail (the detail quotes values: `Key (lower(email))=(…) already exists`).
6. **Redis spans** (`tracing.RedisHook`, on main's client): one client span per command named after it
   (`redis evalsha`), per pipeline (its size) and per dial. **No key, argument or script**: a rate limit's key holds a
   client IP or a folded email. `redis.Nil` is an answer, not a failure; a failure keeps its kind, never go-redis' text.
7. **Logs**: inside a **sampled** trace every record carries `trace_id` and `span_id` (the logging handler reads the
   span context from the record's ctx, a `*gin.Context` included). An unsampled trace adds nothing, so a `trace_id` in
   a log always opens in Tempo. `requestid.Detach` keeps the span context too: a background job of a request (the
   register work, an email) logs with its trace and its queries join it.
8. **The stack** (piece 2): Tempo in `deploy/observability` — OTLP/HTTP receiver on `internal_network` (the services
   reach it by container name, like Prometheus reaches their metrics), no published port, local storage with a
   retention, resource limits and a digest pin like every container (0038 item 3, 0022 item 13); Grafana's Tempo data
   source, and Loki's derived field from `trace_id` to it.

## Why
- One trace shows the request, each query and Redis call in it and the time between them; the log line's `trace_id`
  opens it. Off by default costs nothing: a service without a collector runs exactly as before.
- Own middleware, tracer and hook (~150 lines) instead of the contrib packages: each of those records more than this
  service may send (a full URL with its query, a Redis command with its arguments, a statement's arguments), and the
  attributes here are the only ones there are.

## Not chosen
- **Obeying a client's sampling flag** (the plain parent-based sampler): anyone could have every request traced.
- **gRPC export**: one more port and dependency for what HTTP does as well here.
- **A metric of failed exports**: the stack's Tempo is on the same host, its own panels show what it receives; the
  rate-limited warning says why nothing arrives.
- **Tracing the probes**: compose polls `/healthz` every 10 s; those spans would bury the requests.

## Tests
`TestSetup_U` (off: nothing installed; on: a span exported to `/v1/traces` with the resource, the W3C propagator; a
ratio outside 0..1 refused), `TestSampler_U` (the ratio for new and client traces, a client's "sampled" not obeyed nor
its "not sampled", a local parent followed; at 0.1 a client's trace id that the id-based ratio would always keep or
always drop is kept ~10% of 2000 times; no client tracestate on a kept span or its child), `TestSetup_U` also checks
no panic text reaches the collector, `TestErrorHandler_U`, `TestRedisHook_U` (no key in any attribute,
`redis.Nil` not a failure, failures as kinds), `TestTracing_U` (name, route, path without the query, no header, 5xx
an error and 499 not, a client's trace continued, its "sampled" not forcing, probes untraced, the handler's log with
the span's trace), `TestNewRouter_Tracing_U` (on: a span and the access log's trace; off: no span and the client's
trace id in no log), `TestQueryName_U`, `TestQueryTracer_U` (no argument, message or detail; SQLSTATE and kinds),
`TestPgx_I` (a query through database/sql is a child of the caller's span, named after the query),
`TestHandler_Trace_U`, `TestDetach_Trace_U`, config's `OTEL_*` cases, `TestShutdownBudget_U`.

## Adopting it in a derivative
Copy `internal/platform/tracing`, `middleware/tracing.go`, `pgdriver/trace.go` (needs decision 0048), the logging
handler's lines, `requestid.Detach`'s, the config keys, main's wiring (`tracing.Setup` before the pool,
`Security.TracerProvider`, `rdb.AddHook`, the flush after the background stop) and the tests. Keep the service's
name in `serviceName`. Then piece 2's stack part on the host, and `OTEL_EXPORTER_OTLP_ENDPOINT` in the service's
`.env`.
