#!/bin/sh
# Postgres roles (decisions 0025 and 0032). Run by the superuser inside the Postgres container; safe to run again.
#
#   <prefix>_migrator  owns every table, sequence, function and type in schema public; runs the migrations
#                      (DB_MIGRATE_SOURCE). The only role besides the superuser with CREATE on public.
#   <prefix>_service   the app (DB_SOURCE): SELECT / INSERT / UPDATE / DELETE on the tables, USAGE / SELECT on
#                      the sequences, nothing on schema_migrations. Not superuser, no BYPASSRLS.
#   <prefix>_readonly  people's SQL client: SELECT only, BYPASSRLS (sees every row once RLS is on).
#
# Postgres is one instance shared by several services (decision 0032), each with its own database and roles. Only
# these three roles (and the superuser) may connect to this service's database: by default every login may connect
# to every database. Each role has a connection limit, so one service can't take every connection of the instance.
#
# Run it by hand, once the database exists and before the migrations. A database that already has data is fine: the
# objects the superuser owns move to the migrator.
#   make db_roles                         (local: the container local_postgres)
#   make db_roles DB_CONTAINER=<name>     (= docker exec -i --env-file .env.db <name> sh < scripts/postgres/roles.sh)
# Every run creates what is missing and sets the roles' attributes, passwords, connection limits and grants again,
# so it also rotates a password and takes back a privilege someone granted by hand.
#
# Environment (.env.db): POSTGRES_USER, DB_ROLE_DATABASE, DB_ROLE_PREFIX, DB_MIGRATOR_PASSWORD, DB_SERVICE_PASSWORD,
# DB_READONLY_PASSWORD, and DB_MIGRATOR_CONNECTION_LIMIT / DB_SERVICE_CONNECTION_LIMIT /
# DB_READONLY_CONNECTION_LIMIT (optional: 5, 30 and 10 when unset or empty). The passwords reach psql through the
# environment (\getenv), never on a command line.
# DB_ROLE_DATABASE is never guessed: a shared container's own POSTGRES_DB is another service's database, whose
# tables would move to this service's migrator. For the same reason it must be <prefix> or start with <prefix>_.

roles_main() (
	set -eu
	export LC_ALL=C

	for name in POSTGRES_USER DB_ROLE_DATABASE DB_ROLE_PREFIX DB_MIGRATOR_PASSWORD DB_SERVICE_PASSWORD DB_READONLY_PASSWORD; do
		eval "value=\${$name:-}"
		if [ -z "$value" ]; then
			echo "roles.sh: $name is required" >&2
			exit 1
		fi
	done
	# The whole value, not line by line (grep would pass "app<newline>anything"); C locale: ASCII ranges only.
	prefix_ok=yes
	case "$DB_ROLE_PREFIX" in
	[0-9]* | *[!a-z0-9_]*) prefix_ok=no ;;
	esac
	if [ "$prefix_ok" = no ] || [ "${#DB_ROLE_PREFIX}" -gt 41 ]; then
		echo "roles.sh: DB_ROLE_PREFIX must be lowercase letters, digits and _ (at most 41 characters)" >&2
		exit 1
	fi
	database_ok=no
	case "$DB_ROLE_DATABASE" in
	*[!a-z0-9_]*) ;;
	"$DB_ROLE_PREFIX" | "${DB_ROLE_PREFIX}_"*) database_ok=yes ;;
	esac
	if [ "$database_ok" = no ]; then
		echo "roles.sh: DB_ROLE_DATABASE must be ${DB_ROLE_PREFIX} or start with ${DB_ROLE_PREFIX}_ (lowercase letters, digits and _): is it this service's database?" >&2
		exit 1
	fi
	# The connection limits: a whole number from 1 to 9999 (0 would lock the role out, -1 is no limit at all).
	DB_MIGRATOR_CONNECTION_LIMIT=${DB_MIGRATOR_CONNECTION_LIMIT:-5}
	DB_SERVICE_CONNECTION_LIMIT=${DB_SERVICE_CONNECTION_LIMIT:-30}
	DB_READONLY_CONNECTION_LIMIT=${DB_READONLY_CONNECTION_LIMIT:-10}
	export DB_MIGRATOR_CONNECTION_LIMIT DB_SERVICE_CONNECTION_LIMIT DB_READONLY_CONNECTION_LIMIT
	for name in DB_MIGRATOR_CONNECTION_LIMIT DB_SERVICE_CONNECTION_LIMIT DB_READONLY_CONNECTION_LIMIT; do
		eval "value=\${$name}"
		case "$value" in
		0* | *[!0-9]* | ?????*)
			echo "roles.sh: $name must be a whole number from 1 to 9999" >&2
			exit 1
			;;
		esac
	done

	psql -X -q -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$DB_ROLE_DATABASE" <<'SQL'
\getenv prefix DB_ROLE_PREFIX
\getenv migrator_password DB_MIGRATOR_PASSWORD
\getenv service_password DB_SERVICE_PASSWORD
\getenv readonly_password DB_READONLY_PASSWORD
\getenv migrator_limit DB_MIGRATOR_CONNECTION_LIMIT
\getenv service_limit DB_SERVICE_CONNECTION_LIMIT
\getenv readonly_limit DB_READONLY_CONNECTION_LIMIT
\set migrator :prefix '_migrator'
\set service :prefix '_service'
\set readonly :prefix '_readonly'

-- The passwords are part of the statements below: keep those out of the server's log, whatever it records. Before
-- BEGIN, because a transaction is picked for log_transaction_sample_rate when it starts.
SET log_statement = 'none';
SET log_min_duration_statement = -1;
SET log_min_duration_sample = -1;
SET log_transaction_sample_rate = 0;
SET log_min_error_statement = 'panic';

BEGIN;

-- Roles: created when missing; attributes, passwords and connection limits set on every run. A limit counts the
-- role's sessions on the whole instance; the superuser has none, so it can still get in when a role is at its limit.
SELECT format('CREATE ROLE %I', r)
FROM unnest(ARRAY[:'migrator', :'service', :'readonly']) AS r
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r)
\gexec
SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS CONNECTION LIMIT %s PASSWORD %L',
              :'migrator', :'migrator_limit'::int, :'migrator_password')
\gexec
SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS CONNECTION LIMIT %s PASSWORD %L',
              :'service', :'service_limit'::int, :'service_password')
\gexec
SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION BYPASSRLS CONNECTION LIMIT %s PASSWORD %L',
              :'readonly', :'readonly_limit'::int, :'readonly_password')
\gexec
-- The three roles are members of no role at all: through one (the migrator, a superuser, pg_write_all_data, a group)
-- they would have its power too. A person's login in the read-only role stays. GRANTED BY: since Postgres 16 a REVOKE
-- without it only takes back what the superuser granted.
SELECT format('REVOKE %I FROM %I GRANTED BY %I CASCADE', r.rolname, member.rolname, grantor.rolname)
FROM pg_auth_members m
JOIN pg_roles r ON r.oid = m.roleid
JOIN pg_roles member ON member.oid = m.member
JOIN pg_roles grantor ON grantor.oid = m.grantor
WHERE member.rolname IN (:'migrator', :'service', :'readonly')
\gexec

-- The database: the superuser owns it (its owner could drop it and create in public) and only the three roles
-- connect. Whoever else was let in, PUBLIC (the default) or a role by hand, is taken back.
SELECT format('ALTER DATABASE %I OWNER TO %I', d.datname, current_user)
FROM pg_database d
WHERE d.datname = current_database() AND d.datdba <> current_user::regrole
\gexec
SELECT DISTINCT format('REVOKE ALL ON DATABASE %I FROM %s CASCADE', d.datname,
                       CASE a.grantee WHEN 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END)
FROM pg_database d, aclexplode(coalesce(d.datacl, acldefault('d', d.datdba))) a
WHERE d.datname = current_database() AND a.grantee <> d.datdba
\gexec
SELECT format('GRANT CONNECT ON DATABASE %I TO %I, %I, %I',
              current_database(), :'migrator', :'service', :'readonly')
\gexec

-- Schema public: only the migrator (and the superuser) creates objects in it.
REVOKE CREATE ON SCHEMA public FROM PUBLIC, :"service", :"readonly" CASCADE;
GRANT USAGE, CREATE ON SCHEMA public TO :"migrator";
GRANT USAGE ON SCHEMA public TO :"service", :"readonly";

-- golang-migrate's version table, created here (its own definition, CREATE TABLE IF NOT EXISTS) so that it is
-- the migrator's and outside the default privileges below: the app can't mark a migration dirty or done.
CREATE TABLE IF NOT EXISTS public.schema_migrations (version bigint NOT NULL PRIMARY KEY, dirty boolean NOT NULL);

-- Ownership of everything in public moves to the migrator. Not REASSIGN OWNED BY postgres: the superuser also
-- owns the system catalogs, which can't move. Sequences owned by a column move with their table; objects of an
-- extension stay with it.
SELECT format('ALTER %s %s OWNER TO %I',
              CASE c.relkind WHEN 'v' THEN 'VIEW' WHEN 'm' THEN 'MATERIALIZED VIEW' WHEN 'f' THEN 'FOREIGN TABLE'
                             WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END,
              c.oid::regclass, :'migrator')
FROM pg_class c
WHERE c.relnamespace = 'public'::regnamespace
  AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
  AND c.relowner <> :'migrator'::regrole
  AND NOT EXISTS (SELECT 1 FROM pg_depend d
                  WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid
                    AND (d.deptype = 'e' OR (c.relkind = 'S' AND d.deptype IN ('a', 'i'))))
ORDER BY c.relkind = 'S'
\gexec
SELECT format('ALTER %s %s OWNER TO %I',
              CASE p.prokind WHEN 'p' THEN 'PROCEDURE' WHEN 'a' THEN 'AGGREGATE' ELSE 'FUNCTION' END,
              p.oid::regprocedure, :'migrator')
FROM pg_proc p
WHERE p.pronamespace = 'public'::regnamespace
  AND p.proowner <> :'migrator'::regrole
  AND NOT EXISTS (SELECT 1 FROM pg_depend d
                  WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
\gexec
SELECT format('ALTER %s %s OWNER TO %I', CASE t.typtype WHEN 'd' THEN 'DOMAIN' ELSE 'TYPE' END,
              t.oid::regtype, :'migrator')
FROM pg_type t
WHERE t.typnamespace = 'public'::regnamespace
  AND t.typowner <> :'migrator'::regrole
  AND (t.typtype IN ('e', 'd', 'r')
       OR (t.typtype = 'c' AND (SELECT c.relkind FROM pg_class c WHERE c.oid = t.typrelid) = 'c'))
  AND NOT EXISTS (SELECT 1 FROM pg_depend d
                  WHERE d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e')
\gexec

-- Grants on what exists now: everything taken back first (whatever was granted by hand, MAINTAIN since
-- Postgres 17, a GRANT OPTION and what was passed on with it, a grant to PUBLIC), then exactly these. One
-- transaction: no session sees the gap.
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM PUBLIC, :"service", :"readonly" CASCADE;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM PUBLIC, :"service", :"readonly" CASCADE;

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO :"service";
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO :"service";
REVOKE ALL ON public.schema_migrations FROM :"service";

GRANT SELECT ON ALL TABLES IN SCHEMA public TO :"readonly";
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO :"readonly";

-- The same for every object the migrator creates from now on (the next migrations): taken back first, both the
-- defaults of schema public and those of every schema.
ALTER DEFAULT PRIVILEGES FOR ROLE :"migrator" IN SCHEMA public
    REVOKE ALL ON TABLES FROM PUBLIC, :"service", :"readonly";
ALTER DEFAULT PRIVILEGES FOR ROLE :"migrator" IN SCHEMA public
    REVOKE ALL ON SEQUENCES FROM PUBLIC, :"service", :"readonly";
ALTER DEFAULT PRIVILEGES FOR ROLE :"migrator"
    REVOKE ALL ON TABLES FROM PUBLIC, :"service", :"readonly";
ALTER DEFAULT PRIVILEGES FOR ROLE :"migrator"
    REVOKE ALL ON SEQUENCES FROM PUBLIC, :"service", :"readonly";
ALTER DEFAULT PRIVILEGES FOR ROLE :"migrator" IN SCHEMA public
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO :"service";
ALTER DEFAULT PRIVILEGES FOR ROLE :"migrator" IN SCHEMA public
    GRANT USAGE, SELECT ON SEQUENCES TO :"service";
ALTER DEFAULT PRIVILEGES FOR ROLE :"migrator" IN SCHEMA public
    GRANT SELECT ON TABLES TO :"readonly";
ALTER DEFAULT PRIVILEGES FOR ROLE :"migrator" IN SCHEMA public
    GRANT SELECT ON SEQUENCES TO :"readonly";

COMMIT;
SQL

	echo "roles.sh: roles ${DB_ROLE_PREFIX}_migrator, ${DB_ROLE_PREFIX}_service, ${DB_ROLE_PREFIX}_readonly are set up on ${DB_ROLE_DATABASE}"
)

# A function, called last: sh reads the script from standard input and must have all of it before anything runs.
roles_main
