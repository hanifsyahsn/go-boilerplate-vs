#!/bin/sh
# Postgres roles (decision 0025). Run by the superuser inside the Postgres container; safe to run again.
#
#   <prefix>_migrator  owns every table, sequence, function and type in schema public; runs the migrations
#                      (DB_MIGRATE_SOURCE). The only role besides the superuser with CREATE on public.
#   <prefix>_service   the app (DB_SOURCE): SELECT / INSERT / UPDATE / DELETE on the tables, USAGE / SELECT on
#                      the sequences, nothing on schema_migrations. Not superuser, no BYPASSRLS.
#   <prefix>_readonly  people's SQL client: SELECT only, BYPASSRLS (sees every row once RLS is on).
#
# A fresh volume runs it by itself (docker-compose.yml mounts it into /docker-entrypoint-initdb.d). On a database
# that already has data, run it by hand — it moves the objects the superuser owns to the migrator:
#   make db_roles   (= docker exec --env-file .env.db go_boilerplate_vs_db sh /docker-entrypoint-initdb.d/10-roles.sh)
# --env-file: the container's own environment is the .env.db it was created with; a password changed since then
# reaches the script only this way.
# Every run creates what is missing and sets the roles' attributes, passwords and grants again, so it also
# rotates a password and takes back a privilege someone granted by hand.
#
# Environment (the postgres service's env_file, .env.db): POSTGRES_USER, POSTGRES_DB, DB_ROLE_PREFIX,
# DB_MIGRATOR_PASSWORD, DB_SERVICE_PASSWORD, DB_READONLY_PASSWORD. The passwords reach psql through the
# environment (\getenv), never on a command line.

roles_main() (
	set -eu
	export LC_ALL=C

	for name in POSTGRES_USER DB_ROLE_PREFIX DB_MIGRATOR_PASSWORD DB_SERVICE_PASSWORD DB_READONLY_PASSWORD; do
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

	psql -X -q -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "${POSTGRES_DB:-$POSTGRES_USER}" <<'SQL'
\getenv prefix DB_ROLE_PREFIX
\getenv migrator_password DB_MIGRATOR_PASSWORD
\getenv service_password DB_SERVICE_PASSWORD
\getenv readonly_password DB_READONLY_PASSWORD
\set migrator :prefix '_migrator'
\set service :prefix '_service'
\set readonly :prefix '_readonly'

BEGIN;

-- Roles: created when missing; attributes and passwords set on every run.
SELECT format('CREATE ROLE %I', r)
FROM unnest(ARRAY[:'migrator', :'service', :'readonly']) AS r
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = r)
\gexec
SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD %L',
              :'migrator', :'migrator_password')
\gexec
SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD %L',
              :'service', :'service_password')
\gexec
SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION BYPASSRLS PASSWORD %L',
              :'readonly', :'readonly_password')
\gexec
-- No role acts as another: a member of the migrator would own the tables too.
SELECT format('REVOKE %I FROM %I', m.roleid::regrole::text, m.member::regrole::text)
FROM pg_auth_members m
WHERE m.roleid::regrole::text IN (:'migrator', :'service', :'readonly')
  AND m.member::regrole::text IN (:'migrator', :'service', :'readonly')
\gexec

-- Schema public: only the migrator (and the superuser) creates objects in it.
REVOKE CREATE ON SCHEMA public FROM PUBLIC, :"service", :"readonly";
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
-- Postgres 17, a GRANT OPTION), then exactly these. One transaction: no session sees the gap.
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM :"service", :"readonly";
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM :"service", :"readonly";

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO :"service";
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO :"service";
REVOKE ALL ON public.schema_migrations FROM :"service";

GRANT SELECT ON ALL TABLES IN SCHEMA public TO :"readonly";
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO :"readonly";

-- The same for every object the migrator creates from now on (the next migrations).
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

	echo "roles.sh: roles ${DB_ROLE_PREFIX}_migrator, ${DB_ROLE_PREFIX}_service, ${DB_ROLE_PREFIX}_readonly are set up"
)

# The image's entrypoint sources a script that isn't executable: the subshell keeps set -eu and exit inside.
roles_main
