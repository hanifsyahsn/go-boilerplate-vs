# 0038 — Observability: Prometheus metrics, logs and dashboards on the host

Status: built (2026-12-29) — items 1 (the app's metrics), 2 (auth counters) and 3 (the host stack); amended
2026-12-30: Prometheus asks for a login (item 3); amended 2026-12-31: the socket proxy allows only Alloy's
requests, and every container drops all capabilities with a read-only root filesystem (item 3); amended 2026-12-31:
the alerts are delivered, an Alertmanager sends them to Telegram (item 4); amended 2026-12-31: every container
of the stack has a memory, CPU and process limit (item 3)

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
       the path; a request no route matched is `unmatched`, a method outside the standard ones `OTHER`. `/healthz` is
       not counted (amended 2026-12-31 with 0022 item 10: compose's healthcheck polls it every 10 s, and its instant
       200s would dilute a quiet service's error rate and p95 until `AppHighErrorRate` / `AppSlowRequests` couldn't fire).
     - Runtime and pool: the Go and process collectors, `go_sql_*` of the DB pool (`RegisterDB`),
       `app_build_info{version}` = 1 (the `/healthz` version).
     - Rate limits: `ratelimit_rejections_total{limiter}` — every limit is wrapped by `ratelimit.Observe` (outermost,
       in memory and in Redis alike), named like its Redis keys (`auth`, `public`, `login`, `loginip`, `reset`,
       `pwchange`, `verify`, `register`, `otpsend`, `otp`).
     - Background work: `activitylog_rows_dropped_total{reason}` (`queue_full`, `write_failed`) and the gauge
       `activitylog_queue_rows`; `cleanup_runs_total{result}` (`ok` / `failed` when any table failed; a run a
       shutdown stopped isn't counted) and `cleanup_deleted_rows_total{table}`; `security_alerts_total{rule}` and
       `security_alert_failures_total{rule}` (0029); `notifier_alerts_dropped_total` and
       `notifier_send_failures_total` (0011); `background_jobs_refused_total{pool}` and the gauge
       `background_queue_jobs{pool}` (`jobs`, `login_codes`; 0047, added 2027-01-01 with the alert
       `BackgroundJobsRefused`).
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
3. **The host stack** (`deploy/observability/`, one per host, its `README.md` is the runbook):
   - **Prometheus** scrapes every service's `/metrics` every 15 s **over `internal_network`** by container name (the
     services' containers are there already; one targets file per service with its `service` label), keeps 90 days
     with a size ceiling (`PROMETHEUS_RETENTION_SIZE`, 20 GB: a small disk shortens the history instead of filling
     up), no lifecycle or admin API.
   - **Prometheus asks for a login** (amended 2026-12-30): every container on `internal_network` reaches its port, so
     without one any of them read every service's metrics and ran any PromQL. Basic auth through
     `--web.config.file` (user `prometheus`, a bcrypt hash, re-read on every request); `secrets.sh` makes a random
     32-character password and its hash once per host (htpasswd from a pinned image, the password on its stdin) in
     the gitignored `secrets/`, mounted as compose secrets: Grafana's data source reads the password with
     `$__file{…}`, Prometheus' own scrape with `password_file`, and no `.env` holds it. Started without `secrets/`,
     Docker mounts empty folders and Prometheus refuses to start: it never runs without the login. `make obs_check`
     proves it end to end (`login_test.sh`: 401 without a login and with a wrong password, 200 with the right one,
     the self-scrape up, Grafana's data source healthy).
   - **Loki** (single process, filesystem) keeps 90 days (compactor retention), answers a query over all of them
     (`max_query_length` past its 30-day default), and refuses lines older than 7 days at ingestion.
   - **Alloy** (as its image's user 473) follows every container's log through **docker-socket-proxy**, the only
     container with the socket, mounted read-only, on a network of its own with no way out. **The proxy allows
     exactly Alloy's requests** (amended 2026-12-31): our own `socket-proxy/haproxy.cfg.template` over the image's,
     HEAD / GET `/_ping`, GET `/containers/json`, `/containers/<id>/json`, `/containers/<id>/logs`, `/networks`,
     matched on the raw path, ids starting with a letter or digit, GET / HEAD only; everything else 403. The image's
     switches would have opened all of `/containers` with `CONTAINERS=1`: `/archive` (a container's files, the EC
     keys), `/export`, `/attach/ws` (its stdin). A container's details still carry its environment, so Alloy is
     treated as a reader of every container's env values (not its files; it can't write). `make obs_check` proves
     it (`socket_proxy_test.sh`: the five pass, every other request it tries, encoded and `/../` forms included, gets 403, a refused
     stop left the container running, Alloy's line reaches Loki through the proxy). Labels: `container`, `compose_project`,
     `compose_service`, and `level` from a JSON line; `request_id` / `user_id` stay in the line.
   - **Grafana** with the two data sources and the *Service overview* dashboard provisioned read-only (sign-up and
     anonymous access off, no update checks); admin password from the stack's `.env`, first start only.
   - **Example alert rules** (`prometheus/rules/app.yml`), each with a firing and a quiet `promtool` test; evaluated
     by Prometheus and delivered through the stack's Alertmanager (item 4).
   - Every published port on `127.0.0.1` (Grafana, Prometheus, and Alertmanager since item 4), reached through an SSH tunnel; images pinned by tag
     + digest. **Every container runs with no Linux capability, a read-only root filesystem and `no-new-privileges`**
     (amended 2026-12-31: `cap_drop: [ALL]` on all five, and Alertmanager since item 4, Grafana read-only too with a tmpfs `/tmp`); data only in the
     named volumes. **Every container has resource limits** (amended 2026-12-31, like the services' own, 0022 item
     13): a memory limit with no swap (`mem_limit` = `memswap_limit`), `cpus` and `pids_limit`, the first two
     overridable in the stack's `.env` (`<NAME>_MEMORY_LIMIT`, `<NAME>_CPUS`): Prometheus and Loki 1g / 1 CPU, Grafana
     and Alloy 512m / 0.5, Alertmanager 128m / 0.25, the socket proxy 64m / 0.25; about 3.2 GB and 3.5 CPUs at most.
     Before, the stack shared the host with the services unbounded: a Prometheus or Loki grown by many series or a
     wide query could take the memory the API needs. One at its limit is killed and restarted; Prometheus keeps
     its Go heap under 90% of its limit itself (`--auto-gomemlimit`). A unit test holds the compose file to it; `login_test.sh` and `socket_proxy_test.sh` run the five
     images with the same flags. `make obs_check` (in `make ci` through `ci_config`) checks the configs with the images' own binaries;
     a unit test in `internal/platform/metrics` holds the dashboard and the rules to the metric names the code
     declares, and every declared metric to a panel.
   - **Every known label value is served at 0 from the start** (the auth results, the activity log drop reasons, the
     cleanup results, the revoke reasons, the security alert rules, each observed limiter): a series that first
     appears at 1 is no increase to `increase()`, so the first dropped row or failed run would never alert.

4. **The alerts are delivered** (amended 2026-12-31). Before, the rules were evaluated and shown, and nobody was told:
   an alert nobody receives is a dashboard nobody watches. The stack gets a sixth container, **Alertmanager**
   (`prom/alertmanager`, pinned by digest, hardened like the others: no capability, read-only, `no-new-privileges`,
   its state in the `alertmanager_data` volume), and Prometheus sends its firing alerts to it (`alerting:` in
   `prometheus.yml`).
   - **Telegram**, the channel the services' own alerts already use (0011): the bot token and the chat id are files
     in `secrets/` mounted as compose secrets (`bot_token_file`, `chat_id_file`), never in `.env`, the compose file or
     a tracked file.
   - One message per rule and service (`group_by: [alertname, service]`, 30 s wait, 5 min between updates, a repeat
     every 4 h), `RESOLVED` when it clears, plain text (an annotation can't break markup). The text is the labels and
     annotations only, so no user data (labels never carry one, logging.md *Metrics*).
   - Not Grafana's contact points: Grafana sends only its own alert rules, and these are Prometheus' rules, tested
     with `promtool`; one rule engine, one delivery.
   - Alertmanager has no login: published on `127.0.0.1` (silences through the SSH tunnel), host port
     `ALERTMANAGER_LOCAL_PORT` 9094 (9093 is a service's green slot by default, 0035), and on the `observability`
     network only, which no service container joins.
   - A partly cleared group (several instances, reasons or rules) says which part cleared (`Resolved (n):`).
   - A failed send never logs the bot token (Alertmanager redacts the URL; `alert_delivery_test.sh` holds the pinned
     image to it).
   - **Checked:** `amtool check-config` and `alert_delivery_test.sh` in `make obs_check` (a firing and a resolved
     alert, a partly cleared group and an unreachable Telegram, through the real config to a stub of Telegram's Bot
     API, the token and chat id read from the files);
     `TestObservabilityStack_ContainersHardened_U` holds the compose file to the volume, the two secrets and no
     Telegram value in the environment.
   - The delivery's own failure (a revoked token) shows in Alertmanager's log and its
     `alertmanager_notifications_failed_total` (scraped); it can't alert through the channel that broke.

## Consequences

- A derived service gets the metrics by updating; it adds its own counters in `internal/platform/metrics` with the
  same rule on labels, and lists them here.
- `.env` gains `METRICS_ADDRESS`, `METRICS_PORT`, `LOCAL_METRICS_ADDRESS`, `LOCAL_METRICS_ADDRESS_BLUE`,
  `LOCAL_METRICS_ADDRESS_GREEN` (compose needs the last four; three different host ports).
- `prometheus/client_golang` and `client_model` are direct dependencies (scanned by `make sec`, 0002).
- A host runs one more stack (six containers since item 4, roughly 0.5–1 GB of memory in use, at most about 3.2 GB
  and 3.5 CPUs by their limits, and the disk for 90 days); a derived
  service adds its targets file there, its new metrics to the dashboard, and an alert with its test if it needs one.
