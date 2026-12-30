#!/bin/bash
# Stub docker for the backup script tests: `docker exec -i <container> cmd…` runs cmd here, in the Postgres
# container the test runs in. When $STATE/fail holds a pattern, a call matching it fails the way a stopped
# container does.
echo "docker $*" >>"$STATE/calls"
[ "$1" = exec ] && [ "$2" = -i ] || { echo "stub docker: unexpected $*" >&2; exit 2; }
if [ -f "$STATE/fail" ] && grep -qE -- "$(cat "$STATE/fail")" <<<"$*"; then
	echo "Error response from daemon: container $3 is not running" >&2
	exit 1
fi
shift 3
# When $STATE/garble holds a pattern, a matching call runs but answers with bytes no pg_restore can read.
if [ -f "$STATE/garble" ] && grep -qE -- "$(cat "$STATE/garble")" <<<"$*"; then
	"$@" >/dev/null
	echo "not a dump"
	exit 0
fi
# When $STATE/hang holds a pattern, a matching call runs, then hangs (a dump that takes the night): $STATE/hung holds
# the pid of the hanging process once it got there.
if [ -f "$STATE/hang" ] && grep -qE -- "$(cat "$STATE/hang")" <<<"$*"; then
	"$@"
	echo $$ >"$STATE/hung.tmp" && mv "$STATE/hung.tmp" "$STATE/hung"
	exec sleep 60
fi
exec "$@"
