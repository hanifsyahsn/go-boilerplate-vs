#!/usr/bin/env bash
# socket_proxy_test.sh: make obs_check's end-to-end check of the docker-socket-proxy's allow list (decision 0038 item 3,
# amended 2026-12-31). Runs the proxy with this folder's socket-proxy/haproxy.cfg.template over the real Docker socket
# (read-only), a container to read, then Loki and Alloy (this folder's configs) on a network of their own, and checks:
#   - the five requests Alloy makes pass (200);
#   - everything else is refused with 403 and never reaches Docker: a container's files (/archive, /export), its
#     stdin (/attach/ws), its processes, stats and changes, other sections, every write, and the same with the path
#     encoded or dotted;
#   - the container a refused stop named is still running;
#   - Alloy, through the proxy, gets that container's log line into Loki, and none of its requests was refused;
#   - the compose file mounts this template over the image's (the test mounts it itself);
#   - none of the three logged a write to its read-only filesystem.
# The proxy, Loki and Alloy run as compose runs them: read-only root filesystem, no capability, no-new-privileges, a
# volume for their data (internal/platform/metrics checks the compose file declares the same).
# Everything it starts is removed at the end, pass or fail. Needs docker and curl.
set -euo pipefail

: "${OBS_SOCKET_PROXY_IMAGE:?}" "${OBS_LOKI_IMAGE:?}" "${OBS_ALLOY_IMAGE:?}"
here=$(cd "$(dirname "$0")" && pwd)
# docker on Windows needs C:/… paths; elsewhere pwd -W doesn't exist.
winpath() { (cd "$1" && (pwd -W 2>/dev/null || pwd)); }
mount_here=$(winpath "$here")
run=obs_proxy_$$
marker="socket-proxy-check-$$-$RANDOM"
export MSYS_NO_PATHCONV=1

cleanup() {
	docker rm -f "${run}_proxy" "${run}_target" "${run}_loki" "${run}_alloy" >/dev/null 2>&1 || true
	docker network rm "$run" >/dev/null 2>&1 || true
	docker volume rm "${run}_loki_data" "${run}_alloy_data" >/dev/null 2>&1 || true
}
trap cleanup EXIT

fail() {
	echo "socket proxy check FAILED: $*" >&2
	exit 1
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

grep -qF -- './socket-proxy/haproxy.cfg.template:/usr/local/etc/haproxy/haproxy.cfg.template:ro' "$here/docker-compose.yml" ||
	fail "docker-compose.yml doesn't mount socket-proxy/haproxy.cfg.template over the image's"

docker network create "$run" >/dev/null
docker run -d --name "${run}_proxy" --network "$run" --network-alias docker-socket-proxy -p 127.0.0.1::2375 \
	--read-only --cap-drop ALL --security-opt no-new-privileges:true --tmpfs /run --tmpfs /tmp \
	-v /var/run/docker.sock:/var/run/docker.sock:ro \
	-v "$mount_here/socket-proxy/haproxy.cfg.template:/usr/local/etc/haproxy/haproxy.cfg.template:ro" \
	"$OBS_SOCKET_PROXY_IMAGE" >/dev/null
# The container to read: prints the marker every second (the proxy's image has a shell).
docker run -d --name "${run}_target" --network "$run" --entrypoint sh "$OBS_SOCKET_PROXY_IMAGE" \
	-c "while true; do echo $marker; sleep 1; done" >/dev/null
proxy=http://$(docker port "${run}_proxy" 2375/tcp | head -1)
target=$(docker inspect -f '{{.Id}}' "${run}_target")

# status METHOD PATH: the HTTP status the proxy answers (curl -o /dev/null; a log stream is cut after 3 s).
status() {
	local method=$1 path=$2 flag=(-X "$1")
	[ "$method" = HEAD ] && flag=(-I)
	curl -s -o /dev/null -w '%{http_code}' -m 3 --path-as-is "${flag[@]}" "$proxy$path" || true
}
ping_ok() { [ "$(status HEAD /_ping)" = 200 ]; }
wait_for "proxy up" 30 ping_ok
api=$(curl -s -m 3 -I "$proxy/_ping" | tr -d '\r' | sed -n 's/^[Aa]pi-[Vv]ersion: //p')
[ -n "$api" ] || fail "no Api-Version header on /_ping"
v=/v$api

echo "-- socket proxy: what Alloy needs passes"
for req in "HEAD /_ping" "GET /_ping" "HEAD $v/_ping" "GET $v/containers/json" "GET $v/containers/$target/json" \
	"GET $v/containers/$target/logs?stdout=1&tail=1" "GET $v/networks"; do
	got=$(status "${req%% *}" "${req#* }")
	[ "$got" = 200 ] || fail "$req answered $got, want 200"
done

echo "-- socket proxy: everything else is refused"
for req in "GET $v/containers/$target/archive?path=/etc/hostname" "HEAD $v/containers/$target/archive?path=/" \
	"GET $v/containers/$target/export" "GET $v/containers/$target/attach/ws?stream=1&stdin=1" \
	"GET $v/containers/$target/top" "GET $v/containers/$target/stats?stream=0" "GET $v/containers/$target/changes" \
	"GET /containers/$target/archive?path=/" "GET $v/containers/$target%2Farchive?path=/" \
	"GET $v/containers/$target/json/../archive?path=/" "GET $v/containers/../images/json" "GET $v/containers/../json" \
	"GET $v/containers/$target/logs/../export" "GET //containers/$target/archive?path=/" \
	"GET $v/images/json" "GET $v/info" "GET $v/version" "GET $v/volumes" "GET $v/events" "GET $v/system/df" \
	"GET $v/networks/$run" "GET $v/exec/x/json" "GET $v/secrets" "GET $v/plugins" \
	"POST $v/containers/$target/stop" "POST $v/containers/create" "POST $v/networks" "DELETE $v/containers/$target" \
	"PUT $v/containers/$target/archive?path=/tmp" "POST $v/build" "OPTIONS $v/containers/json"; do
	got=$(status "${req%% *}" "${req#* }")
	[ "$got" = 403 ] || fail "$req answered $got, want 403"
done
[ "$(docker inspect -f '{{.State.Running}}' "${run}_target")" = true ] || fail "the refused stop stopped the container"

# refused: the 403s in the proxy's log so far (haproxy logs a refusal at once; a log stream only when it ends).
refused() { docker logs "${run}_proxy" 2>&1 | grep -c ' 403 ' || true; }
before=$(refused)
[ "$before" -ge 20 ] || fail "the proxy's log shows $before refusals, the checks above made more (log format changed?)"

echo "-- alloy: reads the container's log through the proxy into loki"
docker run -d --name "${run}_loki" --network "$run" --network-alias loki -p 127.0.0.1::3100 \
	--read-only --cap-drop ALL --security-opt no-new-privileges:true -v "${run}_loki_data:/loki" \
	-v "$mount_here/loki:/etc/loki:ro" "$OBS_LOKI_IMAGE" -config.file=/etc/loki/loki.yml >/dev/null
docker run -d --name "${run}_alloy" --network "$run" --user 473:473 \
	--read-only --cap-drop ALL --security-opt no-new-privileges:true -v "${run}_alloy_data:/var/lib/alloy/data" \
	-v "$mount_here/alloy:/etc/alloy:ro" \
	"$OBS_ALLOY_IMAGE" run --storage.path=/var/lib/alloy/data --disable-reporting /etc/alloy/config.alloy >/dev/null
loki=http://$(docker port "${run}_loki" 3100/tcp | head -1)
in_loki() {
	local answer
	answer=$(curl -s -m 5 -G --data-urlencode "query={container=\"${run}_target\"} |= \"$marker\"" \
		--data-urlencode 'limit=1' "$loki/loki/api/v1/query_range") || return 1
	grep -q "$marker" <<<"$answer"
}
wait_for "the target's log line in loki" 120 in_loki
sleep 16 # one more discovery refresh (refresh_interval 15s)
after=$(refused)
[ "$after" = "$before" ] || fail "the proxy refused $((after - before)) of Alloy's requests: $(docker logs "${run}_proxy" 2>&1 |
	grep ' 403 ' | tail -n $((after - before)) | grep -oE '"[A-Z]+ [^ ]+' | sort -u | tr '\n' ' ')"
for c in proxy loki alloy; do
	erofs=$(docker logs "${run}_$c" 2>&1 | grep -i 'read-only file system' || true)
	[ -z "$erofs" ] || fail "$c tried to write outside its volume / tmpfs: $(head -1 <<<"$erofs")"
done

echo "-- socket proxy check: all clean"
