# Observability stack (decision 0038 item 3)

One stack per host, shared by every service on it: **Prometheus** (metrics, 15 s scrape, 90 days), **Loki** (every
container's log, 90 days), **Alloy** (reads the logs through a read-only **docker-socket-proxy**), **Grafana** (the
*Service overview* dashboard and the alert rules). Every port is on `127.0.0.1`; nothing here is public.

```
service containers ──/metrics (internal_network)──► Prometheus ──► Grafana ◄── you (SSH tunnel)
        │ stdout                                         ▲            │
        ▼                                                │ rules      ▼
  Docker ◄── docker-socket-proxy (GET only) ◄── Alloy ──► Loki ───────┘
```

## Files

| Path | What |
| --- | --- |
| `docker-compose.yml` | the five containers, images pinned by tag + digest |
| `.env.example` | copy to `.env`: Grafana's admin password, the two host ports, retention |
| `secrets.sh` | makes `secrets/` once per host: Prometheus' password and its bcrypt hash (gitignored) |
| `login_test.sh` | `make obs_check`'s end-to-end check of that login |
| `socket-proxy/haproxy.cfg.template` | the socket proxy's allow list: only the five Docker API reads Alloy makes |
| `socket_proxy_test.sh` | `make obs_check`'s end-to-end check of that list, Alloy → Loki through it included |
| `prometheus/prometheus.yml` | scrape jobs: `app` (from `targets/`), the stack itself |
| `prometheus/targets/<service>.yml` | one file per service: its containers' `name:METRICS_PORT` and its `service` label |
| `prometheus/rules/app.yml` | the example alert rules |
| `prometheus/tests/app_test.yml` | their behaviour tests (`promtool test rules`) |
| `loki/loki.yml` | single-process Loki on the `loki_data` volume, 90 days |
| `alloy/config.alloy` | container discovery → labels → level from JSON → Loki |
| `grafana/provisioning/` | the two data sources (uids `prometheus`, `loki`) and the dashboard folder |
| `grafana/dashboards/service-overview.json` | the dashboard |

## First start on a host

1. The services' shared network exists (their own compose files say `docker network create internal_network`).
2. `cp .env.example .env`, set `GRAFANA_ADMIN_PASSWORD` (16+ random characters, kept in the team's password
   manager). Grafana reads it on its **first** start only; later changes are made in Grafana.
3. `./secrets.sh` (as the user that runs compose; needs Docker): makes `secrets/prometheus_password` and
   `secrets/prometheus_web.yml` (folder `700`). Copy the password into the team's password manager (`cat
   secrets/prometheus_password`): it is the login to Prometheus' own UI (user `prometheus`). Run it **before** the
   first `docker compose up`: compose started without the files makes empty folders in their place and Prometheus
   refuses to start; then `docker compose down`,
   `sudo rmdir secrets/prometheus_password secrets/prometheus_web.yml secrets` (Docker made those empty folders as
   root; `rmdir` removes nothing that isn't empty), `./secrets.sh`.
4. Each service on the host has its targets file (next section).
5. `docker compose up -d`, then check:
   - `docker compose ps`: five containers up;
   - Prometheus targets (tunnel below, `http://localhost:9090/targets`, user `prometheus`): every `app` target of a
     running service `UP`, and `prometheus`, `loki`, `alloy` `UP`;
   - `curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:9090/-/ready` on the host → `401` (no login, no
     answer);
   - Grafana (`http://localhost:3000`, `admin`): *Services → Service overview* shows the service, its logs panel
     shows lines.

On the first start Alloy reads each container's whole log: Loki refuses lines older than 7 days
(`reject_old_samples`), so Alloy logs `final error sending batch … timestamp too old` once per old container. That
is expected; newer lines are kept.

Reaching it from a laptop: `ssh -L 3000:127.0.0.1:3000 -L 9090:127.0.0.1:9090 <host>`. Never publish these ports
on another interface or put them behind the public nginx: Prometheus' login is basic auth over plain HTTP, and the
metrics say how the services are doing to anyone who reads them.

Changing Prometheus' password: `rm secrets/prometheus_password secrets/prometheus_web.yml`, `./secrets.sh`, then
`docker compose up -d --force-recreate prometheus grafana` (Grafana reads the password when it starts).

## Adding a service

Copy `prometheus/targets/go_boilerplate_vs.yml` to `prometheus/targets/<service>.yml`: its container names with the
container port of `METRICS_ADDRESS` (`:9091`), and `service: <service>`. With `DEPLOY_STRATEGY=bluegreen` list both
slots (the stopped one is down; `AppDown` fires only when none is up). Prometheus picks the file up within a
minute, no restart. The service's containers must be on `internal_network` (the boilerplate's compose file puts
them there). Its logs need nothing: Alloy follows every container.

## What is collected

- **Metrics**: every series a service serves (decision 0038 item 1 and 2: HTTP per route template, DB pool, Go
  runtime, rate limits, background workers, auth counters), with `job="app"`, `service` and `instance`.
- **Logs**: every container on the host, labelled `container`, `compose_project`, `compose_service`, and `level`
  for a JSON line (the services log JSON with `LOG_FORMAT=json`). `request_id` and `user_id` stay inside the line,
  never a label: find a request with the dashboard's *Search* box (its id), or in Explore with
  `{container="…"} | json | request_id="…"`.
- **Retention**: 90 days both (`PROMETHEUS_RETENTION`, `limits_config.retention_period` in `loki.yml`: keep them
  equal). `PROMETHEUS_RETENTION_SIZE` (20 GB) is a ceiling: past it Prometheus drops the oldest blocks first, so a
  disk that is too small shortens the 90 days instead of filling up. A service with a lot of traffic: watch
  `prometheus_tsdb_storage_blocks_bytes` and the `loki_data` volume, and size the disk.

## Alerts

`prometheus/rules/app.yml` holds examples, each grouped by `service`: `AppDown`, `AppHighErrorRate`,
`AppSlowRequests`, `DBPoolExhausted`, `ActivityLogRowsDropped`, `CleanupFailed`, `SecurityAlertCheckFailing`,
`OpsAlertsNotDelivered`, `RefreshTokenReuse`, `LoginFailuresHigh`. Prometheus evaluates them and shows them at
`http://localhost:9090/alerts` (through the tunnel). **They are not sent anywhere yet**: a host that wants them
delivered adds an Alertmanager (or a Grafana contact point) of its own. The services' own urgent events already
reach Telegram (decision 0011) without this stack.

Changing a rule: edit it, add or adjust its case in `prometheus/tests/app_test.yml` (each rule has one that fires
and one that stays quiet), `make obs_check`, then `docker compose restart prometheus` on the host.

## Checks

- `make obs_check` (also part of `make ci` through `ci_config`): promtool checks the config and runs the rules'
  tests, Loki verifies its config, Alloy validates and format-checks its config, compose parses the file, every
  image is pinned by digest with the same pin as the Makefile's, and `login_test.sh` runs Prometheus and Grafana on a
  throwaway network with a throwaway `secrets/`: no login and a wrong password get `401`, the right one `200`,
  Prometheus scrapes itself with the password file, Grafana's Prometheus data source is healthy, and a second
  `secrets.sh` is refused without touching the files; `socket_proxy_test.sh` runs the proxy over the real Docker
  socket: Alloy's five requests pass, a container's files (`/archive`, `/export`), its stdin (`/attach/ws`), every
  other section and every write get `403` (also encoded or with `/../`), and Alloy gets a container's line into Loki
  through it. Both run the five images as compose does (read-only, no capability, `no-new-privileges`, Alloy as
  473) and fail on a container that logged a write to its read-only filesystem, or a Grafana plugin that didn't
  start.
- `go test ./internal/platform/metrics/`: the dashboard and the rules read only metrics a service serves, every
  metric the code declares has a panel, every rule has a test, and every container in the compose file drops every
  capability, has a read-only root filesystem and `no-new-privileges`, adds no capability back, isn't privileged
  (plus Grafana's and the proxy's tmpfs, Alloy's user).

## Upgrading an image

Pick the new release, `docker pull <image>:<tag>`, take its digest (`docker image inspect -f '{{index .RepoDigests
0}}'`), put tag + digest in `docker-compose.yml` **and** in the Makefile's `OBS_*_IMAGE` (Prometheus, Loki, Alloy,
Grafana, the socket proxy; htpasswd's image is pinned in `secrets.sh`),
`make obs_check`, read the release notes for config changes (Loki and Alloy rename settings between minors; an
Alloy that needs another Docker API request fails `socket_proxy_test.sh` — add that one request to
`socket-proxy/haproxy.cfg.template`, never a whole section), then
`docker compose up -d` on the host. One image per change, so a broken one is easy to roll back (the old pin).

## Security

- **Alloy reads every container's environment.** The proxy allows only the five reads Alloy makes
  (`socket-proxy/haproxy.cfg.template`), but one of them, a container's details, carries its environment
  (`DB_SOURCE`, passwords, tokens): that is the price of reading the logs through the Docker API. A container's
  files (`/archive`, `/export`, so the EC keys), its stdin (`/attach/ws`) and every write are refused, so a
  compromised Alloy can read those values but not the files, and can't take the host. Alloy publishes no port, runs as a
  non-root user with a read-only filesystem, and only its own `socket_proxy` network (internal, no way out) reaches
  the proxy.
- **Prometheus sits on `internal_network`** to reach the services' metrics ports by name: every container on that
  network (the services, the shared Postgres) can reach its port 9090, so it **asks for a login** (basic auth, user
  `prometheus`, a bcrypt hash in `secrets/prometheus_web.yml`); without it they get `401`, not the metrics or PromQL.
  It can reach their metrics ports too (those have no login, 0038 item 1). A host that wants it narrower gives the
  metrics a network of their own.
- **`secrets/`** holds the password in clear (Grafana and Prometheus' own scrape need it) and its hash: the folder is
  `700`, the files `644` because they are mounted into containers that run as other users (Prometheus 65534,
  Grafana 472); no `.env` holds them, and the folder is gitignored.
- **Grafana** and **Prometheus** ask for a login (Prometheus' one user is `prometheus`, its password in `secrets/`);
  Grafana's sign-up and anonymous access are off; the admin password comes from `.env` on the
  first start. Give each person their own Grafana user (Viewer by default) instead of sharing `admin`.
- Published ports are on `127.0.0.1` only; images are pinned by digest; every container runs with
  `no-new-privileges`, with no Linux capability at all (`cap_drop: [ALL]`) and a read-only root filesystem (tmpfs:
  Grafana's `/tmp`, the proxy's `/run` and `/tmp`); data lives only in the named volumes. The socket proxy is the one
  container that runs as root: it opens the socket (`root:docker` 660) as its owner, so it needs no capability, and
  with every one dropped root there can't override a file's permissions (a file that is readable by everyone stays
  readable), change owners or bind below 1024. On rootless Docker or a socket another user owns, check the proxy
  still reaches it.

## Backup

The volumes (`prometheus_data`, `loki_data`, `grafana_data`) are not backed up: metrics and logs are history that
is rebuilt by running, and the dashboard, data sources and rules are in this folder. Losing a host loses its
history, not its setup.
