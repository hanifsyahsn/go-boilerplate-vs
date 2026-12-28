#!/bin/bash
# Stub curl for the deploy script tests: http://127.0.0.1:<port>/healthz answers like the app (decision 0022 item 1)
# while the service on that port ($STATE/ports: "<port> <service>") runs and is healthy, else it fails as curl does.
echo "curl $*" >>"$STATE/calls"
url=${!#}
port=${url#http://127.0.0.1:}
port=${port%%/*}
service=$(sed -n "s/^$port //p" "$STATE/ports")
case $service in
    app) name=go_boilerplate_vs_api ;;
    *) name=go_boilerplate_vs_api_${service#app_} ;;
esac
if [ -n "$service" ] && [ -e "$STATE/running/$name" ] && [ -e "$STATE/healthy/$service" ]; then
    printf '{"jsonapi":{"version":"1.1"},"meta":{"status":"up","version":"%s"},"links":{"self":"/healthz"}}' \
        "$(cat "$STATE/healthy/$service")"
    exit 0
fi
echo "curl: (7) Failed to connect to 127.0.0.1 port $port" >&2
exit 7
