#!/usr/bin/env bash
# secrets.sh [DIR]: creates Prometheus' login once per host (decision 0038 item 3): a random password and its bcrypt
# hash, in DIR (default: secrets/ next to this script, gitignored). compose mounts both as secrets:
#   prometheus_password   the password: Grafana's data source and Prometheus' own scrape read it
#   prometheus_web.yml    Prometheus' --web.config.file: the user `prometheus` with the hash
# It never overwrites: to change the password, remove both files, run it again, then
# `docker compose up -d --force-recreate prometheus grafana`.
# The hash is made by htpasswd from a pinned image (OBS_HTPASSWD_IMAGE): the password goes on its stdin, never on a
# command line.
set -euo pipefail

dir=${1:-"$(cd "$(dirname "$0")" && pwd)/secrets"}
image=${OBS_HTPASSWD_IMAGE:-httpd:2.4-alpine@sha256:2b10bc3893685578fd196102382b988821403107f288d3c37ad30f3b282c5e7e}

for f in prometheus_password prometheus_web.yml; do
	if [ -d "$dir/$f" ]; then
		# compose started before this script: Docker made empty folders, as root, in place of the missing files (and
		# DIR itself if it was missing). rmdir removes only empty folders, so the hint can't delete anything else.
		printf -v hint '%q ' "$dir/prometheus_password" "$dir/prometheus_web.yml" "$dir"
		echo "$dir/$f is a folder (docker compose ran before secrets.sh): docker compose down, sudo rmdir -- ${hint% }, and run this again" >&2
		exit 1
	fi
	if [ -e "$dir/$f" ]; then
		echo "$dir/$f is already there: nothing changed (remove both files to make a new password)" >&2
		exit 1
	fi
done

umask 077
mkdir -p -- "$dir"
chmod 700 -- "$dir"

# 32 characters from [A-Za-z0-9]: about 190 bits.
password=$(LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 32) || true
[ "${#password}" -eq 32 ] || { echo "could not read 32 random characters" >&2; exit 1; }

hash=$(printf '%s' "$password" | MSYS_NO_PATHCONV=1 docker run --rm -i "$image" htpasswd -niBC 12 prometheus | tr -d '\r\n')
hash=${hash#prometheus:}
# shellcheck disable=SC2016 # a literal $: a bcrypt hash starts $2y$12$
case $hash in
'$2'?'$12$'*) ;;
*) echo "htpasswd gave no bcrypt hash" >&2; exit 1 ;;
esac

# Both files are mounted into containers that run as other users (Prometheus 65534, Grafana 472): they stay
# readable to them (644), and only the folder (700) keeps them from the host's other users.
tmp=$(mktemp -d "$dir/.new.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
printf '%s' "$password" >"$tmp/prometheus_password"
printf 'basic_auth_users:\n  prometheus: %s\n' "$hash" >"$tmp/prometheus_web.yml"
chmod 644 -- "$tmp/prometheus_password" "$tmp/prometheus_web.yml"
mv -- "$tmp/prometheus_web.yml" "$dir/prometheus_web.yml"
mv -- "$tmp/prometheus_password" "$dir/prometheus_password"
echo "created $dir/prometheus_password and $dir/prometheus_web.yml (user: prometheus)"
