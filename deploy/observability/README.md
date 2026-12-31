# Observability stack (decision 0038 items 3, 4 and 5)

One stack per host, shared by every service on it: **Prometheus** (metrics, 15 s scrape, 90 days, the alert rules),
**Alertmanager** (sends the firing alerts to Telegram, and the Watchdog's pings to healthchecks.io), **Loki** (every
container's log, 90 days), **Alloy** (reads the logs through a read-only **docker-socket-proxy**), **node-exporter**
(the host's disk, memory, CPU and the backup's last good run), **postgres-exporter** (the shared Postgres), **Grafana**
(the *Service overview* and *Host overview* dashboards and the alert rules). Every port is on `127.0.0.1`; nothing here
is public.

```
service containers ──/metrics (internal_network)──► Prometheus ──► Grafana ◄── you (SSH tunnel)
        │ stdout                                         ▲  │ alerts  │
        ▼                                                │  ▼         ▼
  Docker ◄── docker-socket-proxy (GET only) ◄── Alloy ──►│ Alertmanager ──► Telegram
                                                    └──► Loki ────────┘     └── Watchdog ──► healthchecks.io
  host /  ──► node-exporter ◄── backup.sh's textfile          ▲
  local_postgres ◄── postgres-exporter (role monitor) ────────┘ (both scraped by Prometheus)
```

## Files

| Path | What |
| --- | --- |
| `docker-compose.yml` | the eight containers, images pinned by tag + digest |
| `.env.example` | copy to `.env`: the host's name, Grafana's admin password, the three host ports, retention, the exporters' settings, the limits |
| `secrets.sh` | makes `secrets/` once per host: Prometheus' password and its bcrypt hash (gitignored) |
| `postgres_monitor.sh` | sets up the shared Postgres' role `monitor` (`pg_monitor`) and its password in `secrets/`; safe to repeat |
| `exporters_test.sh` | `make obs_check`'s end-to-end check of that role and both exporters |
| `login_test.sh` | `make obs_check`'s end-to-end check of that login |
| `socket-proxy/haproxy.cfg.template` | the socket proxy's allow list: only the five Docker API reads Alloy makes |
| `socket_proxy_test.sh` | `make obs_check`'s end-to-end check of that list, Alloy → Loki through it included |
| `prometheus/prometheus.yml` | scrape jobs: `app` (from `targets/`), the stack itself; where alerts go (Alertmanager) |
| `prometheus/targets/<service>.yml` | one file per service: its containers' `name:METRICS_PORT` and its `service` label |
| `prometheus/rules/app.yml` | the example alert rules over the services |
| `prometheus/rules/host.yml` | the host's, its Postgres', the backup's, and the Watchdog |
| `prometheus/tests/<rules>_test.yml` | their behaviour tests (`promtool test rules`) |
| `alertmanager/alertmanager.yml` | groups the firing alerts and sends them to Telegram (token and chat id from `secrets/`) |
| `alertmanager/templates/telegram.tmpl` | the Telegram message: state, rule, service, each alert's summary and description |
| `alert_delivery_test.sh` | `make obs_check`'s end-to-end check: an alert sent to Alertmanager reaches a stub of Telegram |
| `loki/loki.yml` | single-process Loki on the `loki_data` volume, 90 days |
| `alloy/config.alloy` | container discovery → labels → level from JSON → Loki |
| `grafana/provisioning/` | the two data sources (uids `prometheus`, `loki`) and the dashboard folder |
| `grafana/dashboards/service-overview.json` | one service's dashboard |
| `grafana/dashboards/host-overview.json` | the host's: disk, memory, CPU, Postgres, the backup's age |

## First start on a host

1. The services' shared network exists (their own compose files say `docker network create internal_network`).
2. `cp .env.example .env`, set `HOST_LABEL` (this host's name on every alert, e.g. `prod-1`) and
   `GRAFANA_ADMIN_PASSWORD` (16+ random characters, kept in the team's password manager). Grafana reads the password
   on its **first** start only; later changes are made in Grafana. `POSTGRES_EXPORTER_ADDRESS` is the shared
   Postgres' container and port (`local_postgres:5432`).
3. `./secrets.sh` (as the user that runs compose; needs Docker): makes `secrets/prometheus_password` and
   `secrets/prometheus_web.yml` (folder `700`). Copy the password into the team's password manager (`cat
   secrets/prometheus_password`): it is the login to Prometheus' own UI (user `prometheus`). Run it **before** the
   first `docker compose up`: compose started without the files makes empty folders in their place and Prometheus
   refuses to start; then `docker compose down`,
   `sudo rmdir secrets/prometheus_password secrets/prometheus_web.yml secrets` (Docker made those empty folders as
   root; `rmdir` removes nothing that isn't empty), `./secrets.sh`.
4. The Telegram bot token and chat id for the alerts (*Alerts* below), written into `secrets/` by hand, typed at a
   prompt so neither lands in the shell history:
   `read -rsp 'bot token: ' t && printf '%s' "$t" > secrets/telegram_bot_token && unset t`, the same for
   `secrets/telegram_chat_id`, then `chmod 644 secrets/telegram_*` (Alertmanager runs as 65534; the folder's `700`
   keeps them from the host's users). Before the first `docker compose up`, like step 3: started without them,
   Docker makes empty folders in their place and Alertmanager **starts but sends nothing** (it reads the files only
   when it sends; every alert fails with `Notify attempt failed`) — the test alert of step 10 shows it. Then `docker
   compose down`, `sudo rmdir secrets/telegram_bot_token secrets/telegram_chat_id`, write the files, `up -d`.
5. The dead-man's switch's ping URL in `secrets/healthchecks_ping_url` (*Dead-man's switch* below), written the same
   way as step 4, `chmod 644`. Without it Alertmanager starts and logs a failed ping every minute.
6. `./postgres_monitor.sh local_postgres` (the shared Postgres' container; needs Docker): makes
   `secrets/postgres_monitor_password` and the role `monitor` (*Host and Postgres* below). Again after the instance
   was rebuilt from nothing; safe to repeat.
7. The backup's metric folder: deploy/backup's `BACKUP_METRICS_DIR` and this `.env`'s `NODE_EXPORTER_TEXTFILE_DIR`
   are the same path (`/var/lib/node_exporter/textfile` both by default). Until the first good backup, `BackupTooOld`
   fires (no metric at all is the same as an old one).
8. Each service on the host has its targets file (next section).
9. The host has room for the stack's limits (*Resource limits* below): about 3.3 GB of memory and 4 CPUs at most,
   next to the services' own limits, Postgres, Redis and nginx; change them in `.env` before the first start if not.
10. `docker compose up -d`, then check:
   - `docker compose ps`: eight containers up; `docker stats --no-stream` shows each one's memory limit;
   - Prometheus targets (tunnel below, `http://localhost:9090/targets`, user `prometheus`): every `app` target of a
     running service `UP`, and `prometheus`, `loki`, `alloy`, `alertmanager`, `node`, `postgres` `UP`; the query
     `pg_up` is `1`;
   - the healthchecks.io check turns green within two minutes (the Watchdog's first ping);
   - `http://localhost:9090/status` (the same login): *Alertmanagers* lists `http://alertmanager:9093/…` as active;
   - one test alert reaches the chat: `docker exec observability_alertmanager amtool
     --alertmanager.url=http://localhost:9093 alert add DeliveryTest service=check host=<HOST_LABEL>
     --annotation=summary="delivery test"` → a `FIRING (1)` message ending `@ <HOST_LABEL>` within a minute; the
     same command with `--end=$(date -u -d '-1 min' +%Y-%m-%dT%H:%M:%SZ)` added resolves it (keep the annotation: an
     update replaces them) → `RESOLVED` up to 5 min later (`group_interval`);
   - `curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:9090/-/ready` on the host → `401` (no login, no
     answer);
   - Grafana (`http://localhost:3000`, `admin`): *Services → Service overview* shows the service, its logs panel
     shows lines.

On the first start Alloy reads each container's whole log: Loki refuses lines older than 7 days
(`reject_old_samples`), so Alloy logs `final error sending batch … timestamp too old` once per old container. That
is expected; newer lines are kept.

Reaching it from a laptop: `ssh -L 3000:127.0.0.1:3000 -L 9090:127.0.0.1:9090 -L 9094:127.0.0.1:9094 <host>`. Never publish these ports
on another interface or put them behind the public nginx: Prometheus' login is basic auth over plain HTTP, the
metrics say how the services are doing to anyone who reads them, and Alertmanager has no login at all.

Changing Prometheus' password: `rm secrets/prometheus_password secrets/prometheus_web.yml`, `./secrets.sh`, then
`docker compose up -d --force-recreate prometheus grafana` (Grafana reads the password when it starts).

## Adding a service

Copy `prometheus/targets/go_boilerplate_vs.yml` to `prometheus/targets/<service>.yml`: its container names with the
container port of `METRICS_ADDRESS` (`:9091`), and `service: <service>`. With `DEPLOY_STRATEGY=bluegreen` list both
slots (the stopped one is down; `AppDown` fires only when none is up). Prometheus picks the file up within a
minute, no restart. The service's containers must be on `internal_network` (the boilerplate's compose file puts
them there). Its logs need nothing: Alloy follows every container.

## Host and Postgres

- **node-exporter** reads the host through `/` mounted read-only at `/host` (`--path.rootfs`), as its image's `nobody`
  with no capability: it sees what any user of the host can, no root-only file. Only the collectors the dashboard and
  the rules read (CPU, disks, file systems, load, memory, pressure, `vmstat`, the textfile folder); nothing about the
  network (it would be its own container's). No published port.
- **The backup's metric**: each good run of deploy/backup writes `postgres_backup.prom` (its end time and database
  count) into `NODE_EXPORTER_TEXTFILE_DIR`; the *Host overview* shows its age and `BackupTooOld` fires at 26 h.
- **postgres-exporter** signs in to the shared Postgres' `postgres` database as **`monitor`**: member of `pg_monitor`
  only (the statistics and settings of every database, never a row of a table, not the password hashes), no other
  attribute, at most 3 connections, read-only sessions with a 10 s statement timeout. `postgres_monitor.sh` makes it,
  and on a rerun sets all of that again (a membership or attribute given by hand is taken back) with the same password.
  The password file is read by the exporter (`--datasource.pass-file`), never the environment. Changing it: `rm
  secrets/postgres_monitor_password`, `./postgres_monitor.sh local_postgres`, `docker compose up -d --force-recreate
  postgres-exporter`. It is the instance's role, not a service's: a service's `scripts/postgres/roles.sh` never grants
  it that service's database.
- A Postgres moved to another container or host: `POSTGRES_EXPORTER_ADDRESS`, then `docker compose up -d`.

## What is collected

- **Metrics**: every series a service serves (decision 0038 item 1 and 2: HTTP per route template, DB pool, Go
  runtime, rate limits, background workers, auth counters), with `job="app"`, `service` and `instance`; the host's
  (`job="node"`) and the shared Postgres' (`job="postgres"`, item 5).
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
`AppSlowRequests`, `DBPoolExhausted`, `ActivityLogRowsDropped`, `BackgroundJobsRefused`, `CleanupFailed`, `SecurityAlertCheckFailing`,
`OpsAlertsNotDelivered`, `RefreshTokenReuse`, `LoginFailuresHigh`. `prometheus/rules/host.yml` the host's (decision
0038 item 5): `HostDiskAlmostFull` (> 85 %), `HostMemoryLow` (< 10 % available), `HostOutOfMemoryKills`,
`ExporterDown`, `PostgresDown`, `PostgresConnectionsNearLimit` (> 80 % of `max_connections`), `BackupTooOld` (26 h),
and the `Watchdog`. Every alert carries `host` (`HOST_LABEL`). Prometheus evaluates them and shows them at
`http://localhost:9090/alerts` (through the tunnel) and sends the firing ones to the stack's **Alertmanager**,
which sends them to **Telegram** (decision 0038 item 4):

- **One message per rule and service** (`group_by: [alertname, service]`): five replicas of a service failing at
  once send one message. A group can hold several alerts (`DBPoolExhausted` per instance, `ActivityLogRowsDropped`
  per reason, `SecurityAlertCheckFailing` per rule): when part of it clears, the update lists what still fires and,
  under `Resolved (n):`, what cleared. The first waits 30 s for the rest of its group, updates come at most every 5 min, a
  still-firing alert is repeated every 4 h, and a resolved one sends `RESOLVED` (`send_resolved`).
- **The message** (`alertmanager/templates/telegram.tmpl`, plain text, no markup to break): `FIRING (n):
  <rule> — <service> @ <host>` (a host alert has no service), then each alert's summary and description. Labels and annotations only: no user data
  (a label never holds one, see logging.md *Metrics*).
- **The bot and the chat:** a bot from @BotFather (`/newbot`, its token), added to the team's alert group; the chat
  id is the group's numeric id (negative for a group: send a message in it, then
  `curl -s -K- <<< "url = https://api.telegram.org/bot$t/getUpdates"` after `read -rs t` shows `chat.id`; never
  the URL with the token in a browser or on a command line). The same bot and chat as the services'
  `TELEGRAM_BOT_TOKEN` / `TELEGRAM_CHAT_ID` (decision 0011) are fine: one place to look. Both files are in
  `secrets/` (step 4 of *First start*), never in `.env` or this folder's tracked files; changing one is
  `docker compose restart alertmanager`.
- **Silencing** a known alert (maintenance): Alertmanager's UI through the tunnel (`http://localhost:9094`, *New
  Silence*), with an end time and a comment. It has no login: only someone with SSH to the host reaches it.
- **When the delivery itself breaks** (a revoked token, the bot removed from the group): Alertmanager logs
  `Notify for alerts failed` and keeps retrying; its own metrics (`alertmanager_notifications_failed_total`, the
  `alertmanager` scrape job) show it. That alert can't go through the broken channel; the services' own Telegram
  alerts (0011) are a separate path.

Changing a rule: edit it, add or adjust its case in `prometheus/tests/<rules>_test.yml` (each rule has one that fires
and one that stays quiet), `make obs_check`, then `docker compose restart prometheus` on the host.

## Dead-man's switch

Every alert above goes through Prometheus and Alertmanager on this host: if either stops, the host dies or a broken
rule file stops the evaluation, nothing is sent, and silence looks like all is well. So the rule `Watchdog` always
fires, and Alertmanager sends it **only** to a webhook, the ping URL of a check on **healthchecks.io**, every 60–90 s;
when the pings stop, healthchecks.io alerts through its own channel, off this host.

- On healthchecks.io: one check per host (named like `HOST_LABEL`), **period 2 minutes, grace 3 minutes** (a ping
  comes every 60–90 s), its integrations the team's (its own Telegram integration or email: not this host's bot). Its
  ping URL (`https://hc-ping.com/<uuid>`) goes into `secrets/healthchecks_ping_url` (step 5 of *First start*), never
  a tracked file or `.env`: whoever has it can ping the check and hide a dead host. Changing it: write the file,
  `docker compose restart alertmanager`.
- Checking it: the check's *Last ping* moves every minute or so; `docker compose stop alertmanager` → healthchecks.io
  alerts within about 5 minutes; start it again.
- A failed ping (healthchecks.io unreachable) is logged as `Notify attempt failed … receiver=deadman` with its URL
  redacted; the check then alerts by itself.

## Checks

- `make obs_check` (also part of `make ci` through `ci_config`): promtool checks the config and runs the rules'
  tests, Loki verifies its config, Alloy validates and format-checks its config, compose parses the file, every
  image is pinned by digest with the same pin as the Makefile's, and `login_test.sh` runs Prometheus and Grafana on a
  throwaway network with a throwaway `secrets/`: no login and a wrong password get `401`, the right one `200`,
  Prometheus scrapes itself with the password file, Grafana's Prometheus data source is healthy, and a second
  `secrets.sh` is refused without touching the files; `socket_proxy_test.sh` runs the proxy over the real Docker
  socket: Alloy's five requests pass, a container's files (`/archive`, `/export`), its stdin (`/attach/ws`), every
  other section and every write get `403` (also encoded or with `/../`), and Alloy gets a container's line into Loki
  through it; `alert_delivery_test.sh` runs Alertmanager with this folder's config (only Telegram's address and the
  group timers changed) next to a stub of Telegram's Bot API: a firing alert becomes one `sendMessage` to the bot
  of the token file, for the chat of the chat id file, as plain text with the rule, the service, the summary and
  the description, resolving it sends `RESOLVED`, a group of two of which one clears says which (`Resolved (1):`),
  and a send to an unreachable Telegram is logged without the token, the message names the host, the Watchdog pings a
  stub of healthchecks.io again 60–90 s later and never reaches Telegram, and a failed ping is logged without its
  URL; `exporters_test.sh` runs `postgres_monitor.sh` on a throwaway Postgres (the role's attributes and membership,
  a rerun that keeps the password and takes back a hand grant, nothing it may not read or write, no password in the
  server's or the exporter's log), the postgres-exporter with the password file (`pg_up 1`, and `0` with a wrong one)
  and the node exporter with the compose file's command and a textfile like backup.sh's, and checks every metric
  `host.yml` and the host dashboard read is served; `amtool check-config` checks the config and template. All
  of them run the images as compose does (read-only, no capability, `no-new-privileges`, Alloy as
  473) and fail on a container that logged a write to its read-only filesystem, or a Grafana plugin that didn't
  start.
- `go test ./internal/platform/metrics/`: the service dashboard and `app.yml` read only metrics a service serves, every
  metric the code declares has a panel, every rule of every rule file has a test that `make obs_check` runs, every container has a memory limit with no swap, a
  CPU and a process limit whose defaults are the ones `.env.example` writes out, and every container in the compose file drops every
  capability, has a read-only root filesystem and `no-new-privileges`, adds no capability back, isn't privileged
  (plus Grafana's and the proxy's tmpfs, Alloy's user, and Alertmanager's volume, secrets, `127.0.0.1` port, its one
  network and single instance; the node exporter's read-only `/host`, no port, no host network or PID namespace; the
  postgres-exporter's password file and no password in its environment; `HOST_LABEL`).

## Resource limits

Every container has a memory limit with no swap (`mem_limit` = `memswap_limit`), a CPU limit and a process limit
(`pids_limit`), so a Prometheus or Loki that grows with many series or a wide query can't take the memory the
services on the same host need (decision 0038 item 3, amended 2026-12-31; the services' own limits are 0022 item 13).
The defaults (memory and CPUs overridable in `.env`, the process limit fixed in `docker-compose.yml`):

| Container | `.env` keys | Memory | CPUs | Processes |
|---|---|---|---|---|
| Prometheus | `PROMETHEUS_MEMORY_LIMIT`, `PROMETHEUS_CPUS` | 1g | 1.0 | 256 |
| Loki | `LOKI_MEMORY_LIMIT`, `LOKI_CPUS` | 1g | 1.0 | 256 |
| Grafana | `GRAFANA_MEMORY_LIMIT`, `GRAFANA_CPUS` | 512m | 0.5 | 256 |
| Alloy | `ALLOY_MEMORY_LIMIT`, `ALLOY_CPUS` | 512m | 0.5 | 256 |
| Alertmanager | `ALERTMANAGER_MEMORY_LIMIT`, `ALERTMANAGER_CPUS` | 128m | 0.25 | 64 |
| docker-socket-proxy | `SOCKET_PROXY_MEMORY_LIMIT`, `SOCKET_PROXY_CPUS` | 64m | 0.25 | 64 |
| node-exporter | `NODE_EXPORTER_MEMORY_LIMIT`, `NODE_EXPORTER_CPUS` | 64m | 0.25 | 64 |
| postgres-exporter | `POSTGRES_EXPORTER_MEMORY_LIMIT`, `POSTGRES_EXPORTER_CPUS` | 64m | 0.25 | 64 |

About 3.3 GB and 4 CPUs at most; idle on a laptop the first six used about 400 MB together (Grafana ~190 MB the
most). A container that reaches its memory limit is killed and started again (`restart: unless-stopped`; `docker
inspect -f '{{.State.OOMKilled}}' <container>` says so): raise its limit in `.env`, then `docker compose up -d`
(recreates only the changed one). Prometheus keeps its Go heap under 90% of its limit by itself (`--auto-gomemlimit`,
on by default; its log says `GOMEMLIMIT is updated` at start). Prometheus' memory grows with the number of series
(services × routes × statuses), Loki's with the log volume and the width of a query: watch them in `docker stats`
after adding services.

## Upgrading an image

Pick the new release, `docker pull <image>:<tag>`, take its digest (`docker image inspect -f '{{index .RepoDigests
0}}'`), put tag + digest in `docker-compose.yml` **and** in the Makefile's `OBS_*_IMAGE` (Prometheus, Loki, Alloy,
Grafana, the socket proxy, Alertmanager, the two exporters; htpasswd's image is pinned in `secrets.sh`; the Postgres of
`exporters_test.sh` is the test Postgres' pin, bumped with it),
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
- **`secrets/`** holds the password in clear (Grafana and Prometheus' own scrape need it) and its hash, and the
  Telegram bot token and chat id: the folder is `700`, the files `644` because they are mounted into containers that
  run as other users (Prometheus and Alertmanager 65534, Grafana 472); no `.env` holds them, and the folder is
  gitignored. Anyone with the bot token can post as the bot (and read what it receives): treat it like a password.
- **The postgres-exporter** sits on `internal_network` (where Postgres is) and its port 9187 has no login: a
  container there can read the instance's statistics (database and role names, connection counts, sizes), never a
  row. The role behind it can't read a table or the password hashes (`pg_monitor` only, read-only sessions).
- **The node exporter** has the host's `/` mounted read-only, as `nobody` with no capability: whatever any user of the
  host could read, nothing more. It is on the `observability` network only, with no published port.
- **`secrets/healthchecks_ping_url`** keeps the dead-man's switch honest: with it anyone can keep the check green.
- **Alertmanager** has no login: its UI and API (silence or fake an alert) are on `127.0.0.1` and on the
  `observability` network only (Prometheus, Grafana, Loki, Alloy, the node exporter), not on `internal_network`, so a
  service container can't reach it. It only talks out to `api.telegram.org` and the healthchecks.io ping URL over
  HTTPS.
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

The volumes (`prometheus_data`, `alertmanager_data`, `loki_data`, `grafana_data`) are not backed up: metrics and logs are history that
is rebuilt by running, and the dashboard, data sources and rules are in this folder. Losing a host loses its
history, not its setup.
