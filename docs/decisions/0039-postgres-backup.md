# 0039 — Postgres backup and restore: nightly dumps per host, a tested restore, a monthly drill

Status: built (2026-12-29)

Every service keeps its data in one Postgres per host, shared by the services (0032). Nothing backed it up: a lost
disk, a wrong `DELETE` or a bad migration lost the data for good, and nobody had ever restored a database. Tier S:
a backup that runs by itself, says when it failed, leaves the host, and is proven to restore.

## Decision

1. **One backup per host, of the shared Postgres** (`deploy/backup/`), not one per service: like the instance itself
   (0032) and the observability stack (0038). `backup.sh` is run by a systemd timer on the host
   (`postgres-backup.timer`, every night at 02:30 + up to 15 min, `Persistent`: a night the host was off runs at the
   next boot), as root, at low CPU and I/O priority.
2. **What is dumped, every night:**
   - every database of the instance that takes connections (not `postgres`, not the templates), each as its own
     `pg_dump -Fc` file (`<db>.dump`): one service's database restores on its own, the others untouched;
   - the roles and their settings without their passwords (`pg_dumpall --globals-only --no-role-passwords` →
     `globals.sql`): a backup copied off the host carries no password; `scripts/postgres/roles.sh` sets them again;
   - a `SHA256SUMS` of the files. Each dump is read back with `pg_restore --list` before the day counts, and the day
     goes into place only whole (a temp folder renamed at the end): a failed night leaves the earlier days as they
     were and no half day.
   It reaches the server with `docker exec` as the container's superuser over its local socket: no database password
   in the script or its settings.
3. **Kept 7 daily, 4 weekly (a Sunday's), 3 monthly (a 1st's)** (`KEEP_DAILY` / `KEEP_WEEKLY` / `KEEP_MONTHLY`, each
   at least 1): a week's and a month's backup are hard links to the day's files, no second copy on the disk. Every file
   is root's only (`umask 077`, the folder `700`): a dump holds every row, password hashes and personal data included.
4. **Off the host: `BACKUP_REMOTE`** (an rsync destination, over ssh) mirrors the folder after each run. It is
   optional, but **a backup on the same host is not safe**: every run without it logs a warning, and the runbook says
   so. The remote keeps what the host keeps (`-H` keeps the hard links, `--delete-delay` deletes after the new day
   arrived).
5. **A failed run is seen:** the unit fails (`systemctl --failed`, the journal), and when `TELEGRAM_BOT_TOKEN` +
   `TELEGRAM_CHAT_ID` are set (the ops chat, 0011) a Telegram alert is sent — for every failure: a dump, a full or
   read-only disk, a run still holding the lock, a refused rsync. The token reaches `curl` on its standard input,
   never its command line (every user of the host can read that); a refused alert is logged (`curl -f`). One run or
   prune at a time (`flock`); a killed run's temp folder is removed by the next one.
6. **Restore never writes over a database:** `restore.sh <dump> <new database>` checks the dump against its
   `SHA256SUMS`, refuses a database that exists, and stops at the first error (`--exit-on-error`) and drops the new
   database: a dump that can't be restored whole leaves nothing. Owners and
   grants come back as dumped. Putting the copy in place of a lost database (rename, then `make db_roles` for the
   database's settings, `CONNECT` and the role timeouts, which a plain `pg_dump` doesn't carry) is a deliberate,
   separate step of the runbook.
7. **Restore is proven twice:**
   - in CI: `internal/platform/backup` runs both scripts on a Postgres shared by two services with every run's real
     dumps — what is dumped, the files' modes, the retention, a failed night, the alert, the lock, the remote, each
     refusal of restore — and the whole drill (the database dropped, restored, renamed, the roles script run, the
     service reading its rows and writing new ones);
   - on each host: **a monthly drill** (README *Monthly drill*): last night's dump restored into a scratch database,
     its row counts compared, the scratch database dropped, the date written in the host's ops log.

## Why

- `pg_dump` per database, not a file-system copy or WAL archiving: it restores one service without the others, across
  Postgres versions, and needs nothing but the container. A point-in-time recovery (WAL archiving, pgBackRest) is the
  next step for a service that can't lose a day — a decision of its own when one needs it.
- No passwords in the backup: the remote is a second place the dumps live, and roles.sh already knows every password.
- A restore that only writes into a new name can be run by anyone on call without fear of making things worse.

## Not chosen

- **Encrypting the dumps** (gpg / age before rsync): the remote is our own host over ssh, root-only on both ends. A
  remote someone else runs (object storage, another company's server) needs it first — amend this decision then.
- **A backup per service in its own compose:** the instance is shared (0032); one job sees every database.
- **Dumping from inside the app container or CI:** the backup must run while the app is down, and CI has no data.

## Consequences

- Each host installs it once (README *Install*) and keeps the settings in `/etc/postgres-backup/backup.env`
  (root, `600`).
- The disk holds about 7 + 4 + 3 days of dumps at worst (less: hard links); the README says how to check the size.
- A restore needs the roles first. A host rebuilt from nothing: Postgres, the roles from the day's `globals.sql`, each
  database restored under its own name, then `make db_roles` per service (the script needs its database to exist)
  and `make migrate_up` — README *A host rebuilt from nothing*, proven by `TestRestore_NewHost_I`.

## Adopting it (a derivative)

Nothing in the service's code. On each of its hosts: the timer installed once per host (skip it where another service
already installed it — one per instance), `BACKUP_REMOTE` set, the first drill done and written down.
