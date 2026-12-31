#!/bin/bash
set -e

# Two variables on purpose (see docker-compose.yml, service app):
# - APP_VERSION = the app version baked into the binary, shown by GET /healthz ("version").
#   docker-compose.yml passes it as `build.args: VERSION: ${APP_VERSION:-dev}` (ARG VERSION in the Dockerfile).
#   No --build-arg here: a --build-arg on the command line would override those compose args.
# - VERSION = the image tag only (here the release number; a dev server can use "latest" to overwrite and save storage).
# Assigned, then exported: `export X=$(cat VERSION)` would hide a missing VERSION file from set -e.
APP_VERSION=$(cat VERSION)
VERSION=$(cat VERSION)
export APP_VERSION VERSION
echo "📦 Building go_boilerplate_vs_api:${VERSION} (app version ${APP_VERSION})..."

docker compose build app

echo "🧹 Cleaning up dangling images from this project..."
DANGLING=$(docker images -f "dangling=true" -f "label=project=go_boilerplate_vs_api_label" -q)

if [ -n "$DANGLING" ]; then
    echo "Found dangling: $DANGLING"
    # One at a time, and never fatal: an image a container still uses — the stopped blue-green slot, the rollback
    # (decision 0035) — is refused by docker and kept.
    for image in $DANGLING; do
        if docker rmi "$image" >/dev/null 2>&1; then
            echo "🧹 Removed $image"
        else
            echo "ℹ️  Kept $image: a container still uses it (a stopped blue-green slot is the rollback)"
        fi
    done
else
    echo "ℹ️  No dangling images to clean up."
fi

echo "✅ Build complete: go_boilerplate_vs_api:${VERSION} (app version ${APP_VERSION})"
