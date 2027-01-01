// Package backup holds the tests of deploy/backup/backup.sh and restore.sh (decision 0039). The scripts run inside
// a Postgres container shared by two services (testhelper.SetupRolesDB), with a stub docker on PATH that runs
// `docker exec -i <container> …` right there, and stub curl / rsync that only log: every case makes real dumps and
// restores them. The copy to S3-compatible storage runs the real rclone against versitygw (s3_integration_test.go).
package backup

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/db/dbrole"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

const (
	copyDB   = "app_db_copy"
	botToken = "123456:bot-token-under-test" // #nosec G101 -- a stub curl's input, sent nowhere
)

// scripts is a RolesDB (app_db migrated, other_db with one row) with age installed, the scripts in /src, the stubs
// in /stubs and three age keys in /keys: a and b are the recipients (/keys/recipients.txt, root's, 644), stranger
// is not.
func scripts(t *testing.T) *testhelper.RolesDB {
	t.Helper()
	return scriptsOn(t, testhelper.SetupRolesDBWithPackages(t, "age"))
}

// scriptsOn sets up what scripts describes on r, a RolesDB with age installed.
func scriptsOn(t *testing.T, r *testhelper.RolesDB) *testhelper.RolesDB {
	t.Helper()
	r.CopyFile(t, "deploy/backup/backup.sh", "/src/backup.sh", 0o755)
	r.CopyFile(t, "deploy/backup/restore.sh", "/src/restore.sh", 0o755)
	for _, stub := range []string{"docker", "curl", "rsync"} {
		r.CopyFile(t, "internal/platform/backup/testdata/stubs/"+stub+".sh", "/stubs/"+stub, 0o755)
	}
	code, out := r.Bash(t, `set -e
mkdir -p /keys
for k in a b stranger; do age-keygen -o /keys/$k.txt 2>/dev/null; done
{ echo "# the people who can restore"; age-keygen -y /keys/a.txt; age-keygen -y /keys/b.txt; } >/keys/recipients.txt
chmod 644 /keys/recipients.txt`)
	require.Equal(t, 0, code, out)
	other := r.OpenSuper(t, testhelper.RolesOtherDatabase)
	_, err := other.Exec(`CREATE TABLE marker (v text); INSERT INTO marker VALUES ('other service')`)
	require.NoError(t, err)
	return r
}

// result is one case's run: the command's exit code and output, the stubs' calls, every path under the backup
// folder with its mode (`drwx------ daily/2026-12-02`), and the output of the case's check lines.
type result struct {
	code   int
	out    string
	calls  string
	tree   []string
	checks string
}

// run runs command in a fresh folder $W: settings in $W/backup.env (PG_CONTAINER=pg, BACKUP_DIR=$W/backups, the
// recipients a and b, then env), the case's setup lines first (helper: backup DATE = one good run on that day; $S the stub state), then
// command, then the check lines (in $W/backups).
func run(t *testing.T, r *testhelper.RolesDB, env, setup, command, check string) result {
	t.Helper()
	script := `set -e
W=$(mktemp -d)
S=$W/state
mkdir -p "$S"
touch "$S"/calls
cat >"$W"/backup.env <<EOF
PG_CONTAINER=pg
BACKUP_DIR=$W/backups
BACKUP_AGE_RECIPIENTS_FILE=/keys/recipients.txt
BACKUP_METRICS_DIR=$W/metrics
EOF
cat >>"$W"/backup.env <<'EOF'
` + env + `
EOF
export PATH=/stubs:$PATH STATE=$S BACKUP_ENV_FILE=$W/backup.env
backup() { BACKUP_DATE=$1 /src/backup.sh >/dev/null 2>&1; }
` + setup + `
: >"$S"/calls
cd "$W"
set +e
( ` + command + ` ) >"$S"/out 2>&1
echo "code=$?"
echo "==out=="; cat "$S"/out
echo "==calls=="; cat "$S"/calls
echo "==tree=="
if [ -d backups ]; then (cd backups && find . -mindepth 1 -not -name .lock -printf '%M %P\n' | LC_ALL=C sort -k2); fi
echo "==checks=="
if [ -d backups ]; then cd backups; fi
` + check + `
`
	code, all := r.Bash(t, script)
	require.Equal(t, 0, code, all)
	m := regexp.MustCompile(`(?s)^code=(\d+)\n==out==\n(.*)==calls==\n(.*)==tree==\n(.*)==checks==\n(.*)$`).
		FindStringSubmatch(all)
	require.NotNil(t, m, all)
	var res result
	_, err := fmt.Sscan(m[1], &res.code)
	require.NoError(t, err)
	res.out, res.calls, res.checks = m[2], m[3], m[5]
	for _, line := range strings.Split(strings.TrimSpace(m[4]), "\n") {
		if line != "" {
			res.tree = append(res.tree, line)
		}
	}
	return res
}

// dirs is the tree's folders of one kind (daily, weekly, monthly), by name.
func dirs(tree []string, kind string) []string {
	var out []string
	for _, line := range tree {
		mode, path, _ := strings.Cut(line, " ")
		if strings.HasPrefix(mode, "d") && strings.HasPrefix(path, kind+"/") && strings.Count(path, "/") == 1 {
			out = append(out, strings.TrimPrefix(path, kind+"/"))
		}
	}
	return out
}

// migrationVersion is golang-migrate's record of the schema: its version and whether a run was left dirty.
func migrationVersion(t *testing.T, db *sql.DB) string {
	t.Helper()
	var version int64
	var dirty bool
	require.NoError(t, db.QueryRow(`SELECT version, dirty FROM schema_migrations`).Scan(&version, &dirty))
	return fmt.Sprintf("%d dirty=%t", version, dirty)
}

// requireServiceStarts is what the app checks at start outside development (decision 0025): the restored database
// with its roles set up again passes dbrole.Guard.
func requireServiceStarts(t *testing.T, service *sql.DB) {
	t.Helper()
	require.NoError(t, dbrole.Guard(context.Background(), service, false), "the app would start on it")
}

func databaseExists(t *testing.T, r *testhelper.RolesDB, name string) bool {
	t.Helper()
	var n int
	require.NoError(t, r.OpenSuper(t, testhelper.RolesOtherDatabase).
		QueryRow(`SELECT count(*) FROM pg_database WHERE datname = $1`, name).Scan(&n))
	return n == 1
}

func TestBackup_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := scripts(t)
	userID := testhelper.SeedUser(t, r.Super, testhelper.SeedUserParams{Email: "kept@example.com"})
	seeded := testhelper.GetUser(t, r.Super, userID)

	testCases := []struct {
		name    string
		env     string
		setup   string
		command string
		check   string
		assert  func(t *testing.T, res result)
	}{
		{
			name:    "a run dumps every database and the roles without passwords, encrypted to every recipient, root-only",
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check: `D=daily/2026-12-02
(cd $D && sha256sum -c --quiet SHA256SUMS) && echo sums-ok
age -d -i /keys/a.txt $D/app_db.dump.age | pg_restore --list | grep -c 'TABLE DATA public users'
age -d -i /keys/b.txt $D/other_db.dump.age | pg_restore --list | grep -c 'TABLE DATA public marker'
age -d -i /keys/b.txt $D/globals.sql.age | grep -c 'CREATE ROLE app_service'
age -d -i /keys/a.txt $D/globals.sql.age | grep -ciE 'password|scram-sha-256|md5[0-9a-f]{32}' || true
age -d -i /keys/stranger.txt $D/app_db.dump.age >/dev/null 2>&1 || echo stranger-refused
grep -c 'CREATE ROLE' $D/globals.sql.age || true`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, []string{
					"drwx------ daily",
					"drwx------ daily/2026-12-02",
					"-rw------- daily/2026-12-02/SHA256SUMS",
					"-rw------- daily/2026-12-02/app_db.dump.age",
					"-rw------- daily/2026-12-02/globals.sql.age",
					"-rw------- daily/2026-12-02/other_db.dump.age",
					"drwx------ monthly",
					"drwx------ weekly",
				}, res.tree, "every database but postgres and the templates, no plain file; a Wednesday is no week's or month's")
				require.Equal(t, "sums-ok\n1\n1\n1\n0\nstranger-refused\n0\n", res.checks,
					"both keys open readable dumps of both services and the roles, no password, no other key, no plain text")
				require.Contains(t, res.out, "WARNING: no BACKUP_REMOTE")
				require.Contains(t, res.out, "done: 2 databases in daily/2026-12-02")
				require.NotContains(t, res.calls, "rsync")
				require.NotContains(t, res.calls, "curl", "a good run sends no alert")
			},
		},
		{
			name:    "a Sunday the 1st is also the week's and the month's backup, the same files hard-linked",
			command: `BACKUP_DATE=2026-11-01 /src/backup.sh`,
			check: `stat -c %i daily/2026-11-01/app_db.dump.age weekly/2026-11-01/app_db.dump.age monthly/2026-11-01/app_db.dump.age |
sort -u | wc -l`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, []string{"2026-11-01"}, dirs(res.tree, "daily"))
				require.Equal(t, []string{"2026-11-01"}, dirs(res.tree, "weekly"))
				require.Equal(t, []string{"2026-11-01"}, dirs(res.tree, "monthly"))
				require.Equal(t, "1\n", res.checks, "one inode: no second copy on the disk")
			},
		},
		{
			name: "the newest of each kind are kept, older ones pruned, a week's backup outlives its day's",
			env:  "KEEP_DAILY=2\nKEEP_WEEKLY=2\nKEEP_MONTHLY=1",
			command: `for d in 2026-11-01 2026-11-08 2026-11-15 2026-12-01 2026-12-02 2026-12-03; do
BACKUP_DATE=$d /src/backup.sh || exit 1; done`,
			check: `(cd weekly/2026-11-15 && sha256sum -c --quiet SHA256SUMS) && echo sums-ok`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, []string{"2026-12-02", "2026-12-03"}, dirs(res.tree, "daily"))
				require.Equal(t, []string{"2026-11-08", "2026-11-15"}, dirs(res.tree, "weekly"), "Sundays")
				require.Equal(t, []string{"2026-12-01"}, dirs(res.tree, "monthly"), "1sts")
				require.Equal(t, "sums-ok\n", res.checks)
				require.Contains(t, res.out, "pruned daily/2026-11-01")
				require.Contains(t, res.out, "pruned monthly/2026-11-01")
			},
		},
		{
			name:    "a dump that fails leaves no part of the day, keeps the earlier backups and alerts, the token off argv",
			env:     "TELEGRAM_BOT_TOKEN=" + botToken + "\nTELEGRAM_CHAT_ID=-100200\nHOST_LABEL=db-host-1",
			setup:   `backup 2026-12-01; echo 'pg_dump .*other_db' >"$S"/fail`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check:   `(cd daily/2026-12-01 && sha256sum -c --quiet SHA256SUMS) && echo earlier-ok`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Equal(t, []string{"2026-12-01"}, dirs(res.tree, "daily"), "no 2026-12-02, no .tmp left")
				require.NotContains(t, strings.Join(res.tree, "\n"), ".tmp")
				require.Equal(t, "earlier-ok\n", res.checks)
				require.Contains(t, res.out, "FAILED")
				require.Contains(t, res.calls, "curl -fsS -m 10 -o /dev/null -K - --data-urlencode chat_id=-100200 "+
					"--data-urlencode text=[db-host-1] postgres backup — FAILED on 2026-12-02: the run stopped, "+
					"the earlier backups are untouched.")
				require.Contains(t, res.calls, `curl stdin: url = "https://api.telegram.org/bot`+botToken+`/sendMessage"`)
				for _, line := range strings.Split(res.calls, "\n") {
					if strings.HasPrefix(line, "curl ") && !strings.HasPrefix(line, "curl stdin:") {
						require.NotContains(t, line, botToken, "the token is never on a command line")
					}
				}
			},
		},
		{
			name:    "a dump pg_restore can't read fails the night: it never counts as a backup",
			setup:   `echo 'pg_dump .*app_db' >"$S"/garble`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Empty(t, dirs(res.tree, "daily"))
				require.Contains(t, res.out, "FAILED")
			},
		},
		{
			name:    "a good run writes its time and its database count for the node exporter, readable by it, replaced whole",
			setup:   `backup 2026-12-01`,
			command: `before=$(date +%s); BACKUP_DATE=2026-12-02 /src/backup.sh; c=$?; echo "$before" >"$S"/before; exit $c`,
			check: `M=$(dirname "$PWD")/metrics
stat -c '%a %n' "$M" "$M"/* | sed "s|$M|M|"
ls -A "$M"
t=$(sed -n 's/^postgres_backup_last_success_timestamp_seconds //p' "$M"/postgres_backup.prom)
[ "$t" -ge "$(cat "$(dirname "$PWD")"/state/before)" ] && [ "$t" -le "$(date +%s)" ] && echo time-of-this-run
grep -c '^postgres_backup_databases 2$' "$M"/postgres_backup.prom
grep -c '^# TYPE postgres_backup_last_success_timestamp_seconds gauge$' "$M"/postgres_backup.prom`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, "755 M\n644 M/postgres_backup.prom\npostgres_backup.prom\ntime-of-this-run\n1\n1\n", res.checks,
					"one file, the exporter (nobody) can read it despite the unit's umask 077, no temp file left, the run's own time")
			},
		},
		{
			name:    "a metric folder made root-only before (700) is opened to the exporter again",
			setup:   `mkdir -m 700 "$W"/metrics`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check:   `stat -c %a "$(dirname "$PWD")"/metrics`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, "755\n", res.checks)
			},
		},
		{
			name: "a failed night leaves the last good run's metric as it was, so its age grows",
			setup: `backup 2026-12-01
cp "$W"/metrics/postgres_backup.prom "$S"/good.prom
sleep 1
echo 'pg_dump .*app_db' >"$S"/garble`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check:   `cmp "$(dirname "$PWD")"/metrics/postgres_backup.prom "$(dirname "$PWD")"/state/good.prom && echo unchanged`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Equal(t, "unchanged\n", res.checks)
			},
		},
		{
			name:    "a metric that can't be written is a warning: the backup itself is made",
			setup:   `touch "$W"/metrics # a file where the folder should be`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check:   `(cd daily/2026-12-02 && sha256sum -c --quiet SHA256SUMS) && echo day-ok`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Contains(t, res.out, "WARNING: the metric for the node exporter was not written to ")
				require.Equal(t, "day-ok\n", res.checks)
			},
		},
		{
			name:    "an empty BACKUP_METRICS_DIR writes no metric",
			env:     "BACKUP_METRICS_DIR=",
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check:   `[ -e "$(dirname "$PWD")"/metrics ] || echo none`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, "none\n", res.checks)
			},
		},
		{
			name:    "a stopped Postgres fails the run before anything is written",
			setup:   `echo . >"$S"/fail`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Empty(t, dirs(res.tree, "daily"))
				require.Contains(t, res.out, "FAILED")
				require.NotContains(t, res.calls, "curl", "no alert without the Telegram settings")
			},
		},
		{
			name:    "a remote is mirrored with rsync after the run, the lock and temp folders left out",
			env:     "BACKUP_REMOTE=backup@backup-host:/srv/backups/db-host-1",
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check:   `echo "$PWD"`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				dir := strings.TrimSpace(res.checks)
				require.Contains(t, res.calls, "rsync -aH --delete-delay --exclude .* -- "+dir+"/ backup@backup-host:/srv/backups/db-host-1/")
				require.Contains(t, res.out, "copied to backup@backup-host:/srv/backups/db-host-1")
				require.NotContains(t, res.out, "WARNING")
			},
		},
		{
			name: "a second run while one holds the lock is refused, writes nothing and alerts",
			env:  "TELEGRAM_BOT_TOKEN=" + botToken + "\nTELEGRAM_CHAT_ID=-100200",
			setup: `mkdir -p "$W"/backups
( exec 9>"$W"/backups/.lock; flock 9; sleep 20 ) >/dev/null 2>&1 &
echo $! >"$S"/holder
sleep 1`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh; c=$?; kill "$(cat "$S"/holder)"; exit $c`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "another run still holds")
				require.Empty(t, dirs(res.tree, "daily"))
				require.NotContains(t, res.calls, "pg_dump")
				require.Contains(t, res.calls, "FAILED on 2026-12-02: another run still holds")
			},
		},
		{
			name:    "a refused copy to the remote fails the night and alerts, the day itself kept",
			env:     "BACKUP_REMOTE=backup@backup-host:/srv/backups/db-host-1\nTELEGRAM_BOT_TOKEN=" + botToken + "\nTELEGRAM_CHAT_ID=-100200",
			setup:   `touch "$S"/rsync_fail`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check: `(cd daily/2026-12-02 && sha256sum -c --quiet SHA256SUMS) && echo day-ok
[ -e "$(dirname "$PWD")"/metrics/postgres_backup.prom ] || echo no-metric`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "Permission denied (publickey)")
				require.Contains(t, res.calls, "FAILED on 2026-12-02: the run stopped")
				require.Equal(t, "day-ok\nno-metric\n", res.checks,
					"the local backup is good, only the copy failed; a night that didn't leave the host isn't a good run")
			},
		},
		{
			name:    "a disk the run can't write to fails before any dump and alerts",
			env:     "TELEGRAM_BOT_TOKEN=" + botToken + "\nTELEGRAM_CHAT_ID=-100200",
			setup:   `touch "$W"/backups # a file where the folder should be: root can't write into it either`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.NotContains(t, res.calls, "docker")
				require.Contains(t, res.calls, "FAILED on 2026-12-02: can't write to ")
			},
		},
		{
			name:    "a day that doesn't exist is refused before anything is written",
			command: `BACKUP_DATE=2026-02-30 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "BACKUP_DATE must be a day, YYYY-MM-DD")
				require.Empty(t, res.tree)
			},
		},
		{
			name:    "a failed second run on the same day keeps that day's first backup",
			setup:   `backup 2026-12-02; echo 'pg_dump .*other_db' >"$S"/fail`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check:   `(cd daily/2026-12-02 && sha256sum -c --quiet SHA256SUMS) && echo first-ok`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Equal(t, []string{"2026-12-02"}, dirs(res.tree, "daily"))
				require.Equal(t, "first-ok\n", res.checks)
			},
		},
		{
			name:    "a killed run's temp folder of another day is removed by the next run",
			setup:   `mkdir -p "$W"/backups/daily/.2026-11-30.tmp && touch "$W"/backups/daily/.2026-11-30.tmp/app_db.dump`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.NotContains(t, strings.Join(res.tree, "\n"), ".tmp")
				require.Equal(t, []string{"2026-12-02"}, dirs(res.tree, "daily"))
			},
		},
		{
			name: "prune alone keeps the newest of each kind and dumps nothing",
			env:  "KEEP_DAILY=1\nKEEP_WEEKLY=1\nKEEP_MONTHLY=1",
			setup: `mkdir -p "$W"/backups/daily/2026-12-01 "$W"/backups/daily/2026-12-02 "$W"/backups/weekly/2026-11-22 \
"$W"/backups/weekly/2026-11-29 "$W"/backups/monthly/2026-12-01 "$W"/backups/daily/notes`,
			command: `/src/backup.sh prune`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, []string{"2026-12-02", "notes"}, dirs(res.tree, "daily"), "a folder not named by a day is left alone")
				require.Equal(t, []string{"2026-11-29"}, dirs(res.tree, "weekly"))
				require.Equal(t, []string{"2026-12-01"}, dirs(res.tree, "monthly"))
				require.NotContains(t, res.calls, "docker")
			},
		},
		{
			name:    "a run without an age key refuses before any dump: a dump is never kept unencrypted",
			env:     "BACKUP_AGE_RECIPIENTS_FILE=/keys/none.txt\nTELEGRAM_BOT_TOKEN=" + botToken + "\nTELEGRAM_CHAT_ID=-100200",
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "no age key in /keys/none.txt")
				require.NotContains(t, res.calls, "docker")
				require.Contains(t, res.calls, "FAILED on 2026-12-02: the run stopped")
				require.Empty(t, dirs(res.tree, "daily"))
			},
		},
		{
			name:    "a recipients file others can change is refused: whoever adds a key there reads every backup",
			env:     "BACKUP_AGE_RECIPIENTS_FILE=/keys/open.txt",
			setup:   `cp /keys/recipients.txt /keys/open.txt && chmod 666 /keys/open.txt`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "/keys/open.txt must be root's and writable by root only")
				require.NotContains(t, res.calls, "docker")
			},
		},
		{
			name:    "a recipients file others can write to as a group is refused",
			env:     "BACKUP_AGE_RECIPIENTS_FILE=/keys/group.txt",
			setup:   `cp /keys/recipients.txt /keys/group.txt && chmod 664 /keys/group.txt`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "/keys/group.txt must be root's and writable by root only, as every folder above it")
				require.NotContains(t, res.calls, "docker")
			},
		},
		{
			name:    "a recipients file owned by another user is refused",
			env:     "BACKUP_AGE_RECIPIENTS_FILE=/keys/theirs.txt",
			setup:   `cp /keys/recipients.txt /keys/theirs.txt && chmod 644 /keys/theirs.txt && chown 1000 /keys/theirs.txt`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "/keys/theirs.txt must be root's and writable by root only, as every folder above it")
				require.NotContains(t, res.calls, "docker")
			},
		},
		{
			name:    "a recipients file in a folder others can write to is refused: the file could be swapped while a dump runs",
			env:     "BACKUP_AGE_RECIPIENTS_FILE=/keys/open/recipients.txt",
			setup:   `mkdir -p /keys/open && chmod 777 /keys/open && cp /keys/recipients.txt /keys/open/ && chmod 644 /keys/open/recipients.txt`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "/keys/open/recipients.txt must be root's and writable by root only, as every folder above it")
				require.NotContains(t, res.calls, "docker")
			},
		},
		{
			name:    "a recipients path through a symlink is refused: the link could point elsewhere tomorrow",
			env:     "BACKUP_AGE_RECIPIENTS_FILE=/keys/link.txt",
			setup:   `ln -sfn /keys/recipients.txt /keys/link.txt`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "/keys/link.txt must be root's and writable by root only, as every folder above it")
				require.NotContains(t, res.calls, "docker")
			},
		},
		{
			name:    "a relative recipients path is refused: only an absolute one names the same file wherever the run starts",
			env:     "BACKUP_AGE_RECIPIENTS_FILE=rel/recipients.txt",
			setup:   `mkdir -p "$W"/rel && cp /keys/recipients.txt "$W"/rel/ && chmod 644 "$W"/rel/recipients.txt`,
			command: `BACKUP_DATE=2026-12-02 timeout 20 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "rel/recipients.txt must be root's and writable by root only, as every folder above it")
				require.NotContains(t, res.calls, "docker")
			},
		},
		{
			name:    "a recipients file with comments and no key is refused before any dump",
			env:     "BACKUP_AGE_RECIPIENTS_FILE=/keys/comments.txt",
			setup:   `echo '# nobody yet' >/keys/comments.txt && chmod 644 /keys/comments.txt`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "no age key in /keys/comments.txt")
				require.NotContains(t, res.calls, "docker")
			},
		},
		{
			name:  "a run stopped by a signal mid-dump leaves no plain dump behind and alerts",
			env:   "TELEGRAM_BOT_TOKEN=" + botToken + "\nTELEGRAM_CHAT_ID=-100200",
			setup: `backup 2026-12-01; echo 'pg_dump .*app_db' >"$S"/hang`,
			// The signal reaches the script, then the step it waits on, as a stop of the unit sends it to both. One by
			// one, not to the whole process group: in this container Postgres is PID 1, and a stub process orphaned
			// by the group's death would be reaped by it as a crashed backend.
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh & pid=$!
for _ in $(seq 300); do [ -f "$S"/hung ] && break; sleep 0.1; done
echo "plain while running:" $(ls "$W"/backups/daily/.2026-12-02.tmp)
kill -TERM "$pid"
kill -TERM "$(cat "$S"/hung)"
wait "$pid"`,
			check: `(cd daily/2026-12-01 && sha256sum -c --quiet SHA256SUMS) && echo earlier-ok`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "plain while running: app_db.dump globals.sql.age", "the dump was there, plain")
				require.NotContains(t, strings.Join(res.tree, "\n"), ".tmp")
				require.Equal(t, []string{"2026-12-01"}, dirs(res.tree, "daily"))
				require.Equal(t, "earlier-ok\n", res.checks)
				require.Contains(t, res.calls, "FAILED on 2026-12-02: the run was stopped (a timeout, a shutdown or a stop)")
			},
		},
		{
			name:    "a keep count of 0 is refused before any dump: it would prune every backup",
			env:     "KEEP_WEEKLY=0",
			setup:   ``,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "must be 1 or more")
				require.NotContains(t, res.calls, "docker")
			},
		},
		{
			name:    "restore puts a dump into a new database with its rows, owners and grants",
			setup:   `backup 2026-12-02`,
			command: `/src/restore.sh "$W"/backups/daily/2026-12-02/app_db.dump.age ` + copyDB + ` /keys/a.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Contains(t, res.out, "restored app_db.dump.age into "+copyDB)
				restored := r.OpenSuper(t, copyDB)
				require.Equal(t, seeded, testhelper.GetUser(t, restored, userID))
				var owner string
				require.NoError(t, restored.QueryRow(`SELECT tableowner FROM pg_tables WHERE tablename = 'users'`).Scan(&owner))
				require.Equal(t, testhelper.RolesMigrator, owner)
				var email string
				require.NoError(t, r.OpenRole(t, testhelper.RolesService, copyDB).
					QueryRow(`SELECT email FROM users WHERE id = $1`, userID).Scan(&email), "the service's grants came back")
				require.Equal(t, "kept@example.com", email)
			},
		},
		{
			name:    "restore refuses a database that exists and leaves it as it was",
			setup:   `backup 2026-12-02`,
			command: `/src/restore.sh "$W"/backups/daily/2026-12-02/app_db.dump.age ` + testhelper.RolesOtherDatabase + ` /keys/a.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "database other_db exists")
				var v string
				require.NoError(t, r.OpenSuper(t, testhelper.RolesOtherDatabase).QueryRow(`SELECT v FROM marker`).Scan(&v))
				require.Equal(t, "other service", v)
				var users int
				require.NoError(t, r.OpenSuper(t, testhelper.RolesOtherDatabase).
					QueryRow(`SELECT count(*) FROM pg_tables WHERE tablename = 'users'`).Scan(&users))
				require.Zero(t, users, "nothing restored into it")
			},
		},
		{
			name: "restore refuses a dump that doesn't match its checksum, and creates nothing",
			setup: `backup 2026-12-02
printf X | dd of="$W"/backups/daily/2026-12-02/app_db.dump.age bs=1 seek=200 conv=notrunc 2>/dev/null`,
			command: `/src/restore.sh "$W"/backups/daily/2026-12-02/app_db.dump.age ` + copyDB + ` /keys/a.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "app_db.dump.age doesn't match its SHA256SUMS")
				require.False(t, databaseExists(t, r, copyDB))
			},
		},
		{
			name: "restore refuses a dump with no checksum line of its own",
			setup: `backup 2026-12-02
cp "$W"/backups/daily/2026-12-02/app_db.dump.age "$W"/backups/daily/2026-12-02/extra.dump.age`,
			command: `/src/restore.sh "$W"/backups/daily/2026-12-02/extra.dump.age ` + copyDB + ` /keys/a.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "extra.dump.age doesn't match its SHA256SUMS")
				require.False(t, databaseExists(t, r, copyDB))
			},
		},
		{
			name: "restore refuses a dump with no SHA256SUMS next to it",
			setup: `backup 2026-12-02
mkdir "$W"/loose && cp "$W"/backups/daily/2026-12-02/app_db.dump.age "$W"/loose/`,
			command: `/src/restore.sh "$W"/loose/app_db.dump.age ` + copyDB + ` /keys/a.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "no SHA256SUMS next to app_db.dump.age")
				require.False(t, databaseExists(t, r, copyDB))
			},
		},
		{
			name: "restore works when pg_restore stops reading before the end of the decrypted dump",
			setup: `backup 2026-12-02
cd "$W"/backups/daily/2026-12-02 && { age -d -i /keys/a.txt app_db.dump.age; head -c 1048576 /dev/zero; } |
age -R /keys/recipients.txt -o long.age && mv long.age app_db.dump.age &&
sha256sum -- *.dump.age globals.sql.age >SHA256SUMS`,
			command: `/src/restore.sh "$W"/backups/daily/2026-12-02/app_db.dump.age ` + copyDB + ` /keys/a.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, seeded, testhelper.GetUser(t, r.OpenSuper(t, copyDB), userID))
			},
		},
		{
			name:    "restore with a key the dump isn't encrypted to creates nothing",
			setup:   `backup 2026-12-02`,
			command: `/src/restore.sh "$W"/backups/daily/2026-12-02/app_db.dump.age ` + copyDB + ` /keys/stranger.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "app_db.dump.age can't be opened with this key")
				require.False(t, databaseExists(t, r, copyDB))
				require.NotContains(t, res.calls, "CREATE DATABASE")
			},
		},
		{
			name:    "restore with the other recipient's key works as well",
			setup:   `backup 2026-12-02`,
			command: `/src/restore.sh "$W"/backups/daily/2026-12-02/app_db.dump.age ` + copyDB + ` /keys/b.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, seeded, testhelper.GetUser(t, r.OpenSuper(t, copyDB), userID))
			},
		},
		{
			name: "a dump that fails to restore leaves no database behind",
			setup: `backup 2026-12-02
cd "$W"/backups/daily/2026-12-02 && age -d -i /keys/a.txt app_db.dump.age | head -c 3000 |
age -R /keys/recipients.txt -o short.age && mv short.age app_db.dump.age &&
sha256sum -- *.dump.age globals.sql.age >SHA256SUMS`,
			command: `/src/restore.sh "$W"/backups/daily/2026-12-02/app_db.dump.age ` + copyDB + ` /keys/a.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "pg_restore failed: "+copyDB+" dropped, nothing restored")
				require.False(t, databaseExists(t, r, copyDB))
			},
		},
		{
			name:    "restore refuses a database name that isn't a plain identifier",
			setup:   `backup 2026-12-02`,
			command: `/src/restore.sh "$W"/backups/daily/2026-12-02/app_db.dump.age 'x; DROP DATABASE other_db' /keys/a.txt`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "must be lowercase letters, digits and _")
				require.True(t, databaseExists(t, r, testhelper.RolesOtherDatabase))
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				_, err := r.OpenSuper(t, testhelper.RolesOtherDatabase).Exec(`DROP DATABASE IF EXISTS ` + copyDB + ` WITH (FORCE)`)
				require.NoError(t, err)
			}()
			tc.assert(t, run(t, r, tc.env, tc.setup, tc.command, tc.check))
		})
	}
}

// TestRestore_Drill_I is the runbook's restore end to end (deploy/backup/README.md *Restore*): the database is
// lost, the backup is restored into a new name, renamed into place, the roles script is run again, and the service
// reads its rows and writes new ones.
func TestRestore_Drill_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	testCases := []struct {
		name string
	}{
		{name: "a lost database comes back from last night's backup and the service works on it"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := scripts(t)
			userID := testhelper.SeedUser(t, r.Super, testhelper.SeedUserParams{Email: "drill@example.com"})
			seeded := testhelper.GetUser(t, r.Super, userID)
			version := migrationVersion(t, r.Super)

			res := run(t, r, "", `backup 2026-12-02
docker exec -i pg psql -U "$POSTGRES_USER" -d other_db -v ON_ERROR_STOP=1 -c 'DROP DATABASE app_db WITH (FORCE)' >/dev/null`,
				`/src/restore.sh "$W"/backups/daily/2026-12-02/app_db.dump.age app_db_restore /keys/b.txt &&
docker exec -i pg psql -U "$POSTGRES_USER" -d other_db -v ON_ERROR_STOP=1 -c 'ALTER DATABASE app_db_restore RENAME TO app_db'`, "")
			require.Equal(t, 0, res.code, res.out)
			code, out := r.RunRolesScript(t, nil)
			require.Equal(t, 0, code, out)

			service := r.OpenRole(t, testhelper.RolesService, testhelper.RolesDatabase)
			var email string
			require.NoError(t, service.QueryRow(`SELECT email FROM users WHERE id = $1`, userID).Scan(&email))
			require.Equal(t, "drill@example.com", email)
			restored := r.OpenSuper(t, testhelper.RolesDatabase)
			require.Equal(t, seeded, testhelper.GetUser(t, restored, userID))
			require.Equal(t, version, migrationVersion(t, restored), "the schema's version came back, not dirty")
			requireServiceStarts(t, service)
			var newID int64
			require.NoError(t, service.QueryRow(`INSERT INTO users (name, email, password_hash)
				VALUES ('after', 'after@example.com', 'x') RETURNING id`).Scan(&newID), "the service writes again")
			require.Greater(t, newID, userID, "the sequence came back with the rows")
			var rows int
			require.NoError(t, r.OpenRole(t, testhelper.RolesReadonly, testhelper.RolesDatabase).
				QueryRow(`SELECT count(*) FROM users`).Scan(&rows))
			require.Equal(t, 2, rows, "people read it again too")
		})
	}
}

// TestRestore_NewHost_I is the runbook's host rebuilt from nothing (deploy/backup/README.md *A host rebuilt from
// nothing*): the service's database and its three roles are gone, the roles come back from globals.sql, the database
// is restored under its own name, the roles script sets the passwords and grants, and the service works again.
func TestRestore_NewHost_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	testCases := []struct {
		name string
	}{
		{name: "an instance without the service's roles or database is rebuilt from one night's backup"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := scripts(t)
			userID := testhelper.SeedUser(t, r.Super, testhelper.SeedUserParams{Email: "rebuilt@example.com"})
			version := migrationVersion(t, r.Super)

			res := run(t, r, "", `backup 2026-12-02
psql() { docker exec -i pg psql -U "$POSTGRES_USER" -d other_db -v ON_ERROR_STOP=1 -c "$1" >/dev/null; }
psql 'DROP DATABASE app_db WITH (FORCE)'
psql 'DROP ROLE app_migrator, app_service, app_readonly'`,
				`D="$W"/backups/daily/2026-12-02
age -d -i /keys/a.txt "$D"/globals.sql.age | docker exec -i pg psql -U "$POSTGRES_USER" -d postgres >"$W"/globals.out 2>&1
/src/restore.sh "$D"/app_db.dump.age app_db /keys/a.txt`,
				`grep -c 'ERROR' "$W"/globals.out
grep -o 'role "test" already exists' "$W"/globals.out`)
			require.Equal(t, 0, res.code, res.out)
			require.Equal(t, "1\nrole \"test\" already exists\n", res.checks,
				"the superuser's own line is the only one that fails")
			code, out := r.RunRolesScript(t, nil)
			require.Equal(t, 0, code, out)

			service := r.OpenRole(t, testhelper.RolesService, testhelper.RolesDatabase)
			var email string
			require.NoError(t, service.QueryRow(`SELECT email FROM users WHERE id = $1`, userID).Scan(&email))
			require.Equal(t, "rebuilt@example.com", email)
			_, err := service.Exec(`UPDATE users SET name = 'after the rebuild' WHERE id = $1`, userID)
			require.NoError(t, err, "the service writes again")
			restored := r.OpenSuper(t, testhelper.RolesDatabase)
			var owner string
			require.NoError(t, restored.QueryRow(`SELECT tableowner FROM pg_tables WHERE tablename = 'users'`).Scan(&owner))
			require.Equal(t, testhelper.RolesMigrator, owner)
			require.Equal(t, version, migrationVersion(t, restored), "the schema's version came back, not dirty")
			requireServiceStarts(t, service)
		})
	}
}
