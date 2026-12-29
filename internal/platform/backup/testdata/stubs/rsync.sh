#!/bin/bash
# Stub rsync: logs its arguments, copies nothing; fails like a refused ssh login when $STATE/rsync_fail exists.
echo "rsync $*" >>"$STATE/calls"
if [ -f "$STATE/rsync_fail" ]; then
	echo "backup@backup-host: Permission denied (publickey)." >&2
	exit 255
fi
