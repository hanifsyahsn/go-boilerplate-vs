#!/usr/bin/env bash
# login_test.sh: make obs_check's end-to-end check of Prometheus' login (decision 0038 item 3). Makes a throwaway
# secrets/ with secrets.sh, runs Prometheus (this folder's prometheus/, the compose file's login flag) and Grafana
# (this folder's provisioning) on a network of their own, then checks what a host relies on:
#   - secrets.sh refuses to run a second time and leaves the first files as they were;
#   - Prometheus answers 401 without a login and with a wrong password, 200 with the right one;
#   - Prometheus scrapes itself with the password file (up{job="prometheus"} = 1);
#   - its external label host is HOST_LABEL's value, expanded (decision 0038 item 5: every alert carries it);
#   - Grafana's Prometheus data source signs in (its health check says OK);
#   - Grafana starts every plugin on its read-only filesystem (a plugin process starts from /tmp, a tmpfs), and
#     neither container logged a write to its read-only filesystem.
# Both run as compose runs them: read-only root filesystem, no capability, no-new-privileges, a volume for their data
# (internal/platform/metrics checks the compose file declares the same).
# Everything it starts is removed at the end, pass or fail. Needs docker and curl.
set -euo pipefail

: "${OBS_PROMETHEUS_IMAGE:?}" "${OBS_GRAFANA_IMAGE:?}"
here=$(cd "$(dirname "$0")" && pwd)
# docker on Windows needs C:/… paths; elsewhere pwd -W doesn't exist.
winpath() { (cd "$1" && (pwd -W 2>/dev/null || pwd)); }
mount_here=$(winpath "$here")
run=obs_login_$$
work=$(mktemp -d)
export MSYS_NO_PATHCONV=1

cleanup() {
	docker rm -f "${run}_prometheus" "${run}_grafana" >/dev/null 2>&1 || true
	docker volume rm "${run}_prometheus_data" "${run}_grafana_data" >/dev/null 2>&1 || true
	docker network rm "$run" >/dev/null 2>&1 || true
	rm -rf -- "$work"
}
trap cleanup EXIT

fail() {
	echo "login check FAILED: $*" >&2
	exit 1
}

# code URL [curl args…]: the HTTP status of a GET.
code() {
	local url=$1
	shift
	curl -s -o /dev/null -w '%{http_code}' -m 5 "$@" "$url" || true
}

# wait_for WHAT SECONDS COMMAND…: runs COMMAND every second until it succeeds.
wait_for() {
	local what=$1 secs=$2
	shift 2
	for _ in $(seq "$secs"); do
		"$@" && return 0
		sleep 1
	done
	fail "$what (waited ${secs}s)"
}

echo "-- secrets.sh"
"$here/secrets.sh" "$work/secrets" >/dev/null
sums=$(cd "$work/secrets" && sha256sum prometheus_password prometheus_web.yml)
if "$here/secrets.sh" "$work/secrets" >/dev/null 2>&1; then fail "secrets.sh ran a second time over existing files"; fi
[ "$(cd "$work/secrets" && sha256sum prometheus_password prometheus_web.yml)" = "$sums" ] ||
	fail "a refused second secrets.sh changed the files"
password=$(cat "$work/secrets/prometheus_password")
secrets=$(winpath "$work/secrets")
flag=$(grep -o -- '--web.config.file=[^ ]*' "$here/docker-compose.yml") || fail "no --web.config.file in docker-compose.yml"

docker network create "$run" >/dev/null
docker run -d --name "${run}_prometheus" --network "$run" --network-alias prometheus -p 127.0.0.1::9090 \
	--read-only --cap-drop ALL --security-opt no-new-privileges:true -v "${run}_prometheus_data:/prometheus" \
	-v "$mount_here/prometheus:/etc/prometheus:ro" \
	-v "$secrets/prometheus_web.yml:/run/secrets/prometheus_web.yml:ro" \
	-v "$secrets/prometheus_password:/run/secrets/prometheus_password:ro" -e HOST_LABEL=check-host \
	"$OBS_PROMETHEUS_IMAGE" --config.file=/etc/prometheus/prometheus.yml --storage.tsdb.path=/prometheus "$flag" >/dev/null
prom=http://$(docker port "${run}_prometheus" 9090/tcp | head -1)

echo "-- prometheus: the login"
ready() { [ "$(code "$prom/-/ready" -u "prometheus:$password")" = 200 ]; }
wait_for "prometheus ready" 60 ready
[ "$(code "$prom/api/v1/status/buildinfo")" = 401 ] || fail "no login was not refused with 401"
[ "$(code "$prom/api/v1/status/buildinfo" -u "prometheus:wrong-$password")" = 401 ] || fail "a wrong password was not refused with 401"
[ "$(code "$prom/-/ready")" = 401 ] || fail "/-/ready answered without a login"
[ "$(code "$prom/api/v1/status/buildinfo" -u "prometheus:$password")" = 200 ] || fail "the right password was not let in"

echo "-- prometheus: scrapes itself with the password file"
self_up() {
	local answer
	answer=$(curl -s -m 5 -u "prometheus:$password" -G --data-urlencode 'query=up{job="prometheus"}' "$prom/api/v1/query") || return 1
	grep -q '"value":\[[0-9.]*,"1"\]' <<<"$answer"
}
wait_for 'up{job="prometheus"} = 1' 60 self_up

echo "-- prometheus: the external label host comes from HOST_LABEL (decision 0038 item 5)"
# /federate carries the external labels, as an alert sent to Alertmanager does: expanded, not the literal \${HOST_LABEL}.
federated=$(curl -s -m 5 -u "prometheus:$password" -G --data-urlencode 'match[]=up{job="prometheus"}' "$prom/federate") || true
grep -q 'host="check-host"' <<<"$federated" || fail "the external label host isn't HOST_LABEL's value: $federated"

echo "-- grafana: the Prometheus data source signs in"
admin=$(LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 24) || true
docker run -d --name "${run}_grafana" --network "$run" -p 127.0.0.1::3000 \
	--read-only --cap-drop ALL --security-opt no-new-privileges:true --tmpfs /tmp -v "${run}_grafana_data:/var/lib/grafana" \
	-e GF_SECURITY_ADMIN_PASSWORD="$admin" -e GF_PLUGINS_PREINSTALL_DISABLED=true \
	-e GF_ANALYTICS_REPORTING_ENABLED=false -e GF_ANALYTICS_CHECK_FOR_UPDATES=false \
	-v "$mount_here/grafana/provisioning:/etc/grafana/provisioning:ro" \
	-v "$mount_here/grafana/dashboards:/etc/grafana/dashboards:ro" \
	-v "$secrets/prometheus_password:/run/secrets/prometheus_password:ro" \
	"$OBS_GRAFANA_IMAGE" >/dev/null
graf=http://$(docker port "${run}_grafana" 3000/tcp | head -1)
grafana_up() { [ "$(code "$graf/api/health")" = 200 ]; }
wait_for "grafana up" 120 grafana_up
health=$(curl -s -m 15 -u "admin:$admin" "$graf/api/datasources/uid/prometheus/health" || true)
grep -q '"status":"OK"' <<<"$health" || fail "grafana's Prometheus data source: $health"
plugin_errors=$(docker logs "${run}_grafana" 2>&1 | grep 'plugin init error' || true)
[ -z "$plugin_errors" ] || fail "grafana couldn't start a plugin (a writable /tmp?): $(head -1 <<<"$plugin_errors")"
for c in prometheus grafana; do
	erofs=$(docker logs "${run}_$c" 2>&1 | grep -i 'read-only file system' || true)
	[ -z "$erofs" ] || fail "$c tried to write outside its volume / tmpfs: $(head -1 <<<"$erofs")"
done

echo "-- login check: all clean"
