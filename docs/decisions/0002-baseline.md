# 0002 — Baseline

Status: built (everything below exists in the boilerplate as of commit 871930c); amended 2026-12-22 (when `make sec`
runs)

What a derivative follows from the boilerplate today. Details live in `CLAUDE.md` and `.claude/rules/`.

| Area | Decision | Where |
|---|---|---|
| Layout | Vertical slices, one action per slice, `<domain>/shared` for shared queries | `CLAUDE.md` *Architecture* |
| HTTP | JSON:API 1.1 on both sides: media type middleware (415 / 406), `BindResource`, `ParseQuery`, JSON:API errors | `rules/jsonapi.md` |
| Router | `server.Handlers` struct; graceful shutdown | `CLAUDE.md` |
| Logging | `log/slog`, `request_id` + `user_id` on every line, `AccessLog`, detached goroutines | `rules/logging.md` |
| Auth (local users) | bcrypt; ES256 JWT with `typ`; DB-backed refresh rotation + reuse detection; trusted vs untrusted sessions; `password.VerifyOrWaste` | `rules/auth.md` |
| Security | Per-IP limits on register / login, per-email login-failure limit, `TRUSTED_PROXIES` (to be reshaped by 0003) | `rules/auth.md` |
| Runtime | gin release mode unless `ENVIRONMENT=development`; container uid 10001; pagination `MaxPage` | `CLAUDE.md` *Gotchas* |
| Toolchain | go.mod `toolchain` + patch-tagged Dockerfile builder, bumped together | `CLAUDE.md` *Gotchas* |
| Scanning | `make sec` (gosec, semgrep + `.semgrep/`, govulncheck, gitleaks), local-only guard; findings fixed or `#nosec` with a reason; when it runs: see the amendment below | `Makefile`, `CLAUDE.md` |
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
