# 0002 — Baseline

Status: built (everything below exists in the boilerplate as of commit 871930c); amended 2026-12-22 (when `make sec`
runs), 2026-12-23 (an image scan), 2026-12-27 (a transaction rolls back on a panic) and 2026-12-29 (the scan in CI, weekly)

What a derivative follows from the boilerplate today. Details live in `CLAUDE.md` and `.claude/rules/`.

| Area | Decision | Where |
|---|---|---|
| Layout | Vertical slices, one action per slice, `<domain>/shared` for shared queries | `CLAUDE.md` *Architecture* |
| HTTP | JSON:API 1.1 on both sides: media type middleware (415 / 406), `BindResource`, `ParseQuery`, JSON:API errors | `rules/jsonapi.md` |
| Router | `server.Handlers` struct; graceful shutdown | `CLAUDE.md` |
| Transactions | `tx.Exec` (every slice's `RunInTx`): commit on nil, rollback on an error, **a panic** or `runtime.Goexit` (see the amendment below) | `rules/slice-patterns.md` §3 |
| Logging | `log/slog`, `request_id` + `user_id` on every line, `AccessLog`, detached goroutines | `rules/logging.md` |
| Auth (local users) | bcrypt; ES256 JWT with `typ`; DB-backed refresh rotation + reuse detection; trusted vs untrusted sessions; `password.VerifyOrWaste` | `rules/auth.md` |
| Security | Per-IP limits on register / login, per-email login-failure limit, `TRUSTED_PROXIES` (to be reshaped by 0003) | `rules/auth.md` |
| Runtime | gin release mode unless `ENVIRONMENT=development`; container uid 10001; pagination `MaxPage` | `CLAUDE.md` *Gotchas* |
| Toolchain | go.mod `toolchain` + patch-tagged Dockerfile builder, bumped together | `CLAUDE.md` *Gotchas* |
| Scanning | `make sec` (gosec, semgrep + `.semgrep/`, govulncheck, gitleaks, trivy on the image's OS packages), local-only guard; findings fixed or `#nosec` with a reason; when it runs and the image scan: see the amendments below | `Makefile`, `CLAUDE.md` |
| Lint | `make lint` (staticcheck + golangci-lint), see 0013; `make check` after every change (gofmt, vet, lint, test), see 0014 | `Makefile`, `.golangci.yml`, `staticcheck.conf`, `CLAUDE.md` |
| Tests | Table-driven, `_U` / `_I`, `RunWithDB`, container start retry, behaviour-named cases | `CLAUDE.md` *Testing conventions* |
| Docs for Claude | `.claude/rules/` path-scoped; `slice-patterns.md` independent of any slice | `CLAUDE.md` |

Doesn't apply: the auth rows for a service without local users (machine-to-machine APIs).

## Amended 2026-12-22: when `make sec` runs

The table said what the scan is, not when it runs. A new vulnerability is published against code that hasn't
changed, so a scan run only when someone remembers misses it.

1. **Before every production release**, on the exact commit being released, before it is built. The release waits
   until it is green.
2. **At least once a month on `master`**, even with no release planned: govulncheck reads a live database, and a
   dependency that was clean last month may not be today.
3. **After a dependency or toolchain bump**, in the same piece as the bump.
4. **A finding is handled before the release, never deferred past it:** fixed, or a false positive silenced on its
   own line with the reason (`#nosec` / `nosemgrep` / `.gitleaksignore`, see `CLAUDE.md` *Gotchas*). A govulncheck
   finding in the standard library is fixed by the next Go patch release (go.mod `toolchain`, the Dockerfile builder
   and `RACE_IMAGE`, bumped together); one in a module by `go get <module>@<fixed version>` + `go mod tidy`. Each
   bump is its own small piece with its own commit.
5. **No fixed version yet** (govulncheck lists the vulnerability with no "Fixed in"): the release waits, or the
   maintainer accepts the risk in writing in the release's ticket (which vulnerability, why the code path is
   acceptable for now). The next run checks it again; the acceptance is not carried forward silently.
6. **It stays local-only** (the typed confirmation, `SEC_PASSWORD`): a server gains nothing from the scan. When the
   service gets a CI pipeline, the four tools run there as a job of their own on every merge to the main branch and
   on a monthly schedule, without the confirmation guard (which exists only to stop a run on a server by accident);
   items 1–5 stay the same.

A derivative records where its monthly run is tracked (its own task list); the scan itself needs nothing new in the
code.

## Amended 2026-12-23: the image we ship is scanned too

The four tools read the Go code and the git history. Nothing read the OS packages in the runtime image (Alpine:
musl, busybox, `ca-certificates`), and the image was built on whatever `alpine:latest` a host had cached (0022
item 9 pins it now).

1. **`make sec` gets a fifth step, trivy:** it builds a throwaway image from the `Dockerfile` (tagged
   `<service>_api:sec-scan`, removed afterwards), saves it as a tar and scans it with `trivy image --input`, OS
   packages only (`--pkg-types os`), failing on a MEDIUM, HIGH or CRITICAL finding — the same bar as gosec. It
   builds with a `VERSION` of its own, so the runtime stage's `apk upgrade` runs again (0022 item 9) and the scan
   sees what a release built now would ship. The Go
   code in the image stays govulncheck's: it knows which vulnerable code is actually reachable, trivy only sees
   module versions, and one finding should have one owner.
2. **trivy runs from a Docker image pinned by tag and digest** (`TRIVY_IMAGE` in the Makefile), so there is nothing
   to install and a re-pushed tag can't swap the scanner: trivy's own release images were once replaced by
   malicious ones. It gets the image as a tar on a read-only mount, **never the Docker socket** (which would give
   the scanner root on the host). Its vulnerability database is cached in a named volume. The digest is bumped on
   purpose, from the release's own page.
3. **Items 1–6 of the amendment above apply unchanged:** the scan runs before every production release, monthly
   and after a bump; a finding is handled before the release. A finding with a fixed package in the pinned Alpine
   release's repository disappears on the next build (`apk upgrade`); one that needs a newer Alpine release is fixed
   by bumping the pin (0022 item 9) as its own piece; one with no fixed package yet follows item 5 (the release
   waits, or a written acceptance in the release ticket). There is no ignore file.
4. It needs a running Docker engine, like `make check`; without one the step fails and says so.

## Amended 2026-12-29: the scan runs in CI, weekly

Decision 0037 gives the boilerplate (and every service) a CI pipeline, as item 6 of the 2026-12-22 amendment foresaw.

1. **`make ci_sec` unlocks `make sec` by passing the phrase on its own command line**, so typing `make ci` or
   `make ci_sec` is the deliberate act, as typing `SEC_PASSWORD` is. The guard itself is unchanged and is its own
   target (`make sec_guard`): a `SEC_PASSWORD` from `.env` or the environment still doesn't count. `make ci` is never
   run on a server that runs the app.
2. **The scan runs on every push** (a job of the pipeline) and **weekly on `master`** (Mondays), replacing "at least
   once a month". Items 1 and 3–5 of the 2026-12-22 amendment stay: the release commit's own run must be green, a
   finding is handled before the release, no fixed version = the release waits or a written acceptance.

## Amended 2026-12-27: a transaction rolls back on a panic

Found by the production-readiness audit. `tx.Exec` rolled back when `fn` returned an error, but a panic inside `fn`
skipped both the rollback and the commit. `database/sql` ends a transaction by itself only when its ctx is
cancelled, and no transaction here runs on such a ctx: a service gets the `*gin.Context`, whose `Done` is `nil`
(gin's `ContextWithFallback` is off), and a background job a detached one (`requestid.Detach`: register's work after
its `202`, the password reset request's token). So after any such panic — a request's, recovered into a 500, or a
job's — the connection never went back to the pool (25 of them: 25 such panics stop the API) and the write kept its
locks until the server's `idle_in_transaction_session_timeout` (0025 item 5) closed the session. (Since decision 0046 the `*gin.Context` falls back to
the request's ctx, cancelled when its client hangs up; a panic still cancels neither, so the rollback below is still
the only thing that ends such a transaction.)

1. **`tx.Exec` defers a rollback** that runs unless `Exec` already committed or rolled back: a panic in `fn` or in
   the queries factory, and `runtime.Goexit` (a test's `t.FailNow` inside `fn`), end the transaction too. Nothing is
   recovered: a panic goes on untouched, so recovery and the panic alert (`utility.ReportPanic`) work as before. A
   rollback error on that path is dropped: the panic under way is the failure being reported.
2. Tests: `TestTx_Executor_U` (sqlmock: a panicking `fn`, a panic with a failing rollback, a panicking factory, a
   `Goexit` — each rolls back, the panic keeps its value, every expectation met) and `TestTx_Exec_Panic_I` (real
   Postgres, a background job's ctx and a request's `*gin.Context`: after the panic the pool's in-use count is back
   where it was and the transaction's session is no longer `idle in transaction`). Without the rollback the
   integration test fails (the connection stays out of the pool) and its cleanup hangs on the held lock.
3. A derivative with its own transaction helper (or one copied before this) checks it the same way: a deferred
   rollback that runs unless the transaction already ended.
