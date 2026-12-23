# 0026 — Row level security: considered, documented, not the default

Status: accepted (2026-12-23) — documentation only: the pattern is `slice-patterns.md` §10; no table in the
boilerplate has row level security, and no code sets the request's user in Postgres

## Decision
1. **Not on by default.** Access to a row is decided in Go: the owner check in the query (`GetOwnedNote` /
   `LockOwnedNote`, `slice-patterns.md` §1), proven by the "no access → 404" tests (0024), with the app confined to
   rows by its database role (0025). Postgres row level security (RLS) is not enabled on any table here.
2. **When a service should adopt it** — any one of:
   - many people write queries for it (more places where an owner check can be forgotten than tests will catch);
   - several apps or services read and write the same database, so the Go check is not the only door;
   - an audit or compliance requirement asks that the database itself enforce who sees which rows.
3. **How, when adopted** (the full pattern with code is `slice-patterns.md` §10):
   - **Which tables:** the resource tables a signed-in user owns or is scoped to (`notes`, documents, a
     department's records). **Not** `users` or the auth tables (`refresh_tokens`, `auth_sessions`,
     `auth_tokens`, `login_otps`): login, refresh and password reset read them before a user is known.
   - **The request's user reaches Postgres through the transaction:** every request that touches an RLS table
     runs its queries inside one transaction that starts with `SELECT set_config('app.user_id', $1, true)` (the
     `true` makes it local to that transaction). Never a session-level `SET`: the connection goes back to the
     pool and the next request would run as the previous user. A query outside such a transaction sees no rows.
   - **Policies fail closed:** a policy compares the row's owner column with
     `NULLIF(current_setting('app.user_id', true), '')::bigint` — no setting means no rows, not an error and not
     every row. Each table gets `ENABLE` **and** `FORCE ROW LEVEL SECURITY` (the second applies it to the owner,
     the migrator, too), and a `USING` + `WITH CHECK` per command, so a user can neither read nor write another
     user's row, nor move a row to another owner.
   - **Data migrations on such a table** run as the migrator, which owns it but has no `BYPASSRLS` (0025): under
     `FORCE` its `UPDATE` / `DELETE` match no rows **without an error** and its `INSERT` fails. A migration that
     changes rows of an RLS table lifts `FORCE` inside its own transaction —
     `BEGIN; ALTER TABLE … NO FORCE ROW LEVEL SECURITY; <the data change>; ALTER TABLE … FORCE ROW LEVEL SECURITY;
     COMMIT;` — and checks the row count it expected (on a hot-path table also `SET LOCAL lock_timeout`,
     CLAUDE.md *Gotchas*). The `ALTER` holds the table's exclusive lock until the commit, so no request sees it
     without `FORCE`. `FORCE` stays: a connection as the owner (the migrator's DSN, or an app wrongly running as the
     owner in development, where 0025's guard only warns) is still held to the policies.
   - **Roles:** the app's `_service` role stays without `BYPASSRLS` (0025's startup guard refuses it). A
     background job that must see every row (a cleanup, a report) connects as its own role with `BYPASSRLS` and its
     own DSN, added to the roles script by the service that adopts this — never by unsetting the user or a
     "bypass" setting the app could be tricked into setting. `_readonly` already has `BYPASSRLS` (0025).
   - **The Go owner check stays.** RLS is a second line: the query still filters by owner, and the 0024 tests
     still pass — a hidden row is "not found", the same 404.
   - **Tests run as the restricted role** (`testhelper.SetupRolesDB`, connected as `_service`): another user's row
     is invisible to a read, an update and a delete change nothing, an insert with another owner is refused, and a
     query without the setting sees nothing.
   - **Measure** the list and detail queries (`EXPLAIN ANALYZE`) before and after enabling it on a table: the
     owner column needs its index, and a policy that calls a function per row can turn an index scan into a
     sequential one.
4. **Its limits, written down so nobody over-trusts it:**
   - **Weak against SQL injection.** Injected SQL runs inside the same transaction and can call
     `set_config('app.user_id', …)` itself. Parameterised queries (sqlc) stay the defence.
   - **No help against stolen credentials or tokens** (the attacker is that user, RLS shows them that user's
     rows), a compromised host (its DSN has all the app's rows), or a role with `BYPASSRLS`.
   - **Costs every request** on those tables a transaction and one `set_config` round trip.
   - 0024 (tests) and 0025 (roles) come first; RLS without 0025 does nothing — a superuser and any role with
     `BYPASSRLS` always skip it, and a table owner skips it unless the table has `FORCE`.
5. **Considered and left for now: the auth tables in their own schema.** Moving `users` and the auth tables into a
   schema `auth` would let `_readonly` be kept away from password and token hashes, but costs a migration on every
   server and changes the roles script, the startup guard, sqlc and the test helpers. Reconsider it together with
   RLS when a service adopts RLS, or when auth splits into its own service or several apps share one database. A
   smaller step for the hashes is a column `REVOKE` for `_readonly` (0025 item 1).

## Why
Every row-access rule lives in Go. A query that forgets the owner check is an IDOR (OWASP A01: Broken Access
Control); 0024's tests catch the routes that exist, not a forgotten filter in a new query nobody tested. RLS makes
Postgres refuse such a query by itself — but it costs a transaction per request, needs care with the connection
pool and is easy to believe stronger than it is. For a small team on one app, the tests and the roles give most of
the benefit; the decision records when the trade flips and how to do it right then, so a service doesn't invent
its own version (a session-level `SET`, a policy that shows every row when the setting is missing).

## Tests
None here: nothing is built. A service that adopts it writes the tests of item 3 for each table it enables.

## Adopting it in a derivative
Only when one of item 2's conditions holds, after 0024 and 0025. Per table, in this order: an index on the owner
column; the request transaction helper and every query on the table moved inside it (a read outside it would
return nothing once RLS is on — find them all first); the job role with `BYPASSRLS` if a background job reads the
table; then one migration that enables it (`ENABLE` + `FORCE` + the policies; its down disables it and drops the
policies). Before / after: `EXPLAIN ANALYZE` of the list query, the restricted-role tests green. Rollback: the down
migration (the queries in transactions keep working without RLS).
