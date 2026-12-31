#!/usr/bin/env bash
# alert_delivery_test.sh: make obs_check's end-to-end check that an alert reaches Telegram (decision 0038 item 4).
# Runs this folder's alertmanager/ (its config and message template, with two test-only changes: Telegram's address
# points at a stub and the group timers are a second) and a stub of Telegram's Bot API on a network of their own,
# then checks what a host relies on:
#   - a firing alert sent to Alertmanager the way Prometheus sends one becomes one sendMessage call, to the bot whose
#     token is in the secret file, for the chat in the chat id file, as plain text: the state, the rule, the service,
#     the summary and the description;
#   - resolving it sends a RESOLVED message (send_resolved);
#   - a group of two alerts (one rule, one service, two instances) of which one clears says which one: FIRING (1)
#     with the firing one, then "Resolved (1):" with the other;
#   - a send that fails on the network (Telegram unreachable) logs the failure without the bot token: the token is
#     in the URL, and Alertmanager's logs go to Loki;
#   - Alertmanager runs as compose runs it (read-only root filesystem, no capability, no-new-privileges, a volume for
#     its data) and logged neither a write to its read-only filesystem nor a failed notification.
# Everything it starts is removed at the end, pass or fail. Needs docker.
set -euo pipefail

: "${OBS_ALERTMANAGER_IMAGE:?}"
here=$(cd "$(dirname "$0")" && pwd)
# docker on Windows needs C:/… paths; elsewhere pwd -W doesn't exist.
winpath() { (cd "$1" && (pwd -W 2>/dev/null || pwd)); }
run=obs_alerts_$$
work=$(mktemp -d)
export MSYS_NO_PATHCONV=1

cleanup() {
	docker rm -f "${run}_alertmanager" "${run}_telegram" >/dev/null 2>&1 || true
	docker volume rm "${run}_alertmanager_data" >/dev/null 2>&1 || true
	docker network rm "$run" >/dev/null 2>&1 || true
	rm -rf -- "$work"
}
trap cleanup EXIT

fail() {
	echo "alert delivery check FAILED: $*" >&2
	echo "--- what the Telegram stub received:" >&2
	cat "$work/log/requests.log" >&2 2>/dev/null || true
	echo "--- alertmanager's log:" >&2
	docker logs "${run}_alertmanager" >&2 2>&1 || true
	exit 1
}

token="123456789:test-token-only"
chat="-1001234567890"

# The config under test, with only Telegram's address and the timers changed.
mkdir -p "$work/alertmanager" "$work/secrets" "$work/log" "$work/stub"
cp -R "$here/alertmanager/." "$work/alertmanager/"
# awk, not sed: a newline in a sed replacement is GNU only.
awk -v url="http://${run}_telegram:8080" '
	/^  group_wait: / { print "  group_wait: 1s"; next }
	/^  group_interval: / { print "  group_interval: 1s"; next }
	{ print }
	/^      - bot_token_file: / { print "        api_url: " url }
' "$here/alertmanager/alertmanager.yml" >"$work/alertmanager/alertmanager.yml"
for want in "api_url: http://${run}_telegram:8080" "group_wait: 1s" "group_interval: 1s"; do
	grep -qF -- "$want" "$work/alertmanager/alertmanager.yml" || fail "couldn't change the config for the test: $want"
done
printf '%s' "$token" >"$work/secrets/telegram_bot_token"
printf '%s' "$chat" >"$work/secrets/telegram_chat_id"
chmod 644 "$work/secrets/"* # Alertmanager runs as nobody
chmod 777 "$work/log"

# The stub: one request per connection, written to requests.log, answered as the Bot API answers sendMessage.
cat >"$work/stub/answer.sh" <<'STUB'
#!/bin/sh
len=0
while IFS= read -r line; do
	line=$(printf '%s' "$line" | tr -d '\r')
	echo "$line" >>/log/requests.log
	case $line in [Cc]ontent-[Ll]ength:*) len=${line#*: } ;; esac
	[ -z "$line" ] && break
done
head -c "$len" >>/log/requests.log
echo >>/log/requests.log
body='{"ok":true,"result":{"message_id":1,"date":0,"chat":{"id":1,"type":"group"},"text":"ok"}}'
printf 'HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: %s\r\n\r\n%s' "${#body}" "$body"
STUB
chmod 755 "$work/stub/answer.sh"

docker network create "$run" >/dev/null
docker run -d --name "${run}_telegram" --network "$run" --user 0 \
	-v "$(winpath "$work/stub"):/stub:ro" -v "$(winpath "$work/log"):/log" \
	--entrypoint nc "$OBS_ALERTMANAGER_IMAGE" -lk -p 8080 -e /stub/answer.sh >/dev/null

docker volume create "${run}_alertmanager_data" >/dev/null
docker run -d --name "${run}_alertmanager" --network "$run" \
	--read-only --cap-drop ALL --security-opt no-new-privileges:true \
	-v "$(winpath "$work/alertmanager"):/etc/alertmanager:ro" \
	-v "${run}_alertmanager_data:/alertmanager" \
	-v "$(winpath "$work/secrets")/telegram_bot_token:/run/secrets/telegram_bot_token:ro" \
	-v "$(winpath "$work/secrets")/telegram_chat_id:/run/secrets/telegram_chat_id:ro" \
	"$OBS_ALERTMANAGER_IMAGE" --config.file=/etc/alertmanager/alertmanager.yml --storage.path=/alertmanager \
	--cluster.listen-address= >/dev/null

amtool() {
	docker run --rm --network "$run" --entrypoint amtool "$OBS_ALERTMANAGER_IMAGE" \
		--alertmanager.url="http://${run}_alertmanager:9093" "$@"
}
ready=""
for _ in $(seq 1 30); do
	if amtool config show >/dev/null 2>&1; then ready=1; break; fi
	sleep 1
done
[ -n "$ready" ] || fail "alertmanager didn't start"

# wait_for TEXT: until the stub has received TEXT (20 s).
wait_for() {
	for _ in $(seq 1 20); do
		grep -qF -- "$1" "$work/log/requests.log" 2>/dev/null && return 0
		sleep 1
	done
	fail "the stub never received: $1"
}

summary="notes: 9.5% of requests answered 5xx"
description="More than 5% of the answers were 5xx for 10 minutes."
amtool alert add AppHighErrorRate service=notes severity=warning \
	--annotation=summary="$summary" --annotation=description="$description" >/dev/null

wait_for "FIRING (1): AppHighErrorRate"
grep -qF "POST /bot${token}/sendMessage" "$work/log/requests.log" || fail "not sent to the bot of the token file"
grep -qF -- "$chat" "$work/log/requests.log" || fail "not sent to the chat of the chat id file"
grep -qF "AppHighErrorRate — notes" "$work/log/requests.log" || fail "the message doesn't name the rule and the service"
grep -qF -- "$summary" "$work/log/requests.log" || fail "the message doesn't carry the summary"
grep -qF -- "$description" "$work/log/requests.log" || fail "the message doesn't carry the description"
grep -q '"parse_mode":"[A-Za-z]' "$work/log/requests.log" && fail "the message isn't plain text"

# Resolve it: the same alert with an end in the past.
past=$(date -u -d '-1 minute' +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -v-1M +%Y-%m-%dT%H:%M:%SZ)
amtool alert add AppHighErrorRate service=notes severity=warning \
	--annotation=summary="$summary" --annotation=description="$description" --end="$past" >/dev/null
wait_for "RESOLVED: AppHighErrorRate — notes"

# A group of two (DBPoolExhausted is grouped by instance too), then one of them clears.
for inst in app_blue app_green; do
	amtool alert add DBPoolExhausted service=notes instance="$inst" --annotation=summary="pool of $inst full" >/dev/null
done
wait_for "FIRING (2): DBPoolExhausted — notes"
amtool alert add DBPoolExhausted service=notes instance=app_green --annotation=summary="pool of app_green full" \
	--end="$past" >/dev/null
# The message body is one JSON line: newlines are \n in it.
wait_for 'FIRING (1): DBPoolExhausted — notes\n\n- pool of app_blue full\n\nResolved (1):\n- pool of app_green full"'

logs=$(docker logs "${run}_alertmanager" 2>&1)
if echo "$logs" | grep -qi "read-only file system"; then fail "alertmanager wrote to its read-only filesystem"; fi
if echo "$logs" | grep -qi "Notify attempt failed\|Notify for alerts failed"; then fail "a notification failed"; fi

# Telegram unreachable: the failure is logged, the token isn't.
docker rm -f "${run}_telegram" >/dev/null
amtool alert add TokenCheck service=notes --annotation=summary="unreachable" >/dev/null
logged=""
for _ in $(seq 1 20); do
	if docker logs "${run}_alertmanager" 2>&1 | grep -q 'Notify attempt failed.*TokenCheck'; then logged=1; break; fi
	sleep 1
done
[ -n "$logged" ] || fail "a send to an unreachable Telegram logged no failure"
if docker logs "${run}_alertmanager" 2>&1 | grep -qF -- "${token#*:}"; then fail "a failed send logged the bot token"; fi

echo "alert delivery check: firing, resolved and partly resolved alerts reached Telegram as plain text; a failed send logged no token"
