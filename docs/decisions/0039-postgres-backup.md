# 0039 — Postgres backup and restore: nightly dumps per host, a tested restore, a monthly drill

Status: built (2026-12-29); amended and built the same day — item 8, the dumps are encrypted (age); amended
2027-01-01: a good run writes its time for the node exporter, and a missed night alerts (item 5, with 0038 item 5);
amended 2027-01-01 again: a copy to S3-compatible storage with object lock, which the host can't delete (item 4)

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
   **Or / and a bucket of S3-compatible storage the host can't delete from** (amended 2027-01-01, user: the backups go
   to S3-compatible storage with a new user of their own, put and list only, the bucket with versioning and object
   lock, the retention by the bucket's lifecycle): root on a taken host can wipe an rsync remote; a bucket whose copies
   are locked can't be wiped by anyone for 7 days.
   - `BACKUP_S3_BUCKET` (+ `_ENDPOINT`, `_REGION`, `_PREFIX` = the host's folder, default `HOST_LABEL`, and the
     storage user's `_ACCESS_KEY_ID` / `_SECRET_ACCESS_KEY` in `backup.env`), next to `BACKUP_REMOTE` or instead of it;
     either one stops the "no copy off the host" warning. Checked before any dump (an endpoint `http(s)://host[:port]`,
     a bucket name S3 allows, a prefix of plain folder names with no `.` / `..`, both keys, rclone installed): a night
     must not end with its copy refused for a typo. A plain `http` endpoint is warned (the files are encrypted, their
     names and sizes are not).
   - **rclone** (Debian / Ubuntu package, ≥ 1.60), its settings in the one command's environment: the keys never on a
     command line, no config file. Layout `daily/<host>/<day>/`, `weekly/<host>/<day>/`, `monthly/<host>/<day>/`: one
     lifecycle rule per folder serves every host. Every day written or replaced on the host is listed in
     `.s3-pending` before it changes and uploaded whole (`--ignore-times`: a second run of a day replaces it as new
     versions — comparing times would read the objects' metadata, which the user may not); a copy that failed leaves
     the list, so the next run uploads those days whole again: a day in the bucket never mixes two runs' files (each
     run encrypts anew: same sizes, other bytes, which a size compare can't tell). Then per folder what the bucket
     lacks (`--size-only`: the days from before the bucket), then `rclone check --size-only --one-way` (every local
     file there by name and size); only then is the list emptied (found in review round 1). `copy`, never `sync`; no
     bucket check and no read after a write (`--s3-no-check-bucket`, `--s3-no-head`): **the storage user may only put
     and list.** A refused copy fails the night like a refused rsync (the alert, no metric).
   - **The bucket, the owner's step** (README *S3-compatible storage*): object lock on at creation, default retention
     **COMPLIANCE 7 days**, lifecycle expiring `daily/` after 8 days, `weekly/` after 35, `monthly/` after 100 (a little
     longer than the host keeps them, so the run's check holds) and older versions a day later, the user's policy
     `s3:PutObject` + `s3:ListBucket` on that bucket only; a key that reads, for restores and drills, kept off the hosts.
     Each host checks the real bucket once at set-up (a run, the files and their COMPLIANCE retention, a delete by the
     owner and by the user refused).
   - **Tested against versitygw** (an S3 gateway, pinned by digest; user decision 2027-01-01 — the plan said MinIO,
     which no longer publishes images): it enforces object lock (a put needs a checksum, COMPLIANCE refuses every
     delete) and bucket policies as S3 does, so a put-and-list user and a locked bucket are what the tests run
     against. Not the real provider in CI: the repo is public (no storage key in CI), and a COMPLIANCE test copy can't
     be deleted.
5. **A failed run is seen:** the unit fails (`systemctl --failed`, the journal), and when `TELEGRAM_BOT_TOKEN` +
   `TELEGRAM_CHAT_ID` are set (the ops chat, 0011) a Telegram alert is sent — for every failure: a dump, a full or
   read-only disk, a run still holding the lock, a refused rsync. The token reaches `curl` on its standard input,
   never its command line (every user of the host can read that); a refused alert is logged (`curl -f`). One run or
   prune at a time (`flock`); a killed run's temp folder is removed by the next one.
   **A night that never ran is seen too** (amended 2027-01-01): a failed run alerts, but a timer switched off, a host
   rebooted into a broken unit or a script removed sends nothing. So each good run writes its end time and database
   count to `BACKUP_METRICS_DIR` (`postgres_backup.prom`, default `/var/lib/node_exporter/textfile`, the observability
   stack's node exporter reads it, 0038 item 5), replaced whole, folder `755` and file `644` whatever the unit's umask;
   a failed run leaves it as it was, and the stack's `BackupTooOld` fires when it is 26 h old or missing. A metric
   that can't be written is a warning, never a failed backup. Tests: `TestBackup_I` (written with the run's time and
   modes, unchanged by a failed night, a warning when it can't be written, none with an empty `BACKUP_METRICS_DIR`).
6. **Restore never writes over a database:** `restore.sh <dump>.age <new database> <age key file>` checks the dump
   against its
   `SHA256SUMS`, refuses a database that exists, and stops at the first error (`--exit-on-error`) and drops the new
   database: a dump that can't be restored whole leaves nothing. Owners and
   grants come back as dumped. Putting the copy in place of a lost database (rename, then `make db_roles` for the
   database's settings, `CONNECT` and the role timeouts, which a plain `pg_dump` doesn't carry) is a deliberate,
   separate step of the runbook.
7. **Restore is proven twice:**
   - in CI: `internal/platform/backup` runs both scripts on a Postgres shared by two services with every run's real
     dumps — what is dumped, the files' modes, the retention, a failed night, the alert, the lock, the remote (rsync; the bucket on versitygw: `TestBackup_S3_I`,
     `TestBackup_S3Settings_I`), each
     refusal of restore — and the whole drill (the database dropped, restored, renamed, the roles script run, the
     service reading its rows and writing new ones);
   - on each host: **a monthly drill** (README *Monthly drill*): last night's dump restored into a scratch database,
     its row counts compared, the scratch database dropped, the date written in the host's ops log.
8. **Every file of a backup is encrypted with age** (amended 2026-12-29, user: "tambah ke 0039 untuk enkripsi
   dumpnya"): `<db>.dump.age` and `globals.sql.age`, to every public key in `BACKUP_AGE_RECIPIENTS_FILE`
   (`/etc/postgres-backup/recipients.txt`, one `age1…` line per key that can restore — at least one: a team key,
   amended 2026-12-31, kept in the team's password manager plus one offline copy so a lost copy loses nothing; more
   keys optional). **The private key is never on the host:** it is brought onto the host for a restore only
   (`restore.sh`'s third argument), then deleted. So the backups, on the host and on the remote, are readable by
   whoever holds that key only — not by someone who copies the remote, a backup disk or the folder.
   - The plain dump exists only in the run's temp folder (root's, removed however the run ends — a failure, or a
     stop by the unit's timeout, a shutdown or Ctrl-C, which also alerts): it is read back
     (`pg_restore --list`) and sealed right away; the host can't decrypt it afterwards.
   - `SHA256SUMS` is over the encrypted files: the host and the remote check a day without a key.
   - A run refuses to start without a recipient (a dump is never kept unencrypted) or when the recipients file, or
     any folder above it, is not root's or is writable by others, or the path holds a symlink: whoever adds a key
     there — or swaps the file while a dump runs — reads every backup after it.
   - `restore.sh` decrypts the whole file once before it creates anything: a key the dump isn't encrypted to, or a
     damaged file (age authenticates every chunk), stops there.
   - The monthly drill uses a different person's key each time: a key nobody can find is a backup nobody can read.

## Why

- `pg_dump` per database, not a file-system copy or WAL archiving: it restores one service without the others, across
  Postgres versions, and needs nothing but the container. A point-in-time recovery (WAL archiving, pgBackRest) is the
  next step for a service that can't lose a day — a decision of its own when one needs it.
- No passwords in the backup: the remote is a second place the dumps live, and roles.sh already knows every password.
- A restore that only writes into a new name can be run by anyone on call without fear of making things worse.

## Not chosen

- **gpg instead of age:** a keyring, trust settings and subkeys for what is one public key per person here; age takes
  a file of keys and nothing else. age is a Debian / Ubuntu package (`apt-get install age`).
- **A key on the host that decrypts** (symmetric encryption, a passphrase in the settings): whoever takes the host
  takes the key with the backups — only the remote copy would be protected.
- **A remote the host can't delete from** (object lock, an append-only pull from the backup host): not chosen at
  first — the rsync push with `--delete` lets root on a taken host wipe the remote too. Chosen since 2027-01-01 for the
  bucket (item 4); an rsync remote still can be wiped.
- **rclone `sync` (mirror deletes to the bucket), or the script expiring old copies:** needs a delete right, the one
  thing a taken host must not have. The bucket's lifecycle expires them.
- **A bucket per host:** one lifecycle per bucket and more keys to keep; the host's folder under `daily/` etc. does the
  same with three rules.
- **A backup per service in its own compose:** the instance is shared (0032); one job sees every database.
- **Dumping from inside the app container or CI:** the backup must run while the app is down, and CI has no data.

## Consequences

- Each host installs it once (README *Install*) and keeps the settings in `/etc/postgres-backup/backup.env`
  (root, `600`).
- The disk holds about 7 + 4 + 3 days of dumps at worst (less: hard links); the README says how to check the size.
- A restore needs the roles first. A host rebuilt from nothing: Postgres, the roles from the day's `globals.sql.age`, each
  database restored under its own name, then `make db_roles` per service (the script needs its database to exist)
  and `make migrate_up` — README *A host rebuilt from nothing*, proven by `TestRestore_NewHost_I`.

## Adopting it (a derivative)

Nothing in the service's code. On each of its hosts: the timer installed once per host (skip it where another service
already installed it — one per instance), `age` installed, the recipients file with the team key (or more),
`BACKUP_REMOTE` and / or the bucket set (rclone installed; the bucket and its user the storage owner's step, the
check against the real bucket done), the first drill done (with one of those keys) and written down.
