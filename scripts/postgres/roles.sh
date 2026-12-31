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
# The service and read-only roles have a statement timeout and an idle-in-transaction timeout in this database
# (decision 0025, amended 2026-12-25): a slow query or a transaction left open can't hold a connection and its locks
# for ever. The migrator has neither (a migration may run long).
#
# Run it by hand, once the database exists and before the migrations. A database that already has data is fine: the
# objects the superuser owns move to the migrator.
#   make db_roles                         (local: the container local_postgres)
#   make db_roles DB_CONTAINER=<name>     (= docker exec -i --env-file .env.db <name> sh < scripts/postgres/roles.sh)
# Every run creates what is missing and sets the roles' attributes, passwords, connection limits, timeouts and grants
# again, so it also rotates a password and takes back a privilege or a setting someone gave by hand.
#
# Environment (.env.db): POSTGRES_USER, DB_ROLE_DATABASE, DB_ROLE_PREFIX, DB_MIGRATOR_PASSWORD, DB_SERVICE_PASSWORD,
# DB_READONLY_PASSWORD, and DB_MIGRATOR_CONNECTION_LIMIT / DB_SERVICE_CONNECTION_LIMIT /
# DB_READONLY_CONNECTION_LIMIT (optional: 5, 30 and 10 when unset or empty), DB_SERVICE_STATEMENT_TIMEOUT /
# DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT / DB_READONLY_STATEMENT_TIMEOUT / DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT
# (optional: 20s, 30s, 5min and 5min when unset or empty). The passwords reach psql through the environment
# (\getenv), never on a command line.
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
	# The timeouts: a whole number from 1 to 9999 and one of Postgres' units ms, s, min or h, from 1ms to 24h (0 would
	# turn the timeout off).
	DB_SERVICE_STATEMENT_TIMEOUT=${DB_SERVICE_STATEMENT_TIMEOUT:-20s}
	DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT=${DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT:-30s}
	DB_READONLY_STATEMENT_TIMEOUT=${DB_READONLY_STATEMENT_TIMEOUT:-5min}
	DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT=${DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT:-5min}
	export DB_SERVICE_STATEMENT_TIMEOUT DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT DB_READONLY_STATEMENT_TIMEOUT \
		DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT
	for name in DB_SERVICE_STATEMENT_TIMEOUT DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT DB_READONLY_STATEMENT_TIMEOUT \
		DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT; do
		eval "value=\${$name}"
		case "$value" in
		*ms) number=${value%ms} unit_ms=1 ;;
		*min) number=${value%min} unit_ms=60000 ;;
		*s) number=${value%s} unit_ms=1000 ;;
		*h) number=${value%h} unit_ms=3600000 ;;
		*) number='' unit_ms=0 ;;
		esac
		case "$number" in
		"" | 0* | *[!0-9]* | ?????*) number= ;;
		esac
		if [ -z "$number" ] || [ $((number * unit_ms)) -gt 86400000 ]; then
			echo "roles.sh: $name must be a whole number from 1 to 9999 and a unit (ms, s, min or h), from 1ms to 24h: 20s, 5min" >&2
			exit 1
		fi
	done

	psql -X -q -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$DB_ROLE_DATABASE" <<'SQL'
\getenv prefix DB_ROLE_PREFIX
\getenv migrator_password DB_MIGRATOR_PASSWORD
\getenv service_password DB_SERVICE_PASSWORD
\getenv readonly_password DB_READONLY_PASSWORD
\getenv migrator_limit DB_MIGRATOR_CONNECTION_LIMIT
\getenv service_limit DB_SERVICE_CONNECTION_LIMIT
\getenv readonly_limit DB_READONLY_CONNECTION_LIMIT
\getenv service_statement_timeout DB_SERVICE_STATEMENT_TIMEOUT
\getenv service_idle_timeout DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT
\getenv readonly_statement_timeout DB_READONLY_STATEMENT_TIMEOUT
\getenv readonly_idle_timeout DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT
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
-- Session settings: whatever was set for the three roles (role-wide, in this database or in any database that isn't
-- this service's) is reset, then each gets its timeouts in this database. Another database of the service (<prefix>
-- or <prefix>_…, a restored copy) keeps its own: it got them from its own run, and resetting them would leave the
-- app there with no timeouts, which dbrole.Guard refuses at its next start. A setting for a role in a database
-- outranks a role-wide and a database-wide one; only a SET in the session itself (or the connection string's
-- options) changes it again, which is how a handler that needs longer raises its own (SET LOCAL statement_timeout in
-- its transaction). The migrator's 0 is written out, so a database-wide timeout can't cut a migration short.
SELECT CASE WHEN s.setdatabase = 0 THEN format('ALTER ROLE %I RESET ALL', r.rolname)
            ELSE format('ALTER ROLE %I IN DATABASE %I RESET ALL', r.rolname, d.datname) END
FROM pg_db_role_setting s
JOIN pg_roles r ON r.oid = s.setrole
LEFT JOIN pg_database d ON d.oid = s.setdatabase
WHERE r.rolname IN (:'migrator', :'service', :'readonly')
  AND (d.datname IS NULL OR d.datname = current_database()
       OR NOT (d.datname = :'prefix' OR starts_with(d.datname, :'prefix' || '_')))
\gexec
SELECT format('ALTER ROLE %I IN DATABASE %I SET %s = %L', t.role, current_database(), t.setting, t.value)
FROM (VALUES (:'migrator', 'statement_timeout', '0'),
             (:'migrator', 'idle_in_transaction_session_timeout', '0'),
             (:'service', 'statement_timeout', :'service_statement_timeout'),
             (:'service', 'idle_in_transaction_session_timeout', :'service_idle_timeout'),
             (:'readonly', 'statement_timeout', :'readonly_statement_timeout'),
             (:'readonly', 'idle_in_transaction_session_timeout', :'readonly_idle_timeout')) AS t (role, setting, value)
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
-- connect. Whoever else was let in, PUBLIC (the default) or a role by hand, is taken back. The superuser by its oid:
-- current_user::regrole would read a name like Ops-Admin as an unquoted identifier and fail.
SELECT format('ALTER DATABASE %I OWNER TO %I', d.datname, current_user)
FROM pg_database d
WHERE d.datname = current_database() AND d.datdba <> (SELECT oid FROM pg_roles WHERE rolname = current_user)
\gexec
SELECT DISTINCT format('REVOKE ALL ON DATABASE %I FROM %s CASCADE', d.datname,
                       CASE a.grantee WHEN 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END)
FROM pg_database d, aclexplode(coalesce(d.datacl, acldefault('d', d.datdba))) a
WHERE d.datname = current_database() AND a.grantee <> d.datdba
\gexec
SELECT format('GRANT CONNECT ON DATABASE %I TO %I, %I, %I',
              current_database(), :'migrator', :'service', :'readonly')
\gexec

-- Schema public: only the migrator (and the superuser) creates objects in it. Every grant but the owner's own is
-- taken back first, whoever holds it (the three roles, a person's login, a group) and whoever gave it: a superuser's
-- REVOKE acts as the owner and only takes back the owner's grants, so a grant passed on by another role goes with
-- that role's CASCADE. PUBLIC keeps its USAGE (Postgres' default), never CREATE. Then exactly these.
SELECT DISTINCT format('REVOKE ALL ON SCHEMA public FROM %s CASCADE', a.grantee::regrole)
FROM pg_namespace n, aclexplode(n.nspacl) a
WHERE n.nspname = 'public' AND a.grantee NOT IN (0, n.nspowner)
\gexec
REVOKE CREATE ON SCHEMA public FROM PUBLIC CASCADE;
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

-- Grants on what exists now: everything but the owner's own taken back first, from every grantee as on the schema
-- (whatever was granted by hand, MAINTAIN since Postgres 17, a GRANT OPTION and what was passed on with it, a grant to
-- PUBLIC or to a person's login), then exactly these. A grantee of one column only counts too: revoking on the table
-- takes back its column privileges. One transaction: no session sees the gap.
SELECT DISTINCT format('REVOKE ALL ON %s %s FROM %s CASCADE', CASE c.relkind WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END,
                       c.oid::regclass, CASE g.grantee WHEN 0 THEN 'PUBLIC' ELSE g.grantee::regrole::text END)
FROM pg_class c
CROSS JOIN LATERAL (SELECT a.grantee FROM aclexplode(c.relacl) a
                    UNION
                    SELECT a.grantee FROM pg_attribute att, aclexplode(att.attacl) a WHERE att.attrelid = c.oid) g
WHERE c.relnamespace = 'public'::regnamespace
  AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
  AND g.grantee <> c.relowner
\gexec

GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO :"service";
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO :"service";
REVOKE ALL ON public.schema_migrations FROM :"service";

GRANT SELECT ON ALL TABLES IN SCHEMA public TO :"readonly";
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO :"readonly";

-- The same for every table and sequence the migrator creates from now on (the next migrations): its default
-- privileges taken back first, from every grantee, both the defaults of schema public and those of any schema.
SELECT DISTINCT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I%s REVOKE ALL ON %s FROM %s', :'migrator',
                       CASE WHEN d.defaclnamespace = 0 THEN ''
                            ELSE ' IN SCHEMA ' || d.defaclnamespace::regnamespace::text END,
                       CASE d.defaclobjtype WHEN 'S' THEN 'SEQUENCES' ELSE 'TABLES' END,
                       CASE a.grantee WHEN 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END)
FROM pg_default_acl d, aclexplode(d.defaclacl) a
WHERE d.defaclrole = :'migrator'::regrole
  AND d.defaclobjtype IN ('r', 'S')
  AND a.grantee <> d.defaclrole
\gexec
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
