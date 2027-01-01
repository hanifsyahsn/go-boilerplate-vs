# 0048 — Postgres through pgx's database/sql driver

Status: **built** (2027-01-01). Decided by the owner on 2026-12-31 (the tier grade's plan toward S: "pgx through
`pgx/v5/stdlib`, database/sql and sqlc kept; `pq.Error` → `pgconn.PgError`; the lib/pq workarounds removed").

## Context
The service opened Postgres with lib/pq (`sql.Open(DB_DRIVER, DB_SOURCE)`, `DB_DRIVER=postgres`). lib/pq is in
maintenance mode, and three of its behaviours had each cost a workaround:
- a connection the server closed (a Postgres restart, `pg_terminate_backend`) failed the query that used it: lib/pq
  answers a reset socket with a `*net.OpError`, not `driver.ErrBadConn`, so database/sql never retried it.
  `/readyz` therefore tried once per idle connection (decision 0042), and every request path could see a burst of
  500s after a database restart, one per dead pooled connection;
- a cancelled query came back as a Postgres error (`57014`), not `context.Canceled`, after a second connection to
  the server to cancel it;
- its dial ignored the context (`sql.Open` with a driver that has no connector).

## Decision
1. **`internal/platform/db/pgdriver`** is the one way to open Postgres: `pgdriver.Open(dsn)` parses the DSN
   (`pgx.ParseConfig`) and opens a database/sql pool over it (`stdlib.OpenDB`, `github.com/jackc/pgx/v5/stdlib`),
   with item 3's two settings. database/sql, sqlc (its database/sql code) and `db/tx` stay as they are.
   `DB_SOURCE` keeps its syntax (a `postgres://` URL or libpq's key=value pairs).
2. **`DB_DRIVER` is gone** from the config: the driver is not a setting. A server's `.env` that still has it loads
   unchanged (the key is ignored), so no server needs an edit for this release.
3. **Two lib/pq behaviours are kept** (`pgdriver.Open`; review r1):
   - **TLS fails closed.** pgx's default `sslmode` (none given) and `prefer` try TLS, then fall back to plaintext: a
     server that drops TLS, or anyone on the path who answers Postgres' unauthenticated SSLRequest with "no", would
     get the password and every row in clear. `Open` drops those plaintext fallbacks, so both act as `require`
     (lib/pq's default; it refused `prefer`). `disable` / `allow` are an explicit choice and stay. A DSN pgx can't
     parse is now an error at `Open` (the password masked), so `main` stops at start.
   - **A timestamptz is read in UTC** (a codec with `ScanLocation: time.UTC` on every connection), as lib/pq gave it
     (offset 0): pgx's default is the process' local zone, so a host or a developer machine with a `TZ` would answer
     `+07:00` where `docs/API.md` promises UTC (`…Z`).
4. **A Postgres error is a `*pgconn.PgError`** (`Code` = the SQLSTATE): register's unique violation, the test-account
   CLI, the role tests.
5. **What pgx fixes, and what it doesn't.** pgx pings a pooled connection idle for over a second before handing it
   out and drops a dead one (`driver.ErrBadConn`: database/sql takes another or dials), so after a restart of
   Postgres a connection that sat idle costs no request an error. A connection used within the last second is handed
   out unchecked: the query is written, the read fails, and that error is not one database/sql may retry (the query
   might have run). So under load a restart still fails some requests, one per such connection, as before.
   - `server.DBReady` **keeps** its try per idle connection (decision 0042) for that case (`TestRouter_Readyz_I`
     fails with one try). Still not `db.PingContext`: database/sql never retries a ping itself.
   - `/readyz` keeps its own context and one check at a time (decision 0042: one caller's hang-up must not cancel
     the check the others wait on); only its comment no longer speaks of lib/pq.
   - `jsonapi.WriteErrorsContext` keeps the request context as the cancel signal (Redis and any other store may
     report a cancel their own way); with pgx a cancelled query is also `context.Canceled` in the chain.
6. **lib/pq stays in go.mod for `pq.Array` only**: sqlc's database/sql code wraps array parameters in it (the
   activity log's batch insert); the array literal it writes is text, which pgx passes to Postgres as any other.
   Its `postgres` driver is never opened: `TestNoOtherDriver_U` fails on a `sql.Open(` or `stdlib.OpenDB(` outside
   `pgdriver.go`, a lib/pq import outside a `sqlc` folder, a `pq.Error` / `pq.ErrorCode` / `pq.QuoteIdentifier`, or
   golang-migrate's `database/postgres` (it opens lib/pq) anywhere in the repo. Leaving it needs sqlc's `pgx/v5` package (pgx's own API,
   not database/sql), a larger change not made here.
7. **A URL `DB_SOURCE` follows libpq's rules** (pgx parses it like libpq): a space in a value is `%20`, never `+`
   (`options=-c%20statement_timeout%3D0`); lib/pq read `+` as a space, pgx passes it on and Postgres refuses the
   connection (`unrecognized configuration parameter "+statement_timeout"`). A server whose `DB_SOURCE` carries
   `options` checks it before this release; key=value form (`options='-c statement_timeout=0'`) is unchanged. lib/pq's
   own keys (`binary_parameters`, `disable_prepared_binary_result`) mean nothing to pgx, which sends them to Postgres
   as settings, and the connection is refused (`42704`): remove them. `sslmode=verify-ca` / `verify-full` behave as
   in libpq (with `sslrootcert`, or the system's roots).
8. **pgx's statement cache stays on** (its default, `cache_statement`: each query is prepared once per connection,
   then runs in one round trip; lib/pq prepared it on every call). A migration that changes the **type** of a column a
   cached query returns makes that query fail once per connection (`cached plan must not change result type`), and
   pgx drops it from the cache. Under expand-then-contract (CLAUDE.md *Gotchas*, decision 0035) a column's type
   isn't changed in place while a release reads it (a new column, a copy, then the old one dropped), so this stays a
   migration done wrong, not a routine cost; a service behind a transaction pooler (PgBouncer) sets
   `default_query_exec_mode=exec` in `DB_SOURCE` instead.
9. **Migrations in tests** run through golang-migrate's `pgx/v5` driver; the `migrate` CLI and `make migrate_*` are
   unchanged (they take `DB_MIGRATE_SOURCE`, a `postgres://` URL, with their own driver).

## Why
- pgx is maintained, and its behaviours above are what the service wants: a dead idle connection is found before
  use, a hang-up ends the query at once (no second connection to cancel it), a dial respects its deadline.
- Through `stdlib` nothing above the driver changes: no query, transaction or mock is rewritten.

## Not chosen
- **sqlc's `pgx/v5` package + `pgxpool`**: every querier, `db/tx`, mock and test helper would change, for no
  behaviour the service needs now.
- **`db.PingContext` for `/readyz`**, or one `SELECT 1`: see item 5, both fail on a connection used within the last
  second (`TestRouter_Readyz_I`).
- **pgx's `OptionShouldPing` set to always ping**: no dead connection would ever fail a query, for one more round
  trip on every query of every request. Not worth it for a restart that happens at a deploy of Postgres.
- **Keeping `DB_DRIVER` and mapping `postgres` to pgx**: a setting that can only have one value.

## Tests
`TestPgx_I` (`db/pgdriver`, a real Postgres: every pooled connection ended, idle over a second → ten queries in a row
succeed; a cancelled query → `context.Canceled` at once and the pool goes on; a Postgres error → `*pgconn.PgError` with
its SQLSTATE — all three fail on lib/pq), `TestRouter_Readyz_I` (after Postgres ended connections used within the last
second the first probe is still ready — fails with one try), the role tests' `options` in a URL (`%20`, `%3D`), `TestConfig_U` (no plaintext fallback for no `sslmode` / `prefer`, key=value and two hosts included; `disable` and
`allow` as asked; a bad DSN's error without its password), the UTC case of `TestPgx_I` (with `time.Local` at +07:00),
`TestNoOtherDriver_U`, config's `DB_DRIVER` cases, the register and role tests on
`pgconn.PgError`, the whole integration suite on pgx (testhelper opens through `pgdriver`).

## Adopting it in a derivative
Add `github.com/jackc/pgx/v5`, copy `internal/platform/db/pgdriver`, replace every `sql.Open(conf.DBDriver, …)` and
`sql.Open("postgres", …)` with `pgdriver.Open`, every `*pq.Error` with `*pgconn.PgError` (a `pq.ErrorCode` is a plain
string now), remove the blank `_ "github.com/lib/pq"` imports and the `DB_DRIVER` key from the config and
`.env.example` (servers' `.env` can keep it). Check each server's `DB_SOURCE` for an `options` with `+` and for lib/pq-only keys (item 7).
Remove a derivative's own lib/pq workaround only with a test that proves pgx makes it unnecessary; keep a retry past
dead connections (item 5). Run the whole integration suite.
