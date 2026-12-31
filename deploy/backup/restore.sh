#!/bin/bash
# Restore one database dump of backup.sh into a NEW database (decision 0039): it never writes over an existing one.
#
#   restore.sh <db>.dump.age <new database> <age key file>
#
# The key is the private age key of one of the people the backup is encrypted to (BACKUP_AGE_RECIPIENTS_FILE),
# brought onto the host for the restore only. The roles must exist first (scripts/postgres/roles.sh, which also sets
# their passwords: the backup holds none). The dump's owners and grants come back as they were. Putting the copy in
# place of a live database is a separate, deliberate step (deploy/backup/README.md *Restore*).
set -Eeuo pipefail
umask 077

BACKUP_ENV_FILE=${BACKUP_ENV_FILE:-/etc/postgres-backup/backup.env}
if [ -f "$BACKUP_ENV_FILE" ]; then
	set -a
	# shellcheck disable=SC1090
	. "$BACKUP_ENV_FILE"
	set +a
fi
PG_CONTAINER=${PG_CONTAINER:-}

log() { printf '%s restore: %s\n' "$(date '+%F %T')" "$*"; }
die() {
	log "$*"
	exit 1
}

[ $# -eq 3 ] || {
	echo "usage: $0 <db>.dump.age <new database> <age key file>" >&2
	exit 2
}
dump=$1 target=$2 key=$3
[ -n "$PG_CONTAINER" ] || die "PG_CONTAINER is not set"
[ -f "$dump" ] || die "no such file: $dump"
[ -f "$key" ] || die "no such key file: $key"
[[ $target =~ ^[a-z_][a-z0-9_]{0,62}$ ]] || die "the new database's name must be lowercase letters, digits and _"

# The checksum written next to the dump on the day it was made: a damaged or swapped file is refused.
dir=$(cd "$(dirname "$dump")" && pwd) name=$(basename "$dump")
[ -f "$dir/SHA256SUMS" ] || die "no SHA256SUMS next to $name"
# No line for it gives sha256sum nothing to check, which it refuses too.
(cd "$dir" && awk -v n="$name" '$2 == n' SHA256SUMS | sha256sum -c --status) || die "$name doesn't match its SHA256SUMS"

# The whole file once, before anything is created: a key it isn't encrypted to, or a damaged file (age checks every
# chunk), stops here.
age -d -i "$key" -o /dev/null "$dump" 2>/dev/null || die "$name can't be opened with this key (not one it was encrypted to?)"

pg() { docker exec -i "$PG_CONTAINER" "$@"; }
# shellcheck disable=SC2016 # expanded by the container's sh ($1 = the statement, passed as an argument)
psql_super() { pg sh -c 'psql -U "${POSTGRES_USER:-postgres}" -d postgres -AtX -v ON_ERROR_STOP=1 -c "$1"' sh "$1"; }

[ -z "$(psql_super "SELECT 1 FROM pg_database WHERE datname = '$target'")" ] ||
	die "database $target exists: restore into a new name, never over a database"

psql_super "CREATE DATABASE $target"
# A dump that can't be restored whole leaves nothing half-done: the first error stops it and the new database is
# dropped. pg_restore can stop reading before the file's end; the rest is read away (cat) so age never dies on a
# closed pipe (silently: SIGPIPE) and the status is pg_restore's own.
# shellcheck disable=SC2016 # expanded by the container's sh ($1 = the new database, passed as an argument)
if ! age -d -i "$key" "$dump" |
	pg sh -c 'pg_restore -U "${POSTGRES_USER:-postgres}" --exit-on-error -d "$1"; s=$?; cat >/dev/null; exit $s' sh "$target"; then
	psql_super "DROP DATABASE $target" >/dev/null || true
	die "pg_restore failed: $target dropped, nothing restored"
fi
# shellcheck disable=SC2016 # expanded by the container's sh ($1 = the new database, passed as an argument)
tables=$(pg sh -c 'psql -U "${POSTGRES_USER:-postgres}" -d "$1" -AtX -c "SELECT count(*) FROM pg_tables WHERE schemaname = '"'public'"'"' sh "$target")
log "restored $name into $target ($tables tables)"
