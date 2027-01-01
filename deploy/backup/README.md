# Postgres backup and restore (decision 0039)

One backup per host, of the shared Postgres (decision 0032): every night each database is dumped on its own, the
roles without their passwords, every file encrypted with [age](https://age-encryption.org) to the team's key (the
one that can restore), kept 7 daily / 4 weekly / 3 monthly, and copied off the host: to `BACKUP_REMOTE` (rsync over
ssh) and / or to a bucket of S3-compatible storage (`BACKUP_S3_BUCKET`), whose object lock keeps every copy for 7
days even against root on a host that was taken. **Without either the backups live on the same disk as the
database: not a safe backup.** The private keys
are never on the host: lose every one of them and the backups are unreadable.

## Files

| File | What it is |
|---|---|
| `backup.sh` | one run: `pg_dump -Fc` per database, `globals.sql` (roles, no passwords), each sealed with age, `SHA256SUMS`, retention, the copies off the host (rsync, rclone) |
| `restore.sh` | `restore.sh <db>.dump.age <new database> <age key file>`: checks and opens the dump, restores it into a database that doesn't exist yet |
| `postgres-backup.service` / `.timer` | the systemd units: every night at 02:30 (+ up to 15 min) |
| `.env.example` | the settings, installed as `/etc/postgres-backup/backup.env` |

A day's folder, `/var/backups/postgres/daily/2026-12-29/`: `<database>.dump.age` for each database (not `postgres`,
not the templates), `globals.sql.age`, `SHA256SUMS` (of the encrypted files: checked without a key). A Sunday's is also in `weekly/`, a 1st's in `monthly/` (hard links: no
second copy). Everything is root's only (`700` / `600`): a dump holds every row, password hashes included.

`<superuser>` below is the instance's (`POSTGRES_USER` of `.env.db`); the scripts read it from the container
themselves.

## Install (once per host)

**The key, once per team (not per host):** one team key, made once on a trusted machine, `age-keygen -o backup.key`
(it prints the public key, `age1…`). The file goes into the team's password manager **and** one offline copy, then
off that machine: a lost key makes every backup unreadable, so two copies, never on a host. Its public line goes into
each host's recipients file. More keys (one per person) are optional: each line is one more key that opens every
backup.

From the repo's folder on the host:

0. `sudo apt-get install -y age` (Debian / Ubuntu; `age --version` ≥ 1.1), and `rclone` too for a bucket
   (`rclone version` ≥ 1.60).
1. `sudo install -m 700 deploy/backup/backup.sh /usr/local/sbin/postgres-backup` and
   `sudo install -m 700 deploy/backup/restore.sh /usr/local/sbin/postgres-restore`
2. `sudo install -d -m 700 /etc/postgres-backup` and
   `sudo install -m 600 deploy/backup/.env.example /etc/postgres-backup/backup.env`, then set in it
   `PG_CONTAINER` (the shared Postgres' container, `docker ps`), `BACKUP_REMOTE` and / or the `BACKUP_S3_*` keys (see
   *Off the host*), the
   Telegram pair to be told of a failed night, and `BACKUP_METRICS_DIR` (the observability stack's
   `NODE_EXPORTER_TEXTFILE_DIR`, the same path; the default is both's). The recipients: `sudo tee /etc/postgres-backup/recipients.txt`, paste
   one `age1…` line per person (a `# name` line above each helps), Ctrl-D; it stays `root:root`, mode `644`, in a
   folder only root can write to (a run refuses a file others can change, in a folder others can write to or behind a
   symlink: whoever adds a key there reads every backup after it). A person who leaves: take
   the line out; the days already made stay readable by their key until they are pruned.
3. `sudo cp deploy/backup/postgres-backup.service deploy/backup/postgres-backup.timer /etc/systemd/system/`, then
   `sudo systemctl daemon-reload && sudo systemctl enable --now postgres-backup.timer`
4. A first run by hand: `sudo systemctl start postgres-backup.service`, then `journalctl -u postgres-backup -n 30`
   ends with `done: <n> databases in daily/<today>`; `sudo ls -l /var/backups/postgres/daily/<today>`;
   `cat /var/lib/node_exporter/textfile/postgres_backup.prom` has this run's time (the stack's *Host overview* shows
   its age).
5. `systemctl list-timers postgres-backup.timer` shows the next run.

An update of the scripts: step 1 again (the settings and the backups stay).

## Off the host: `BACKUP_REMOTE`

An rsync destination over ssh, e.g. `backup@backup-host:/srv/backups/db-host-1`, mirrored after each run (what is
pruned here is pruned there). On the host, as root: an ssh key of its own (`sudo ssh-keygen -t ed25519 -f
/root/.ssh/postgres_backup -N ''`), its public key on the remote for a user that can write only that folder, and in
`/root/.ssh/config`:

```
Host backup-host
    User backup
    IdentityFile /root/.ssh/postgres_backup
```

Then `sudo ssh backup-host true` once (to accept the host key) and a run by hand: the journal says `copied to …`.
Without it (or a bucket) every run logs `WARNING: no BACKUP_REMOTE or BACKUP_S3_BUCKET`. root on the host can delete
what it mirrored there: for copies a taken host can't erase, use a bucket as well.

## Off the host: S3-compatible storage (`BACKUP_S3_BUCKET`)

After each run `backup.sh` copies the backups with rclone to `daily/<host>/<day>/`, `weekly/<host>/<day>/` and
`monthly/<host>/<day>/` of the bucket (`<host>` = `BACKUP_S3_PREFIX`, by default `HOST_LABEL`, then the host's
name). Every day written or replaced on the host since the last good copy is uploaded whole (a second run of a day
replaces its files as new versions, the first ones kept until they expire; a night whose copy failed leaves its days
listed in `/var/backups/postgres/.s3-pending`, and the next run uploads them whole, so a day in the bucket never mixes
two runs' files), then whatever of the local days the bucket lacks (the days from before the bucket was set), then
every local file is checked there by name and size; only then is the list emptied. It **never deletes** in the bucket, and its user can't: the bucket expires
the copies by itself. Its keys reach rclone in its environment, never on a command line; `backup.env` stays root's,
`600`.

### The bucket (once, by the storage's owner)

1. **A new bucket with object lock**, turned on when it is created (most providers can't add it later; it turns on
   versioning).
2. **Default retention: COMPLIANCE, 7 days.** For 7 days after it arrives nobody — the storage's own admin included —
   can delete a copy or shorten its retention: a taken host, a leaked key or a wrong click can't erase last week.
3. **Lifecycle, one rule per folder** (the providers take the S3 JSON, or the same in their console):

   ```json
   {"Rules": [
     {"ID": "daily",   "Status": "Enabled", "Filter": {"Prefix": "daily/"},   "Expiration": {"Days": 8},   "NoncurrentVersionExpiration": {"NoncurrentDays": 1}},
     {"ID": "weekly",  "Status": "Enabled", "Filter": {"Prefix": "weekly/"},  "Expiration": {"Days": 35},  "NoncurrentVersionExpiration": {"NoncurrentDays": 1}},
     {"ID": "monthly", "Status": "Enabled", "Filter": {"Prefix": "monthly/"}, "Expiration": {"Days": 100}, "NoncurrentVersionExpiration": {"NoncurrentDays": 1}},
     {"ID": "leftovers", "Status": "Enabled", "Filter": {"Prefix": ""}, "Expiration": {"ExpiredObjectDeleteMarker": true}, "AbortIncompleteMultipartUpload": {"DaysAfterInitiation": 1}}
   ]}
   ```

   8 / 35 / 100 days: a little longer than the host keeps its 7 days / 4 Sundays / 3 firsts, so every day the host has
   is in the bucket too (the run's check counts on it). Raising `KEEP_DAILY` / `KEEP_WEEKLY` / `KEEP_MONTHLY` means
   raising these too: a day the bucket expired while the host still keeps it is uploaded again every night. An expired copy becomes an older version and goes a day
   later — never before its 7 locked days are over. Check the provider's minimum storage duration: some bill a file
   for 30 or 90 days whatever the rule says.
4. **A user of its own for the backups** (not an application's), allowed to put and list on this bucket only:

   ```json
   {"Version": "2012-10-17", "Statement": [
     {"Effect": "Allow", "Action": ["s3:PutObject"],  "Resource": ["arn:aws:s3:::<bucket>/*"]},
     {"Effect": "Allow", "Action": ["s3:ListBucket"], "Resource": ["arn:aws:s3:::<bucket>"]}
   ]}
   ```

   Its access key and secret go into each host's `backup.env` (`BACKUP_S3_ACCESS_KEY_ID`,
   `BACKUP_S3_SECRET_ACCESS_KEY`), nowhere else. `BACKUP_S3_ENDPOINT` is the provider's `https://` endpoint of the
   bucket's region, `BACKUP_S3_REGION` that region.
5. **A key that reads, for a restore and the drill:** the storage owner's, or a user with `s3:GetObject`,
   `s3:GetObjectVersion`, `s3:ListBucket` and `s3:ListBucketVersions` on the bucket (the versions are what is left if
   a taken host overwrote the current files with its put right: they are locked, the new ones are only newer). It lives in the team's password manager, never on a host
   except for the minutes of a restore.

### Check it once against the real bucket (at set-up, and on each new host)

The automated tests run against an S3 gateway in a container; only this proves the provider's bucket is set up as
above.

1. A run by hand (*Install* step 4): the journal says `copied to s3 <bucket>/{daily,weekly,monthly}/<host> and
   checked`, then `done: …`.
2. In the provider's console (or with the reading key): `daily/<host>/<today>/` holds `SHA256SUMS`,
   `globals.sql.age` and one `<db>.dump.age` per database, and a file's retention says COMPLIANCE, until 7 days after
   the run.
3. As the storage owner, with the console showing versions, delete one of those files' **version**: refused
   (locked). A plain delete without a version is not refused, on any S3 with versioning: it only adds a delete
   marker, the version stays (and the lifecycle's last rule clears the marker).
4. As the backup user, a delete is refused too (the keys on curl's standard input, never its command line):
   `read -rs id; read -rs secret;` then `printf 'user = "%s:%s"\n' "$id" "$secret" | curl -sS -o /dev/null -w
   '%{http_code}\n' -K - --aws-sigv4 'aws:amz:<region>:s3' -X DELETE
   https://<endpoint host>/<bucket>/daily/<host>/<today>/SHA256SUMS` → `403`; then `unset id secret`.
5. Write the date and what you saw in the host's ops log.

### Restore from the bucket

When the host's own copy is gone (a lost disk, a host rebuilt from nothing): the reading key on the host for the
restore only, then the day back into the backup folder, then *Restore* as usual.

```sh
read -rs id; read -rs secret; export RCLONE_S3_ACCESS_KEY_ID="$id" RCLONE_S3_SECRET_ACCESS_KEY="$secret"
sudo -E RCLONE_CONFIG=/dev/null RCLONE_S3_PROVIDER=Other RCLONE_S3_ENDPOINT=https://<endpoint host> \
  RCLONE_S3_REGION=<region> rclone copy :s3:<bucket>/daily/<host>/<day> /var/backups/postgres/daily/<day>
sudo sh -c 'cd /var/backups/postgres/daily/<day> && sha256sum -c SHA256SUMS'   # every line OK
unset RCLONE_S3_ACCESS_KEY_ID RCLONE_S3_SECRET_ACCESS_KEY id secret
```

## When a night fails

The unit fails (`systemctl --failed` lists `postgres-backup.service`), the journal says why
(`journalctl -u postgres-backup`), and with the Telegram pair set the ops chat gets `postgres backup — FAILED on
<day>: <what failed>` — also for a full or read-only disk, a run still holding the lock, a refused copy to the
remote. The earlier days are untouched and no half day is left. Fix the cause, then run it by hand (step 4).

**A night that never ran** (the timer off, a broken unit, the script gone) sends no alert of its own: each good run
writes its time to `BACKUP_METRICS_DIR/postgres_backup.prom` (decision 0039 item 5), and the observability stack's
`BackupTooOld` fires when that is 26 hours old, or missing (decision 0038 item 5). A failed run leaves it as it was.
A metric that can't be written is only a warning in the journal (`WARNING: the metric for the node exporter was not
written`): the backup itself is made.

## Restore

**The key, for the restore only:** the person restoring puts their private key on the host, `sudo install -m 600
/dev/stdin /root/restore.key` (paste, Ctrl-D), and removes it afterwards, `sudo shred -u /root/restore.key`.

`postgres-restore` only ever restores into a **new** database: it checks the dump against the `SHA256SUMS` next to
it, opens the whole file with the key once before it creates anything (a key it isn't encrypted to, or a damaged
file, stops there), refuses a name that exists, and drops the new database at the first error (a dump that can't be
restored whole leaves nothing).
The roles must exist on the instance: they do on a running host; a host rebuilt from nothing: see below.
`<superuser>` connects to the `postgres` database (`-d postgres`): psql's default is a database named like the user.

A lost or broken database `<db>` of one service:

1. Stop that service's app (`docker stop <app container>`): nothing writes while it is swapped.
2. `sudo postgres-restore /var/backups/postgres/daily/<day>/<db>.dump.age <db>_restore /root/restore.key` →
   `restored <db>.dump.age into <db>_restore (<n> tables)`.
3. Keep the broken one aside, don't drop it yet: `docker exec <pg> psql -U <superuser> -d postgres -c 'ALTER DATABASE
   <db> RENAME TO <db>_broken'` (a database that is gone: skip), then `docker exec <pg> psql -U <superuser> -d postgres
   -c 'ALTER DATABASE <db>_restore RENAME TO <db>'`. A rename fails while anyone is connected to it:
   `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '<db>'` first.
4. `make db_roles DB_CONTAINER=<pg>` from the service's folder: the database's `CONNECT` grants and the roles'
   timeouts in it (a `pg_dump` doesn't carry them) come back.
5. Migrations: `make migrate_up` (a backup from before the last release is a version behind).
6. Start the app; `/healthz`, a login, one main flow. Then, once it is right, `DROP DATABASE <db>_broken`, and
   `sudo shred -u /root/restore.key`.

The day you restore from loses what was written after its dump (up to a day): say so to the service's owner.

### A host rebuilt from nothing

The backups come back from the remote first (`sudo install -d -m 700 /var/backups/postgres`, then
`sudo rsync -aH backup-host:/srv/backups/<host>/ /var/backups/postgres/`, or the days from the bucket: *Restore from
the bucket*), the scripts are installed (*Install*,
steps 0–2; the timer once the databases are back), the restoring person's key is in `/root/restore.key`.

1. Start the shared Postgres (README of the repo, the same `docker run`).
2. The roles of every service, from the day's `globals.sql.age` (no passwords in it; the superuser's own line fails,
   it exists already): `sudo age -d -i /root/restore.key /var/backups/postgres/daily/<day>/globals.sql.age |
   docker exec -i <pg> psql -U <superuser> -d postgres`.
3. Each database under its own name (none exists yet): `sudo postgres-restore
   /var/backups/postgres/daily/<day>/<db>.dump.age <db> /root/restore.key`.
4. From each service's folder: `make db_roles DB_CONTAINER=<pg>` (passwords, `CONNECT`, timeouts), then
   `make migrate_up`, then start the app and check it as in step 6 above; `sudo shred -u /root/restore.key`.
5. The observability stack's role `monitor` (its password isn't in `globals.sql` either): from
   `deploy/observability`, `./postgres_monitor.sh <pg>` (it keeps the password in `secrets/`, or makes one and then
   `docker compose up -d --force-recreate postgres-exporter`); `pg_up` is `1` again.

## Monthly drill

The first working day of each month, on each host: a backup nobody has restored is a guess.

1. **A different person each month, with their own key** (a key nobody can find is a backup nobody can read): the
   key into `/root/restore.key` (*Restore*), then `sudo postgres-restore
   /var/backups/postgres/daily/<yesterday>/<db>.dump.age drill_<db> /root/restore.key` for one service's database (a
   different one each month).
2. Compare it with the live one: `docker exec <pg> psql -U <superuser> -d drill_<db> -c 'ANALYZE' -c "SELECT relname,
   n_live_tup FROM pg_stat_user_tables ORDER BY relname"` against the same on `<db>` (a day's writes apart), and one
   known row.
3. `docker exec <pg> psql -U <superuser> -d postgres -c 'DROP DATABASE drill_<db>'`, `sudo shred -u
   /root/restore.key`.
4. On the remote too, once a quarter, as root (the ssh key is root's): `sudo rsync -a
   backup-host:/srv/backups/<host>/daily/<day>/ /root/drill/`, `sudo sh -c 'cd /root/drill && sha256sum -c SHA256SUMS'`
   (every line `OK`), then `sudo rm -rf /root/drill`. From a bucket: the same with the reading key (*Restore from the
   bucket*, into `/root/drill/`), and once a quarter restore a database from that copy (step 1 on it).
5. Write the date, the database, whose key, the counts and the time it took in the host's ops log.

## Size

`sudo du -sh /var/backups/postgres` (hard links counted once) and `sudo du -sh /var/backups/postgres/daily/*`:
at worst 14 days of dumps. A custom-format dump is compressed, usually a fraction of the database's size on disk
(`SELECT pg_size_pretty(pg_database_size('<db>'))`).

## Checks

`internal/platform/backup` (in `make check` and CI) runs both scripts on a Postgres shared by two services, with age
and two recipients' keys: what is dumped and its modes, every file sealed to both keys and to no other, no plain file
kept, the refusal without a recipient or with a recipients file others can change (the file, a folder above it, a
symlink, another owner), a run stopped by a signal (no plain file left, an alert), the weekly / monthly links, the retention, a failed night (no half day, the earlier days
intact, the alert with the token off the command line), the metric for the node exporter (this run's time, readable
by the exporter, unchanged by a failed night, a warning when it can't be written), the lock, the remote, every refusal of restore (a key the
dump isn't encrypted to included), and both restores above end to end. The copy to a bucket runs the real rclone
against versitygw (an S3 gateway, in a container) with a bucket set up as above — object lock COMPLIANCE 7 days and a
user that may only put and list: the layout under each folder, a Sunday the 1st in all three, a second run of a day
replacing its copies (with no request the user may not make), a failed night caught up by the next, a rerun whose
copy failed uploaded whole the next night (never a day mixing two runs), the days from before the bucket, a refused copy
(the night fails and alerts, the secret in no output, no metric), rsync and a bucket together, nobody able to delete
a copy, and every setting refused before a dump.
