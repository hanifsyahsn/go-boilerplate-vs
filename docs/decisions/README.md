# Architecture decisions

`go_boilerplate_vs` is the **spearhead** for the services derived from it: an architecture decision is made,
built and tested here first, then every derivative adopts it (or records why it doesn't apply). One file per
decision, numbered, never renumbered; a reversed decision gets a new file that supersedes the old one.

Statuses: **built** = implemented in the boilerplate · **accepted** = agreed, not built here yet · **proposed** = under
discussion, open points marked in the file.

| # | Decision | Status here |
|---|---|---|
| [0001](0001-decision-log-and-propagation.md) | Decision log + propagation to derivatives | built |
| [0002](0002-baseline.md) | Baseline: what every derivative follows from the boilerplate today; amended: `make sec` before every production release, after a bump, and (2026-12-29) on every push and weekly on `master` in CI, unlocked by `make ci_sec`; trivy scans the image's OS packages; amended 2026-12-27: `tx.Exec` rolls back on a panic | built |
| [0003](0003-rate-limit.md) | Rate limit: `Limiter` interface, token bucket, optional Redis | built |
| [0004](0004-csrf-origin-guard.md) | CSRF `OriginGuard` | built |
| [0005](0005-cleanup-worker.md) | Worker that deletes expired rows | built |
| [0006](0006-sessions-devices.md) | Signed-in devices list + remote sign-out | built |
| [0007](0007-password-and-email-flows.md) | Forgot / change password, email verification, `Mailer` | built |
| [0008](0008-api-activity-log.md) | API activity log | built |
| [0009](0009-cors.md) | CORS allowlist | built |
| [0010](0010-api-key.md) | API-key middleware for service-to-service calls | built (not mounted) |
| [0011](0011-ops-notifier.md) | Ops alerts through a `Notifier` interface (Telegram first); amended 2026-12-26: a title's dedupe entry is forgotten after its window, its held-back count sent as a closing alert | built |
| [0012](0012-patterns-in-slice-patterns.md) | Recurring patterns go into `slice-patterns.md` | accepted |
| [0013](0013-lint.md) | Lint: staticcheck + golangci-lint (`make lint`) | built |
| [0014](0014-after-coding-check.md) | After coding: `make check` (gofmt, go vet, lint, go test), humans and AI | built |
| [0015](0015-error-code-carries-status.md) | An error code carries its HTTP status and title (`apperror.NewCode`) | built |
| [0016](0016-piece-done-size-review-stop.md) | One piece: done checklist, size, and when code review stops | built |
| [0017](0017-race-detector-in-docker.md) | Race detector: `go test -race` inside Docker (`make test_race`) | built |
| [0018](0018-password-limit-in-bytes.md) | Password length is validated in bytes (`maxbytes=72`), bcrypt's limit | built |
| [0019](0019-password-nfc.md) | Passwords are hashed and compared in Unicode NFC (`nfcmaxbytes=72`, legacy hashes rehashed at login) | built |
| [0020](0020-auth-401-codes.md) | Auth 401s carry a code (`refresh_superseded`, `session_expired`, `session_ended`, `account_inactive`); the access cookie lives as long as the refresh token | built |
| [0021](0021-allowed-origins-required.md) | `ALLOWED_ORIGINS` required outside development; `none` for a service without browser callers | built |
| [0022](0022-compose-build-deploy.md) | Compose, build and deploy: `APP_VERSION` / `VERSION` split, json-file log rotation, external networks, Redis service; amended: keys out of the build + owned by uid 10001, every port on `127.0.0.1`, the runtime Alpine pinned to a patch release, Postgres out of the service's compose (0032), app + Redis read-only without capabilities, an app healthcheck, Redis pinned by digest with its password on no command line (2026-12-31), the app restarts on its own and every stop waits its whole 55 s shutdown, the stop-start deploy waits until the new app reports its version on `/healthz`, resource limits on every container with the Go heap's limit read from the cgroup, every image pinned by digest (2026-12-31) | built |
| [0023](0023-login-otp.md) | Login OTP: a 6-digit email code after every password login, no off switch; fixed codes for test accounts from env | built |
| [0024](0024-no-access-404.md) | Every resource-by-id route has a "no access → 404, the same answer as a missing id, nothing changed" test; a router test guards that none is missing | built |
| [0025](0025-postgres-roles.md) | Postgres roles: the migrator owns the schema, the app runs as a rows-only service role, a read-only role for people; idempotent roles script, `.env.db`, startup guard; amended by 0032; amended 2026-12-25: statement and idle-in-transaction timeouts per role, checked by the guard | built |
| [0026](0026-row-level-security.md) | Row level security: not the default; when to adopt it (many query writers, several apps on one database, an audit requirement), the pattern (`set_config` local to the request transaction, fail-closed policies with `FORCE`, a separate `BYPASSRLS` job role) and its limits | accepted (documentation only) |
| [0027](0027-security-headers.md) | Security response headers on every answer (`nosniff`, no framing, CSP `default-src 'none'`, `no-referrer`, `Cache-Control: no-store`); HSTS at the reverse proxy; amended: no trailing-slash redirect (a JSON:API 404) | built |
| [0028](0028-ssrf-netguard.md) | A server-side fetch or render of user input: host allowlist, only public addresses after DNS and every redirect, no environment proxy (`netguard`); a renderer on an isolated network | built (not used by a slice) |
| [0029](0029-security-alerts.md) | Security alerts from the activity log: 401s per IP, failed logins per account (a hashed `login_key`, never the email), 404 enumeration and admin writes per user; one alert per rule + subject per window across replicas, through the ops notifier | built |
| [0031](0031-request-limits.md) | Request limits: every body capped (`MAX_REQUEST_BODY_BYTES`, 1 MiB, a route raises its own; JSON:API 413 `request_too_large`), `ReadTimeout` / `WriteTimeout` 30 s, `IdleTimeout` 120 s, headers 64 KiB | built |
| [0032](0032-shared-postgres.md) | One Postgres shared between services: a database per service (`DB_ROLE_DATABASE`), only its three roles connect, the superuser owns it, a connection limit per role; the roles script run by hand (`make db_roles DB_CONTAINER=…`); 0025's script and guard tightened (memberships, server log, `PUBLIC`, default privileges, `CASCADE`, roles reached by `SET ROLE`); amended: the service role's limit 30 (one replica), the instance's `max_connections` 200; amended 2026-12-27: a merged migration is never edited, `CHECK` lists hold fixed values, every migration round-trips (`TestMigrations_RoundTrip_I`) | built |
| [0033](0033-register-same-answer.md) | Register answers the same for a new and a taken email: `202` meta-only, the work after the answer in the background (hash, account + verification link, or an "account already exists" email to an active owner, 3 / h per account); failures only logged; breaking (was `201` + account / `409`) | built |
| [0034](0034-literal-search.md) | A search filter matches its text literally: `%`, `_` and `\` in `filter[q]` are escaped (`utility.ContainsPattern`), the query takes a ready `q_pattern` | built |
| [0035](0035-blue-green-deploy.md) | Blue-green deploy, optional (`DEPLOY_STRATEGY=bluegreen`): two slots, the new one checked on `/healthz` with its version, nginx's upstream file switched and reloaded, the old slot drained and stopped (kept for `./deploy.sh rollback`); sudo without a password through a sudoers line (CI) or asked once at a terminal; migrations compatible with the release before, the service role's connection limit 50 | built |
| [0037](0037-ci.md) | CI is mandatory: `make ci` (check, race, scan, image as 10001, actionlint) on every push and weekly on `master`, the same targets from GitHub Actions (actions pinned by SHA, read-only token) and a `Jenkinsfile`; `make ci_sec` unlocks `make sec` on its own command line (0002 amended); a red build blocks the merge | built |
| [0038](0038-observability.md) | Observability: Prometheus metrics on a listener of their own (`METRICS_ADDRESS`, 127.0.0.1 only, no auth): HTTP by route template, runtime, DB pool, rate-limit refusals, background workers; labels bounded (no user, IP or path); auth counters (login / code results, refresh reuse, sessions ended); one host stack per host in `deploy/observability` (Prometheus 15 s / 90 days over internal_network behind a login (amended 2026-12-30), Loki 90 days, Alloy through a read-only docker-socket-proxy that allows only Alloy's five reads, every container without capabilities and read-only (amended 2026-12-31), `/healthz` not counted (2026-12-31, with 0022 item 10), Grafana dashboard, tested example alert rules delivered to Telegram through an Alertmanager (amended 2026-12-31), 127.0.0.1 only) | built |
| [0039](0039-postgres-backup.md) | Postgres backup per host (`deploy/backup`): a systemd timer runs `pg_dump -Fc` per database + the roles without passwords every night, kept 7 daily / 4 weekly / 3 monthly (hard links), root-only, every file encrypted with age to the people who can restore (no private key on the host; amended 2026-12-29), mirrored to an optional `BACKUP_REMOTE` (none = not safe, warned); a failed night alerts; restore only into a new database, checked against `SHA256SUMS`, dropped again on any error; proven in CI (`internal/platform/backup`) and by a monthly drill | built |
| [0040](0040-no-secret-in-a-log.md) | No request secret and no email body in a log: the router recovers with its own `middleware.Recovery` (one `panic recovered` record, no request header — gin's dumps the cookies in debug mode and on a broken pipe), the development mailer never logs a body | built |
| [0041](0041-role-from-the-database.md) | Authorization reads the stored role: `AccessTokenMiddleware` takes `user_role` from `GetAccessStatus` (the row it already reads on every request), never from the token's `role` claim — a demoted admin loses `/api/admin` at once | built |
| [0042](0042-readiness-probe.md) | A readiness probe: `GET /readyz` runs a `SELECT 1` through the app's pool (one check at a time, 1 s cache, answer within 2 s, dead idle connections retried): `200` ready or a JSON:API `503` `not_ready`, the cause in the log only; `NewRouter` requires the check; `/healthz` stays liveness only; both are probes (no activity row, no metric, an access log line only on failure) | built |
| [0043](0043-uber-mock.md) | Mocks from `go.uber.org/mock` (golang/mock is archived); mockgen pinned as a `go.mod` tool (`go tool mockgen`, `make mock`), every mock regenerated | built |
| [0044](0044-jwt-key-rotation.md) | JWT key rotation: a `kid` in every token (derived from the public key), one signing key and a verifying keyset (`EC_PUBLIC_KEY_PATHS_PREVIOUS`), a planned rotation signs nobody out, a leak rotates without a previous key; no JWKS unless other services verify | accepted |

The list of derivatives, where each decision came from and the adoption tracker are kept out of this public repo,
in a gitignored `DERIVATIVES.local.md` next to this file on the maintainer's machine.
