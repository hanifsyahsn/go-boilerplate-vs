#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"

# ./deploy.sh            deploy the image build.sh made (VERSION)
# ./deploy.sh rollback   blue-green only: back to the slot that ran before
#
# DEPLOY_STRATEGY (.env, or the environment first, decision 0035) picks how:
# - recreate (default): stop the running container (SIGTERM, TIMEOUT = 55 s, then SIGKILL), start the new one, then
#   wait until its /healthz on 127.0.0.1:LOCAL_ADDRESS (the port nginx uses) reports VERSION; it fails if it never does.
#   A few seconds with no app behind nginx.
# - bluegreen: start the idle slot (app_blue / app_green), check its /healthz version on the port nginx will use,
#   point nginx's upstream file at it (nginx -t, reload), wait DEPLOY_DRAIN_SECONDS for the old slot's last requests,
#   then SIGTERM it. The old container is stopped, not removed: `./deploy.sh rollback` goes back to it.
#
# VERSION = the image tag to run; it must match the tag build.sh gave (exports don't carry over between scripts).
# APP_VERSION isn't needed here: `docker compose up` only runs the built image, it doesn't build
# (compose falls back to "dev" for the unused build arg). It's what /healthz must report.
VERSION=$(cat VERSION)
export VERSION
APP_VERSION=$(cat VERSION)
CONTAINER_NAME="go_boilerplate_vs_api" # the app service's; the slots add _blue / _green
IMAGE_TAG="go_boilerplate_vs_api:${VERSION}"
TIMEOUT=55      # seconds between SIGTERM and SIGKILL: the app's drain (30 s) + its background work (20 s) + 5 s to exit;
                # docker-compose.yml's stop_grace_period is the same (decision 0022 item 11)
HEALTH_TRIES=30 # /healthz attempts, one a second, each at most 2 s

ACTION=${1:-deploy}

# cfg KEY DEFAULT: the environment's value, else the last KEY=value line of .env (read, never sourced: .env is the
# app's settings, not a script), else DEFAULT.
cfg() {
    local value="${!1:-}"
    if [ -z "$value" ] && [ -f .env ]; then
        value=$(sed -n "s/^$1=//p" .env | tail -n 1)
        value=${value%$'\r'}
        value=${value#\"}
        value=${value%\"}
    fi
    printf '%s' "${value:-$2}"
}

fail() {
    echo "❌ $*" >&2
    exit 1
}

# running NAME / exists NAME: the container by its exact name (a plain name filter also matches name_blue). No pipe
# into `grep -q`: under pipefail, docker writing after grep quit would read as "not running".
running() { [ -n "$(docker ps -q --filter "name=^$1\$" --filter "status=running")" ]; }
# active NAME: running, or crash-looping under the restart policy (unless-stopped; Docker's status is then
# "restarting", not "running"). Only a stop ends that loop: a check for "running" alone would leave it to come back.
active() { [ -n "$(docker ps -q --filter "name=^$1\$" --filter "status=running" --filter "status=restarting")" ]; }
exists() { [ -n "$(docker ps -aq --filter "name=^$1\$")" ]; }

deploy_recreate() {
    # Checked before anything stops: the health check needs it, and compose would refuse to start the app without it.
    APP_PORT=$(cfg LOCAL_ADDRESS "")
    valid_port "$APP_PORT" || fail "LOCAL_ADDRESS must be a port (1-65535), got '$APP_PORT'"

    if active "$CONTAINER_NAME"; then
        # A stop, not a kill: Docker records it as stopped on purpose, so the restart policy (unless-stopped) leaves it
        # down. SIGTERM, then SIGKILL after TIMEOUT if it hasn't exited.
        echo "⏳ Stopping $CONTAINER_NAME (SIGTERM, ${TIMEOUT}s)..."
        docker compose stop --timeout "$TIMEOUT" app
        echo "✅ Old container stopped."
    else
        echo "ℹ️ No running container found, skipping graceful shutdown..."
    fi

    echo "🚀 Starting new version $VERSION..."
    docker compose up -d app

    # The old container is gone, so there is nothing to fall back to: the deploy only says it failed, loudly. The new
    # container is left as it is (the restart policy may still bring it up, e.g. once the database is back).
    echo "🩺 Waiting for 127.0.0.1:$APP_PORT/healthz to report $APP_VERSION..."
    if ! wait_healthy "$APP_PORT" "$APP_VERSION"; then
        echo "Last log lines of $CONTAINER_NAME:" >&2
        docker logs --tail 30 "$CONTAINER_NAME" >&2 || true
        fail "$CONTAINER_NAME did not report version $APP_VERSION on 127.0.0.1:$APP_PORT/healthz (down, or another version):
  it is left running as it is, behind nginx. Fix it, or roll back: put the previous version in VERSION and ./deploy.sh
  (docker images go_boilerplate_vs_api shows which tagged versions are still on this host)"
    fi

    local uid
    uid=$(docker exec "$CONTAINER_NAME" id -u 2>/dev/null) || uid="unknown: docker exec failed"
    echo "🎉 Deployed go_boilerplate_vs_api:${VERSION} (app version ${APP_VERSION}), healthy on 127.0.0.1:$APP_PORT (uid $uid)"
}

# ---- blue-green (decision 0035) ----

compose() { docker compose --profile bluegreen "$@"; }

# A slot is a compose service: app (the stop-start one, live until the first blue-green deploy), app_blue, app_green.
slot_port() {
    case $1 in
        app) printf '%s' "$APP_PORT" ;;
        app_blue) printf '%s' "$BLUE_PORT" ;;
        app_green) printf '%s' "$GREEN_PORT" ;;
    esac
}
slot_container() {
    case $1 in
        app) printf '%s' "$CONTAINER_NAME" ;;
        app_blue) printf '%s' "${CONTAINER_NAME}_blue" ;;
        app_green) printf '%s' "${CONTAINER_NAME}_green" ;;
    esac
}

valid_port() { [[ $1 =~ ^[0-9]{1,5}$ ]] && [ "$1" -ge 1 ] && [ "$1" -le 65535 ]; }

load_bluegreen() {
    APP_PORT=$(cfg LOCAL_ADDRESS "")
    BLUE_PORT=$(cfg LOCAL_ADDRESS_BLUE "")
    GREEN_PORT=$(cfg LOCAL_ADDRESS_GREEN "")
    UPSTREAM_FILE=$(cfg NGINX_UPSTREAM_FILE "")
    DRAIN=$(cfg DEPLOY_DRAIN_SECONDS 35)

    valid_port "$APP_PORT" || fail "LOCAL_ADDRESS must be a port (1-65535), got '$APP_PORT'"
    valid_port "$BLUE_PORT" || fail "LOCAL_ADDRESS_BLUE must be a port (1-65535), got '$BLUE_PORT'"
    valid_port "$GREEN_PORT" || fail "LOCAL_ADDRESS_GREEN must be a port (1-65535), got '$GREEN_PORT'"
    [ "$BLUE_PORT" != "$GREEN_PORT" ] || fail "LOCAL_ADDRESS_BLUE and LOCAL_ADDRESS_GREEN must differ"
    # The upstream port picks the live container, so one port for two containers would pick the wrong one.
    [ "$APP_PORT" != "$BLUE_PORT" ] && [ "$APP_PORT" != "$GREEN_PORT" ] ||
        fail "LOCAL_ADDRESS must differ from LOCAL_ADDRESS_BLUE and LOCAL_ADDRESS_GREEN: the slots start next to app"
    [[ $DRAIN =~ ^[0-9]{1,4}$ ]] || fail "DEPLOY_DRAIN_SECONDS must be a whole number of seconds, got '$DRAIN'"
    [[ $UPSTREAM_FILE == /* ]] || fail "NGINX_UPSTREAM_FILE must be an absolute path, got '$UPSTREAM_FILE'"
    [ -f "$UPSTREAM_FILE" ] ||
        fail "$UPSTREAM_FILE doesn't exist: create it once with the live port (decision 0035, Adopting it)"
    [ -w "$UPSTREAM_FILE" ] || fail "$UPSTREAM_FILE isn't writable by $(id -un): chown it to the deploy user"

    # The live slot = the one port the upstream file names. The file is the only record: no state file of our own.
    local ports
    ports=$(sed -n 's/^[[:space:]]*server[[:space:]]\{1,\}127\.0\.0\.1:\([0-9]\{1,5\}\)[[:space:]]*;.*$/\1/p' \
        "$UPSTREAM_FILE")
    [ "$(printf '%s\n' "$ports" | grep -c .)" -eq 1 ] ||
        fail "$UPSTREAM_FILE must hold exactly one 'server 127.0.0.1:<port>;' line"
    case $ports in
        "$BLUE_PORT") LIVE=app_blue ;;
        "$GREEN_PORT") LIVE=app_green ;;
        "$APP_PORT") LIVE=app ;;
        *) fail "$UPSTREAM_FILE names port $ports: none of LOCAL_ADDRESS, LOCAL_ADDRESS_BLUE, LOCAL_ADDRESS_GREEN" ;;
    esac
}

# nginx is reloaded as root. With a sudoers line for `nginx -t` / `nginx -s reload` (a CI runner) nothing is asked;
# at a terminal without one, the sudo password is asked once, here, so nothing stops halfway. Without either, stop
# before anything changed.
need_sudo() {
    if sudo -n nginx -t >/dev/null 2>&1; then
        return
    fi
    if [ -t 0 ]; then
        echo "🔑 nginx is reloaded as root: sudo asks for your password once."
        sudo -v || fail "sudo refused"
        sudo -n nginx -t || fail "nginx -t fails on the current configuration: fix it before deploying"
        return
    fi
    sudo -n nginx -t || true
    fail "sudo needs a password and there is no terminal: add a sudoers line for this user, e.g.
  $(id -un) ALL=(root) NOPASSWD: $(command -v nginx || echo /usr/sbin/nginx) -t, $(command -v nginx || echo /usr/sbin/nginx) -s reload
(visudo -f /etc/sudoers.d/$(id -un)-nginx), or fix nginx -t if that is what failed above"
}

# wait_healthy PORT VERSION: /healthz on 127.0.0.1:PORT, the port nginx is pointed at, says up — with VERSION, if
# given (so a slot that started another image never gets traffic).
wait_healthy() {
    local want='"meta":{"status":"up","version":"'"$2"
    local attempt last=""
    for ((attempt = 1; attempt <= HEALTH_TRIES; attempt++)); do
        last=$(curl -fsS --max-time 2 "http://127.0.0.1:$1/healthz" 2>/dev/null || true)
        if [ -n "$2" ] && printf '%s' "$last" | grep -qF "$want\"}"; then
            return 0
        fi
        if [ -z "$2" ] && printf '%s' "$last" | grep -qF '"meta":{"status":"up"'; then
            return 0
        fi
        sleep 1
    done
    echo "❌ 127.0.0.1:$1/healthz did not report ${2:-up} within ${HEALTH_TRIES} tries. Last answer: ${last:-none}" >&2
    return 1
}

# switch_to SLOT: rewrite the upstream file, nginx -t (a failure puts the old file back), reload.
switch_to() {
    local old
    old=$(cat "$UPSTREAM_FILE")
    printf 'server 127.0.0.1:%s;\n' "$(slot_port "$1")" >"$UPSTREAM_FILE"
    if ! sudo -n nginx -t; then
        printf '%s\n' "$old" >"$UPSTREAM_FILE"
        echo "❌ nginx -t failed with the new upstream: $UPSTREAM_FILE put back, nginx not reloaded" >&2
        return 1
    fi
    if ! sudo -n nginx -s reload; then
        printf '%s\n' "$old" >"$UPSTREAM_FILE"
        echo "❌ nginx reload failed: $UPSTREAM_FILE put back" >&2
        return 1
    fi
}

# give_up SLOT [remove]: the slot is stopped again, its last log lines shown. With remove (a new release that never
# got traffic) it is removed too: left stopped, a later rollback would take it for the release that ran before.
give_up() {
    echo "Last log lines of $(slot_container "$1"):" >&2
    docker logs --tail 30 "$(slot_container "$1")" >&2 || true
    compose stop --timeout "$TIMEOUT" "$1" || true
    if [ "${2:-}" = remove ]; then
        compose rm -f "$1" || true
        fail "$(slot_container "$1") stopped and removed (it never served); $(slot_container "$LIVE") still serves, nginx unchanged"
    fi
    fail "$(slot_container "$1") stopped; $(slot_container "$LIVE") still serves, nginx unchanged"
}

# retire SLOT: after the switch, let its requests end, then SIGTERM it (stopped, not removed: the rollback). A slot
# that is crash-looping serves nothing: stopped at once, no drain, so the restart policy doesn't bring it back.
retire() {
    if running "$(slot_container "$1")"; then
        echo "⏳ Draining $(slot_container "$1") for ${DRAIN}s (its requests from before the switch end on their own)..."
        sleep "$DRAIN"
        echo "⏳ Stopping $(slot_container "$1") (SIGTERM, ${TIMEOUT}s)..."
        compose stop --timeout "$TIMEOUT" "$1"
    elif active "$(slot_container "$1")"; then
        echo "⏳ Stopping $(slot_container "$1"), restarting after a crash (no drain: it serves nothing)..."
        compose stop --timeout "$TIMEOUT" "$1"
    fi
}

report() {
    local container
    container=$(slot_container "$1")
    echo "🎉 $container is live on 127.0.0.1:$(slot_port "$1") ($2, uid $(docker exec "$container" id -u))"
}

deploy_bluegreen() {
    local next
    case $LIVE in
        app_blue) next=app_green ;;
        *) next=app_blue ;;
    esac
    need_sudo

    echo "🚀 Starting $IMAGE_TAG in $(slot_container "$next") (live: $(slot_container "$LIVE"))..."
    compose up -d --force-recreate --no-build "$next" || give_up "$next" remove
    echo "🩺 Waiting for 127.0.0.1:$(slot_port "$next")/healthz to report $APP_VERSION..."
    wait_healthy "$(slot_port "$next")" "$APP_VERSION" || give_up "$next" remove
    switch_to "$next" || give_up "$next" remove
    echo "🔀 nginx now sends new requests to $(slot_container "$next")"
    retire "$LIVE"
    # The stop-start app is the rollback only right after the first blue-green deploy. Once a slot follows a slot it
    # is two releases back: removed, so a rollback can never start it.
    if [ "$LIVE" != app ] && exists "$(slot_container app)" && ! active "$(slot_container app)"; then
        compose rm -f app || true
        echo "🧹 Removed $(slot_container app): two releases back, no longer a rollback"
    fi
    report "$next" "version $APP_VERSION"
}

rollback_bluegreen() {
    local back
    case $LIVE in
        # A stopped slot exists only if it served before (a failed deploy removes its slot); the stop-start app only
        # until a second slot has served.
        app_blue) if exists "$(slot_container app_green)"; then back=app_green; else back=app; fi ;;
        app_green) back=app_blue ;; # green only ever follows blue: app never ran right before it
        app) fail "the live container is the stop-start one: nothing to roll back to" ;;
    esac
    exists "$(slot_container "$back")" ||
        fail "nothing to roll back to: no $(slot_container "$back") (the release before was replaced or never served)"
    need_sudo

    echo "⏪ Starting $(slot_container "$back") again (live: $(slot_container "$LIVE"))..."
    compose start "$back" || give_up "$back"
    wait_healthy "$(slot_port "$back")" "" || give_up "$back"
    switch_to "$back" || give_up "$back"
    echo "🔀 nginx now sends new requests to $(slot_container "$back")"
    retire "$LIVE"
    local version
    version=$(curl -fsS --max-time 2 "http://127.0.0.1:$(slot_port "$back")/healthz" 2>/dev/null |
        sed -n 's/.*"version":"\([^"]*\)".*/\1/p' || true)
    report "$back" "version ${version:-unknown}"
}

STRATEGY=$(cfg DEPLOY_STRATEGY recreate)
case "$STRATEGY:$ACTION" in
    recreate:deploy | bluegreen:deploy)
        echo "🚀 Deploying version $VERSION ($STRATEGY)..."
        docker image inspect "$IMAGE_TAG" >/dev/null 2>&1 || fail "Image $IMAGE_TAG not found. Run build.sh first."
        ;;
    bluegreen:rollback) ;;
    recreate:rollback)
        fail "rollback needs DEPLOY_STRATEGY=bluegreen; with recreate, put the previous VERSION back and ./deploy.sh" ;;
    recreate:* | bluegreen:*) fail "usage: ./deploy.sh [rollback]" ;;
    *) fail "DEPLOY_STRATEGY must be recreate or bluegreen, got '$STRATEGY'" ;;
esac

if [ "$STRATEGY" = recreate ]; then
    deploy_recreate
    exit 0
fi
load_bluegreen
if [ "$ACTION" = rollback ]; then
    rollback_bluegreen
else
    deploy_bluegreen
fi
