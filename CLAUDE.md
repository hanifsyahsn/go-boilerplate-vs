# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Overview

`go_boilerplate_vs` is a Go 1.26 HTTP API boilerplate (Gin + Postgres) organised as vertical feature slices.
It keeps one layering, error model and test conventions across the services built from it, and is
**fully JSON:API 1.1** on both sides (request documents, content negotiation, query parameters, errors) — see
*JSON:API*. The shipped example domain is `notes`; auth is local (bcrypt passwords + ES256 JWTs).

## Instruction files — read first

This file holds what applies everywhere. The topic sections live in **path-scoped rules** under `.claude/rules/`
(moved verbatim on 2026-11-04; the full original is in git history before that commit). Each rule loads by itself
when a file matching its `paths:` is read / edited, but **don't rely on that alone**:

- **Before designing or changing anything**, read (with the Read tool) every rule whose topic the task touches —
  the folders you edit **and** the cross-topic map below — and start each plan / design proposal with a line
  `Context read: <rule files>` so the user can see what was read.
- A "see *Section*" reference anywhere points to the section of that name; the index below says which file has it.
- **A new slice / folder** → add it to the `paths:` of every rule whose topic it touches, in the same change, and to
  the cross-topic map. A new section → into the rule of its topic (or a new rule, kept under 40,000 characters),
  never dropped.

Index:
- `.claude/rules/jsonapi.md` — Request flow (middleware order, handler pattern, error writing) and JSON:API 1.1
  (media type, request documents, query parameters, responses, errors). Sections: *Request flow*; *JSON:API*.
- `.claude/rules/logging.md` — `log/slog` conventions (`*Context` variants, `request_id` / `user_id`, detached
  goroutines, log assertions in tests). Sections: *Logging*.
- `.claude/rules/auth.md` — Register, login, token rotation, trusted / untrusted sessions, reuse detection,
  logout, rate limits and the client IP (trusted proxies). Sections: *Auth*; *Rate limits and the client IP*.
- `.claude/rules/slice-patterns.md` — reference code for the recurring slice patterns (owned resource + 404,
  create + read-back, lock-before-write tx over two queriers, partial PATCH, list filter/sort/page, tests,
  sqlc block, a server-side fetch of a user's URL, row level security on an owned table). Kept even when no slice uses a pattern — see its *Maintenance rule*.

Cross-topic map (touching the left → also read the right):

- **A new slice / endpoint** → `jsonapi.md` (both sections) + `logging.md` + `slice-patterns.md`.
- **Deleting a slice** → `slice-patterns.md`: drop only its `Used by:` entries, never a pattern.
- **Middleware / router** (`internal/platform/middleware`, `server`) → `jsonapi.md` + `logging.md` (+ `auth.md`
  for `AccessTokenMiddleware` / `RequireRole`).
- **Users, roles, tokens, cookies, `refresh_tokens`, `auth_sessions`, `login_otps`, `session/*`, `testaccount` (login-OTP test accounts, `cmd/testaccount`)** → `auth.md` + `jsonapi.md`
  (*Request documents*).
- **A rate limit, a public endpoint, the client IP / `TRUSTED_PROXIES`** (`internal/platform/ratelimit`,
  `middleware/rate_limit.go`, `server.Security`) → `auth.md` (*Rate limits and the client IP*) + `jsonapi.md`
  (*Request flow*).
- **An error shape / status code** → `jsonapi.md` (*Errors*, *Request flow* step 4) + `logging.md`.
- **A goroutine / background worker, a bounded pool (`internal/platform/workpool`), the activity log, an ops alert, a security alert (`securityalert`), a metric
  (`internal/platform/metrics`), a trace span (`internal/platform/tracing`, decision 0049), the host observability stack (`deploy/observability`: dashboard, alert rules)** →
  `logging.md`.
- **A migration** → *Gotchas* here + the rule of the table's feature (`users` / `refresh_tokens` → `auth.md`,
  `api_activity_logs` / `security_alerts` → `logging.md`)
  + `slice-patterns.md` §1 for an owned, soft-deleted table. `login_otps` → `auth.md`.
- **Database roles, grants, `scripts/postgres/roles.sh`, `internal/platform/db/dbrole`, `.env.db`, the instance's
  `monitor` role (`deploy/observability/postgres_monitor.sh`, 0038 item 5)** → *Gotchas*
  here (*Database roles*) + `docs/decisions/0025-postgres-roles.md` + `docs/decisions/0032-shared-postgres.md`
  (the shared instance).
- **Row level security** (a policy, `set_config('app.user_id', …)`, a `BYPASSRLS` job role) → `slice-patterns.md` §10
  + `docs/decisions/0026-row-level-security.md` + *Gotchas* here (*Database roles*).
- **The Postgres backup / restore** (`deploy/backup`, `internal/platform/backup`) → *Gotchas* here (*Database roles*)
  + `docs/decisions/0039-postgres-backup.md` + `deploy/backup/README.md` (the runbook).
- **A fetch of a URL from a user, a webhook, a server-side renderer** (`internal/platform/netguard`) →
  `slice-patterns.md` §9 + `docs/decisions/0028-ssrf-netguard.md`.

## Decisions and derivatives

This boilerplate is the **spearhead** of the services derived from it. Architecture decisions are made, built and
tested here first; the derivatives follow. The log is `docs/decisions/` (numbered files, listed in its
`README.md`). **This repo is public:** the derivatives' names, paths, plans and the adoption tracker live only in
the gitignored `docs/decisions/DERIVATIVES.local.md` — never put them in a tracked file, nor where a piece of code
was ported from or that some service has (had) a gap. Only we, the first party, know the derivatives' weaknesses.

- **A global change** (anything a derivative would also want: security, auth, logging, JSON:API, tooling, test
  conventions, slice patterns) → a new decision file + a row in the local tracker, and **remind the user at
  the end to tell the derivatives** (they adopt one repo at a time, on the user's order). Purely local changes
  (the `notes` example domain, wording) don't need one.
- Building an *accepted* decision → set its status to built here, keep the tracker's derivative columns as they are.
- A derivative that adopts → its tracker cells change (and that repo's `CLAUDE.md` records it).

## After coding — `make check` (mandatory, humans and AI)

Every change to Go code ends with **`make check`**: gofmt → go vet → `make lint` (staticcheck + golangci-lint)
→ `go test ./...` (full suite, Docker). All four must pass before the work is called done, committed or handed
back. `make check_short` (unit tests only) is for iterating; it doesn't replace the final `make check`.
- A formatting finding → `make fmt`. A lint finding → fix it, or silence a false positive on its own line with
  the reason (see *Gotchas*). Never loosen `.golangci.yml` / `staticcheck.conf` to get green without the user's
  OK.
- Report the result as it is: which step failed and its output. If Docker isn't available, say the integration
  tests didn't run — don't present `check_short` as `check`.
- Decision 0014 (`docs/decisions/0014-after-coding-check.md`).
- **A change that touches concurrency** (goroutines, channels, `sync`, state shared between requests, a parallel
  test) also passes **`make test_race`**: unit tests under `-race`, in Docker (decision 0017).

### A piece: done checklist, size, review stop (decision 0016)

- **Done, in this order:** `make check` green → `docs/API.md` updated if the API changed (a new / removed
  route also its row in the README's *Endpoints* table: `TestNewRouter_READMEListsEveryEndpoint_U` fails otherwise) → every agreed
  behaviour has an outcome-asserting test, reported as a behaviour → test mapping (a new resource-by-id route:
  its no-access test, listed in the router guard — decision 0024) → 100% coverage of new,
  non-generated code (`make test_coverage`; coverage supports, the mapping answers "is it safe?"). Only then
  `/code-review`.
- **One piece = one endpoint, one small feature or one complete bug fix**, with its tests; it builds and passes
  on its own and is its own commit (committed when the user orders it). Plan a ticket as a list of pieces up
  front. Not 5-line slivers (each review has a base cost), not the whole ticket as one diff.
- **Review stops by rule.** Fix now only: a bug in normal use (wrong result, wrong access, broken data), a
  security hole, a break of the `docs/API.md` contract. Everything else → the backlog
  (`docs/review-backlog.local.md`, gitignored — read it before a review so declined findings aren't argued
  again) without a long discussion. One round per piece; a second only to check the fixes of a fix-now finding.

## Commands

Tooling on PATH: `go`, `sqlc`, `migrate` (golang-migrate CLI), `openssl`,
`staticcheck` + `golangci-lint` (`make lint_install`, pinned versions in the Makefile),
and a running Docker engine for integration tests (testcontainers). For `make sec` also `gosec`, `govulncheck`,
`gitleaks` (`make sec_install`, pinned versions in the Makefile), Docker (trivy runs from the pinned `TRIVY_IMAGE`)
and `semgrep` (`pipx install semgrep`, or
`pip install --user semgrep` and put its Scripts / bin folder on PATH). `make` reads `.env` and `.env.db` (decision 0025) and exports them.

```sh
make run                       # go run cmd/api/main.go
docker exec local_postgres createdb -U postgres go_boilerplate_vs_db  # once: this service's database on the shared
                               # local Postgres (`docker run` it first, see README; decision 0032)
make migrate_up                # as the migrator (DB_MIGRATE_SOURCE in .env.db); or migrate_up1 / migrate_down /
                               # migrate_down1 / migrate_dirty SEQ=<n>
make db_roles                  # the roles script on DB_ROLE_DATABASE of local_postgres (DB_CONTAINER=<name> for
                               # another; decisions 0025, 0032; safe to repeat)
make migrate_create NAME=add_something
make sqlc                      # regenerate every */sqlc package
make mock SOURCE=path/file.go DESTINATION=path/mock_file.go PKG_NAME=pkg
make ec_private && make ec_public
make test_account EMAIL=qa@app.test NAME=QA  # login-OTP test account (password on stdin, hidden at a terminal) → prints its env entry
./build.sh && ./deploy.sh      # image go_boilerplate_vs_api:$(cat VERSION); deploy = graceful stop-start swap
                               # (55 s stop budget, the app restarts on its own unless stopped: 0022 item 11;
                               # fails unless /healthz then reports the new version: item 12)
                               # (APP_VERSION = /healthz version via compose build args, VERSION = image tag;
                               # decision 0022); DEPLOY_STRATEGY=bluegreen = blue-green instead, with
                               # `./deploy.sh rollback` (decision 0035)
make sec                       # gosec (medium+, no generated code), semgrep (p/golang + .semgrep/), govulncheck,
                               # gitleaks (git history), trivy (OS packages of a throwaway image built from the
                               # Dockerfile, MEDIUM+); runs all five, fails at the end if any failed.
                               # Local only: `make sec SEC_PASSWORD=imsureitislocal`, typed on the command
                               # line (a value from .env / the environment is refused)

make ci                        # what CI runs (decision 0037): check, test_race, ci_sec (make sec, unlocked on its
                               # own command line), ci_image (builds, runs as 10001, starts read-only), ci_config (actionlint +
                               # shellcheck on every *.sh + obs_check); every
                               # step runs, fails at the end if any did. GitHub Actions + Jenkinsfile call these targets
make obs_check                 # deploy/observability: promtool config + alert rule tests, loki / alloy config,
                               # compose file, image pins, Prometheus' login end to end (login_test.sh),
                               # the socket proxy's allow list end to end (socket_proxy_test.sh; decision 0038),
                               # alert delivery + the Watchdog (alert_delivery_test.sh), the monitor role and both
                               # exporters (exporters_test.sh; 0038 item 5)
make check                     # AFTER CODING: gofmt, go vet, lint, go test ./... (full); fails if any step did
make check_short               # same with go test -short (no Docker) — for iterating, not the final run
make test_race                 # go test -race -short in Docker (decision 0017); PACKAGE=./internal/... to narrow
make lint                      # staticcheck (staticcheck.conf) + golangci-lint (.golangci.yml)
make fmt                       # apply gofmt + goimports

go test ./... -short           # unit tests only (no Docker)
go test ./...                  # full suite; TestMain starts a migrated postgres:17.9-trixie (pinned by digest) container per package
go test -run '^TestService_Update_I$' ./internal/features/note/update -count=1
```

The Postgres container start goes through `testhelper.startContainer`, which retries a failed start up to 3 times
(2 s, 4 s): the packages of one `go test ./...` share one Ryuk reaper and the first ones race to create it ("wait
for reaper … unexpected container status "created""). Ryuk stays on — it cleans up after a crash / Ctrl-C.

On Windows the Makefile sets `DOCKER_HOST=npipe:////./pipe/docker_engine` for the test targets. Set it yourself for a plain
`go test ./...` — without it testcontainers' auto-detection intermittently fails with "rootless Docker is not supported on
Windows".

## Architecture

### Package layout

- `cmd/testaccount` — creates a login-OTP test account (`.test` email, decision 0023) and prints its
  `LOGIN_OTP_TEST_ACCOUNTS` entry; `make test_account`.
- `cmd/api` — entrypoint: config → db pool → DB role guard (`dbrole.Guard`) → background group (`bgCtx`, `bg`) → validators → token maker → one
  service/handler per slice → `server.Handlers` → `server.NewServer(...).Run(ctx)` (graceful shutdown on
  SIGINT/SIGTERM) → `stopBackground` (`stopBg()` → `bg.Wait()` → then the alert sender's own ctx and group, so a
  job's last alert still goes out; one 20 s deadline over both) → the DB pool closes (see *Logging*).
- `internal/platform` — infrastructure: `config` (viper, `.env` optional), `logging` (`log/slog` setup: `New` /
  `Setup` / `Check` / `Fatal`, a handler adding `request_id`), `server` (`server.go` + `router.go` with the
  `Handlers` and `Security` structs; `/healthz` = liveness, `/readyz` = readiness through the required
  `Handlers.Ready`, decision 0042), `middleware` (`RequestID`, `SecurityHeaders`, `MaxBody`, `AccessLog`, `Metrics`, `ActivityLog`, `Recovery` (our own: no request header in a panic's log, decision 0040), `CORS`, `OriginGuard`, `JSONAPIMediaType`, `APIKey`,
  `RateLimitByIP`, `AccessTokenMiddleware`, `RequireRole`, its own sqlc for `GetAccessStatus` — user active + stored role + session live, decision 0041), `ratelimit`
  (token-bucket `Limiter` interface + in-memory `NewMemory` — see *Rate limits and the client IP*; `Observe` counts
  refusals), `metrics` (Prometheus collectors on their own registry, the `/metrics` listener — decision 0038,
  logging.md *Metrics*), `tracing` (OpenTelemetry, off unless `OTEL_EXPORTER_OTLP_ENDPOINT`: `Setup`, `Sampler`,
  `RedisHook` — decision 0049, logging.md *Tracing*), `memlimit` (the Go heap's soft limit = 90% of the container's cgroup limit, first thing in
  `main`; decision 0022 item 13), `mailer`
  (`Mailer` interface: `NewSMTP`, the development `NewLog`, `Fake` for tests), `workpool` (a request's background work: fixed workers + a bounded queue, a place
  reserved before any work, full → 503 `server_busy`; pools `jobs` and `login_codes`, decision 0047), `notifier` (ops alerts: `NewTelegram`
  / `NewNoop`), `netguard` (SSRF guard for a server-side fetch of a user's URL: `Policy`, `Control`, `NewClient`;
  unused until a slice needs it, decision 0028), `jwttoken` (ES256), `db/pgdriver` (the one way to open Postgres: pgx's database/sql driver,
  decision 0048; never `sql.Open("postgres", …)`), `db/tx` (generic
  transaction helper), `db/migration`, `db/dbrole` (the startup check of the app's DB role, decision 0025),
  `constant`.
- `internal/shared` — cross-cutting: `apperror` (typed error → HTTP status, with a JSON:API `Source`),
  `jsonapi` (documents, serializer, sparse fieldsets, links, error objects, `?include` policy, the query
  parser), `handlerutil` (`ParseQuery` / `BindResource` / `ParamID` / `WriteData` / `WriteMeta` /
  `WriteError`), `validation` (`notblank`, `rfc3339`, `maxbytes`, `nfcmaxbytes`, `checkmaxbytes`, `assignedchars`,
  `RegisterGinValidators`), `pagination`,
  `password` (bcrypt on the NFC form, decision 0019), `enum` (`Role`: `user` / `admin`), `requestid` (`Header`, `Key`, `With` / `FromContext` / `Detach`),
  `dto`, `testaccount` (the login-OTP test accounts: `.test` rule, `Parse`, `Code`), `constant` (context keys, cookie names), `onetimetoken` (email-link tokens: `New` → plain + SHA-256 hash),
  `utility` (`SafeGo` / `SafeGoContext` / `RunRecovered`, `Group` for
  background work main waits for at shutdown, …), `testhelper`.
- `internal/features/<domain>/<action>` — the vertical slices:
  `auth/{register,login,loginotpverification,loginotpresend,refresh,logout,passwordresetrequest,passwordreset,
  passwordchange,emailverification,emailverificationrequest}`, `me`, `activitylog` (the recorder, no endpoint), `cleanup` (the worker, no endpoint), `securityalert` (the security alert worker over the activity log, no endpoint, decision 0029),
  `note/{create,list,detail,update,delete}`, `session/{list,revoke}` (signed-in devices), `admin/user`. `<domain>/shared` holds what more than one slice of
  that domain needs (`note/shared`: the `NoteResource`, the include policy, the ownership helpers
  `GetOwnedNote` / `LockOwnedNote`, and the shared sqlc querier; `auth/shared`: cookies, reading the refresh
  token off a request, response shapes, the session revoke reasons, and the session queries — `StartSession`,
  `InsertRefreshToken`, `RevokeSession`, `RevokeUserSessions`, `LockLoginChallenge` for verify + resend, `EndUserLoginChallenges` for password reset + change, and
  `GetUserByEmail` for the reset request + register); `auth/shared/authsharedtest` = test helpers over
  those queries (`FoldingQuerier`), kept out of `internal/shared/testhelper`, which imports no feature package.

### Slice structure

```
route.go        Route(rg *gin.RouterGroup, h H)   registers the endpoint(s)
handler.go      H interface + handler             ParseQuery → BindResource → service → WriteData
service.go      S interface + service             business logic; returns *apperror.AppError
store.go        StoreI + Store + Querier          only when the slice writes in a transaction
dto.go          QuerySpec, Request, Resource      Request = the document's attributes, gin binding +
                                                  `label` tags (shown in 422 details)
query/*.sql     sqlc queries                      the slice's own; sqlc/ is generated
mock_*.go       mockgen output                    MockH, MockS, MockStoreI + MockQuerier
main_test.go    TestMain → testhelper.RunWithDB
*_unit_test.go / *_integration_test.go
```

Rules:
- **One slice = one action** (or one small resource's CRUD, like `admin/user`). A flow that isn't the slice's
  own action gets its own slice.
- **A query needed by two slices goes in `<domain>/shared/query`, never copied into both.** A slice whose
  reads are all shared has no sqlc block (`note/detail`).
- A slice that writes in a transaction declares `Querier interface { sqlc.Querier; sharedsqlc.Querier }` in
  `store.go`; `RunInTx` binds both to one `*sql.Tx` (`txQueries` embeds both, the shared one under the alias
  `sharedQuerier`). `mockgen -source=store.go` emits `MockStoreI` + `MockQuerier`; unit tests make
  `RunInTx` call `fn(mockQuerier)` (see `slice-patterns.md` §3 and §7).
- Lock before you write: update/delete start with `LockNoteForUpdate` (`FOR UPDATE`) inside the tx.
- Not-yours reads as not-found: another user's note is a 404 with the same message as a missing one
  (`slice-patterns.md` §1).

### Adding a slice (checklist)

1. Migration (`make migrate_create NAME=...`) if the schema changes.
2. `query/queries.sql` + a block in `sqlc.yaml` (copy one) → `make sqlc` → `mockgen` the `sqlc/querier.go`.
3. `dto.go`, `service.go`, `handler.go`, `route.go` (+ `store.go` for a transaction) → `mockgen` them.
4. Add the handler to `server.Handlers`, one `Route` call in `NewRouter`, wire it in `cmd/api/main.go`, and a
   case in `server/router_unit_test.go`. The group: `authed` / `admin` for a signed-in caller; a public route goes
   into `guarded` (the general per-IP limit), or `limited` when it touches credentials or sends email — only one
   that runs automatically per tab (like refresh) goes straight into `public` (see `auth.md`).
5. Tests: handler unit (MockS), service unit (MockQuerier / MockStoreI), service integration (real Postgres).
   A route with a resource id: its no-access case (404, `testhelper.RequireSameAnswer` against a missing id,
   nothing changed) listed in `noAccessTests` (`server/router_access_unit_test.go`) — decision 0024.

### Config

`config.LoadConfig(".")` reads `.env` (optional) then OS env; `Validate()` requires every field except the
optional `REFRESH_TOKEN_DURATION` (default `168h`), `UNTRUSTED_SESSION_DURATION` (default `168h`), `COOKIE_SECURE` (default `true`;
`false` refused unless `ENVIRONMENT=development`, decision 0021 amended 2026-12-31), `COOKIE_DOMAIN`,
`LOG_FORMAT` (default `text`; `json` in production), `LOG_LEVEL` (default `info`) — those two must still
be values `logging.Check` accepts — and `TRUSTED_PROXIES` (comma-separated IPs / CIDRs; each entry
is checked, see *Rate limits and the client IP*; **required unless `ENVIRONMENT=development`**, `none` alone
(`platformconstant.NoTrustedProxies`) = clients connect directly, no proxy trusted — decision 0021 amended
2026-12-31) and `ALLOWED_ORIGINS` (comma-separated `scheme://host[:port]`,
scheme http / https or a hybrid app's `capacitor` / `ionic` (`config.originSchemes`); checked in `Validate`, stored normalised — lowercase, no trailing `/`; one list for CORS and the
origin guard). **`ALLOWED_ORIGINS` is required unless `ENVIRONMENT=development`** (decision 0021): `none` alone
(`platformconstant.NoBrowserOrigins`) = a service without browser callers, both stay on with no origin allowed;
empty (development only) = both off with a startup warning. `APP_BASE_URL` (the front end, `http(s)://…`, no trailing
`/`; email links are built on it) is required; `SMTP_HOST`, `SMTP_FROM` (an address) are required except with
`ENVIRONMENT=development` (an empty `SMTP_HOST` there logs each email's recipient and subject instead, never the
body — decision 0040; a set one, e.g. a local mail sink,
needs `SMTP_FROM` too), `SMTP_PORT` defaults to `587`
(465 = implicit TLS, any other port must offer STARTTLS), `SMTP_USERNAME` / `SMTP_PASSWORD` optional.
`ACTIVITY_LOG_RETENTION` (optional, default `17520h` = 2 years, `0` = keep forever; the cleanup worker applies it).
`MAX_REQUEST_BODY_BYTES` (optional, default `1048576` = 1 MiB, at least `1024`, bytes only: every request body's
cap, `middleware.MaxBody`, over it a JSON:API 413 — decision 0031; a route that takes uploads raises its own).
`SECURITY_ALERT_UNAUTHORIZED_PER_IP` (`20/10m`), `SECURITY_ALERT_LOGIN_FAILURES_PER_IDENTIFIER` (`10/15m`),
`SECURITY_ALERT_NOT_FOUND_PER_USER` (`50/10m`), `SECURITY_ALERT_ADMIN_WRITES_PER_USER` (`30/10m`) — optional,
`count/window`, `0` = off, window 1m–24h (`config.SecurityAlerts`, decision 0029; see logging.md *Security alerts*).
`TELEGRAM_BOT_TOKEN` + `TELEGRAM_CHAT_ID` (optional, both or neither: ops alerts, see logging.md *Ops alerts*).
`OTEL_EXPORTER_OTLP_ENDPOINT` (optional, `http(s)://host[:port]`, empty = no tracing) and `OTEL_TRACES_SAMPLER_ARG`
(optional, 0 to 1, default `0.1`) — decision 0049, logging.md *Tracing*.
`METRICS_ADDRESS` (optional, `host:port`, `:9091` in the container; empty = no `/metrics`; never `SERVER_ADDRESS`'s
port — decision 0038; compose publishes `METRICS_PORT` on `127.0.0.1:${LOCAL_METRICS_ADDRESS}`, the slots on
`LOCAL_METRICS_ADDRESS_BLUE` / `_GREEN`).
`EC_PUBLIC_KEY_PATHS_PREVIOUS` (optional, comma-separated paths, default none: the public keys of earlier signing
keys, whose tokens still verify — decision 0044; the maker refuses a public key that isn't the private key's half,
a key that isn't P-256 and a key listed twice or equal to the current one; `main` logs the `kid`s at start).
`REDIS_URL` (optional, `redis://` / `rediss://`, checked with `redis.ParseURL` without echoing it: the rate limits
in Redis, see *Gotchas*). `LOGIN_OTP_TEST_ACCOUNTS` (optional, `email:code,…`: every email an ASCII address under `.test` — `testaccount.CheckEmail`,
hardcoded —, codes 6 digits, emails unique; errors never echo a code; decision 0023). `API_KEYS` (optional, `name:key,…`, keys ≥ 32 bytes, names ≤ 100 characters, names and keys unique; errors never
echo a key) for `middleware.APIKey`.
Durations are Go duration strings (`15m`); the three token / session lifetimes are refused when negative
(`-15m` parses, and would sign tokens born expired).
See `.env.example` — one template: its last block (`# ==== .env.db ====`) is `.env.db`, the database roles
(not app config: the app never reads it); `make env` splits it into `.env` and `.env.db`.

## Testing conventions

- `*_unit_test.go` → test names end `_U`; `*_integration_test.go` → `_I` and start with
  `if testing.Short() { t.Skip(...) }`.
- **Every test is table-driven** (`testCases` slice + loop with `t.Run`), `testify/require`, gomock.
- Integration tests use `testhelper.SeedUser` / `SeedNote`, `defer testhelper.Truncate(t, testDB)` per case,
  and read back with `testhelper.GetNote` / `GetUser`. Add new tables to `Truncate`. They connect as the
  container's superuser (seeding and `TRUNCATE` need it); a test about privileges uses `testhelper.SetupRolesDB`
  (a Postgres shared with another service, the roles script run as `make db_roles` runs it, migrated as the
  migrator, one connection per role; `SetupSharedPostgres` for a database from before the script, decision 0032).
  A test of the migrations themselves uses `testhelper.SetupEmptyDB` (a container no migration has touched;
  `TestMigrations_RoundTrip_I`).
- Mocks are committed; regenerate after changing an interface, with `make mock …` = `go tool mockgen`
  (go.uber.org/mock, pinned as a tool in go.mod with the `gomock` library it matches — never a `mockgen` from PATH;
  decision 0043).

## Gotchas

- `.env` and `*.pem` are gitignored; never commit keys or secrets.
- **The test Postgres image is pinned** (`testhelper.postgresImage`, `postgres:17.9-trixie@sha256:…`, tag and digest bumped together): the email fold tests
  need `lower()` to know Unicode 16 (glibc ≥ 2.41). Bump it on purpose and re-run `*_FoldedLikeTheLookup_I`.
- `sqlc.yaml` has one block per slice with queries — a new one needs its entry, then `make sqlc`.
- `updated_at` is maintained by the `update_updated_at_column()` trigger on every table that has it.
- **A merged migration is never edited** (decision 0032 item 9): once a migration file is on `master` (a service:
  its shared branch), some database has run it, and migrate never runs a version twice, so an edit reaches only
  fresh databases and the servers drift apart silently. A fix, a forgotten index, a wrong default — even a comment —
  is a **new** migration. Only a migration still unmerged on its own branch may change. The one exception: a merged
  **down** file that doesn't undo its up file (`TestMigrations_RoundTrip_I` fails) is corrected in place — a later
  migration can't change what an earlier down does, and no server runs a down file unless a release is rolled back.
- **Every migration's down file undoes exactly its up file** (decision 0032 item 11):
  `TestMigrations_RoundTrip_I` (`internal/platform/db/migration`) runs each one up, down, up on an empty database
  and compares a catalog snapshot (tables, columns, constraints, indexes, triggers, functions, sequences, comments,
  policies, types): the down must give back the schema from before the up, the second up the same schema as the
  first. It reads the folder, so a new migration is covered without touching the test.
- **A column with a fixed set of values is `varchar` + a named `CHECK (col IN (…))`, and that list is the source of
  truth** (decision 0032 item 10): never a Postgres `ENUM` type (a value can't be removed, and one added by
  `ALTER TYPE … ADD VALUE` can't be used in the transaction that adds it). The Go constants mirror the list
  (`users_role_check` → `enum.Role`, `auth_sessions_revoke_reason_check` →
  `authshared.RevokeReason*`, `auth_tokens_purpose_check` → `authshared.Purpose*`, `login_otps_end_reason_check` → the challenge end reasons in `authshared/otp.go`); a new
  value is a new migration that drops and re-adds the named constraint, with the constant in the same change.
- **A migration that ALTERs a table on a hot write path** (every request: `api_activity_logs`; every login /
  refresh: `refresh_tokens`, `auth_sessions`), up **and** down, runs in its own `BEGIN; SET LOCAL lock_timeout =
  '5s'; …; COMMIT;` (000009): it gives up instead of waiting behind a running write while those writes queue
  behind it. `SET LOCAL`, never a plain `SET`: migrate runs a whole run on one connection, so a session setting
  would reach the later migrations. A timed-out run leaves the version dirty →
  `make migrate_dirty SEQ=<previous>`, then run it again (`TestMigration_LockTimeout_I`). **An index on such a
  table** is the exception: `CREATE INDEX CONCURRENTLY`, alone in its file, no transaction (000013; a plain one holds
  the table's writes for the whole build), with the runbook for an `INVALID` leftover in its comment.
- **`make sec` runs only on a developer's machine or in CI**, unlocked by `SEC_PASSWORD=imsureitislocal` typed on the
  command line (`$(origin SEC_PASSWORD)` must be `command line`, so a `.env` copied to a server can't carry it;
  `make sec_guard`), or by `make ci` / `make ci_sec`, which pass it on their own command line (decision 0037).
  `ENVIRONMENT` can't be the switch: laptops and the dev server both run `development`. A server gains nothing
  from the scan (same source) and would pay CPU, outbound calls and `.env` secrets exported to the tools. Never
  put `SEC_PASSWORD` in `.env` / `.env.example`.
- **Security scan (`make sec`) stays green**, and runs before every production release (on that commit, before the
  build), on every push and weekly on `master` in CI, and after a dependency / toolchain bump (decision 0002, amended
  2026-12-22 and 2026-12-29); a
  govulncheck or trivy hit with no fixed version blocks the release unless the maintainer accepts it in the release ticket. A finding is fixed, or — when it's a false positive — silenced on
  its own line with the reason: `// #nosec G101 -- a cookie name, not a credential`,
  `// nosemgrep: <rule-id>` on the line before; a gitleaks finding in history → its exact fingerprint in
  `.gitleaksignore` with the reason. Never a blanket exclude. Current ones: the cookie names, the login, API-key and
  invalid-token messages and the `X-API-Key` header name (G101), a test fixture password (`.gitleaksignore`), the configurable `Secure` cookie (G124 + semgrep), pagination's bounded int32 offset
  (G115), `metricstest` re-running its own test binary (G204 + G702), `/readyz`'s check on its own context, never the
  caller's (G118, decision 0042), the made-up `X-API-Key` of the panic-log tests (`.gitleaksignore`), memlimit's read of the cgroup file under main's
  constant root (G304).
- **Lint (`make lint`) stays green**, same rule: fix, or silence on its own line with the reason —
  `//nolint:<linter> // why` (golangci-lint; `nolintlint` rejects one without a linter name or a reason),
  `//lint:ignore <check> why` on the line before (standalone staticcheck; a golangci `//nolint` doesn't reach it).
  staticcheck runs every check but ST1000. Current ones: logout returns nil for an unusable token (nilerr),
  refresh's `%v` on a possibly-nil err (errorlint), the plain string context key test (SA1029). Scoped config
  exclusions: noctx in tests / `testhelper`, testifylint `float-compare` (JSON numbers are float64).
- **Go files are LF** (`*.go text eol=lf` in `.gitattributes`): with `core.autocrlf=true` a CRLF checkout fails
  gofmt. Writing a file from Python on Windows emits CRLF — use `newline=''` or the editor tools.
- **Go version = go.mod `toolchain` + the Dockerfile builder image + the Makefile `RACE_IMAGE`, bumped together**
  (`go1.26.12` / `golang:1.26.12-alpine@sha256:…` / `golang:1.26.12@sha256:…`; the digest bumped with the tag, decision 0022 item 13). `GOTOOLCHAIN=auto` makes the local `go` download and use the `toolchain` version for
  this module only; `build.sh` doesn't pull, so the image is pinned rather than a floating `1.26` tag (which
  reuses whatever is cached on the host). Most `govulncheck` hits are stdlib, fixed only by a newer patch release.
  **The runtime stage is pinned the same way** (`alpine:3.25.1@sha256:…`, decision 0022 items 9 and 13), never `latest`; bumped as its
  own piece when a new Alpine release is out. It runs `apk upgrade` under an `ARG VERSION`, so each new release
  number takes the packages fixed since the image was cut (a same-`VERSION` rebuild reuses the cached layer).
  trivy itself runs from `TRIVY_IMAGE` (tag + digest), gets the image as a tar, never the Docker socket (0002,
  amended 2026-12-23).
  **A minor bump (1.26 → 1.27) also moves `x/text` to newer Unicode tables** (15 → 17): password NFC and
  `assignedchars` follow together (decision 0019, amended 2026-11-28); re-run the `password` and `validation` tests.
- **The container runs as uid 10001** (non-root, `USER` in the Dockerfile): files mounted into it (the EC keys)
  must be readable by that uid. On each server, **before the first deploy of the 10001 image** (and again after a
  key is regenerated, rotated or restored from a backup — a new file belongs to whoever wrote it), from the app
  folder: `getent passwd 10001` must be empty (the user exists only inside the image; a host account with uid 10001
  could read the private key); `ls -ln
  internal/platform/config/ec-*.pem` (note the old owner / mode for rollback); `sudo chown 10001:10001` both keys;
  `sudo chmod 400` the private one, `sudo chmod 444` the public one. Keys first, image second: the running root
  container still reads them, a 10001 one can't read a key it doesn't own and won't start. Check after the deploy:
  `docker exec <app> id` → `uid=10001(app)`, `/healthz` up, a login works. Rollback: the old root Dockerfile (root
  reads any owner), the keys can stay. Regenerating keys on such a server: `sudo rm -f` the old ones first
  (`openssl -out` can't overwrite a read-only file owned by 10001), `make ec_private && make ec_public`, then the
  `chown` / `chmod` again — a planned rotation first keeps the old public key in `previous-keys/` (README *Rotating the
  JWT keys*, decision 0044). `.dockerignore` must keep `**/*.pem` (decision 0022 item 7), or `docker
  build` itself fails once the host user can't read the keys. `docker exec -u 0 -it <app> sh` gives a root shell
  for debugging; the app process stays 10001.
- **Blue-green deploy is optional** (decision 0035, `DEPLOY_STRATEGY=bluegreen`; default `recreate`, the stop-start
  swap): two slots `app_blue` / `app_green` (compose profile `bluegreen`, the `x-app` anchor), nginx's upstream file
  (`NGINX_UPSTREAM_FILE`) is the only record of the live one, the new slot gets traffic only after its `/healthz`
  reports the new version on its own port, the old one is drained (`DEPLOY_DRAIN_SECONDS`, 35) and stopped, not
  removed (`./deploy.sh rollback`); a new slot that failed is removed, so a rollback only ever starts a release that
  served. A service that turns it on: `DB_SERVICE_CONNECTION_LIMIT` 50 (two pools during the
  drain), and **every migration runs under the release before too** (expand, then contract: drop / rename only what
  no running release reads) — true for stop-start as well, since migrations run before the rebuild. `deploy.sh` finds
  containers by exact name (`name=^…$`: a plain filter also matches `_blue`). Tests: `internal/platform/deploy`
  (both scripts in a container with stub docker / curl / sudo / sleep).
- **Every container has resource limits and every image a digest** (decision 0022 item 13): `mem_limit` =
  `memswap_limit`, `cpus`, `pids_limit` on `x-app` (`APP_MEMORY_LIMIT` / `APP_CPUS`) and Redis (`--maxmemory` half of
  its limit, `volatile-ttl`), `TestCompose_ResourceLimits_U`; the eight containers of `deploy/observability` too
  (`<NAME>_MEMORY_LIMIT` / `<NAME>_CPUS` in its `.env`, decision 0038 item 3, `TestObservabilityStack_ResourceLimits_U`);
  each `FROM`, `RACE_IMAGE` and the test Postgres are
  `tag@sha256:…`, bumped tag and digest together (`TestImages_PinnedByDigest_U`).
- **The app and Redis containers are hardened** (decision 0022 item 10): `read_only`, `cap_drop: [ALL]`,
  `no-new-privileges` on `x-app` and Redis, an app healthcheck on `/healthz`, Redis pinned by digest
  (`testhelper.RedisImage` = the same pin, bumped together) and run as its `redis` user, its password never on a
  command line (a config file on the tmpfs, `REDISCLI_AUTH`) — so `REDIS_PASSWORD` has no space, quote, backslash or
  `#`. `TestCompose_ContainersHardened_U` holds the file to it; a new service gets the same keys.
- **Compose publishes every port on `127.0.0.1` only** (decision 0022 item 8): Redis and the app (and the shared
  Postgres' own `docker run`). Never
  a bare `"${PORT}:${PORT}"` — Docker opens it on every interface, past ufw. Only the reverse proxy is public (nginx
  on the host → `127.0.0.1:${LOCAL_ADDRESS}`); `TRUSTED_PROXIES` = the Docker gateway address nginx's requests arrive
  from (the `client_ip` in the access log), that address only — never the shared network's subnet.
- **Database roles** (decisions 0025, 0032): one Postgres instance per host, **shared by the services** (locally
  `local_postgres`, not in compose); each service has its own database (`DB_ROLE_DATABASE`, `<prefix>` or
  `<prefix>_…`) and three roles of its own. The app's `DB_SOURCE` is `<prefix>_service` (rows only: no `DROP` / `ALTER`
  / `TRUNCATE` / `CREATE`, nothing on `schema_migrations`), migrations run as `<prefix>_migrator` (owns everything in
  `public`, `DB_MIGRATE_SOURCE`), people use `<prefix>_readonly` (`SELECT`, `BYPASSRLS`). `scripts/postgres/roles.sh`
  sets them up, run by hand only (`make db_roles DB_CONTAINER=<shared container>`, the script on stdin); it is
  idempotent and enforcing (re-run rotates passwords and connection limits, takes back hand grants, memberships and
  other logins' `CONNECT`): only the three roles connect to the database, the superuser owns it, each role has a
  `CONNECTION LIMIT` (`DB_*_CONNECTION_LIMIT`, 5 / 30 / 10: the service's = one replica's pool of 25 + slack, 50 with a
  second replica), the service and read-only roles a `statement_timeout` / `idle_in_transaction_session_timeout` in
  the service's database (`DB_SERVICE_*_TIMEOUT` 20s / 30s, `DB_READONLY_*_TIMEOUT` 5min / 5min, the migrator `0`;
  0025 item 5), and no password reaches the server log. The shared instance runs with `-c max_connections=200`
  (≥ services × service limit + ~20; README). The
  superuser's name, the role settings and passwords and `DB_MIGRATE_SOURCE` are in **`.env.db`**, read by `make`
  only, never by the app container (`.env`); the superuser's password is in no service's files. A migration needs no `GRANT`: the migrator's default privileges give every new table / sequence to the
  service and read-only roles. Outside `development` the app refuses to start (`dbrole.Guard`) when its role is a
  superuser, has `BYPASSRLS`, `CREATE` on `public` or owns a table there — itself or through any role it is a member of
  (inheriting or only able to `SET ROLE`) — or its session has either timeout off; in development it warns.
- **Request limits** (decision 0031): every body is capped by `middleware.MaxBody` (`MAX_REQUEST_BODY_BYTES`); a route
  that takes bigger bodies mounts `middleware.MaxBody(n)` again on itself (it replaces the engine's) and widens its
  read and write deadlines with `http.NewResponseController(c.Writer)` (the write deadline runs from the end of the
  headers, so a long upload outlives it too). `http.Server` has `ReadTimeout` / `WriteTimeout` 30 s, `IdleTimeout`
  120 s, `MaxHeaderBytes` 64 KiB (`server.go` constants): a handler that runs longer than 30 s (an export, a
  render) widens its own write deadline, or its client gets a closed connection — and a query of it longer than the
  service role's 20 s `statement_timeout` raises that with `SET LOCAL statement_timeout` as the first statement of
  its transaction (0025 item 5). nginx's `client_max_body_size`
  must not be below the app's limit.
- **The shared Postgres is backed up per host** (decision 0039, `deploy/backup`, runbook in its `README.md`): a systemd
  timer runs `backup.sh` every night (`pg_dump -Fc` per database, the roles **without** passwords, every file
  **encrypted with age** to `BACKUP_AGE_RECIPIENTS_FILE` — no private key on the host, no unencrypted dump kept —,
  `SHA256SUMS` over the encrypted files, 7 / 4 / 3 kept, root-only; a good run's time as a textfile metric, so the
  stack's `BackupTooOld` fires after 26 h without one), mirrored to `BACKUP_REMOTE` (rsync) and / or copied with rclone to a bucket of
  S3-compatible storage (`BACKUP_S3_BUCKET`: object lock COMPLIANCE 7 days, a user that may only put and list, expiry
  by the bucket's lifecycle per `daily/` / `weekly/` / `monthly/` — the script never deletes there; amended
  2027-01-01) (neither = on the same disk, not safe: warned each run). `restore.sh <dump>.age <new db> <key file>` only restores into a **new** database; putting it in place is rename + `make db_roles` (a `pg_dump` carries no
  database settings, `CONNECT` or role timeouts) + `make migrate_up`. A new table needs nothing; a new database on the
  instance is picked up by itself. Tests: `internal/platform/backup` (real dumps in a shared Postgres, stub docker; the bucket copy with the
  real rclone against versitygw, `versitygwImage` pinned by digest).
- **gin runs in release mode except when `ENVIRONMENT=development`** (`server.GinMode`, set in `main`): no route
  dump or gin debug output on a deployed server.
- **Rate limits are in memory unless `REDIS_URL` is set** (`internal/platform/ratelimit`): in memory they hold for
  one instance, so running several replicas multiplies every limit by the replica count — set `REDIS_URL`
  (Redis ≥ 7) first, and raise `DB_SERVICE_CONNECTION_LIMIT` (30 = one pool of 25) to cover every replica's pool. With Redis down, the auth limits fall back to memory and the general per-IP limit fails open
  (one warning per limiter per 30 s); an unreachable Redis at start is only a warning.
  Behind a reverse proxy, `TRUSTED_PROXIES` must list it, or every client shares the proxy's IP.
- **CI is mandatory** (decision 0037): `.github/workflows/ci.yml` and `Jenkinsfile` only install tools and call
  Makefile targets — a new check goes into a target (and `CI_STEPS` if it's a new step), never only into a pipeline
  file. Actions are pinned by commit SHA with the tag in a comment, `permissions: contents: read`; `make ci_config`
  (actionlint) checks the workflow. A red build blocks the merge; a flaky test is fixed, not re-run until green.
- `.semgrep/` is `make sec`'s project ruleset; `semgrep --config .semgrep/` errors if the folder is missing, so
  keep at least one rule there.
- **Expired rows are pruned by `cleanup.Worker`** (decision 0005, in main's background group): a minute after
  start, then every 24 h, on every replica (idempotent deletes, 10,000 rows per batch): refresh tokens past
  their expiry or session cap (a revoked but unexpired one is **kept** — reuse detection needs it), sessions
  with no token left, expired one-time tokens, expired login challenges (`login_otps`), activity rows past
  `ACTIVITY_LOG_RETENTION`, security alert claims (`security_alerts`, decision 0029) older than 24 h — each time-bounded
  delete through an index matching its condition (`TestCleanup_DeletesUseAnIndex_I`, 0005 part 3). One table's error is
  logged (`cleanup failed`, `table`) and the others still run; a run ends with `cleanup done` and the counts. A
  new table that grows → one more step there (one log field).
