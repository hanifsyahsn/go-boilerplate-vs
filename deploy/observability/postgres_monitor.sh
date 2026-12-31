#!/usr/bin/env bash
# postgres_monitor.sh [CONTAINER]: the role the stack's postgres-exporter signs in with (decision 0038 item 5), on the
# host's shared Postgres (decision 0032; CONTAINER, default local_postgres). Once per host, and again after the
# instance was rebuilt or the password file changed; safe to repeat.
#
#   monitor   LOGIN, member of pg_monitor only (reads the instance's statistics and settings, never a table's rows),
#             no other attribute, at most 3 connections, read-only sessions with a 10 s statement timeout. It is the
#             instance's role, not a service's: scripts/postgres/roles.sh never gives it a service's database, and
#             the exporter connects to the `postgres` database only.
#
# The password is secrets/postgres_monitor_password (gitignored, next to secrets.sh's files; OBS_SECRETS_DIR for
# another folder): made here once (32 random characters), kept on every later run, so a rerun sets the role up again
# with the same password. To change it, remove the file, run this again, then
# `docker compose up -d --force-recreate postgres-exporter`.
# The password reaches psql through the environment (docker exec -e, \getenv), never on a command line, and the
# statement that holds it is kept out of the server's log.
set -euo pipefail

container=${1:-local_postgres}
dir=${OBS_SECRETS_DIR:-"$(cd "$(dirname "$0")" && pwd)/secrets"}
file=$dir/postgres_monitor_password

if [ -d "$file" ]; then
	# compose started before this script: Docker made an empty folder, as root, where the file belongs.
	printf -v hint '%q' "$file"
	echo "$file is a folder (docker compose ran before postgres_monitor.sh): docker compose down, sudo rmdir -- $hint, and run this again" >&2
	exit 1
fi
umask 077
if [ ! -e "$file" ]; then
	mkdir -p -- "$dir"
	chmod 700 -- "$dir"
	# 32 characters from [A-Za-z0-9]: about 190 bits.
	password=$(LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 32) || true
	[ "${#password}" -eq 32 ] || { echo "could not read 32 random characters" >&2; exit 1; }
	tmp=$(mktemp "$dir/.new.XXXXXX")
	trap 'rm -f -- "$tmp"' EXIT
	printf '%s' "$password" >"$tmp"
	# Mounted into the exporter, which runs as nobody: readable to it (644); the folder (700) keeps it from the host's
	# other users.
	chmod 644 -- "$tmp"
	mv -- "$tmp" "$file"
	echo "created $file"
fi
PGMON_PASSWORD=$(cat -- "$file")
[ -n "$PGMON_PASSWORD" ] && [[ $PGMON_PASSWORD != *[[:space:]]* ]] ||
	{ echo "$file is empty or holds white space: remove it and run this again" >&2; exit 1; }
export PGMON_PASSWORD

# shellcheck disable=SC2016 # expanded by the container's sh (its POSTGRES_USER), not here
docker exec -i -e PGMON_PASSWORD "$container" sh -c 'psql -X -q -v ON_ERROR_STOP=1 -U "${POSTGRES_USER:-postgres}" -d postgres' <<'SQL'
\getenv password PGMON_PASSWORD
-- No NOTICE on a rerun (the role and its membership already there).
SET client_min_messages = warning;

-- The password is part of a statement below: keep it out of the server's log, whatever it records (as roles.sh).
SET log_statement = 'none';
SET log_min_duration_statement = -1;
SET log_min_duration_sample = -1;
SET log_transaction_sample_rate = 0;
SET log_min_error_statement = 'panic';

BEGIN;
SELECT 'CREATE ROLE monitor' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'monitor')
\gexec
SELECT format('ALTER ROLE monitor WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS INHERIT CONNECTION LIMIT 3 PASSWORD %L',
              :'password')
\gexec
-- pg_monitor and nothing else: a membership given by hand is taken back, whoever granted it (GRANTED BY: since
-- Postgres 16 a REVOKE without it only takes back the superuser's grants, as in roles.sh).
SELECT format('REVOKE %I FROM monitor GRANTED BY %I CASCADE', r.rolname, grantor.rolname)
FROM pg_auth_members m
JOIN pg_roles r ON r.oid = m.roleid
JOIN pg_roles grantor ON grantor.oid = m.grantor
WHERE m.member = 'monitor'::regrole AND r.rolname <> 'pg_monitor'
\gexec
GRANT pg_monitor TO monitor;
-- Its settings are exactly these three: any other, role-wide or in one database, set by hand is reset first.
SELECT CASE WHEN s.setdatabase = 0 THEN 'ALTER ROLE monitor RESET ALL'
            ELSE format('ALTER ROLE monitor IN DATABASE %I RESET ALL', d.datname) END
FROM pg_db_role_setting s LEFT JOIN pg_database d ON d.oid = s.setdatabase
WHERE s.setrole = 'monitor'::regrole
\gexec
-- Its sessions read, briefly: a statistics query that hangs can't hold a connection.
ALTER ROLE monitor SET default_transaction_read_only = on;
ALTER ROLE monitor SET statement_timeout = '10s';
ALTER ROLE monitor SET idle_in_transaction_session_timeout = '10s';
COMMIT;
SQL
echo "role monitor set up on $container (member of pg_monitor, 3 connections at most)"
