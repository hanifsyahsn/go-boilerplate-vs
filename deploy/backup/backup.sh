#!/bin/bash
# Daily backup of the host's shared Postgres (decision 0039): every database as its own pg_dump custom-format file,
# the roles without their passwords, kept 7 daily / 4 weekly / 3 monthly, copied to BACKUP_REMOTE when it is set.
#
#   backup.sh          one run (the systemd timer starts it every night)
#   backup.sh prune    apply the retention only
#
# Settings: /etc/postgres-backup/backup.env (BACKUP_ENV_FILE for another; see .env.example), or the environment.
# It runs as root (it needs docker); every file it writes is readable by root only: a dump holds every row, password
# hashes included.
set -Eeuo pipefail
umask 077

BACKUP_ENV_FILE=${BACKUP_ENV_FILE:-/etc/postgres-backup/backup.env}
if [ -f "$BACKUP_ENV_FILE" ]; then
	set -a
	# shellcheck disable=SC1090
	. "$BACKUP_ENV_FILE"
	set +a
fi

BACKUP_DIR=${BACKUP_DIR:-/var/backups/postgres}
PG_CONTAINER=${PG_CONTAINER:-}
BACKUP_REMOTE=${BACKUP_REMOTE:-}
KEEP_DAILY=${KEEP_DAILY:-7}
KEEP_WEEKLY=${KEEP_WEEKLY:-4}
KEEP_MONTHLY=${KEEP_MONTHLY:-3}
# The day of the run (YYYY-MM-DD); only a test or a drill sets it.
BACKUP_DATE=${BACKUP_DATE:-$(date +%F)}
HOST_LABEL=${HOST_LABEL:-$(uname -n)}

log() { printf '%s backup: %s\n' "$(date '+%F %T')" "$*"; }

# alert TEXT: a Telegram message when TELEGRAM_BOT_TOKEN and TELEGRAM_CHAT_ID are set. The token goes to curl on
# its standard input (-K -), never on its command line, where every user of the host could read it. -f: a refused
# message (a wrong token or chat, a limit) is logged as not sent.
alert() {
	[ -n "${TELEGRAM_BOT_TOKEN:-}" ] && [ -n "${TELEGRAM_CHAT_ID:-}" ] || return 0
	printf 'url = "https://api.telegram.org/bot%s/sendMessage"\n' "$TELEGRAM_BOT_TOKEN" |
		curl -fsS -m 10 -o /dev/null -K - --data-urlencode "chat_id=$TELEGRAM_CHAT_ID" \
			--data-urlencode "text=[$HOST_LABEL] postgres backup — $1" ||
		log "alert not sent"
}

# keep DIR N: removes all but the N newest entries of DIR (named YYYY-MM-DD, so the name sorts by date).
keep() {
	local dir=$1 n=$2 old
	[ -d "$dir" ] || return 0
	ls -1 "$dir" | { grep -E '^[0-9]{4}-[0-9]{2}-[0-9]{2}$' || true; } | sort | head -n "-$n" | while read -r old; do
		rm -rf -- "${dir:?}/$old"
		log "pruned ${dir##*/}/$old"
	done
}

# check_keep: each KEEP_* is a whole number of 1 or more (0 would prune every backup).
check_keep() {
	local n
	for n in "$KEEP_DAILY" "$KEEP_WEEKLY" "$KEEP_MONTHLY"; do
		[[ $n =~ ^[1-9][0-9]*$ ]] || { log "KEEP_DAILY, KEEP_WEEKLY and KEEP_MONTHLY must be 1 or more"; return 1; }
	done
}

prune() {
	check_keep
	keep "$BACKUP_DIR/daily" "$KEEP_DAILY"
	keep "$BACKUP_DIR/weekly" "$KEEP_WEEKLY"
	keep "$BACKUP_DIR/monthly" "$KEEP_MONTHLY"
}

pg() { docker exec -i "$PG_CONTAINER" "$@"; }

# fail TEXT: logs it, alerts and exits 1.
fail() {
	log "FAILED: $1"
	alert "FAILED on $BACKUP_DATE: $1. journalctl -u postgres-backup says more."
	exit 1
}

run() {
	[ -n "$PG_CONTAINER" ] || { log "PG_CONTAINER is not set"; return 1; }
	check_keep
	mkdir -p "$BACKUP_DIR/daily" "$BACKUP_DIR/weekly" "$BACKUP_DIR/monthly"
	chmod 700 "$BACKUP_DIR"

	local day=$BACKUP_DIR/daily/$BACKUP_DATE tmp=$BACKUP_DIR/daily/.$BACKUP_DATE.tmp db
	# What a run that was killed (a timeout, a reboot) left behind, any day's: nothing else runs under the lock.
	rm -rf -- "$BACKUP_DIR"/daily/.*.tmp
	mkdir "$tmp"

	# The superuser of the container (its POSTGRES_USER) over the local socket: no password in this script or its
	# settings.
	local databases
	databases=$(pg sh -c 'psql -U "${POSTGRES_USER:-postgres}" -d postgres -AtX -c "SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate AND datname <> '"'postgres'"' ORDER BY datname"')
	[ -n "$databases" ] || { log "no database found in $PG_CONTAINER"; return 1; }

	pg sh -c 'pg_dumpall -U "${POSTGRES_USER:-postgres}" --globals-only --no-role-passwords' >"$tmp/globals.sql"
	for db in $databases; do
		pg sh -c 'pg_dump -U "${POSTGRES_USER:-postgres}" -Fc -d "$1"' sh "$db" >"$tmp/$db.dump"
		# A dump pg_restore can't read is no backup: list its contents before it counts.
		pg pg_restore --list <"$tmp/$db.dump" >/dev/null
		log "dumped $db ($(du -h "$tmp/$db.dump" | cut -f1))"
	done
	(cd "$tmp" && sha256sum -- *.dump globals.sql >SHA256SUMS)

	rm -rf -- "$day"
	mv "$tmp" "$day"
	# A Sunday's backup is also the week's, the 1st's also the month's: hard links, no second copy on the disk.
	if [ "$(date -u -d "$BACKUP_DATE" +%u)" = 7 ]; then
		rm -rf -- "$BACKUP_DIR/weekly/$BACKUP_DATE"
		cp -al "$day" "$BACKUP_DIR/weekly/$BACKUP_DATE"
	fi
	if [ "$(date -u -d "$BACKUP_DATE" +%d)" = 01 ]; then
		rm -rf -- "$BACKUP_DIR/monthly/$BACKUP_DATE"
		cp -al "$day" "$BACKUP_DIR/monthly/$BACKUP_DATE"
	fi
	prune

	if [ -n "$BACKUP_REMOTE" ]; then
		# The remote mirrors this folder, pruned days included: -H keeps the weekly / monthly hard links (no second
		# copy there either), --delete-delay deletes only after the new day arrived.
		rsync -aH --delete-delay --exclude '.*' -- "$BACKUP_DIR/" "$BACKUP_REMOTE/"
		log "copied to $BACKUP_REMOTE"
	else
		log "WARNING: no BACKUP_REMOTE: the backups are on this host only, a lost disk loses them too"
	fi
	log "done: $(echo "$databases" | wc -w) databases in daily/$BACKUP_DATE"
}

mode=${1:-run}
case "$mode" in
run | prune) ;;
*)
	echo "usage: $0 [run|prune]" >&2
	exit 2
	;;
esac
# A real day (UTC: no midnight a clock change skips), before anything uses it.
[[ $BACKUP_DATE =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]] && [ "$(date -u -d "$BACKUP_DATE" +%F 2>/dev/null)" = "$BACKUP_DATE" ] ||
	fail "BACKUP_DATE must be a day, YYYY-MM-DD"
# One run or prune at a time. Each step is a plain command, so a full or read-only disk fails here with an alert.
mkdir -p "$BACKUP_DIR" && touch "$BACKUP_DIR/.lock" || fail "can't write to $BACKUP_DIR"
exec 9>>"$BACKUP_DIR/.lock"
flock -n 9 || fail "another run still holds $BACKUP_DIR/.lock"

case "$mode" in
prune)
	prune
	;;
run)
	# In a subshell, not `if ! run`: bash ignores set -e inside a function called as a condition, so a failed
	# pg_dump would go unnoticed.
	# set -e again inside: the subshell inherits the set +e around it.
	set +e
	(
		set -e
		run
	)
	status=$?
	set -e
	if [ "$status" -ne 0 ]; then
		rm -rf -- "$BACKUP_DIR/daily/.$BACKUP_DATE.tmp"
		fail "the run stopped, the earlier backups are untouched"
	fi
	;;
esac
