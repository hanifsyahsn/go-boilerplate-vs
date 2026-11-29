#!/bin/bash
set -e

# VERSION = the image tag to run; it must match the tag build.sh gave (exports don't carry over between scripts).
# APP_VERSION isn't needed here: `docker compose up` only runs the built image, it doesn't build
# (compose falls back to "dev" for the unused build arg). It's only read for the log line below.
export VERSION=$(cat VERSION)
APP_VERSION=$(cat VERSION)
CONTAINER_NAME="go_boilerplate_vs_api"
IMAGE_TAG="go_boilerplate_vs_api:${VERSION}"
TIMEOUT=30

echo "🚀 Deploying version $VERSION..."

if ! docker image inspect "$IMAGE_TAG" >/dev/null 2>&1; then
    echo "❌ Image $IMAGE_TAG not found. Run build.sh first."
    exit 1
fi

if docker ps -q --filter "name=$CONTAINER_NAME" --filter "status=running" | grep -q .; then
    echo "⏳ Sending SIGTERM to $CONTAINER_NAME..."
    docker kill --signal=SIGTERM $CONTAINER_NAME

    echo "⏳ Waiting for container to finish (timeout: ${TIMEOUT}s)..."
    ELAPSED=0
    while docker ps -q --filter "name=$CONTAINER_NAME" --filter "status=running" | grep -q .; do
        if [ $ELAPSED -ge $TIMEOUT ]; then
            echo "⚠️  Timeout reached, force stopping container..."
            docker compose stop app
            break
        fi
        echo "ℹ️ still running... ($ELAPSED s)"
        sleep 2
        ELAPSED=$((ELAPSED + 2))
    done
    echo "✅ Old container stopped."
else
    echo "ℹ️ No running container found, skipping graceful shutdown..."
fi

echo "🚀 Starting new version $VERSION..."
docker compose up -d app

echo "🎉 Deployed go_boilerplate_vs_api:${VERSION} (app version ${APP_VERSION}) successfully!"
