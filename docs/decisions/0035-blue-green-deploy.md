# 0035 — Blue-green deploy, optional, for a service that can't take a deploy's downtime

Status: built (2026-12-28) — `deploy.sh`, `build.sh`, `docker-compose.yml` (`x-app`, `app_blue`, `app_green`),
`.env.example`, tests in `internal/platform/deploy`. Amends 0022 item 6 (the deploy) for a service that turns it on;
every other service keeps the stop-start `deploy.sh`.

## Decision
1. **Optional, per service.** The default stays the stop-start swap of 0022 item 6: stop the running container
   (SIGTERM, up to 55 s since 0022 item 11), then start the new one — a few seconds with no app behind nginx (502s), however graceful the
   shutdown is. That is fine for an internal app deployed at a quiet hour. A service used all day by the public, or
   one other apps sign in through, turns blue-green on with `DEPLOY_STRATEGY=bluegreen` (default `recreate`, today's
   behaviour). `./deploy.sh` stays the one command in every runbook. `deploy.sh` reads its settings from the
   environment first, then `.env` (read line by line, never sourced: `.env` is the app's settings, not a script), so
   a CI runner can set them without a file.
2. **Two slots of one app.** Compose services `app_blue` and `app_green`, in the compose profile `bluegreen`, share
   the `app` service's settings through one YAML anchor (`x-app`): the same image `<service>_api:${VERSION}`, `.env`,
   key mounts, logging and networks; only `app` has the `build` section. Each has its own container name
   (`<service>_api_blue` / `_green`) and host port, `127.0.0.1:${LOCAL_ADDRESS_BLUE}` / `${LOCAL_ADDRESS_GREEN}`
   (0022 item 8). The plain `app` service stays for stop-start; on a blue-green service it is the live container
   until its first blue-green deploy, which moves traffic off it like off a slot.
3. **nginx's upstream file is the one record of the live slot.** The site config proxies to `upstream <service>_api
   { include <NGINX_UPSTREAM_FILE>; }`; that file holds one line, `server 127.0.0.1:<port>;`, created once at adoption
   (pointing at the running `app`'s `LOCAL_ADDRESS`), owned by the deploy user and from then on written only by
   `deploy.sh`. No state file of its own that could disagree with what nginx serves. A file that is missing, names no
   known port or holds more than one `server` line stops the script before anything changes.
4. **nginx is reloaded as root, in one of two ways, checked before anything changes.** If `sudo -n nginx -t` works
   (a sudoers line `<deploy user> ALL=(root) NOPASSWD: /usr/sbin/nginx -t, /usr/sbin/nginx -s reload`, for a CI
   runner such as Jenkins), nothing is asked. Otherwise, at a terminal (a person over SSH), `sudo -v` asks the
   password once at the start, so nothing stops halfway; the later calls are `sudo -n`. Without either (no terminal,
   no sudoers line) the script stops with the line to add. No server needs a change to deploy by hand.
5. **A blue-green deploy**, in this order; a failed step leaves the live slot serving and exits non-zero:
   1. The image exists (as today); the live slot is the one the upstream file names.
   2. Recreate the idle slot (blue after `app` or green, green after blue) with the new image (`docker compose
      --profile bluegreen up -d --force-recreate --no-build app_<idle>`); a stopped container left there by the
      previous release is replaced. If docker fails to start it, the slot is stopped and removed (as in 3 and 4).
   3. `GET /healthz` on `127.0.0.1:<idle port>` — the port nginx will use — must answer `"status":"up"` with the
      version being deployed (`APP_VERSION`), within 30 tries a second apart (each at most 2 s). Else the new slot is
      stopped, its last log lines printed, and **removed**: it never served, and left stopped a later rollback would
      take it for the release before (that one was replaced in step 2). nginx and the live slot untouched. The host needs `curl`.
   4. The upstream file is rewritten and `nginx -t` run; a failure puts the old file back and stops and removes the new slot. Then
      `nginx -s reload`: nginx's new workers send every new request to the new slot, its old workers finish the
      requests they already hold.
   5. **Drain**, then stop: wait `DEPLOY_DRAIN_SECONDS` (default 35 = the app's `WriteTimeout` of 30 s + margin, 0031)
      so the old slot's last requests end on their own, then `docker compose stop --timeout 55`: SIGTERM and the
      graceful shutdown as today (the server's 30 s, the background group's 20 s, 5 s to exit; 0022 item 11, amended
      2026-12-31 from 30 s). A service with a route
      that widens its own write deadline past 30 s raises the drain. An old slot that wasn't running (a new server)
      gets no drain. The old container is **stopped, not removed**: it is the rollback. A stopped stop-start `app`
      is removed once a slot follows a slot (the second blue-green deploy): it is two releases back then, never
      the rollback (a running one is left alone).
   6. Print the live container, its port, version and uid (10001).
6. **Rollback = `./deploy.sh rollback`**: start the stopped container that ran before (from green: blue; from blue:
   green if it exists, else the stop-start `app`; green with no blue is refused — green only ever follows blue, so
   `app` is older than the release before). A stopped container exists only if it served (5.2–5.4 remove a failed
   one, 5.5 the stop-start `app` two releases back), so none left = "nothing to roll back to": after a failed
   deploy the release before was already replaced, and the live one is still the good one. Then the same health
   check without a version (it prints the version it found), switch the upstream back, drain, stop the bad slot. It works until the next deploy recreates that slot. No
   down migration is part of it (item 7). `rollback` with `recreate` is refused: there, put the previous `VERSION`
   back and deploy.
7. **What a blue-green service takes on:**
   - **Migrations stay compatible with the release before** (expand, then contract): a column or table the running
     release uses is dropped or renamed only in a later release, once no slot runs code that reads it. This is already
     needed with stop-start — the runbook migrates before the rebuild, so the old container runs on the new schema
     until the swap — blue-green lengthens that window to the drain, and a rollback runs the old release on the new
     schema for as long as it serves.
   - **`DB_SERVICE_CONNECTION_LIMIT` 50**, as for a second replica (0032, amended 2026-12-25): during the drain two
     pools of 25 are open; with 30 the new slot can be refused (SQLSTATE 53300) under load. The shared instance's
     `max_connections` covers it.
   - The background work runs in both slots during the drain and is already safe on several replicas: the cleanup
     worker's deletes are idempotent, security alerts are claimed in `security_alerts` (0029), activity rows are only
     inserts. The ops alerts' dedupe is per process (0011): the same alert can come once from each slot.
   - Rate limits in memory are per slot; the old slot gets no new requests after the switch, so the counts start
     again at each deploy — as with stop-start. With `REDIS_URL` they carry over.
   - Both slots are on the same networks, so nginx's requests arrive from the same Docker gateway and
     `TRUSTED_PROXIES` doesn't change; check `client_ip` in the access log after the first blue-green deploy.
   - Clients see either release during the drain and after a rollback: the API stays backward compatible
     (`docs/API.md`), as it already must for a client that loaded before a deploy.
8. **`deploy.sh` finds a container by its exact name** (`docker ps --filter name=^<name>$`): a plain name filter
   matches every name that holds it, so the stop-start check counted a running `<service>_api_blue` as the app. The
   check reads docker's output whole (`[ -n "$(docker ps …)" ]`), never through `| grep -q`: under `pipefail` a
   docker that writes after `grep` quit reads as "not running".
9. **`build.sh`'s prune removes dangling images one by one and never fails on one in use.** With a reused tag
   (`latest` on a dev server) the stopped slot keeps the replaced image; `docker rmi` of all of them at once failed on
   it and, under `set -e`, stopped `build.sh` — and that image is the rollback.

## Why
- A stop-start deploy is a short outage every release. For an internal app that is a scheduling question; for a
  public service, or a sign-in service every other app depends on, it is a visible failure, and it pushes releases
  to night hours.
- Switching nginx's upstream is atomic for new requests and keeps the two releases apart: after the reload only the
  new one gets traffic, and the old one serves only the requests it already had. The health check runs on the very
  port nginx is switched to, with the version, so a slot that started another image or didn't start never gets
  traffic.
- Keeping the old slot stopped makes rollback a switch back to a release that already ran, without a rebuild.
- The two sudo modes cost nothing today (deploys are run by hand) and leave a CI runner one sudoers line away.
- Optional because it costs every adopting service two ports, an upstream file, the expand / contract discipline and
  a higher connection limit; an internal app gains little for that.

## Not chosen
- **Both slots in one upstream**, nginx failing over when the old one stops: no reload, but both releases serve side
  by side for the whole drain, and a request on a keep-alive connection the old slot closes can come back 502 (nginx
  doesn't pass a non-idempotent request on once it was sent).
- **A proxy container** (Traefik, Caddy) switched by labels or an API: one more moving part on each host, where every
  host already runs nginx (the deploy runbook).
- **Swarm / Kubernetes rolling updates**: not how the hosts run.
- **A state file of the live slot**: it can disagree with nginx after a manual change; the upstream file can't.
- **A sudoers line on every server from the start**: a server change nobody needs while deploys are run by hand.

## Tests
`internal/platform/deploy` runs both scripts in a Debian container (`testhelper.StartShell`, the pinned Postgres
image, its server never started) with stub `docker`, `curl`, `sudo` and `sleep` on `PATH` (`testdata/stubs`) that
log every call and keep the containers as files; the stub's name filter matches like Docker's (anchored = exact,
plain = substring).
- `TestDeployScript_I`: recreate is the stop-start swap; a running slot isn't taken for the app; the first blue-green
  deploy starts blue next to `app`, switches, drains, stops `app`; blue → green → blue; a live slot that isn't
  running gets no drain; a slot docker fails to start, one that never reports up and one that reports another version are stopped and
  removed, nginx untouched; the second blue-green deploy removes a stopped `app`, a running one is left alone; after a
  failed deploy a rollback refuses (never starts the rejected release) or, right after the first deploy, goes back to
  `app`;
  `nginx -t` refusing the new upstream puts the old file back; sudo needing a password with no terminal stops before
  anything changes, at a terminal (`script`) asks once and runs through; rollback from green to blue and from blue
  to `app`, refused with `app` live, from green with no blue (`app` not started) and with `recreate`; a missing
  upstream file, a port of no slot, one port for both slots, `LOCAL_ADDRESS` on a slot's port or not a port, a drain that isn't a number, an unknown strategy, a missing image are refused before anything changes; the
  environment wins over `.env`.
- `TestBuildScript_I`: dangling images removed one by one; one a container still uses is kept and the build passes.
- Mutations caught: the name filter without anchors, the health check without the version or without the check, the
  old upstream file not put back, no drain, a password asked without a terminal, the environment ignored, the old slot
  removed instead of stopped, a failed start left running, `docker rmi` of all dangling images at once.
- Before a service relies on it: one real deploy and one rollback on its dev server with a request loop through the
  domain that sees no error (adoption step 6 below).

## Adopting it in a derivative
Only a service that turns it on.
1. Copy the `x-app` anchor and both slot services into its compose, and `deploy.sh` / `build.sh` (rename the
   containers). Into `.env` / `.env.example`, with these values written out:
   ```
   DEPLOY_STRATEGY=bluegreen
   LOCAL_ADDRESS_BLUE=8081
   LOCAL_ADDRESS_GREEN=8082
   NGINX_UPSTREAM_FILE=/etc/nginx/upstreams/<service>_api.conf
   DEPLOY_DRAIN_SECONDS=35
   ```
   (`LOCAL_ADDRESS` stays: the stop-start `app` keeps it until the first blue-green deploy.) Pick two host ports free
   on that server, both different from `LOCAL_ADDRESS` (`deploy.sh` refuses one port for two containers).
2. `.env.db`: `DB_SERVICE_CONNECTION_LIMIT=50`, then `make db_roles DB_CONTAINER=<shared container>`; check the
   shared instance's `max_connections` covers it.
3. On the server, once: back up the site file (`cp` to `.bak-*`); `sudo mkdir -p /etc/nginx/upstreams`; create the
   upstream file with the running app's port and give it to the deploy user:
   `echo 'server 127.0.0.1:<LOCAL_ADDRESS>;' | sudo tee /etc/nginx/upstreams/<service>_api.conf` and
   `sudo chown <deploy user> /etc/nginx/upstreams/<service>_api.conf`.
4. In the site file (per-line edit), add `upstream <service>_api { include /etc/nginx/upstreams/<service>_api.conf; }`
   and change this app's `proxy_pass http://127.0.0.1:<LOCAL_ADDRESS>` to `proxy_pass http://<service>_api`; `sudo
   nginx -t`, `sudo nginx -s reload`; the domain still answers (nothing moved yet).
5. `./build.sh && ./deploy.sh` (it asks the sudo password once): blue starts, takes the traffic, `app` is stopped.
6. Check: a request loop through the domain (`while sleep 0.2; do curl -s -o /dev/null -w '%{http_code}\n'
   https://<domain>/healthz; done`) shows only 200 during a second `./deploy.sh` and during `./deploy.sh rollback`;
   `client_ip` in the access log is the real client.
For a CI runner later: the sudoers line of item 4 (`sudo visudo -f /etc/sudoers.d/<deploy user>-nginx`).
Rollback of the adoption: the site's old `proxy_pass`, `nginx -s reload`, `DEPLOY_STRATEGY=recreate` and
`./deploy.sh` (stop-start on `app`); stop the slots by hand.
