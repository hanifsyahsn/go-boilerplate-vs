# 0038 — Observability: Prometheus metrics, logs and dashboards on the host

Status: in progress (2026-12-29) — items 1 (the app's metrics) and 2 (auth counters) built; item 3 (the host stack) follows

A service told us what happened only through its logs (`log/slog`, JSON in production) and the ops alerts (0011):
nothing showed a trend (requests per route, latency, the DB pool filling up, a rate limit refusing more and more), and
the logs lived in `docker logs` on each host, gone with the container. This decision gives every service the same
metrics, one place to read its logs, and one dashboard.

## Decision

1. **Metrics in the app: `prometheus/client_golang`** (`internal/platform/metrics`), on a registry of our own (never
   the library's default one, which any imported package could add to).
   - **Served on a listener of its own**, `METRICS_ADDRESS` (`:9091` in the container; empty = no metrics served),
     `GET /metrics` only. Never on the API's port (`config.Validate` refuses `SERVER_ADDRESS`'s port), never behind
     nginx, no auth: compose publishes it on `127.0.0.1:${LOCAL_METRICS_ADDRESS}` only (the blue / green slots on
     `LOCAL_METRICS_ADDRESS_BLUE` / `_GREEN`, 0035), like every other port (0022 item 8). Timeouts of its own (read
     header 5 s, write 30 s, idle 60 s, 16 KiB headers). A port already taken stops the start. It runs in main's
     background group, so it stops after the API drained (the last scrape sees the final counts).
   - **What is counted** (the metric names are the contract the dashboard and the alert rules read):
     - HTTP (`middleware.Metrics`, on the engine after `AccessLog`, outside recovery so a panic counts as its 500):
       `http_requests_total{method,route,status}`, `http_request_duration_seconds{method,route}` (buckets 5 ms–30 s,
       the write timeout), `http_requests_in_flight`. `route` is gin's **route template** (`/api/notes/:id`), never
       the path; a request no route matched is `unmatched`, a method outside the standard ones `OTHER`.
     - Runtime and pool: the Go and process collectors, `go_sql_*` of the DB pool (`RegisterDB`),
       `app_build_info{version}` = 1 (the `/healthz` version).
     - Rate limits: `ratelimit_rejections_total{limiter}` — every limit is wrapped by `ratelimit.Observe` (outermost,
       in memory and in Redis alike), named like its Redis keys (`auth`, `public`, `login`, `loginip`, `reset`,
       `pwchange`, `verify`, `register`, `otpsend`, `otp`).
     - Background work: `activitylog_rows_dropped_total{reason}` (`queue_full`, `write_failed`) and the gauge
       `activitylog_queue_rows`; `cleanup_runs_total{result}` (`ok` / `failed` when any table failed; a run a
       shutdown stopped isn't counted) and `cleanup_deleted_rows_total{table}`; `security_alerts_total{rule}` and
       `security_alert_failures_total{rule}` (0029); `notifier_alerts_dropped_total` and
       `notifier_send_failures_total` (0011).
   - **Labels are bounded sets only.** Never a user id, an email, an IP, a path, a request id or an error text in a
     label: each new value is a new series kept in memory and on disk, and the metrics port has no auth. A per-user
     question is answered by the activity log (0008), not a metric.
2. **Auth counters** (`authshared.Outcome`, `authshared.CountSessionsRevoked`), counts only, never who:
   - `auth_login_attempts_total{result}` (login step 1) and `auth_login_code_verifications_total{result}` (step 2):
     `result` from the error the service returned — nil `ok` (a code sent / a session started), a 429 `limited`,
     any other 4xx `failed` (wrong credentials, a wrong code, an ended challenge, an inactive account), the rest
     `error`. A request refused before the service (validation, the per-IP limit) is not an attempt here; the
     per-IP refusals are in `ratelimit_rejections_total`.
   - `auth_refresh_token_reuse_total`: a spent token presented outside the grace window (its session ended).
   - `auth_sessions_revoked_total{reason}` (the `auth_sessions.revoke_reason` values): logout, a remote sign-out,
     a password change / reset, a deactivation, a reuse — **counted after the transaction committed**, by the
     number of sessions it ended (a rolled-back revoke ended nothing).
3. **The host stack** (`deploy/observability/`, one per host): Prometheus (scrape 15 s, 90 days), Loki (90 days),
   Alloy reading the containers' logs through a read-only docker-socket-proxy, Grafana with a dashboard and example
   alert rules, every port on 127.0.0.1: a piece of its own.

## Consequences

- A derived service gets the metrics by updating; it adds its own counters in `internal/platform/metrics` with the
  same rule on labels, and lists them here.
- `.env` gains `METRICS_ADDRESS`, `METRICS_PORT`, `LOCAL_METRICS_ADDRESS`, `LOCAL_METRICS_ADDRESS_BLUE`,
  `LOCAL_METRICS_ADDRESS_GREEN` (compose needs the last four; three different host ports).
- `prometheus/client_golang` and `client_model` are direct dependencies (scanned by `make sec`, 0002).
