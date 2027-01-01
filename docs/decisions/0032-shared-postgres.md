# 0032 — One Postgres shared between services: a database per service, closed to every other service's roles

Status: built (2026-12-24) — `scripts/postgres/roles.sh`, `internal/platform/db/dbrole`, `docker-compose.yml`,
`Makefile`, `.env.example`, `internal/shared/testhelper/roles.go`. Amends 0022 (item 3: Postgres leaves the
service's compose) and 0025 (items 2–4: the script, `.env.db`, the guard). Amended 2026-12-25 (the service role's
default connection limit 50 → 30, the instance's `max_connections` 200). Amended 2026-12-27 (items 9–11: a
merged migration is never edited, `CHECK` lists hold a column's fixed values, every migration round-trips —
`internal/platform/db/migration/roundtrip_integration_test.go`, `testhelper.SetupEmptyDB`).

## Decision
1. **One Postgres instance per host, shared by its services**, not a Postgres container in each service's compose
   — also locally (`local_postgres`, started once with `docker run`, README). It publishes its port on `127.0.0.1`
   only (0022 item 8) and joins `internal_network`, where an app in compose reaches it by container name. The
   instance is set up and upgraded once, outside every service repo; its superuser is the instance's, written in no
   service's files (a service's `.env.db` holds only its name, `POSTGRES_USER`, which `make db_roles` needs).
2. **Each service has its own database and its own three roles** (0025: `<prefix>_migrator`, `<prefix>_service`,
   `<prefix>_readonly`); every database decision (0025 roles and guard, 0026 row level security, the
   `lock_timeout` migrations) applies per service exactly as before. The database is created once by hand
   (`createdb`), before the roles script.
3. **The roles script works on one database, named explicitly: `DB_ROLE_DATABASE`**, required, and it must be
   `<prefix>` or start with `<prefix>_`. It is never taken from `POSTGRES_DB`: on a shared container that is the
   database the container was created for — another service's — whose tables the script would move to this
   service's migrator.
4. **The database is closed to every other login.** Roles are cluster-wide and by default every login may connect
   to every database (`CONNECT` for `PUBLIC`), so another service's role (or a leaked password of one) reached
   this service's tables wherever its grants allowed. Each run: the superuser owns the database (its owner could
   drop it and create in `public`; found by its oid, so a superuser named `Ops-Admin` works too — *fixed 2026-12-28*,
   the name was read as an unquoted identifier and the script stopped), every grant on the database is taken back (`PUBLIC`, a role let in by hand,
   with `CASCADE`), and only the three roles get `CONNECT`. A person's own login that is a member of
   `<prefix>_readonly` still connects (through the membership).
5. **A connection limit per role** (`CONNECTION LIMIT`), from `.env.db`: `DB_MIGRATOR_CONNECTION_LIMIT` (5),
   `DB_SERVICE_CONNECTION_LIMIT` (30 = one replica's pool of 25 + 5 slack), `DB_READONLY_CONNECTION_LIMIT` (10);
   empty means those defaults, anything but a whole number from 1 to 9999 stops the script. It keeps one service (a
   leak, a stuck worker, a runaway client) from taking every connection of the shared instance. The limit counts a
   role's sessions on the whole instance; the superuser has none, so it still gets in. `deploy.sh` stops the old
   container before it starts the new one, so a deploy never holds two pools; a service that runs a second replica
   (which needs `REDIS_URL` first, see the rate limits) raises its limit to 50.
6. **The script is run by hand, never by the container's init**: `make db_roles DB_CONTAINER=<shared container>`
   (default `local_postgres`) pipes it into `docker exec -i --env-file .env.db <container> sh`. The script travels
   on standard input, so it needs no mount in the shared container; its settings come with `--env-file`, so no
   password is on a command line.
7. **The 0025 script and guard were tightened** (gaps found when a service adopted 0025):
   - the three roles are **members of no role at all**: every membership they hold is revoked, `GRANTED BY` its
     grantor (since Postgres 16 a `REVOKE` without it only takes back what the superuser granted) and `CASCADE`.
     Before, only memberships among the three were revoked, so `GRANT postgres` / `pg_write_all_data` / a group
     `TO <prefix>_service` survived a run;
   - **no password reaches the server log**: `log_statement`, the duration and sampled logging, and
     `log_min_error_statement` (a failing `ALTER ROLE` is logged with its text) are switched off for the script's
     session, before `BEGIN` (`log_transaction_sample_rate` is decided when the transaction starts);
   - grants to **`PUBLIC`** on the tables and sequences are taken back, and the migrator's **default privileges are
     reset** first (in `public` and those without `IN SCHEMA`), so a hand-made default grant doesn't survive;
   - every `REVOKE` on the schema, tables and sequences has **`CASCADE`**: a privilege one of the roles passed on
     with a `GRANT OPTION` stopped the whole run with "dependent privileges exist";
   - `make migrate_*` pass `"$$DB_MIGRATE_SOURCE"`: make's echo of the command no longer prints the migrator's
     password;
   - **the guard** (`dbrole.Guard`) reads superuser, `BYPASSRLS` and `CREATE` on `public` **through every role the
     app's login is a member of**, inheriting or only able to `SET ROLE`, not only on the login itself — one
     statement away is the same power.
8. **The instance runs with `max_connections` ≥ services × service limit + about 20** (the migrators, the
   read-only logins, the superuser; Postgres' default is 100, 3 of them reserved): `-c max_connections=200` on its
   `docker run` (README), which covers six services at 30. It is the host's setting, not this repo's: a host with
   more services, or a service with a raised limit, raises it too — by recreating the container with the higher
   `-c` (a command-line `-c` always wins over `ALTER SYSTEM`).
9. **A merged migration is never edited.** Once a migration is on the shared branch (`master` here, a service's
   own shared branch), some database has run it, and migrate never runs a version again: an edit reaches only the
   databases created after it, so two servers on the same version hold different schemas and nothing says so. A
   fix — a wrong default, a forgotten index, a constraint, even a comment — is a new migration. A migration still
   unmerged on its own branch may change. The one exception is a merged **down** file that doesn't undo its up file
   (item 11): it is corrected in place, since a later migration can't change what an earlier down does and no server
   runs a down file unless a release is rolled back.
10. **A column with a fixed set of values is `varchar` with a named `CHECK (col IN (…))`, and that list is the
    source of truth**, not a Postgres `ENUM` type: an enum value can't be removed, and a value added by
    `ALTER TYPE … ADD VALUE` can't be used in the transaction that adds it. The Go constants mirror the list; a new
    value is a new migration that drops and re-adds the named constraint
    (item 9), with the constant in the same change. The database then refuses any value the list doesn't have,
    whatever the code sends.
11. **Every migration round-trips**: on an empty database, each migration's down file takes the schema back to
    exactly what it was before its up file, and the up file, run again, builds the same schema as the first time.
    `TestMigrations_RoundTrip_I` checks it for every file of the folder (it reads the folder, so a new migration
    needs no change to it) by comparing a catalog snapshot: schemas, extensions, relations (row level security,
    persistence, replica identity, storage parameters), columns by name (type, nullability, default, identity,
    generated, collation, comment — not their position: Postgres adds a column only at the end, so a down file that
    adds back a dropped column changes the order and nothing else), table comments, constraints, indexes, triggers,
    functions, sequences and their owning column, views, policies, enum and domain types; golang-migrate's own
    `schema_migrations` is left out. Then, from the top, the down files must leave the empty schema and the up files
    must build the same schema again.

## Why
The maintainer chose one shared instance (2026-12-24) so the services of a host use one Postgres together: one
process to size, back up, monitor and upgrade instead of one per service. Sharing it must not undo 0025: on a
shared instance the other services' roles are neighbours, so the database is closed to them, its owner is the
superuser rather than any service role, one service can't exhaust the connections, and the script can't be pointed
at a neighbour's database by mistake.

## Amended 2026-12-25: the service limit is one replica's, the instance is sized for it
Built first with `DB_SERVICE_CONNECTION_LIMIT` 50 (two replicas of the pool of 25) and no word on the instance's
`max_connections`. The app runs one replica, and a deploy doesn't overlap two pools, so 50 reserved 20
connections per service that nothing used, while the instance stayed at Postgres' default of 100: four services
with a full pool already reach it. Now 30 (item 5) and `max_connections` 200 (item 8). A service that adopted the
first version: `DB_SERVICE_CONNECTION_LIMIT=30` in `.env.db` (unless it runs two replicas), `make db_roles DB_CONTAINER=<shared
container>`, and the instance check of adoption step 2.

## Amended 2026-12-27: migration rules (items 9–11)
Three database conventions were kept by hand and written down nowhere here: a merged migration is never edited, a
`CHECK` list (not an `ENUM` type) holds a column's fixed values, and every down file undoes its up file. A down file
is a release's rollback, run in anger only on the day a release goes wrong: one that leaves a column or a function
behind, or drops one it didn't create, fails then, or leaves a schema the next up can't build on. Items 9–11 make
them rules, the last one with a generic test.

## Tests
`TestRolesScript_FreshDatabase_I` (a new database: what each role can and can't do, ownership, the database owner,
attributes and the default connection limits); `TestRolesScript_SharedPostgres_I` (`testhelper.SetupSharedPostgres`:
a container made for another service, with its own database, roles and tables; every bad setting — database
missing, another service's, a look-alike name, a connection string, prefix, passwords, connection limits — refused
with nothing changed on either database; adopting a superuser-owned database changes no row; the other service's
database untouched; its logins refused here; a login let in by hand refused after the run; a person's login in the
read-only role still reads; ten kinds of hand grants — table / schema / version table, the database, `PUBLIC`,
passed-on grant options, default privileges in `public` and everywhere, memberships of every kind and grantor,
attributes and limits — all taken back on the next run; new limits and a new password take effect; no password in
a server log that records every statement, also for a failing run, with a control password that is logged);
`TestRolesScript_ConnectionLimit_I` (at its limit a role is refused with `53300`, on any database of the instance;
the superuser still connects); `TestGuard_I` (each role, plus logins that can only `SET ROLE` to the migrator, a
superuser, the read-only role and a role with `CREATE` on `public`); `TestMigrations_RoundTrip_I` (item 11: every
migration up, down and up again, one step at a time, then down from the top and up again, each compared by its
catalog snapshot; a down file that leaves a column, a sequence or a changed function behind fails at its own
migration).

## Adopting it in a derivative
New service: create its database on the host's shared instance, `make db_roles DB_CONTAINER=<name>`, then
`make migrate_up`. A service that still has its own Postgres container (0025 built or not) moves in this order, dev
first, with the before-state and rollback written down first:

1. Note the before-state: `\du`, `\l` and the table owners, and take a backup dump (`pg_dump -Fc`) from the current
   container. Ask who else connects to the database (a DB client, a report, another service): after step 5 only the
   three roles can.
2. On the shared instance: `createdb -U postgres <db>`, and check `max_connections` (item 8) with
   `SELECT setting, source FROM pg_settings WHERE name = 'max_connections'`. Below services × service limit +
   about 20 (counting this service) → raise it to at least that, at a quiet moment (every service on it loses its
   connections briefly): source `command line` (started with `-c`, which always wins over `ALTER SYSTEM`) →
   recreate the container with the higher `-c` (same `docker run`, same data volume); otherwise
   `ALTER SYSTEM SET max_connections = <needed>` and `docker restart <shared container>`. Check again: the setting
   must be the new value.
3. `.env.db`: every key written out with its value, also where it equals the default; remove `POSTGRES_PASSWORD`
   (the shared superuser's password is in no service's files). The four timeouts are 0025 item 5 (amended
   2026-12-25): before them, look for queries that already run longer than 20 s (0025's adoption note for item 5). Copy the script and the `db_roles` / `migrate_*`
   targets of the Makefile (`DB_CONTAINER`, `$$DB_MIGRATE_SOURCE`).
   ```sh
   POSTGRES_USER=postgres
   DB_ROLE_DATABASE=<prefix>_db
   DB_ROLE_PREFIX=<prefix>
   DB_MIGRATOR_PASSWORD=<new random password>
   DB_SERVICE_PASSWORD=<new random password>
   DB_READONLY_PASSWORD=<new random password>
   DB_MIGRATOR_CONNECTION_LIMIT=5
   DB_SERVICE_CONNECTION_LIMIT=30
   DB_READONLY_CONNECTION_LIMIT=10
   DB_SERVICE_STATEMENT_TIMEOUT=20s
   DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT=30s
   DB_READONLY_STATEMENT_TIMEOUT=5min
   DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT=5min
   DB_MIGRATE_SOURCE=postgresql://<prefix>_migrator:<migrator password>@localhost:5432/<prefix>_db?sslmode=disable
   ```
4. Stop the app (`docker compose stop app`) so that no write lands after the dump, then dump again from the old
   container (`pg_dump -U <its user> -Fc <db>`) and restore that dump on the shared instance as the superuser
   (`pg_restore -U postgres --no-owner --no-acl --exit-on-error -d <db>`: ownership and grants come from the
   script, not the old server).
5. `make db_roles DB_CONTAINER=<shared container>`, then `make migrate_up` → "no change".
6. `.env`: `DB_DRIVER=postgres` (no longer read since decision 0048: the app always connects through pgx) and
   `DB_SOURCE=postgresql://<prefix>_service:<service password>@<shared container>:5432/<prefix>_db?sslmode=disable`
   (the shared container's name on `internal_network`; `localhost` under `make run`); remove `DB_NAME` / `DB_PORT` /
   `DB_LOCAL_PORT`. In compose (per-line edits on the server's own file): remove the
   Postgres service, its volume and the app's `depends_on` on it; the app joins `internal_network` already (0022
   item 3). `./build.sh && ./deploy.sh` (the new image carries the tightened guard), then `docker stop` the old
   Postgres container: once its service is out of compose, a deploy leaves it running as an orphan. Verify: the app
   starts (the guard passes), login + one write, no `permission denied` in the logs, `psql` as another service's
   role to this database is refused.
7. Keep the old Postgres container stopped, not removed, until the release has run for a while; then remove it and
   its volume (after a last dump).

Items 9–11 (amended 2026-12-27), in any service: write items 9 and 10 into its instruction file; copy
`roundtrip_integration_test.go` into its migration folder, and `testhelper.SetupEmptyDB` with `startPostgres`; run
it. A down file that fails it is corrected in place (item 9's exception); an up file that differs between servers is
fixed by a new migration. A column on a Postgres `ENUM` type stays until a migration of its own moves it to
`varchar` + `CHECK`.

Rollback: put the old compose file back (Postgres service and all), `DB_SOURCE` / `DB_MIGRATE_SOURCE` back to the old
container, and for a service from before 0025 the previous app image too (the guard refuses its superuser
`DB_SOURCE` outside development); `docker compose up -d` (recreate). Writes made on the shared instance meanwhile are
lost unless dumped back. The shared instance's database can stay.
