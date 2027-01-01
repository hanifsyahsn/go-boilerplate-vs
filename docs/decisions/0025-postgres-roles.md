# 0025 — Postgres roles: an owner for migrations, a least-privilege app role, a read-only role

Status: built (2026-12-20) — `scripts/postgres/roles.sh`, `internal/platform/db/dbrole`, `docker-compose.yml`,
`Makefile`, `.env.example`; amended 2026-12-24 by 0032 (one Postgres shared between services: the script works on
`DB_ROLE_DATABASE`, closes the database to other logins, sets connection limits, runs by hand through `make
db_roles`, never at init; the gaps in items 2 and 4 closed — see 0032 item 7); amended 2026-12-25 (item 5: statement
and idle-in-transaction timeouts per role, checked by the guard)

## Decision
1. **Four roles.**
   - `postgres` (the superuser): first setup and emergencies only — never the app, never a day-to-day SQL client.
   - `<prefix>_migrator`: **owns** every table, sequence, function and type in schema `public`, and is the only role
     besides the superuser with `CREATE` on it. Runs the migrations (`make migrate_*` through
     `DB_MIGRATE_SOURCE`), later a CI job. Its DSN is never in the app's environment.
   - `<prefix>_service`: the app (`DB_SOURCE`). Not superuser, no `BYPASSRLS`; `SELECT / INSERT / UPDATE /
     DELETE` on the tables, `USAGE, SELECT` on the sequences, nothing on `schema_migrations`. It can't `DROP`,
     `ALTER`, `TRUNCATE`, disable a trigger, create a table or reset a sequence.
   - `<prefix>_readonly`: people's SQL client. `SELECT` on the tables (and `schema_migrations`), with
     **`BYPASSRLS`** so debugging sees every row once row level security is on (0026). Reached only through
     `127.0.0.1` / an SSH tunnel (0022 item 8). Whole tables by default; withholding secret columns (password and
     token hashes) with column grants is an option a service may take, not the default — every new secret column
     would have to be remembered by hand.
2. **One idempotent script, `scripts/postgres/roles.sh`**, run by the superuser inside the Postgres container. Each
   run creates the roles that are missing; sets their attributes and passwords (so a re-run rotates a changed
   password); removes membership between them (a member of the migrator would own the tables too); revokes
   `CREATE` on `public` from `PUBLIC` and everything on it from every role but its owner (a hand grant, a `GRANT
   OPTION` and what was passed on with it), then grants the migrator `USAGE, CREATE` and the other two `USAGE`; creates golang-migrate's `schema_migrations` with its own definition when
   missing (so the version table is the migrator's and outside the default privileges); moves ownership of every
   object in `public` to the migrator — table by table, never `REASSIGN OWNED BY postgres`, which fails on the
   system catalogs (sequences owned by a column move with their table, partitions move one by one, extension
   objects stay); revokes **everything** on the tables and sequences (their columns too) from every role but their owner (a
   hand grant, Postgres 17's `MAINTAIN`, a `GRANT OPTION`, a grant to a person's login) and grants exactly the above, in
   one transaction; and, after taking back every other default on tables and sequences, sets
   `ALTER DEFAULT PRIVILEGES FOR ROLE <prefix>_migrator`, so every table a later migration creates is the app's
   to use at once. Passwords reach `psql` through the environment (`\getenv`), never a command line.
   (*Fixed 2026-12-28*: only the three roles' and `PUBLIC`'s grants used to be taken back, and only those the owner
   had given — a superuser's `REVOKE` acts as the owner — so a hand `USAGE … WITH GRANT OPTION` on `public`, a grant
   passed on by another role, or one to a person's login in the read-only role survived a run;
   `TestRolesScript_SharedPostgres_I`, *given by hand*.) A prefix
   other than lowercase letters, digits and `_`, or a missing password, stops it before anything changes.
3. **Compose** (*replaced by 0032*: Postgres is no longer in the service's compose, the script runs only through
   `make db_roles`, `.env.db` holds the superuser's name but no password): the Postgres service mounts the script into `/docker-entrypoint-initdb.d` (a fresh volume runs it
   by itself) and reads **`.env.db`** (gitignored; its template is the last block of `.env.example`, split off by
   `make env`): `POSTGRES_USER` / `POSTGRES_PASSWORD`,
   `DB_ROLE_PREFIX`, the three passwords, `DB_MIGRATE_SOURCE`. The app container reads only `.env`, so neither the
   superuser nor the migrator is in its environment. `make` reads both files. `make db_roles` runs the script on
   a database that already has data, with `--env-file .env.db` (the container keeps the `.env.db` it was
   created with, so a changed password reaches the script only this way). `DB_USER` / `DB_PASSWORD` /
   `DB_SOURCE_LOCAL` are gone from `.env`.
4. **Startup guard** (`dbrole.Guard`, in `main` after the ping): the app reads its own role's powers —
   superuser, `BYPASSRLS`, `CREATE` on `public`, owning a table in `public` or being a member of its owner
   (inheriting or only able to `SET ROLE`). Any of
   them **stops the app outside `development`**; in `development` it is a warning, so a local database still on
   the superuser keeps working. A failed check stops the app everywhere.

5. **Timeouts per role** (*amended 2026-12-25*). The script sets, for each role **in this service's database**
   (`ALTER ROLE … IN DATABASE`, which outranks a role-wide and a database-wide setting), `statement_timeout` and
   `idle_in_transaction_session_timeout`: the service `DB_SERVICE_STATEMENT_TIMEOUT` (20s) and
   `DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT` (30s), the read-only role `DB_READONLY_STATEMENT_TIMEOUT` (5min) and
   `DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT` (5min), from `.env.db` (a whole number from 1 to 9999 and a unit `ms` /
   `s` / `min` / `h`, 1ms to 24h — `20s`, not `20000ms` — checked before anything changes); the migrator gets `0` for both, written out, so a database-wide
   default can't cut a migration short. Every other setting of the three roles — role-wide, in this database or in a
   database that isn't this service's — is reset on each run, like a hand grant. Another database of the service
   (`<prefix>` or `<prefix>_…`, a restored copy) keeps its settings — whatever is set there, by its own run or by hand,
   stays until the script runs for that database, as its grants and owners do (*fixed 2026-12-27*: a run
   for a restored copy used to reset the live database's timeouts too, and the guard then refused the app at its
   next start; `TestRolesScript_FreshDatabase_I`). The service's 20 s stays under the HTTP server's 30 s write timeout (0031),
   so the client still gets the JSON:API 500 of a cancelled query (SQLSTATE `57014`); the 30 s idle timeout ends a
   transaction a stuck goroutine left open, with its row locks. A handler that needs longer (an export, a report)
   raises its own for its transaction only: `SET LOCAL statement_timeout = '2min'` as the first statement in its
   `RunInTx` (and widens its write deadline, 0031). A person's own login in the read-only role (item 1) doesn't inherit
   these settings: give it the same with `ALTER ROLE <login> IN DATABASE <db> SET …`. The startup guard (item 4)
   counts a session with either timeout off (`0`) as a problem — the role was not set up by the script, or
   `DB_SOURCE` overrides it (`options=-c statement_timeout=0`; in a URL `options=-c%20statement_timeout%3D0`, a space as
   `%20`, never `+` — decision 0048).

## Why
With one owner / superuser role for everything, a SQL injection or a bug in the app can `DROP` / `ALTER` tables,
disable the `updated_at` triggers, truncate the activity log or mark a migration done. The service role confines
the app to rows. It is also a prerequisite of row level security (0026): a superuser, a table owner and a role with
`BYPASSRLS` all skip it. The guard keeps a server from quietly running on the superuser after the switch was
forgotten — the failure mode this decision exists for. Without timeouts (item 5) one slow query, or a transaction left open,
holds a connection and its locks for ever: a handful of them use up the app's pool of 25 and the API stops answering;
an idle transaction also blocks migrations (their `lock_timeout` gives up) and vacuum.

## Tests
`TestRolesScript_FreshDatabase_I` (what each role can and can't do after init + migrate, ownership, attributes),
`TestRolesScript_ExistingDatabase_I` (adopting superuser-owned tables, sequences, a view, a function, an enum, a
domain; hand grants taken back; a second run changes nothing; a later table is usable at once; password
rotation), `TestRolesScript_BadInput_I`, `TestGuard_I` (each role against the guard, in and outside
development, the warning; since item 5 also a login without the timeouts), `TestRolesScript_Timeouts_I` (a query
cancelled at the role's limit, an idle transaction ended and its row lock released, `SET LOCAL` raising it for one
transaction, the migrator not cut short, a database-wide default changing none of it), `TestGuard_CheckFails_U`, `TestCheck_Problems_U`. `testhelper.SetupRolesDB` starts
Postgres with the script mounted where compose mounts it and migrates as the migrator (since 0032: the script runs
the way `make db_roles` runs it, and the tests above are replaced by 0032's). The other packages' tests
keep one superuser connection (seeding and `TRUNCATE` need it).

## Adopting it in a derivative (a running server)
*Since 0032 (one shared Postgres) a service adopts 0025 and 0032 together, by 0032's steps; the steps below are for
a service that keeps its own Postgres container for now.*
Rename `go_boilerplate_vs` in the script's comment, the Makefile container name and the example prefix. Then on
each server (dev first), with the before-state and rollback written down first:

1. Back up the database (`pg_dump`) and note `\du` and the table owners (`\dt`); note which logins exist besides
   the app's — they keep working (the script doesn't revoke `CONNECT`), but lose `CREATE` on `public`.
2. Write `.env.db` (new random passwords; `POSTGRES_USER` / `POSTGRES_PASSWORD` = the current superuser; the
   prefix). In the Postgres service, with per-line edits: add `env_file: .env.db` and the script mount, **remove**
   `POSTGRES_USER` / `POSTGRES_PASSWORD` from `environment:` (they would override `.env.db`, and become empty
   once step 5 drops `DB_USER` / `DB_PASSWORD`), and change the healthcheck to `pg_isready -U $${POSTGRES_USER}`.
   Check with `docker compose config postgres`, then recreate it (`docker compose up -d postgres`; the data volume
   is untouched) and wait for `healthy`.
3. Run the script once by hand (`make db_roles`, or `docker exec --env-file .env.db <db> sh
   /docker-entrypoint-initdb.d/10-roles.sh`).
4. Point `make migrate_*` at `DB_MIGRATE_SOURCE` and check `make migrate_up` → "no change".
5. Switch `DB_SOURCE` in `.env` to `<prefix>_service`, remove `DB_USER` / `DB_PASSWORD` / `DB_SOURCE_LOCAL` from
   `.env`, deploy (recreate). Verify: the app starts (the guard passes), login + one write, the logs show no
   `permission denied`.
6. Give people `<prefix>_readonly` (or one login each, created by the superuser `WITH LOGIN BYPASSRLS IN ROLE
   <prefix>_readonly` — `BYPASSRLS` isn't inherited) instead of the superuser.

Rollback: `DB_SOURCE` back to the old role **and the previous app image** (the new one's guard refuses the
superuser outside `development`), recreate; ownership can stay with the migrator (the superuser still reads and
writes everything). The compose edits of step 2 can stay. **Item 5 on a server that already runs 0025 / 0032** (dev first): add the four keys to `.env.db`, with their values
written out —

```sh
DB_SERVICE_STATEMENT_TIMEOUT=20s
DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT=30s
DB_READONLY_STATEMENT_TIMEOUT=5min
DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT=5min
```

— look for queries that already run longer than 20 s (`SELECT now() - query_start, left(query, 80) FROM
pg_stat_activity WHERE usename = '<prefix>_service' AND state = 'active' ORDER BY 1 DESC`, the app's slow requests in
its access log; an export or report gets its `SET LOCAL` first), then run the script (`make db_roles
DB_CONTAINER=<shared container>`) **before** deploying the image with the new guard, and recreate the app (settings
are read when a session connects, so the running pool keeps the old ones until then). Check:
`SELECT rolname, setconfig FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole` shows the timeouts, the
app starts (the guard passes), login + one write. Rollback: the previous image (its guard doesn't check timeouts) and,
if a timeout cuts a real query, a larger value in `.env.db` + the script again + recreate.

A derivative that uses another migration table name (`x-migrations-table`)
changes the script's `schema_migrations` lines to match.
