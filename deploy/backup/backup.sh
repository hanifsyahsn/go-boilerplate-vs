#!/bin/bash
# Daily backup of the host's shared Postgres (decision 0039): every database as its own pg_dump custom-format file,
# the roles without their passwords, each encrypted with age to the people who can restore, kept 7 daily / 4 weekly
# / 3 monthly, copied to BACKUP_REMOTE when it is set. A good run also writes its time for the host's node exporter
# (BACKUP_METRICS_DIR, decision 0038 item 5): the alert BackupTooOld fires when none came for 26 h.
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
# The age public keys (age1…, one per line) of the people who can restore; their private keys never are on the host.
BACKUP_AGE_RECIPIENTS_FILE=${BACKUP_AGE_RECIPIENTS_FILE:-/etc/postgres-backup/recipients.txt}
KEEP_DAILY=${KEEP_DAILY:-7}
KEEP_WEEKLY=${KEEP_WEEKLY:-4}
KEEP_MONTHLY=${KEEP_MONTHLY:-3}
# The day of the run (YYYY-MM-DD); only a test or a drill sets it.
BACKUP_DATE=${BACKUP_DATE:-$(date +%F)}
HOST_LABEL=${HOST_LABEL:-$(uname -n)}
# The node exporter's textfile folder (deploy/observability); empty = no metric written.
BACKUP_METRICS_DIR=${BACKUP_METRICS_DIR-/var/lib/node_exporter/textfile}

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
	# shellcheck disable=SC2012 # only names matching YYYY-MM-DD go on: find would add nothing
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

# root_only PATH: PATH is absolute with no symlink on the way, and it and every folder above it are root's and
# writable by root only (whoever can write to a folder can swap a file in it for another).
root_only() {
	local p m
	p=$(realpath -e -- "$1" 2>/dev/null) && [ "$p" = "$1" ] || return 1
	while :; do
		[ "$(stat -c %u -- "$p")" = 0 ] || return 1
		m=$(stat -c %a -- "$p")
		((8#$m & 8#022)) && return 1
		[ "$p" = / ] && return 0
		p=${p%/*}
		p=${p:-/}
	done
}

# check_recipients: at least one age key, in a file only root can change (whoever adds a key there reads every backup
# after it). A dump is never kept unencrypted.
check_recipients() {
	local f=$BACKUP_AGE_RECIPIENTS_FILE
	# shellcheck disable=SC2015 # meant: complain when either test fails
	[ -f "$f" ] && grep -qE '^age1[0-9a-z]+$' "$f" ||
		{ log "no age key in $f: a dump is never kept unencrypted"; return 1; }
	root_only "$f" ||
		{ log "$f must be root's and writable by root only, as every folder above it, with no symlink on the way"; return 1; }
}

# seal FILE: encrypts it to every recipient as FILE.age and removes the plain file.
seal() {
	age -R "$BACKUP_AGE_RECIPIENTS_FILE" -o "$1.age" "$1"
	rm -f -- "$1"
}

# write_metrics DATABASES: the time of this good run and how many databases it dumped, as postgres_backup.prom in
# BACKUP_METRICS_DIR, replaced whole (a scrape never reads half a file). Readable by the exporter (it runs as
# nobody): the folder 755, the file 644, whatever the unit's umask. Only a good run writes it, so a failed or missed
# night leaves the last good time and its age grows. A failure here is a warning: the backup itself is made.
write_metrics() {
	[ -n "$BACKUP_METRICS_DIR" ] || return 0
	local dir=$BACKUP_METRICS_DIR tmp
	if ! { (umask 022 && mkdir -p -- "$dir") && chmod 755 -- "$dir" && tmp=$(mktemp "$dir/.postgres_backup.XXXXXX") &&
		printf '%s\n' \
			'# HELP postgres_backup_last_success_timestamp_seconds When the last good backup run of this host ended.' \
			'# TYPE postgres_backup_last_success_timestamp_seconds gauge' \
			"postgres_backup_last_success_timestamp_seconds $(date +%s)" \
			'# HELP postgres_backup_databases How many databases the last good backup run dumped.' \
			'# TYPE postgres_backup_databases gauge' \
			"postgres_backup_databases $1" >"$tmp" &&
		chmod 644 -- "$tmp" && mv -f -- "$tmp" "$dir/postgres_backup.prom"; }; then
		[ -n "${tmp:-}" ] && { rm -f -- "$tmp" || true; }
		log "WARNING: the metric for the node exporter was not written to $dir"
	fi
	return 0
}

# fail TEXT: logs it, alerts and exits 1.
fail() {
	log "FAILED: $1"
	alert "FAILED on $BACKUP_DATE: $1. journalctl -u postgres-backup says more."
	exit 1
}

run() {
	[ -n "$PG_CONTAINER" ] || { log "PG_CONTAINER is not set"; return 1; }
	check_keep
	check_recipients
	mkdir -p "$BACKUP_DIR/daily" "$BACKUP_DIR/weekly" "$BACKUP_DIR/monthly"
	chmod 700 "$BACKUP_DIR"

	local day=$BACKUP_DIR/daily/$BACKUP_DATE tmp=$BACKUP_DIR/daily/.$BACKUP_DATE.tmp db
	# What a run that was killed (a timeout, a reboot) left behind, any day's: nothing else runs under the lock.
	rm -rf -- "$BACKUP_DIR"/daily/.*.tmp
	mkdir "$tmp"

	# The superuser of the container (its POSTGRES_USER) over the local socket: no password in this script or its
	# settings.
	local databases
	# shellcheck disable=SC2016 # expanded by the container's sh (its POSTGRES_USER), not here
	databases=$(pg sh -c 'psql -U "${POSTGRES_USER:-postgres}" -d postgres -AtX -c "SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate AND datname <> '"'postgres'"' ORDER BY datname"')
	[ -n "$databases" ] || { log "no database found in $PG_CONTAINER"; return 1; }

	# Plain only in the temp folder (root's, removed on any failure), sealed one by one.
	# shellcheck disable=SC2016 # expanded by the container's sh, not here
	pg sh -c 'pg_dumpall -U "${POSTGRES_USER:-postgres}" --globals-only --no-role-passwords' >"$tmp/globals.sql"
	seal "$tmp/globals.sql"
	for db in $databases; do
		# shellcheck disable=SC2016 # expanded by the container's sh ($1 = the database, passed as an argument)
		pg sh -c 'pg_dump -U "${POSTGRES_USER:-postgres}" -Fc -d "$1"' sh "$db" >"$tmp/$db.dump"
		# A dump pg_restore can't read is no backup: list its contents before it counts (the host can't decrypt it
		# afterwards).
		pg pg_restore --list <"$tmp/$db.dump" >/dev/null
		seal "$tmp/$db.dump"
		log "dumped $db ($(du -h "$tmp/$db.dump.age" | cut -f1), encrypted)"
	done
	# Over the encrypted files: checked on the host or the remote without a key.
	(cd "$tmp" && sha256sum -- *.dump.age globals.sql.age >SHA256SUMS)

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
	local count
	count=$(echo "$databases" | wc -w)
	write_metrics "$count"
	log "done: $count databases in daily/$BACKUP_DATE"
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
# shellcheck disable=SC2015 # meant: fail when either step does
mkdir -p "$BACKUP_DIR" && touch "$BACKUP_DIR/.lock" || fail "can't write to $BACKUP_DIR"
exec 9>>"$BACKUP_DIR/.lock"
flock -n 9 || fail "another run still holds $BACKUP_DIR/.lock"

case "$mode" in
prune)
	prune
	;;
run)
	# However the run ends, its temp folder goes with it: no plain dump outlives the run. A stop (the unit's
	# timeout, a shutdown, Ctrl-C) alerts as well. Set only now, under the lock: a refused second run must not
	# remove the folder of the run that holds it.
	trap 'rm -rf -- "$BACKUP_DIR/daily/.$BACKUP_DATE.tmp"' EXIT
	trap 'fail "the run was stopped (a timeout, a shutdown or a stop), the earlier backups are untouched"' INT TERM HUP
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
	[ "$status" -eq 0 ] || fail "the run stopped, the earlier backups are untouched"
	;;
esac
