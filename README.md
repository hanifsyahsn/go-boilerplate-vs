# go_boilerplate_vs

A Go 1.26 HTTP API boilerplate organised as **vertical slices**: every endpoint is a self-contained package
(route → handler → service → store → sqlc queries → tests). Gin, Postgres (sqlc + golang-migrate), ES256 JWT
auth, a **JSON:API 1.1** API (request and response documents, content negotiation, include / sparse
fieldsets / sort / pagination / filter), gomock + testcontainers tests.

It ships with a working example: auth (register, a two-step login with an emailed code, refresh, logout, forgot /
change password, email verification, signed-in devices), `GET /api/me`, a `notes` CRUD domain and an admin user
directory — copy a slice to start a new one. Every endpoint is listed under [Endpoints](#endpoints); the full
contract is [`docs/API.md`](docs/API.md).

## Quick start

```sh
make env                                   # .env + .env.db from .env.example (never overwrites)
make ec_private && make ec_public          # JWT signing keys (gitignored)
docker network create go_boilerplate_vs_network && docker network create internal_network  # once per host
docker exec local_postgres createdb -U postgres go_boilerplate_vs_db   # this service's database (DB_ROLE_DATABASE)
make db_roles                              # its migrator / service / readonly roles (decisions 0025, 0032)
make migrate_up                            # as the migrator (DB_MIGRATE_SOURCE)
make run                                   # http://localhost:8080
```

Postgres is one container shared by every service on the machine, not part of this repo's compose (decision 0032).
If you don't have it yet, start it once (the image the tests use; `<password>` is the superuser's, kept outside
every service's files):

```sh
docker run -d --name local_postgres --restart unless-stopped --network internal_network \
  -e POSTGRES_PASSWORD=<password> -p 127.0.0.1:5432:5432 \
  -v local_postgres_data:/var/lib/postgresql/data postgres:17.9-trixie@sha256:2a0d0fe14825b0939f78a8cad5cd4e6aa68bf94d0e5dd96e24b6d23af4315545 -c max_connections=200
```

`max_connections` (Postgres' default is 100, 3 of them reserved) must cover every service on the instance: at least
the number of services × each one's `DB_SERVICE_CONNECTION_LIMIT` (30) + about 20 for the migrators, the read-only
logins and the superuser — 200 covers six services. To check it, and where it comes from:
`docker exec local_postgres psql -U postgres -c "SELECT setting, source FROM pg_settings WHERE name =
'max_connections'"`. To raise it (every service on the instance loses its connections for a moment):
- source `command line` (started with `-c`, as above): the `-c` value always wins over `ALTER SYSTEM`, so recreate
  the container with the higher `-c` — `docker stop local_postgres && docker rm local_postgres`, then the same
  `docker run` with the new value (the data stays in the `local_postgres_data` volume);
- source `default` or `configuration file` (started without `-c`): `docker exec local_postgres psql -U postgres -c
  'ALTER SYSTEM SET max_connections = <needed>'`, then `docker restart local_postgres`.

Check again afterwards: the setting must be the new value.

Another port: change it in `DB_SOURCE` (`.env`) and `DB_MIGRATE_SOURCE` (`.env.db`). Another container name:
`make db_roles DB_CONTAINER=<name>`.

Tooling on PATH: `go`, `sqlc`, `migrate` (golang-migrate CLI), `openssl`,
`staticcheck` + `golangci-lint` (`make lint_install`), and Docker (for Postgres and the integration tests).
Mocks come from `go tool mockgen` (go.uber.org/mock, pinned in `go.mod`; `make mock SOURCE=… DESTINATION=… PKG_NAME=…`),
so no `mockgen` needs installing.

**After coding, always run `make check`** — gofmt, go vet, staticcheck + golangci-lint, then the full test suite.
It must pass before you commit or open a PR (`make fmt` fixes formatting; `make check_short` skips the
integration tests while iterating).

**Work in pieces.** One piece is one endpoint, one small feature or one complete bug fix, with its tests, in its
own commit. It's ready for review when `make check` passes, `docs/API.md` reflects any API change, every agreed
behaviour has a test that asserts the outcome, and the new code is fully covered (`make test_coverage`). Review
fixes only bugs in normal use, security holes and API-contract breaks; the rest goes to the backlog. One review
round per piece (decision 0016).

```sh
make check               # gofmt + go vet + lint + go test ./...
make lint                # staticcheck + golangci-lint only
make test_race           # race detector, in Docker (after a change that touches concurrency)
go test ./... -short     # unit tests only, no Docker
go test ./...            # + integration tests (testcontainers starts Postgres)
make sqlc                # regenerate */sqlc after editing query/*.sql or a migration
```

## Build & deploy

```sh
docker network create go_boilerplate_vs_network   # once per host: the service's own network
docker network create internal_network            # once per host: shared with the reverse proxy / other services
./build.sh     # docker compose build → go_boilerplate_vs_api:$(cat VERSION), prunes this project's dangling images
./deploy.sh    # DEPLOY_STRATEGY=recreate (default): stop the running container (SIGTERM, 55 s, then SIGKILL),
               # `docker compose up -d app`, then wait until 127.0.0.1:$LOCAL_ADDRESS/healthz reports VERSION (exit 1
               # with its logs if it never does); bluegreen: see below. The app restarts on its own after a crash or
               # a reboot, never after a stop (decision 0022 items 11, 12)
./deploy.sh rollback   # bluegreen only: back to the slot that ran before
```

### Blue-green deploy (optional, decision 0035)

For a service that can't take the few seconds a stop-start deploy has no app behind nginx (a public one, or one other
apps sign in through). With `DEPLOY_STRATEGY=bluegreen`, `./deploy.sh` starts the idle slot (`app_blue` on
`LOCAL_ADDRESS_BLUE` / `app_green` on `LOCAL_ADDRESS_GREEN`, compose profile `bluegreen`), waits for its `/healthz`
to report the new version on that port, rewrites nginx's upstream file (`NGINX_UPSTREAM_FILE`, one line
`server 127.0.0.1:<port>;`), runs `nginx -t` and reloads, waits `DEPLOY_DRAIN_SECONDS` (35) for the old slot's last
requests, then stops it — stopped, not removed, so `./deploy.sh rollback` goes back to it. Any failed step leaves the
live slot serving and removes the new one (it never served, so it is never a rollback). nginx is reloaded with `sudo`: the password is asked once at the start at a terminal; a CI runner
needs a sudoers line for `nginx -t` and `nginx -s reload` (the script prints it). The site file includes the
upstream file:

```nginx
upstream go_boilerplate_vs_api {
    include /etc/nginx/upstreams/go_boilerplate_vs_api.conf;   # written by deploy.sh
}
# in the server block:
location / {
    proxy_pass http://go_boilerplate_vs_api;
}
```

It asks for `DB_SERVICE_CONNECTION_LIMIT=50` (two pools during the drain) and migrations the release before still
runs on (drop or rename a column only a release after the code stopped using it). Setup on a server: decision 0035,
*Adopting it*.

Bump `VERSION` before building. Two variables: `APP_VERSION` is baked into the binary (`-ldflags -X main.Version`,
shown by `GET /healthz`; `dev` when the image wasn't built by `build.sh`), `VERSION` is only the image tag (a dev
server may use `latest`). On the host running the app in compose, `DB_SOURCE` in `.env` points at the shared
Postgres container's name on `internal_network` (`local_postgres` locally, decision 0032) and `REDIS_URL` at `redis`
(see `.env.example`). Every container logs to `json-file`, 50 MB × 15 files. Run the migrations
(`make migrate_up`) before deploying a release that adds one. Before building a production release, CI on that
commit must be green (`make ci`, decision 0037; it runs `make sec`, which decision 0002 also wants weekly and after a
dependency or toolchain bump); besides the Go code it scans the OS packages of the image (trivy, run from a pinned
Docker image). The runtime image is pinned to an exact Alpine release (decision 0022 item 9), bumped on purpose.

Every published port (Redis, the app, the shared Postgres) binds `127.0.0.1` only (decision 0022 item 8): only the reverse
proxy is public, nginx on the host proxies to `127.0.0.1:${LOCAL_ADDRESS}`, and people reach the database through an
SSH tunnel. Behind it, set `TRUSTED_PROXIES` to the Docker gateway address the proxy's requests arrive from (the
`client_ip` in the access log; that address only, not its network's subnet), or every client shares one IP. Outside
`ENVIRONMENT=development` the API doesn't start without it (`none` when clients connect directly, no proxy in front),
nor with `COOKIE_SECURE=false` (decision 0021, amended 2026-12-31).

### Rotating the JWT keys (decision 0044)

Every token names its signing key (`kid`); a key listed in `EC_PUBLIC_KEY_PATHS_PREVIOUS` still verifies the tokens
it signed. **When:** once a year, at once when someone with access to the private key leaves, at once on a suspected
leak. From the app folder on the server (keys owned by uid 10001, see CLAUDE.md *Gotchas*):

```sh
K=internal/platform/config
# 1. planned rotation only (yearly, a departure): keep the old public key — skip on a leak
OLD=$K/previous-keys/ec-public-$(date +%Y%m%d).pem
sudo mkdir -p $K/previous-keys && sudo chmod 755 $K/previous-keys && sudo cp $K/ec-public.pem $OLD
sudo chown 10001:10001 $OLD && sudo chmod 444 $OLD
# 2. the old pair kept root-only for a rollback, then the new pair (openssl can't overwrite the read-only files)
# (bak-*.pem: gitignored by *.pem, kept out of the build context by **/*.pem, not matched by the ec-*.pem below)
sudo cp $K/ec-private.pem $K/bak-ec-private-$(date +%Y%m%d).pem && sudo cp $K/ec-public.pem $K/bak-ec-public-$(date +%Y%m%d).pem
sudo chown 0:0 $K/bak-ec-*.pem && sudo chmod 400 $K/bak-ec-*.pem
sudo rm -f $K/ec-private.pem $K/ec-public.pem
(umask 077 && make ec_private) && make ec_public   # the private key is never readable by others, even briefly
sudo chown 10001:10001 $K/ec-*.pem
sudo chmod 400 $K/ec-private.pem && sudo chmod 444 $K/ec-public.pem
# 3. .env (planned only): EC_PUBLIC_KEY_PATHS_PREVIOUS=./internal/platform/config/previous-keys/ec-public-<date>.pem
./deploy.sh
docker logs <app> 2>&1 | grep '"jwt keys"'   # signing_kid = the new key, previous_kids = the old one (planned)
```

- **The deploy failed:** put the `bak-ec-*-<date>.pem` pair back under its own names (`sudo mv`, owner 10001, `400` / `444`), empty
  `EC_PUBLIC_KEY_PATHS_PREVIOUS`, deploy again. Once the new key serves (a login and a refresh work), `sudo rm` the
  `bak-ec-*.pem` files: an old private key left on the host is a key that can still leak.
- **Planned:** nobody is signed out; every refresh re-signs with the new key. After `REFRESH_TOKEN_DURATION` (168h)
  no live token is the old key's: empty `EC_PUBLIC_KEY_PATHS_PREVIOUS`, deploy, `sudo rm` the old file.
- **Leak:** no previous key, so every token of the leaked key stops at once — everyone signs in again, on purpose.
- **The first rotation after the release that brought `kid`s** ends the tokens issued before it (they have no `kid`,
  and are checked against the current key only): wait `REFRESH_TOKEN_DURATION` after that release when you can.
- **A rollback past a rotation:** an older container (`./deploy.sh rollback`'s stopped slot, an earlier image) keeps
  the `.env` it was created with — no `EC_PUBLIC_KEY_PATHS_PREVIOUS` — but mounts the key files as they are on disk
  now, so it signs with the **new** key and no longer verifies the old one: the sessions from before the rotation are
  signed out. To roll back the key too, put the `bak-ec-*.pem` pair back first (*The deploy failed*).

### CI (decision 0037)

Every push runs `make ci`, the same on a laptop, on GitHub Actions (`.github/workflows/ci.yml`) and on Jenkins
(`Jenkinsfile`): `make check` (gofmt, vet, lint, full tests), `make test_race`, `make ci_sec` (the five scans of
`make sec`), `make ci_image` (the release image builds and runs as `10001:10001`) and `make ci_config` (actionlint on
the workflows, shellcheck on every `*.sh`, the observability checks). Every step runs even when one fails; the run fails at the end if any did. Both pipelines also run
weekly on `master` (govulncheck and trivy read live databases). A CI machine installs the pinned tools with
`make ci_tools` (Go, Docker, `pipx`, git, make and curl must be there). Never run `make ci` on a server that runs the
app: it exports `.env` to the tools.

A red build blocks the merge: on GitHub, a branch protection rule (or ruleset) on `master` requiring the five `CI`
jobs; on a self-hosted Git server, its branch protection if it can require a commit status, otherwise only merge
after Jenkins is green. Jenkins: an agent with one executor (two full suites at once run it out of memory), a multibranch pipeline job on
this repository (built on a push webhook), Secret text credentials `telegram-bot-token` and `telegram-chat-id` for the failure message.

### Database roles

Postgres is one instance shared by the services of a host (decision 0032): each service has its own database and
three roles of its own. Four roles matter here (decision 0025), set up by `scripts/postgres/roles.sh`: the
instance's superuser (`postgres`, setup and emergencies only), `<prefix>_migrator` (owns the schema, runs `make migrate_*` through `DB_MIGRATE_SOURCE`),
`<prefix>_service` (the app's `DB_SOURCE`: rows only, no `DROP` / `ALTER` / `TRUNCATE`) and `<prefix>_readonly`
(people's SQL client: `SELECT` only). Their settings and passwords live in `.env.db`, which only `make` reads,
never the app. `make db_roles` (on a server `make db_roles DB_CONTAINER=<shared container>`) runs the script on
`DB_ROLE_DATABASE`: only the three roles may connect to it, each with a connection limit
(`DB_*_CONNECTION_LIMIT`), and what the superuser owns there moves to the migrator. The service and read-only roles
get a statement timeout and an idle-in-transaction timeout there (`DB_SERVICE_*_TIMEOUT` 20s / 30s,
`DB_READONLY_*_TIMEOUT` 5min / 5min): a slow query is cancelled, a transaction left open is ended with its locks; a
handler that needs longer raises its own with `SET LOCAL statement_timeout` in its transaction. It is safe to repeat:
it also rotates a changed password and takes back a privilege or a setting given by hand. Outside `development` the
app refuses to start when `DB_SOURCE` connects as a superuser, a table owner or a role with `BYPASSRLS`, or without
those timeouts.

Row level security is not on (decision 0026): row access is checked in Go and proven by the no-access tests. The
decision says when a service should add it and how (`.claude/rules/slice-patterns.md` §10).

### Logging

Logs go to stdout through `log/slog`: `LOG_FORMAT=text` (default) for development, **`LOG_FORMAT=json` in
production** so a log aggregator can filter by field (`status`, `user_id`, …); `LOG_LEVEL` is `debug` / `info`
(default) / `warn` / `error`. Every request gets one `request` access-log record, and every line it writes
carries a `request_id` — the same value as the `X-Request-ID` response header, so `grep 3f2a9c1e` finds a whole
request — and, once the caller is authenticated, their `user_id`, so `grep user_id=42` finds everything one user
did.

The `request` record also has `method`, `path`, `status`, `latency_ms`, `client_ip` and `bytes`. A request the client abandoned (closed tab, navigated away) is logged at **warn**
with `cancelled=true` — and its error as `request cancelled` — instead of as a server error; a 5xx is `error`,
everything else `info`. A client error (4xx) logs its cause as `request rejected` (warn), a real failure as
`request failed` (error).

Behind nginx, forward nginx's own id so the proxy and app logs share it (the app keeps a well-formed incoming
`X-Request-ID`), and expose the header to a cross-origin frontend:

```nginx
location /api/ {
    proxy_set_header X-Request-ID $request_id;
    add_header Access-Control-Expose-Headers X-Request-ID always;   # only for a cross-origin client
    proxy_pass http://app:8080;
}
```

### Metrics (decision 0038)

With `METRICS_ADDRESS=:9091` the app serves `GET /metrics` (Prometheus text format) on a listener of its own,
which compose publishes on `127.0.0.1:${LOCAL_METRICS_ADDRESS}` only — never through nginx, it has no auth.
`curl -s 127.0.0.1:9091/metrics | grep ^http_requests_total` on the host shows the counts. It carries requests per
route template and status, their latency, requests in flight, the Go runtime, the process, the DB pool
(`go_sql_*`), rate-limit refusals per limiter, the activity log's queue and drops, cleanup runs, security alerts,
ops-alert drops and failures, login and login-code results (`ok` / `failed` / `limited` / `error`), refresh
token reuse, sessions ended by reason, and `app_build_info{version}`. No label ever holds a user, an IP or a path. Empty
`METRICS_ADDRESS` serves nothing (the counters still run, in memory).

Prometheus, Loki (every container's log), Alloy and Grafana with the *Service overview* dashboard and example alert
rules run once per host from [`deploy/observability`](deploy/observability/README.md) (90 days of metrics and logs,
127.0.0.1 only, reached through an SSH tunnel); its README is the runbook. `make obs_check` checks its configs and
runs the alert rules' tests.

## Backup

The shared Postgres is backed up once per host from [`deploy/backup`](deploy/backup/README.md) (decision 0039): every
night a systemd timer dumps each database (`pg_dump -Fc`) and the roles without their passwords, keeps 7 daily /
4 weekly / 3 monthly, and mirrors them to `BACKUP_REMOTE` — without one the backup is on the database's own disk,
not safe. `restore.sh` restores a dump into a new database only. Its README is the runbook, with the monthly restore
drill; `internal/platform/backup` tests both scripts on real dumps.

## Endpoints

| Method | Path | Auth | Slice |
|---|---|---|---|
| GET | `/healthz` | – | router (liveness) |
| GET | `/readyz` | – | router (readiness: the database answers, decision 0042) |
| POST | `/api/auth/register` | – | `auth/register` — always 202, a new and a taken email alike; the work and the email happen afterwards (decision 0033) |
| POST | `/api/auth/login` | – | `auth/login` — step 1: the password; answers 202 `login-challenges` and emails a 6-digit code |
| POST | `/api/auth/login-otp-verifications` | – | `auth/loginotpverification` — step 2: the code; sets the cookies, or the tokens in `meta` with `token_delivery: "body"` (never both) |
| POST | `/api/auth/login-otp-resends` | – | `auth/loginotpresend` — a new code for a pending login (60 s apart, 3 at most) |
| POST | `/api/auth/refresh` | refresh token (cookie or body) | `auth/refresh` — rotates: a new access **and** refresh token, back the way the old one came (cookie or body) |
| POST | `/api/auth/logout` | – | `auth/logout` — revokes the login's refresh tokens, clears the cookies |
| POST | `/api/auth/password-reset-requests` | – | `auth/passwordresetrequest` — "forgot password": always 202, emails a link valid 1 h |
| POST | `/api/auth/password-resets` | – | `auth/passwordreset` — the link's `token` + a new password: 204, every session and pending login ends |
| POST | `/api/auth/password-changes` | user | `auth/passwordchange` — `current_password` + `password`: 204, every **other** device is signed out |
| POST | `/api/auth/email-verifications` | – | `auth/emailverification` — the verification link's `token`: 204, the email counts as verified |
| GET | `/api/me` | user | `me` — the caller's account, `email_verified` included |
| POST | `/api/me/email-verification-requests` | user | `auth/emailverificationrequest` — a new verification link (202); 409 if already verified |
| GET | `/api/me/sessions` | user | `session/list` — the caller's signed-in devices (`current` marks this one), `sort` (`last_used_at`, `created_at`) |
| DELETE | `/api/me/sessions/:id` | user (owner) | `session/revoke` — signs that device out (204); the current one = a logout |
| POST | `/api/notes` | user | `note/create` |
| GET | `/api/notes` | user | `note/list` — `filter[q]`, `sort` (`title`, `created_at`, `updated_at`, `-` = desc), `page[number]`, `page[size]` |
| GET | `/api/notes/:id` | user (owner) | `note/detail` |
| PATCH | `/api/notes/:id` | user (owner) | `note/update` (partial) |
| DELETE | `/api/notes/:id` | user (owner) | `note/delete` (soft delete) |
| GET | `/api/admin/users` | admin | `admin/user` — `filter[q]`, `filter[is_active]`, `sort` (`name`, `email`, `created_at`), `page[...]` |
| PATCH | `/api/admin/users/:userId` | admin | `admin/user` — `is_active` |

Every request body is a JSON:API document sent as `application/vnd.api+json` (anything else is a 415), at most
`MAX_REQUEST_BODY_BYTES` (1 MiB by default; more is a 413, decision 0031 — keep nginx's `client_max_body_size` at
least as high). The server closes a request that takes over 30 s to arrive or to answer, an idle keep-alive after
120 s, and refuses headers over 64 KiB (431):

```sh
curl -X POST localhost:8080/api/auth/login -H 'Content-Type: application/vnd.api+json' \
  -d '{"data":{"type":"sessions","attributes":{"email":"jane@example.com","password":"Passw0rd!"}}}'

curl -X PATCH localhost:8080/api/notes/5 -H 'Content-Type: application/vnd.api+json' -H "Authorization: Bearer $TOKEN" \
  -d '{"data":{"type":"notes","id":"5","attributes":{"title":"Renamed"}}}'
```

Register takes a `users` document, login / refresh / logout a `sessions` one. Every endpoint supports sparse
fieldsets (`?fields[notes]=title`), and note endpoints `?include=created_by` (the default; `?include=` for none).

Every response carries an `X-Request-ID` header; show it next to error messages (*"ref: …"*) so a user's report
leads straight to the logs.

Refresh tokens rotate on every refresh and live `REFRESH_TOKEN_DURATION` (default 7 days) from the last refresh,
so an active user stays logged in — on a device logged in with `"trust_device": true`. Without it the login
ends `UNTRUSTED_SESSION_DURATION` (default 7 days) after it, refresh or not. Tokens come back in the HttpOnly cookies
**or** in the body, never both (decision 0045): a browser asks for nothing and gets cookies (the answer's `meta`
has only the expiry times); a client that doesn't use the cookies sends `"token_delivery": "body"` with the login
code and refreshes with the token in a `sessions` document, and must store the new `refresh_token` from `meta`
each time: a spent one presented again revokes the whole login.

A new account is always a `user`;
promote the first admin by hand: `UPDATE users SET role = 'admin' WHERE email = '...';`

See [CLAUDE.md](CLAUDE.md) for the architecture and the conventions to follow when adding a slice.
