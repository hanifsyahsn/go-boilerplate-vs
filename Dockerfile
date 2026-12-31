# Pinned to the go.mod `toolchain` (bump it, this and the Makefile's RACE_IMAGE together): build.sh doesn't pull, so a
# floating tag would silently reuse whatever golang image is cached on the host. And by digest (decision 0022 item 13):
# a tag can be pushed again with other bytes, so two hosts building the same commit got different images. A bump
# changes the tag and its digest together: the top-level (multi-arch index) digest that
# `docker buildx imagetools inspect <image:tag>` prints as Digest, never one platform's manifest.
FROM golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS builder
LABEL project="go_boilerplate_vs_api_label"
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The app version (GET /healthz) comes from docker-compose.yml's build args (APP_VERSION, exported by build.sh):
# VERSION is in .dockerignore, so the file can't be read here. Built without build.sh → "dev".
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags="-s -w -X main.Version=$VERSION" -o main ./cmd/api/main.go

# Pinned to an exact Alpine patch release for the same reason (decision 0022 item 9): with `latest`, each host would
# ship the Alpine it happened to cache first. Bumped on purpose, as its own piece, when a new Alpine release comes out,
# tag and digest together (item 13).
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
# Alpine publishes fixed packages before it cuts a new image, so the stage upgrades them. Declaring VERSION here makes
# the RUN below miss the layer cache whenever the release number changes: every release build takes the packages
# current that day, instead of a layer cached at the first build on that host (make sec's scan builds the same way).
ARG VERSION=dev
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates     && addgroup -S -g 10001 app     && adduser -S -D -H -u 10001 -G app app
WORKDIR /app
COPY --from=builder /app/main .
# Run unprivileged: a compromised process can't write the binary or act as root
# in the container. Keep the COPY above without --chown, so main stays root-owned.
# The mounted EC keys must be readable by uid 10001 (CLAUDE.md Gotchas).
USER 10001:10001
EXPOSE 8080
CMD ["./main"]
