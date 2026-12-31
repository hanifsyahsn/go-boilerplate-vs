#!/usr/bin/env bash
# exporters_test.sh: make obs_check's end-to-end check of the host's two exporters (decision 0038 item 5). On a
# network of its own it starts a Postgres like the shared one (the test Postgres' pin, every statement logged), runs
# postgres_monitor.sh on it with a throwaway secrets folder, then the exporters as compose runs them (read-only, no
# capability, no-new-privileges, their images' own user), and checks what a host relies on:
#   - postgres_monitor.sh makes the password file (644 in a 700 folder) and the role monitor: LOGIN, member of
#     pg_monitor only, no other attribute, 3 connections, read-only sessions with a 10 s statement timeout; it reads
#     the statistics but not pg_authid (the password hashes) and writes nothing;
#   - a second run keeps the password and takes back what was given by hand (a membership, an attribute);
#   - the password reaches neither the server's log nor the exporter's;
#   - the postgres-exporter signs in with the password file and serves pg_up 1 and what PostgresConnectionsNearLimit
#     reads; with a wrong password it serves pg_up 0;
#   - the node exporter reads the host's file systems and memory through /host, serves a textfile metric shaped like
#     backup.sh's, and nothing about the network;
#   - every node_ / pg_ / postgres_backup_ metric rules/host.yml and the host dashboard read is served by one of them.
# Everything it starts is removed at the end, pass or fail. Needs docker and curl.
set -euo pipefail

: "${OBS_NODE_EXPORTER_IMAGE:?}" "${OBS_POSTGRES_EXPORTER_IMAGE:?}" "${OBS_POSTGRES_IMAGE:?}"
here=$(cd "$(dirname "$0")" && pwd)
winpath() { (cd "$1" && (pwd -W 2>/dev/null || pwd)); }
run=obs_exporters_$$
work=$(mktemp -d)
export MSYS_NO_PATHCONV=1

cleanup() {
	docker rm -f "${run}_pg" "${run}_pgexp" "${run}_pgexp_wrong" "${run}_node" >/dev/null 2>&1 || true
	docker network rm "$run" >/dev/null 2>&1 || true
	rm -rf -- "$work"
}
trap cleanup EXIT

fail() {
	echo "exporters check FAILED: $*" >&2
	for c in pg pgexp pgexp_wrong node; do
		echo "--- ${c}'s log:" >&2
		docker logs "${run}_$c" 2>&1 | tail -20 >&2 || true
	done
	exit 1
}

# metrics CONTAINER PORT: its /metrics, through the port published on 127.0.0.1 (20 s for it to answer).
metrics() {
	local url
	url="http://$(docker port "$1" "$2/tcp" | head -n1)/metrics"
	for _ in $(seq 1 20); do
		curl -fsS -m 5 "$url" 2>/dev/null && return 0
		sleep 1
	done
	fail "$1 served no metrics"
}

psql_super() { docker exec -i "${run}_pg" psql -X -q -At -v ON_ERROR_STOP=1 -U postgres -d postgres "$@"; }
psql_monitor() {
	docker exec -i -e PGPASSWORD="$(cat "$work/secrets/postgres_monitor_password")" "${run}_pg" \
		psql -X -q -At -h 127.0.0.1 -U monitor -d postgres "$@"
}

docker network create "$run" >/dev/null
docker run -d --name "${run}_pg" --network "$run" --network-alias pg -e POSTGRES_PASSWORD=superuser-only-in-this-test \
	"$OBS_POSTGRES_IMAGE" -c log_statement=all -c log_min_duration_statement=0 >/dev/null
ready=""
for _ in $(seq 1 60); do
	# The image restarts once after its init scripts: ask over TCP, which only the final server answers.
	if docker exec "${run}_pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then ready=1; break; fi
	sleep 1
done
[ -n "$ready" ] || fail "postgres didn't start"

# 1. The first run makes the password and the role.
OBS_SECRETS_DIR="$work/secrets" bash "$here/postgres_monitor.sh" "${run}_pg" >/dev/null || fail "postgres_monitor.sh failed"
password=$(cat "$work/secrets/postgres_monitor_password")
[ "${#password}" -eq 32 ] || fail "the password isn't 32 characters"
# File modes only where the file system keeps them (CI, a Linux host): Git Bash on Windows shows every file as 644.
case "$(uname -s)" in
MINGW* | MSYS* | CYGWIN*) echo "exporters check: file modes not checked on $(uname -s)" ;;
*)
	[ "$(stat -c %a "$work/secrets")" = 700 ] || fail "the secrets folder isn't 700"
	[ "$(stat -c %a "$work/secrets/postgres_monitor_password")" = 644 ] || fail "the password file isn't 644 (the exporter runs as nobody)"
	;;
esac

want_role='t|f|f|f|f|f|t|3'
role_sql="SELECT concat_ws('|', rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolreplication, rolbypassrls, rolinherit, rolconnlimit) FROM pg_roles WHERE rolname = 'monitor'"
members_sql="SELECT string_agg(r.rolname, ',' ORDER BY r.rolname) FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid WHERE m.member = 'monitor'::regrole"
[ "$(psql_super -c "$role_sql")" = "$want_role" ] || fail "the role's attributes: $(psql_super -c "$role_sql")"
[ "$(psql_super -c "$members_sql")" = pg_monitor ] || fail "the role's memberships: $(psql_super -c "$members_sql")"

[ "$(psql_monitor -c 'SELECT count(*) > 0 FROM pg_stat_activity WHERE query IS NOT NULL')" = t ] ||
	fail "monitor can't read the statistics"
[ "$(psql_monitor -c 'SHOW default_transaction_read_only')" = on ] || fail "monitor's sessions aren't read-only"
[ "$(psql_monitor -c 'SHOW statement_timeout')" = 10s ] || fail "monitor's statement timeout isn't 10s"
[ "$(psql_monitor -c 'SHOW idle_in_transaction_session_timeout')" = 10s ] || fail "monitor's idle-in-transaction timeout isn't 10s"
psql_monitor -c 'SELECT rolpassword FROM pg_authid' >/dev/null 2>&1 && fail "monitor reads the password hashes"
psql_monitor -c 'CREATE TABLE monitor_wrote_this (id int)' >/dev/null 2>&1 && fail "monitor can create a table"

# 2. A second run keeps the password and takes back what a person gave by hand.
# A grant by another role than the superuser too (Postgres 16+: a plain REVOKE wouldn't take it back), and settings.
psql_super -c 'CREATE ROLE grantor_role CREATEROLE' -c 'GRANT pg_read_server_files TO grantor_role WITH ADMIN OPTION' \
	-c 'ALTER ROLE monitor CREATEDB CONNECTION LIMIT 50' -c "ALTER ROLE monitor SET statement_timeout = '0'" \
	-c "ALTER ROLE monitor IN DATABASE postgres SET work_mem = '1GB'"
psql_super -c 'SET ROLE grantor_role' -c 'GRANT pg_read_server_files TO monitor'
cp "$work/secrets/postgres_monitor_password" "$work/password.before"
OBS_SECRETS_DIR="$work/secrets" bash "$here/postgres_monitor.sh" "${run}_pg" >/dev/null || fail "the second run failed"
cmp -s "$work/password.before" "$work/secrets/postgres_monitor_password" || fail "the second run changed the password"
[ "$(psql_super -c "$role_sql")" = "$want_role" ] || fail "the second run left: $(psql_super -c "$role_sql")"
[ "$(psql_super -c "$members_sql")" = pg_monitor ] || fail "the second run left the memberships: $(psql_super -c "$members_sql")"
[ "$(psql_monitor -c 'SELECT 1')" = 1 ] || fail "monitor can't sign in after the second run"
[ "$(psql_monitor -c 'SHOW statement_timeout')" = 10s ] || fail "the second run left a hand-set statement timeout"
[ "$(psql_monitor -c 'SHOW work_mem')" != 1GB ] || fail "the second run left a hand-set setting in a database"

# A folder where the file belongs (compose ran first) is refused with the way out.
mkdir -p "$work/early/postgres_monitor_password"
if OBS_SECRETS_DIR="$work/early" bash "$here/postgres_monitor.sh" "${run}_pg" >"$work/early.out" 2>&1; then
	fail "a folder in place of the password file was accepted"
fi
grep -q "docker compose ran before postgres_monitor.sh" "$work/early.out" || fail "no hint for the folder: $(cat "$work/early.out")"

# 3. The postgres-exporter, as compose runs it.
secret="$(winpath "$work/secrets")/postgres_monitor_password"
exporter() { # name password-file
	docker run -d --name "$1" --network "$run" -p 127.0.0.1::9187 \
		--read-only --cap-drop ALL --security-opt no-new-privileges:true \
		-e DATA_SOURCE_URI="pg:5432/postgres?sslmode=disable" -e DATA_SOURCE_USER=monitor \
		-v "$2:/run/secrets/postgres_monitor_password:ro" \
		"$OBS_POSTGRES_EXPORTER_IMAGE" --datasource.pass-file=/run/secrets/postgres_monitor_password \
		--web.listen-address=:9187 >/dev/null
}
exporter "${run}_pgexp" "$secret"
got=$(metrics "${run}_pgexp" 9187)
pg_metrics=$got
grep -qE '^pg_up 1$' <<<"$got" || fail "pg_up isn't 1: $(echo "$got" | grep '^pg_up')"
for m in pg_settings_max_connections pg_settings_superuser_reserved_connections pg_stat_activity_count; do
	grep -qE "^$m(\{| )" <<<"$got" || fail "the exporter serves no $m (PostgresConnectionsNearLimit reads it)"
done

printf 'wrong-password' >"$work/wrong"
chmod 644 "$work/wrong"
exporter "${run}_pgexp_wrong" "$(winpath "$work")/wrong"
got=$(metrics "${run}_pgexp_wrong" 9187)
grep -qE '^pg_up 0$' <<<"$got" || fail "a wrong password doesn't serve pg_up 0"

for c in pgexp pgexp_wrong; do
	logs=$(docker logs "${run}_$c" 2>&1)
	if grep -qF -- "$password" <<<"$logs"; then fail "$c logged the password"; fi
	if grep -qi "read-only file system" <<<"$logs"; then fail "$c wrote to its read-only filesystem"; fi
done
grep -qF -- "$password" <<<"$(docker logs "${run}_pg" 2>&1)" && fail "the password reached the server's log"
grep -q "statement: SELECT 1" <<<"$(docker logs "${run}_pg" 2>&1)" || fail "the server's log records no statement: the check above proves nothing"

# 4. The node exporter, as compose runs it, with a textfile like backup.sh's.
mkdir -p "$work/textfile"
printf '%s\n' \
	'# HELP postgres_backup_last_success_timestamp_seconds When the last good backup run of this host ended.' \
	'# TYPE postgres_backup_last_success_timestamp_seconds gauge' \
	'postgres_backup_last_success_timestamp_seconds 1798761600' \
	'# HELP postgres_backup_databases How many databases the last good backup run dumped.' \
	'# TYPE postgres_backup_databases gauge' \
	'postgres_backup_databases 2' >"$work/textfile/postgres_backup.prom"
chmod 755 "$work/textfile"
chmod 644 "$work/textfile/postgres_backup.prom"
# The command is the compose file's, read from it: a flag changed there is tested here.
mapfile -t args < <(awk '
	{ sub(/\r$/, "") }
	/^  node-exporter:$/ { svc = 1; next }
	svc && /^  [a-z]/ { exit }
	svc && /^    command:$/ { cmd = 1; next }
	cmd && /^ *#/ { next }
	cmd && /^      - / { sub(/^      - /, ""); print; next }
	cmd { cmd = 0 }
' "$here/docker-compose.yml")
[ "${#args[@]}" -gt 5 ] || fail "couldn't read the node exporter's command from docker-compose.yml"
node() { # the propagation of the / mount
	docker run -d --name "${run}_node" --network "$run" -p 127.0.0.1::9100 \
		--read-only --cap-drop ALL --security-opt no-new-privileges:true \
		-v "/:/host:$1" -v "$(winpath "$work/textfile"):/textfile:ro" \
		"$OBS_NODE_EXPORTER_IMAGE" "${args[@]}"
}
# rslave as in compose (a disk mounted later shows up); Docker Desktop's VM has no shared / and refuses it.
if ! node ro,rslave >/dev/null 2>"$work/node.err"; then
	grep -q "is not a shared or slave mount" "$work/node.err" || fail "the node exporter didn't start: $(cat "$work/node.err")"
	echo "exporters check: / is not a shared mount here (Docker Desktop): the node exporter runs without rslave"
	docker rm -f "${run}_node" >/dev/null 2>&1 || true
	node ro >/dev/null
fi
got=$(metrics "${run}_node" 9100)
grep -qE '^postgres_backup_last_success_timestamp_seconds 1\.7987616e\+09$' <<<"$got" ||
	fail "the backup's textfile metric isn't served: $(echo "$got" | grep postgres_backup)"
grep -qE '^node_textfile_scrape_error 0$' <<<"$got" || fail "the textfile collector reported an error"
# A real disk (Docker Desktop's VM has no plain / to show, a Linux host does), read from the host's mount table: a
# writable one reads as writable (with the container's own /proc every disk reads read-only under /host:ro, and
# HostDiskAlmostFull, which skips read-only ones, could never fire), and no mount of the container itself shows.
grep -qE '^node_filesystem_avail_bytes\{[^}]*fstype="(ext4|xfs|btrfs)"' <<<"$got" || fail "no disk file system (the disk alert reads it)"
grep -qE '^node_filesystem_readonly\{[^}]*fstype="(ext4|xfs|btrfs)"[^}]*\} 0$' <<<"$got" ||
	fail "every disk reads as read-only: the node exporter reads the container's mount table, not the host's"
grep -qE '^node_filesystem_[a-z_]+\{[^}]*mountpoint="/etc/(hostname|hosts|resolv\.conf)"' <<<"$got" &&
	fail "the container's own bind mounts show as the host's file systems"
grep -qE '^node_memory_MemAvailable_bytes ' <<<"$got" || fail "no MemAvailable (the memory alert reads it)"
grep -qE '^node_vmstat_oom_kill ' <<<"$got" || fail "no oom_kill counter (HostOutOfMemoryKills reads it)"
grep -qE '^node_network_' <<<"$got" && fail "network metrics are served (they'd be the container's own)"

# 5. Every host metric the alert rules and the host dashboard read is one of these two serves (a renamed metric
# would leave a rule silent). pg_stat_activity alone is Postgres' view, named in a description's SQL.
read_by=$(grep -ohE '\b(node|pg|postgres_backup)_[A-Za-z0-9_]+' "$here/prometheus/rules/host.yml" \
	"$here/grafana/dashboards/host-overview.json" | grep -vx pg_stat_activity | sort -u)
[ "$(wc -l <<<"$read_by")" -gt 10 ] || fail "too few host metrics found in the rules and the dashboard: the pattern no longer matches"
for m in $read_by; do
	grep -qE "^$m(\{| )" <<<"$got"$'\n'"$pg_metrics" || fail "$m is read by rules/host.yml or host-overview.json, served by neither exporter"
done

if grep -qi "read-only file system" <<<"$(docker logs "${run}_node" 2>&1)"; then fail "the node exporter wrote to its read-only filesystem"; fi

echo "exporters check: role monitor (pg_monitor only, read-only, kept and enforced on a rerun, no password in a log), postgres-exporter up / refused, node exporter with the backup's textfile metric"
