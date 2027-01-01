package backup

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

// versitygwImage is the S3-compatible storage of the copy's tests (decision 0039 item 4, amended 2027-01-01): an
// S3 gateway that enforces object lock (COMPLIANCE refuses every delete, a put needs a checksum) and bucket policies
// as S3 does. Pinned by tag and digest (TestImages_PinnedByDigest_U).
const versitygwImage = "versity/versitygw:v1.12.0@sha256:6c597c8e9f7aa4ea25ebc1c414349949d1b385a08eac84705e1ec2a876bb8158"

const (
	s3RootKey       = "rootkey"
	s3RootSecret    = "root-secret-under-test" // #nosec G101 -- a throwaway test container's admin
	s3StorageKey    = "backupkey"
	s3StorageSecret = "storage-secret-under-test" // #nosec G101 -- a throwaway test container's user
)

// s3Prelude is bash for a case's setup and check lines: s3r (curl signed as the storage's admin, the bucket owner),
// s3u (signed as the storage user: prints the HTTP status only), keys PREFIX (the bucket's keys under PREFIX, one a
// line), fetch KEY-PREFIX DIR (downloads those keys into DIR, as a restore from the bucket does) and mkbucket (the bucket of backup.env as the README makes it: versioning, object lock COMPLIANCE 7 days,
// the storage user put + list only). /usr/bin/curl: the alert stub is first on PATH.
const s3Prelude = `. "$W"/backup.env
E=http://s3:7070
s3r() { /usr/bin/curl -sS --fail-with-body --aws-sigv4 aws:amz:us-east-1:s3 -u ` + s3RootKey + `:` + s3RootSecret + ` "$@"; }
s3u() { /usr/bin/curl -sS -o /dev/null -w '%{http_code}' --aws-sigv4 aws:amz:us-east-1:s3 -u ` + s3StorageKey + `:` + s3StorageSecret + ` "$@"; }
keys() { s3r "$E/$BACKUP_S3_BUCKET?list-type=2&prefix=$1" | grep -o '<Key>[^<]*</Key>' | sed 's/<[^>]*>//g' | LC_ALL=C sort; }
fetch() { local k; mkdir -p "$2"; for k in $(keys "$1"); do s3r -o "$2/${k##*/}" "$E/$BACKUP_S3_BUCKET/$k"; done; }
mkbucket() {
	local lock policy
	lock='<ObjectLockConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><Mode>COMPLIANCE</Mode><Days>7</Days></DefaultRetention></Rule></ObjectLockConfiguration>'
	policy='{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["` + s3StorageKey + `"]},"Action":["s3:PutObject"],"Resource":["arn:aws:s3:::'"$BACKUP_S3_BUCKET"'/*"]},{"Effect":"Allow","Principal":{"AWS":["` + s3StorageKey + `"]},"Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::'"$BACKUP_S3_BUCKET"'"]}]}'
	s3r -X PUT -H 'x-amz-bucket-object-lock-enabled: true' "$E/$BACKUP_S3_BUCKET" >/dev/null
	s3r -X PUT -H "Content-MD5: $(printf '%s' "$lock" | openssl dgst -md5 -binary | base64)" --data-binary "$lock" "$E/$BACKUP_S3_BUCKET?object-lock" >/dev/null
	s3r -X PUT --data-binary "$policy" "$E/$BACKUP_S3_BUCKET?policy" >/dev/null
}
`

// storage starts versitygw on a network of the test's, reachable there as s3:7070, with the storage user made, and
// the scripts' Postgres (with rclone, and curl for the bucket's set-up) on the same network.
func storage(t *testing.T) *testhelper.RolesDB {
	t.Helper()
	ctx := context.Background()
	nw, err := network.New(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = nw.Remove(context.Background()) })

	gw, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:          versitygwImage,
			Entrypoint:     []string{"sh", "-c"},
			Cmd:            []string{"mkdir -p /data/gw /data/versions /data/iam && exec versitygw --iam-dir /data/iam posix --versioning-dir /data/versions /data/gw"},
			Env:            map[string]string{"ROOT_ACCESS_KEY": s3RootKey, "ROOT_SECRET_KEY": s3RootSecret},
			ExposedPorts:   []string{"7070/tcp"},
			Networks:       []string{nw.Name},
			NetworkAliases: map[string][]string{nw.Name: {"s3"}},
			WaitingFor:     wait.ForListeningPort("7070/tcp").WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	require.NoError(t, err, "start versitygw")
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(gw) })
	code, out, err := gw.Exec(ctx, []string{"versitygw", "admin", "-a", s3RootKey, "-s", s3RootSecret,
		"--er", "http://localhost:7070", "create-user", "-a", s3StorageKey, "-s", s3StorageSecret, "-r", "user"})
	require.NoError(t, err)
	msg, _ := io.ReadAll(out)
	require.Equal(t, 0, code, string(msg))

	return scriptsOn(t, testhelper.SetupRolesDBOnNetwork(t, nw.Name, "age", "rclone", "curl"))
}

func TestBackup_S3_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := storage(t)

	// env is each case's backup.env lines for the bucket b<case>, signed as the storage user.
	env := func(bucket, extra string) string {
		return "BACKUP_S3_BUCKET=" + bucket + "\nBACKUP_S3_ENDPOINT=http://s3:7070\nBACKUP_S3_ACCESS_KEY_ID=" + s3StorageKey +
			"\nBACKUP_S3_SECRET_ACCESS_KEY=" + s3StorageSecret + "\n" + extra
	}
	testCases := []struct {
		name    string
		env     string
		setup   string
		command string
		check   string
		assert  func(t *testing.T, res result)
	}{
		{
			name:    "a run copies the day to the host's folder of the bucket, checks it, and the copy is locked against a delete",
			env:     env("backups-1", "HOST_LABEL=db-host-1\nTELEGRAM_BOT_TOKEN="+botToken+"\nTELEGRAM_CHAT_ID=-100200"),
			setup:   s3Prelude + `mkbucket`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check: s3Prelude + `keys ""
echo "--"
s3r "$E/backups-1/daily/db-host-1/2026-12-02/app_db.dump.age" | cmp - daily/2026-12-02/app_db.dump.age && echo same-bytes
s3r "$E/backups-1/daily/db-host-1/2026-12-02/app_db.dump.age?retention" | grep -o '<Mode>[A-Z]*</Mode>'
echo "storage user: get $(s3u "$E/backups-1/daily/db-host-1/2026-12-02/SHA256SUMS") delete $(s3u -X DELETE "$E/backups-1/daily/db-host-1/2026-12-02/SHA256SUMS")"
v=$(s3r "$E/backups-1?versions&prefix=daily/db-host-1/2026-12-02/SHA256SUMS" | grep -o '<VersionId>[^<]*' | head -1 | cut -d'>' -f2)
[ -n "$v" ] && echo "owner deletes the version: $(/usr/bin/curl -sS -o /dev/null -w '%{http_code}' --aws-sigv4 aws:amz:us-east-1:s3 \
	-u ` + s3RootKey + `:` + s3RootSecret + ` -X DELETE "$E/backups-1/daily/db-host-1/2026-12-02/SHA256SUMS?versionId=$v")"
[ -e "$(dirname "$PWD")"/metrics/postgres_backup.prom ] && echo metric`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, `daily/db-host-1/2026-12-02/SHA256SUMS
daily/db-host-1/2026-12-02/app_db.dump.age
daily/db-host-1/2026-12-02/globals.sql.age
daily/db-host-1/2026-12-02/other_db.dump.age
--
same-bytes
<Mode>COMPLIANCE</Mode>
storage user: get 403 delete 403
owner deletes the version: 403
metric
`, res.checks, "the encrypted files only, under HOST_LABEL; a put-and-list user was enough, and nobody can delete the copy")
				require.Contains(t, res.out, "copied to s3 backups-1/{daily,weekly,monthly}/db-host-1 and checked")
				require.Contains(t, res.out, "WARNING: BACKUP_S3_ENDPOINT is plain http")
				require.NotContains(t, res.out, "WARNING: no BACKUP_REMOTE", "the bucket is a copy off the host")
				require.NotContains(t, res.calls, "curl", "a good run sends no alert")
			},
		},
		{
			name:    "a Sunday the 1st is copied as the day's, the week's and the month's",
			env:     env("backups-2", "BACKUP_S3_PREFIX=hosts/db-host-2"),
			setup:   s3Prelude + `mkbucket`,
			command: `BACKUP_DATE=2026-11-01 /src/backup.sh`,
			check:   s3Prelude + `keys "" | grep app_db`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, `daily/hosts/db-host-2/2026-11-01/app_db.dump.age
monthly/hosts/db-host-2/2026-11-01/app_db.dump.age
weekly/hosts/db-host-2/2026-11-01/app_db.dump.age
`, res.checks)
			},
		},
		{
			name:    "a second run of the same day replaces the day's and the week's copy with its own files, the first kept as older versions",
			env:     env("backups-3", "BACKUP_S3_PREFIX=h"),
			setup:   s3Prelude + `mkbucket; backup 2026-12-06`,
			command: `BACKUP_DATE=2026-12-06 /src/backup.sh`,
			check: s3Prelude + `s3r "$E/backups-3?versions&prefix=daily/h/2026-12-06/app_db.dump.age" | grep -o '<Version>' | wc -l
for kind in daily weekly; do
	s3r "$E/backups-3/$kind/h/2026-12-06/SHA256SUMS" | cmp - $kind/2026-12-06/SHA256SUMS && echo "$kind: latest is this run"
	fetch $kind/h/2026-12-06/ "$W/got-$kind" && (cd "$W/got-$kind" && sha256sum -c --quiet SHA256SUMS) && echo "$kind: whole"
done`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, "2\ndaily: latest is this run\ndaily: whole\nweekly: latest is this run\nweekly: whole\n", res.checks,
					"a Sunday's files of the same size are replaced too, so each copy matches its SHA256SUMS; nothing was deleted")
				require.NotContains(t, res.out, "Forbidden", "no request a put-and-list user may not make (reading an object's times)")
			},
		},
		{
			name: "a night whose copy failed is caught up by the next run",
			env:  env("backups-4", "BACKUP_S3_PREFIX=h"),
			setup: s3Prelude + `mkbucket
sed 's/^BACKUP_S3_SECRET_ACCESS_KEY=.*/BACKUP_S3_SECRET_ACCESS_KEY=wrong/' "$W"/backup.env >"$W"/refused.env
BACKUP_ENV_FILE="$W"/refused.env BACKUP_DATE=2026-12-01 /src/backup.sh >/dev/null 2>&1 && { echo "the refused night passed" >&2; exit 1; }`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check:   s3Prelude + `keys "" | grep SHA256SUMS`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, "daily/h/2026-12-01/SHA256SUMS\ndaily/h/2026-12-02/SHA256SUMS\nmonthly/h/2026-12-01/SHA256SUMS\n",
					res.checks, "the 1st's day and month copies, refused that night, came with the 2nd's")
			},
		},
		{
			name: "a second run of a day whose copy failed is uploaded whole by the next night, never mixed with the first",
			env:  env("backups-7", "BACKUP_S3_PREFIX=h"),
			setup: s3Prelude + `mkbucket; backup 2026-12-06
sed 's/^BACKUP_S3_SECRET_ACCESS_KEY=.*/BACKUP_S3_SECRET_ACCESS_KEY=wrong/' "$W"/backup.env >"$W"/refused.env
BACKUP_ENV_FILE="$W"/refused.env BACKUP_DATE=2026-12-06 /src/backup.sh >/dev/null 2>&1 && { echo "the refused rerun passed" >&2; exit 1; }`,
			command: `BACKUP_DATE=2026-12-07 /src/backup.sh; c=$?; [ -e backups/.s3-pending ] && echo "pending left" >&2; exit $c`,
			check: s3Prelude + `for kind in daily weekly; do
	fetch $kind/h/2026-12-06/ "$W/got-$kind" && (cd "$W/got-$kind" && sha256sum -c --quiet SHA256SUMS) && echo "$kind: whole"
	cmp "$W/got-$kind/SHA256SUMS" $kind/2026-12-06/SHA256SUMS && echo "$kind: the host's"
done`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, "daily: whole\ndaily: the host's\nweekly: whole\nweekly: the host's\n", res.checks,
					"the Sunday the host holds now (the rerun's files, same sizes, other bytes) is the bucket's, whole")
				require.NotContains(t, res.out, "pending left", "a good copy empties the list")
			},
		},
		{
			name: "the days made before the bucket was set are copied by the first run with it",
			env:  env("backups-8", "BACKUP_S3_PREFIX=h"),
			setup: s3Prelude + `mkbucket
grep -v '^BACKUP_S3_' "$W"/backup.env >"$W"/local.env
BACKUP_ENV_FILE="$W"/local.env BACKUP_DATE=2026-11-30 /src/backup.sh >/dev/null 2>&1
BACKUP_ENV_FILE="$W"/local.env BACKUP_DATE=2026-12-01 /src/backup.sh >/dev/null 2>&1`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check: s3Prelude + `keys "" | grep SHA256SUMS
fetch daily/h/2026-11-30/ "$W/got" && (cd "$W/got" && sha256sum -c --quiet SHA256SUMS) && echo whole`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, `daily/h/2026-11-30/SHA256SUMS
daily/h/2026-12-01/SHA256SUMS
daily/h/2026-12-02/SHA256SUMS
monthly/h/2026-12-01/SHA256SUMS
whole
`, res.checks)
			},
		},
		{
			name:    "a listed day pruned since, or a line that is no day, is skipped and the list emptied",
			env:     env("backups-9", "BACKUP_S3_PREFIX=h"),
			setup:   s3Prelude + `mkbucket; mkdir -p "$W"/backups; printf '%s\n' daily/2020-01-01 'daily/../../etc' weekly >"$W"/backups/.s3-pending`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh; c=$?; [ -e backups/.s3-pending ] && echo "pending left" >&2; exit $c`,
			check:   s3Prelude + `keys "" | cut -d/ -f1-3 | sort -u`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Equal(t, "daily/h/2026-12-02\n", res.checks, "only the day the host has")
				require.NotContains(t, res.out, "pending left")
			},
		},
		{
			name:    "a refused copy fails the night and alerts, the secret in no output, the day kept, no metric",
			env:     env("backups-5", "TELEGRAM_BOT_TOKEN="+botToken+"\nTELEGRAM_CHAT_ID=-100200\nBACKUP_S3_SECRET_ACCESS_KEY=secret-that-is-wrong"),
			setup:   s3Prelude + `mkbucket`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check: s3Prelude + `keys "" | wc -l
(cd daily/2026-12-02 && sha256sum -c --quiet SHA256SUMS) && echo day-ok
[ -e "$(dirname "$PWD")"/metrics/postgres_backup.prom ] || echo no-metric`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 1, res.code, res.out)
				require.Contains(t, res.out, "SignatureDoesNotMatch")
				require.Contains(t, res.calls, "FAILED on 2026-12-02: the run stopped")
				require.NotContains(t, res.out+res.calls, "secret-that-is-wrong")
				require.Equal(t, "0\nday-ok\nno-metric\n", res.checks)
			},
		},
		{
			name:    "both remotes set: rsync mirrors and the bucket gets its copy",
			env:     env("backups-6", "BACKUP_S3_PREFIX=h\nBACKUP_REMOTE=backup@backup-host:/srv/backups/db-host-1"),
			setup:   s3Prelude + `mkbucket`,
			command: `BACKUP_DATE=2026-12-02 /src/backup.sh`,
			check:   s3Prelude + `keys "" | wc -l`,
			assert: func(t *testing.T, res result) {
				require.Equal(t, 0, res.code, res.out)
				require.Contains(t, res.calls, "rsync -aH --delete-delay")
				require.Equal(t, "4\n", res.checks)
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.assert(t, run(t, r, tc.env, tc.setup, tc.command, tc.check))
		})
	}
}

// Settings rclone can't use are refused before any dump: a night must not end with its copy refused for a typo.
func TestBackup_S3Settings_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := scripts(t)
	good := map[string]string{
		"BACKUP_S3_BUCKET":            "backups",
		"BACKUP_S3_ENDPOINT":          "https://s3.example.test",
		"BACKUP_S3_ACCESS_KEY_ID":     "id",
		"BACKUP_S3_SECRET_ACCESS_KEY": "secret",
	}
	testCases := []struct {
		name    string
		key     string
		value   string
		message string
	}{
		{name: "an endpoint that isn't http(s)://host[:port] is refused", key: "BACKUP_S3_ENDPOINT", value: "ftp://s3.example.test", message: "BACKUP_S3_ENDPOINT must be"},
		{name: "an endpoint with a path is refused", key: "BACKUP_S3_ENDPOINT", value: "https://s3.example.test/backups", message: "BACKUP_S3_ENDPOINT must be"},
		{name: "a bucket name S3 doesn't allow is refused", key: "BACKUP_S3_BUCKET", value: "Backups_1", message: "BACKUP_S3_BUCKET is not a bucket name"},
		{name: "a prefix climbing out with .. is refused", key: "BACKUP_S3_PREFIX", value: "hosts/../other", message: "BACKUP_S3_PREFIX must be"},
		{name: "a prefix with a leading / is refused", key: "BACKUP_S3_PREFIX", value: "/hosts", message: "BACKUP_S3_PREFIX must be"},
		{name: "a bucket without its secret is refused", key: "BACKUP_S3_SECRET_ACCESS_KEY", value: "", message: "BACKUP_S3_ACCESS_KEY_ID and BACKUP_S3_SECRET_ACCESS_KEY are needed"},
		{name: "a bucket name of two characters is refused", key: "BACKUP_S3_BUCKET", value: "ab", message: "BACKUP_S3_BUCKET is not a bucket name"},
		{name: "a bucket name with two dots in a row is refused", key: "BACKUP_S3_BUCKET", value: "a..b", message: "BACKUP_S3_BUCKET is not a bucket name"},
		{name: "a prefix with a . folder is refused", key: "BACKUP_S3_PREFIX", value: "hosts/./a", message: "BACKUP_S3_PREFIX must be"},
		{name: "a bucket without its access key id is refused", key: "BACKUP_S3_ACCESS_KEY_ID", value: "", message: "BACKUP_S3_ACCESS_KEY_ID and BACKUP_S3_SECRET_ACCESS_KEY are needed"},
		{name: "good settings without rclone installed are refused", key: "BACKUP_S3_REGION", value: "us-east-1", message: "rclone is not installed"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var env strings.Builder
			for k, v := range good {
				if k != tc.key {
					env.WriteString(k + "=" + v + "\n")
				}
			}
			env.WriteString(tc.key + "=" + tc.value + "\n")
			res := run(t, r, env.String(), "", `BACKUP_DATE=2026-12-02 /src/backup.sh`, "")
			require.Equal(t, 1, res.code, res.out)
			require.Contains(t, res.out, tc.message)
			require.NotContains(t, res.calls, "pg_dump", "refused before any dump")
			require.Empty(t, dirs(res.tree, "daily"))
		})
	}

	t.Run("storage keys without a bucket warn that nothing goes to a bucket, and the night runs", func(t *testing.T) {
		res := run(t, r, "BACKUP_S3_ENDPOINT=https://s3.example.test\nBACKUP_S3_ACCESS_KEY_ID=id\n", "", `BACKUP_DATE=2026-12-02 /src/backup.sh`, "")
		require.Equal(t, 0, res.code, res.out)
		require.Contains(t, res.out, "WARNING: BACKUP_S3_* keys are set but BACKUP_S3_BUCKET is empty")
		require.Contains(t, res.out, "WARNING: no BACKUP_REMOTE or BACKUP_S3_BUCKET")
	})
}
