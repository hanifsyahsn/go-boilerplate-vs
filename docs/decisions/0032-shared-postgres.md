# 0032 — One Postgres shared between services: a database per service, closed to every other service's roles

Status: built (2026-12-24) — `scripts/postgres/roles.sh`, `internal/platform/db/dbrole`, `docker-compose.yml`,
`Makefile`, `.env.example`, `internal/shared/testhelper/roles.go`. Amends 0022 (item 3: Postgres leaves the
service's compose) and 0025 (items 2–4: the script, `.env.db`, the guard).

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
   drop it and create in `public`), every grant on the database is taken back (`PUBLIC`, a role let in by hand,
   with `CASCADE`), and only the three roles get `CONNECT`. A person's own login that is a member of
   `<prefix>_readonly` still connects (through the membership).
5. **A connection limit per role** (`CONNECTION LIMIT`), from `.env.db`: `DB_MIGRATOR_CONNECTION_LIMIT` (5),
   `DB_SERVICE_CONNECTION_LIMIT` (50 = two replicas of the app's pool of 25), `DB_READONLY_CONNECTION_LIMIT` (10);
   empty means those defaults, anything but a whole number from 1 to 9999 stops the script. It keeps one service (a
   leak, a stuck worker, a runaway client) from taking every connection of the shared instance. The limit counts a
   role's sessions on the whole instance; the superuser has none, so it still gets in. The instance's
   `max_connections` must cover the sum over its services (a host-level setting, not in this repo).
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

## Why
The maintainer chose one shared instance (2026-12-24) so the services of a host use one Postgres together: one
process to size, back up, monitor and upgrade instead of one per service. Sharing it must not undo 0025: on a
shared instance the other services' roles are neighbours, so the database is closed to them, its owner is the
superuser rather than any service role, one service can't exhaust the connections, and the script can't be pointed
at a neighbour's database by mistake.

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
superuser, the read-only role and a role with `CREATE` on `public`).

## Adopting it in a derivative
New service: create its database on the host's shared instance, `make db_roles DB_CONTAINER=<name>`, then
`make migrate_up`. A service that still has its own Postgres container (0025 built or not) moves in this order, dev
first, with the before-state and rollback written down first:

1. Note the before-state: `\du`, `\l` and the table owners, and take a backup dump (`pg_dump -Fc`) from the current
   container. Ask who else connects to the database (a DB client, a report, another service): after step 5 only the
   three roles can.
2. On the shared instance: `createdb -U postgres <db>`.
3. `.env.db`: every key written out with its value, also where it equals the default; remove `POSTGRES_PASSWORD`
   (the shared superuser's password is in no service's files). Copy the script and the `db_roles` / `migrate_*`
   targets of the Makefile (`DB_CONTAINER`, `$$DB_MIGRATE_SOURCE`).
   ```sh
   POSTGRES_USER=postgres
   DB_ROLE_DATABASE=<prefix>_db
   DB_ROLE_PREFIX=<prefix>
   DB_MIGRATOR_PASSWORD=<new random password>
   DB_SERVICE_PASSWORD=<new random password>
   DB_READONLY_PASSWORD=<new random password>
   DB_MIGRATOR_CONNECTION_LIMIT=5
   DB_SERVICE_CONNECTION_LIMIT=50
   DB_READONLY_CONNECTION_LIMIT=10
   DB_MIGRATE_SOURCE=postgresql://<prefix>_migrator:<migrator password>@localhost:5432/<prefix>_db?sslmode=disable
   ```
4. Stop the app (`docker compose stop app`) so that no write lands after the dump, then dump again from the old
   container (`pg_dump -U <its user> -Fc <db>`) and restore that dump on the shared instance as the superuser
   (`pg_restore -U postgres --no-owner --no-acl --exit-on-error -d <db>`: ownership and grants come from the
   script, not the old server).
5. `make db_roles DB_CONTAINER=<shared container>`, then `make migrate_up` → "no change".
6. `.env`: `DB_DRIVER=postgres` and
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

Rollback: put the old compose file back (Postgres service and all), `DB_SOURCE` / `DB_MIGRATE_SOURCE` back to the old
container, and for a service from before 0025 the previous app image too (the guard refuses its superuser
`DB_SOURCE` outside development); `docker compose up -d` (recreate). Writes made on the shared instance meanwhile are
lost unless dumped back. The shared instance's database can stay.
