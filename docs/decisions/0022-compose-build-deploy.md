# 0022 — Compose, build and deploy: version split, log rotation, external networks, Redis

Status: built (2026-11-29) — `docker-compose.yml`, `Dockerfile`, `build.sh`, `deploy.sh`, `.dockerignore`;
amended 2026-11-30 (item 7), 2026-12-19 (item 8), 2026-12-23 (item 9), 2026-12-24 (item 3, by 0032) and
2026-12-31 (items 10 to 13)

## Decision
1. **Two version variables.** `APP_VERSION` is the app version baked into the binary (`-ldflags -X main.Version`,
   shown by `GET /healthz`); `VERSION` is only the image tag. `build.sh` exports both from the `VERSION` file and
   runs `docker compose build app` with **no `--build-arg`**: compose passes `build.args: VERSION:
   ${APP_VERSION:-dev}` to the Dockerfile's `ARG VERSION=dev` (a command-line `--build-arg` would override it).
   A `/healthz` that says `dev` means the image wasn't built by `build.sh`. A dev server may tag `latest` to
   overwrite the previous image; `build.sh` prunes this project's dangling images.
2. **Every container logs to `json-file`, `max-size: 50m`, `max-file: 15`**, so a chatty service can't fill the
   host's disk.
3. **Two external networks**, created once per host (`docker network create`): `<service>_network` for the
   service's own containers and a shared `internal_network` (the reverse proxy, other services) that only the
   app joins. *Amended 2026-12-24 (0032):* Postgres is no longer one of the service's own containers — one shared
   instance per host, on `internal_network`, reached by container name; the service's compose has the app and
   Redis. Compose doesn't override `DB_SOURCE`: on a host that runs the app in compose, `.env` points
   `DB_SOURCE` / `REDIS_URL` at the service names (`postgres`, `redis`); `DB_SOURCE_LOCAL` stays on localhost for
   `make migrate_*` (since 0025: `DB_MIGRATE_SOURCE` in `.env.db`, the migrator).
4. **A `redis:7-alpine` service** (password, AOF, healthcheck) for the rate limits (0003); the app waits for it.
   `REDIS_URL` stays optional — a service that never runs more than one replica may drop the container.
5. The app port is published as `${LOCAL_ADDRESS}:${ADDRESS}` (host : container) — on `127.0.0.1` since item 8 —
   and the app has no compose profile.
6. Kept from before: the builder image pinned to the `toolchain` patch, `CGO_ENABLED=0` and `-s -w`, the
   non-root uid 10001 (0002), the graceful SIGTERM swap in `deploy.sh` (30 s, then `docker compose stop`; a stop of 55 s since item 11).
7. **Amended 2026-11-30: the EC keys never enter the build, and on the server they belong to uid 10001.**
   `.dockerignore` lists `**/*.pem` (it said `*.pem`, which only matches the context root — the keys in
   `internal/platform/config/` were copied into the builder stage on every build). On each server the mounted keys
   are `chown 10001:10001`, private `400`, public `444`, before the first 10001 image runs (steps in `CLAUDE.md`
   *Gotchas*). The binary is copied without `--chown`, so the app can't rewrite it.
8. **Amended 2026-12-19: every published port binds `127.0.0.1` only** — Postgres
   (`127.0.0.1:${DB_LOCAL_PORT}:${DB_PORT}`), Redis and the app. They were published on all interfaces, so anyone
   who could reach the host reached the database, Redis and the app around the reverse proxy; Docker writes its
   own iptables rules, so a host firewall (ufw) doesn't close a port Docker publishes. Only the reverse proxy is
   public: nginx on the host proxies to `127.0.0.1:${LOCAL_ADDRESS}`; a proxy in a container reaches the app by
   name on `internal_network`. People reach the database through an SSH tunnel to the host's `127.0.0.1`.
   Through a published port the app sees nginx as a Docker network gateway, not `127.0.0.1`: after the first
   request through the proxy, read `client_ip` in the access log and put that gateway address alone in
   `TRUSTED_PROXIES` (0003), or every client shares one IP. Not the network's subnet: the app is also on the
   shared `internal_network`, and trusting its subnet would let any container there set `X-Forwarded-For`.
9. **Amended 2026-12-23: the runtime base image is pinned to an exact Alpine patch release** (`alpine:3.25.1`), not
   `alpine:latest`. `build.sh` never pulls, so `latest` meant whatever Alpine each host cached first: the OS packages
   in the shipped image (musl, busybox, `ca-certificates`) went stale without anyone noticing and differed from host
   to host — one machine still built on 3.24.4 while 3.25.1 was out. A pinned tag gives every host the same base
   and moves only on purpose: a base image bump is its own small piece, made when a new Alpine release comes out
   (checked with the monthly scan). An Alpine minor release is supported for about two years; staying on a minor
   past its end means no more fixes, which the scan then shows.
   Alpine ships fixed packages days or weeks before it cuts a new image (the first scan found busybox fixes in the
   3.25 repository while `3.25.1` was still the newest tag), so the runtime stage runs **`apk upgrade --no-cache`**
   before `apk add`. The stage declares `ARG VERSION`, so that `RUN` misses the layer cache whenever the release
   number changes: each release build takes the packages current that day, not a layer cached at the host's first
   build. The price: two builds of one release on different days (or a first build on a fresh host) can carry
   different package revisions, and every release build needs the Alpine mirror. The build arg is the release
   number compose passes (`APP_VERSION`, from the `VERSION` file — item 1), also on a dev server that tags
   `latest`: a rebuild of the same release reuses the cached layer, the next release number takes fresh packages.
   `make sec`'s scan builds with a `VERSION` of its own, so it always sees what a release built now would ship.
10. **Amended 2026-12-31: the app and Redis containers are hardened, and Redis' password is on no command line.**
   - The app (`x-app`, so `app`, `app_blue`, `app_green` alike): `read_only: true` (a `/tmp` tmpfs of 64 MB for what
     Go writes there, a multipart upload over its memory limit), `cap_drop: [ALL]`, `no-new-privileges`, and a
     **healthcheck** on its own `/healthz` (`wget` from the runtime image's busybox, `127.0.0.1:${ADDRESS}`), so
     `docker ps` shows an app that stopped answering as unhealthy. Its probes (8,640 a day per container) are kept
     out of the request metrics (0038) and, while healthy, out of the access log (a failing one is still logged); the
     activity log already skipped `/healthz`.
   - Redis: **pinned to a patch release and its digest** (`redis:7.4.12-alpine@sha256:…`, the same constant as
     `testhelper.RedisImage`; bumped on purpose, both together), run as the image's own `redis` user (`999:1000`, the
     owner of `/data`), read-only with a private tmpfs `/tmp`, `cap_drop: [ALL]`, `no-new-privileges`.
   - **The Redis password never reaches a command line.** Before, compose put the value into `redis-server
     --requirepass …` (the container's `Cmd`, readable with `docker inspect`) and into the healthcheck's `redis-cli
     -a …` (`docker inspect`, and the host's `ps` during every check). Now the container gets it in its environment,
     the shell writes it into a config file on the tmpfs (`printf`, a builtin) and `exec`s `redis-server` on it; the
     healthcheck hands it to `redis-cli` through `REDISCLI_AUTH`. So `REDIS_PASSWORD` has no space, quote, backslash
     or `#` (`openssl rand -hex 32`).
   - Tests: `TestCompose_ContainersHardened_U` (the compose file: hardening on `x-app` and Redis, the three app
     services override none of it, no service adds a capability or runs privileged, the healthcheck, the pin equal to
     the tests' image, no `-a` / `--requirepass` / interpolated password); `TestCompose_RedisHardened_I` (Redis run with
     the file's own image, user, tmpfs, command and healthcheck: it starts and stores data, refuses without the
     password, the healthcheck passes and fails with a wrong one, `CapEff` 0, the password in no process's command
     line nor the `Cmd`); `make ci_image` (the image starts read-only without capabilities up to its config check and
     has `wget`).
11. **Amended 2026-12-31: the app comes back on its own, and every stop gives it its whole shutdown.**
   - `restart: unless-stopped` on `x-app` (it was `"no"`, with no recorded reason): after a crash, an OOM kill or a
     host reboot the API starts again instead of waiting for someone. A container stopped on purpose stays down,
     reboot included — the old slot of a blue-green deploy is the rollback and must not come back as a second live
     slot. So `deploy.sh`'s recreate path **stops** the app (`docker compose stop --timeout`), never `docker kill`: a
     kill would read as a crash on another Docker version. A crash loop (a bad config) restarts with Docker's backoff;
     the deploy's own check (`/healthz` reports the new version) is what catches it. A crash-looping container is
     "restarting" to Docker, not "running": `deploy.sh` treats it as active (`active`: running or restarting), so a
     recreate or a retired slot that is looping is stopped (no drain: it serves nothing) instead of being left to come
     back, and a looping stop-start `app` next to the slots is not removed as if it were stopped.
   - **The server drains as long as a request may run**: `server.ShutdownTimeout` = `writeTimeout` (30 s, 0031); it
     was 5 s, which cut a request still inside its deadline. With nothing in flight `Shutdown` returns at once, so a
     normal deploy is no slower.
   - **One stop budget, 55 s**: the drain (30 s) + the background group (`backgroundStopTimeout`, 20 s, 0005) + 5 s to
     close the pools and exit. `deploy.sh`'s `TIMEOUT` (recreate and blue-green stops) and compose's
     `stop_grace_period` (every other stop: `compose down`, the daemon at a reboot; Docker's default was 10 s) are both
     55 s.
   - Tests: `TestServer_Run_Shutdown_U` (a 6 s request started before the shutdown gets its answer; an idle server
     stops at once), `TestShutdownBudget_U` (`TIMEOUT` and `stop_grace_period` ≥ drain + background + 5 s),
     `TestCompose_AppRestartsAndStopsGracefully_U` (the policy, the grace period equal to `TIMEOUT`, no slot
     overriding them, recreate stops instead of killing), `TestDeployScript_I` (the stop calls).
12. **Amended 2026-12-31: the stop-start deploy waits until the new app is healthy.** `./deploy.sh` (recreate) printed
   "Deployed … successfully" as soon as `docker compose up -d` returned, before the app had read its config or
   reached the database: a release that never starts looked like a success, and a CI deploy stayed green. Now, after
   the start, it calls the same `wait_healthy` as blue-green (0035): `/healthz` on `127.0.0.1:${LOCAL_ADDRESS}`, the
   port nginx proxies to, must report the new `APP_VERSION` within `HEALTH_TRIES` (30 checks, one a second). Not
   healthy in time → the last 30 log lines, the rollback steps (the previous `VERSION`, if `docker images` still shows
   it tagged, and `./deploy.sh`) and exit 1. The new container is left as it is: the old one is already gone, and the restart policy
   (item 11) may still bring it up once what it waited for is back. `LOCAL_ADDRESS` is checked before anything stops.
   The success line shows the port and the container's uid. Tests: `TestDeployScript_I` (healthy at once, healthy
   after a slow start, never healthy, another version answering, no valid `LOCAL_ADDRESS`).
13. **Amended 2026-12-31: every container has resource limits, and every image is pinned by digest.**
   - **Limits.** The app (`x-app`, so every slot): `mem_limit` `${APP_MEMORY_LIMIT:-512m}` with `memswap_limit` the
     same (no swap: a swapping API is slower than a restarted one), `cpus` `${APP_CPUS:-1.0}`, `pids_limit` 256.
     Redis: 256 MiB without swap, 0.5 CPU, 64 pids. Before, one container could take the host's memory from the
     shared Postgres, nginx and the other services. A blue-green drain runs two app containers: the host needs room
     for twice `APP_MEMORY_LIMIT`.
   - **The Go heap's soft limit follows the container's** (`internal/platform/memlimit`, called first in `main`): it
     reads the cgroup's limit (v2 `memory.max`, else v1 `memory/memory.limit_in_bytes`) and sets the runtime's
     memory limit to 90% of it, so the collector works harder before the kernel's OOM kill instead of following
     GOGC alone. One number to change (`APP_MEMORY_LIMIT`), not two. `GOMEMLIMIT` in `.env` overrides it; no limit
     found → none, logged (`memory limit`, `limit_bytes`, `source`). Checked in real containers (cgroup v1, Docker
     Desktop): 512 MiB → 483183820, none → none, `GOMEMLIMIT=300MiB` → 300 MiB.
   - **Redis keeps its data inside its limit**: `--maxmemory 128mb` (half of 256 MiB: the AOF rewrite forks, and its
     copy-on-write can need a second copy under churn, on top of the allocator's fragmentation) and
     `--maxmemory-policy volatile-ttl` (it needs every key to have a TTL, as every rate-limit key does). Every `Take` renews a bucket's TTL, so the
     keys closest to expiry are the buckets idle longest, nearly refilled anyway; a live count (an attacker's, a
     victim's) is kept. `noeviction` would make every write fail when full, so the general per-IP limit would fail
     open during the very flood that filled it; `allkeys-lru` could forget an attacker's count.
   - **Digests.** `FROM golang:<toolchain>-alpine@sha256:…` and `FROM alpine:<release>@sha256:…`, the Makefile's
     `RACE_IMAGE` and the test Postgres (`testhelper.postgresImage`) carry their digest next to the tag (Redis and
     the observability images already did). A tag can be pushed again with other bytes — `golang:1.26.12` had been,
     between this host's cache and the registry — so two hosts building one commit could get different images. A
     bump changes the tag and the digest together: the top-level multi-arch index digest that `docker buildx
     imagetools inspect <image:tag>` prints, never one platform's manifest. The shared Postgres the README starts,
     `TRIVY_IMAGE` and `ACTIONLINT_IMAGE` are pinned the same way.
   - Tests: `TestCompose_ResourceLimits_U` (both services limited, no swap, no slot overriding, the defaults equal
     `.env.example`, CPU and pids limits above 0, Redis' `maxmemory` ≤ half its limit and its policy), `TestImages_PinnedByDigest_U` (every
     `FROM`, `RACE_IMAGE`, `TRIVY_IMAGE`, `ACTIONLINT_IMAGE`, the test and the README's Postgres pinned by digest; the
     Go images on go.mod's toolchain),
     `TestLimit_U`, `TestApply_U`.

## Why
Every service deploys the same way on the same hosts; one layout means one runbook. The version split lets a dev
server reuse one `latest` tag while `/healthz` still reports the real release, and makes a hand-built image
visible (`dev`). Unbounded `json-file` logs have filled hosts' disks before. External networks let the reverse
proxy reach the app by container name without publishing the database or Redis to it.

## Adopting it in a derivative
Copy the four files and `.dockerignore`, rename the containers, volumes, label and `<service>_network`; add
`ADDRESS`, `LOCAL_ADDRESS`, `REDIS_PASSWORD`, `REDIS_PORT`, `REDIS_LOCAL_PORT` to `.env` / `.env.example`; point
`DB_SOURCE` (and `REDIS_URL`, if set) at the compose service names on the server; create both networks on the host
before the first deploy, and give the EC keys to uid 10001 (`chown 10001:10001`, private `400`, public `444`; item 7)
before the first 10001 image runs. Keep the repo's own extra services (e.g. a headless browser).

Item 11 (per-line `sed` on a server's own compose file and `deploy.sh`, then `grep -n`): `restart: unless-stopped` and
`stop_grace_period: 55s` on the app service (or its anchor); `deploy.sh`'s `TIMEOUT=55` and its recreate stop as
`docker compose stop --timeout "$TIMEOUT" app` instead of `docker kill` + the wait loop, and an `active` check
(running or restarting) wherever the script decides whether to stop a container; the server's shutdown timeout =
its write timeout (`ShutdownTimeout`, exported for `TestShutdownBudget_U`). A service whose background group or write
timeout differs adds its own numbers. Then `./build.sh` (the Go change goes into the image) and `./deploy.sh`, never a
`restart`.

Item 12 (`deploy.sh` only): the `LOCAL_ADDRESS` check at the top of the recreate function and the `wait_healthy` block
after `docker compose up -d app` (`wait_healthy`, `valid_port` and `HEALTH_TRIES` come with 0035; a script without
them copies them, with `cfg` and `fail` if it has neither, and needs `curl` on the host).
The app's `/healthz` must report its version (item 1). A port that isn't the one nginx proxies to proves nothing.

Item 13 (per-line `sed` on the server's own compose file and Dockerfile, then `grep -n`): the four limit keys on the
app service (or its anchor) and on Redis, Redis' two `--maxmemory` flags, `APP_MEMORY_LIMIT` / `APP_CPUS` in `.env`
sized for that host (check `free -m` first: the services' limits, the shared Postgres and nginx must fit, twice the
app's during a blue-green drain); `internal/platform/memlimit` and its call in `main`; the digests in each `FROM` (the
service's own builder and runtime tags, looked up with `docker buildx imagetools inspect`). Then `docker compose up -d
redis` (Redis' new limits, outside the app's stop-start), `./build.sh` and `./deploy.sh`; after it, `docker stats --no-stream` shows the limits and the app's start log `memory limit` with
`source=cgroup`.

Item 9: back up the server's `Dockerfile` (`cp` to `.bak-*`), change the runtime stage's `FROM alpine:latest` to the
exact tag the boilerplate pins, and add `ARG
VERSION=dev` + `apk upgrade --no-cache &&` in front of its `apk add` (per-line `sed` on a server's own Dockerfile,
then `grep -nE '^(FROM|ARG|RUN)'`); a service that still needs a package the old `latest` had (a font,
`tzdata`) keeps its `apk add` line. Rebuild with `./build.sh && ./deploy.sh`; verify `docker exec <app> cat
/etc/alpine-release` shows the pinned release, `/healthz` is up and a login works. Rollback: the previous image
(`VERSION` of the last release) with `./deploy.sh`; where the rebuild overwrote that tag (a dev server on `latest`,
or the same release rebuilt — `./build.sh` prunes the old image), put the backed-up `Dockerfile` back and run
`./build.sh && ./deploy.sh`.

Item 10 on a running server (back up the compose file first; rollback: put it back and recreate the same way): check
the host's `.env` `REDIS_PASSWORD` has no space, quote, backslash or `#` (rotate it, and `REDIS_URL` with it, if it
does); while the old Redis still runs, `docker exec <redis> find /data ! -user 999 -o ! -group 1000` prints nothing
(the old image's entrypoint chowned `/data` to `redis`; anything listed needs `docker exec -u 0 <redis> chown -R
999:1000 /data` once — the volume's real name, compose project prefix included, is in `docker inspect <redis> -f
'{{json .Mounts}}'`); change the redis and `x-app` blocks with per-line edits; recreate: `docker compose up -d
redis`, then `./deploy.sh`. Verify: `docker ps` shows both `(healthy)`; `docker inspect <redis> -f '{{json
.Config.Cmd}} {{json .Config.Healthcheck.Test}}'` holds no password; `docker exec <app> id` → 10001; a login works
**and** `docker logs <app>` has no `rate limit: store unavailable` (a login also passes on the memory fallback when
Redis refuses the password).

Item 8 on a running server, in this order (rollback: the old `ports:` lines, then recreate the same way): back up
the compose file; point every nginx `proxy_pass` / upstream for this app at `127.0.0.1:<port>` (`nginx -T | grep -nE
':(<ports>)\b'`) and reload; ask whether anything calls `<server IP>:<port>` directly (another server, a cron, a
DB client) and move it to the proxy or an SSH tunnel; change each `ports:` line with a per-line `sed` (server
compose files differ — never paste a whole file); recreate, never `restart`: `docker compose up -d postgres redis`,
then `./deploy.sh` for the app (it exports `VERSION`, the image tag, which `.env` doesn't hold — a bare `docker
compose up -d` resolves the app's image to `<name>:` and fails — and swaps the app with its graceful stop). Verify:
`docker ps` / `ss -ltnp` show only `127.0.0.1:` for these ports, the domain still answers, `client_ip` in the
access log is the real client (else fix `TRUSTED_PROXIES`), and `<server IP>:<port>` from another machine fails.
