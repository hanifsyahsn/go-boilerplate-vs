#!/bin/bash
# Stub sudo for the deploy script tests. $STATE/sudo_password = no sudoers line: -n fails until -v was given (the
# password typed). nginx -t fails while the upstream file names the port in $STATE/nginx_rejects.
echo "sudo $*" >>"$STATE/calls"
case $1 in
    -v) touch "$STATE/sudo_ok"; exit 0 ;;
    -n)
        shift
        if [ -e "$STATE/sudo_password" ] && [ ! -e "$STATE/sudo_ok" ]; then
            echo "sudo: a password is required" >&2
            exit 1
        fi
        ;;
esac
case "$*" in
    "nginx -t")
        if [ -e "$STATE/nginx_rejects" ] && grep -qF ":$(cat "$STATE/nginx_rejects");" "$UPSTREAM"; then
            echo "nginx: [emerg] host not found in upstream" >&2
            exit 1
        fi
        echo "nginx: configuration file /etc/nginx/nginx.conf test is successful"
        ;;
    "nginx -s reload") echo "nginx reloaded with: $(cat "$UPSTREAM")" >>"$STATE/calls" ;;
    *) echo "stub sudo: unexpected call $*" >&2; exit 99 ;;
esac
