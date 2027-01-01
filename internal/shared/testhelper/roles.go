package testhelper

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/db/pgdriver"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"
)

// The database and roles of a RolesDB: prefix "app" gives app_migrator,
// app_service and app_readonly on app_db. RolesOtherDatabase is another
// service's database on the same Postgres (decision 0032).
const (
	RolesPrefix         = "app"
	RolesDatabase       = RolesPrefix + "_db"
	RolesMigrator       = RolesPrefix + "_migrator"
	RolesService        = RolesPrefix + "_service"
	RolesReadonly       = RolesPrefix + "_readonly"
	RolesOtherDatabase  = "other_db"
	rolesSuperuser      = "test"
	rolesScript         = "/roles.sh"
	rolesMigratorSecret = "migrator-pw" // #nosec G101 -- a throwaway test container's password
	rolesServiceSecret  = "service-pw"
	rolesReadonlySecret = "readonly-pw"
)

// RolesDB is a Postgres container for scripts/postgres/roles.sh (decisions
// 0025 and 0032), shared with another service. Super is the superuser on
// RolesDatabase; the three role connections are nil until the script has run
// (ConnectRoles).
type RolesDB struct {
	container testcontainers.Container
	address   string

	Super    *sql.DB
	Migrator *sql.DB
	Service  *sql.DB
	Readonly *sql.DB
}

// SetupRolesDB is a new, empty database set up like a server: the script ran
// first, then the migrations as the migrator. One connection per role. The
// container is terminated by t.Cleanup; a failure stops the test.
func SetupRolesDB(t *testing.T) *RolesDB {
	t.Helper()
	return setupRolesDB(t, nil, "")
}

// SetupRolesDBWithPackages is SetupRolesDB on the pinned Postgres image with Debian packages added (a tool a
// script next to the server needs, like age for deploy/backup). The image is built once per package list and kept.
func SetupRolesDBWithPackages(t *testing.T, packages ...string) *RolesDB {
	t.Helper()
	return setupRolesDB(t, packagesImage(t, packages), "")
}

// SetupRolesDBOnNetwork is SetupRolesDBWithPackages on the Docker network networkName (the test's, from
// testcontainers' network.New): a script in it reaches another container of that network by its alias, like
// deploy/backup's copy to S3-compatible storage.
func SetupRolesDBOnNetwork(t *testing.T, networkName string, packages ...string) *RolesDB {
	t.Helper()
	return setupRolesDB(t, packagesImage(t, packages), networkName)
}

// packagesImage is the pinned Postgres image with Debian packages added, built once per package list and kept.
func packagesImage(t *testing.T, packages []string) *testcontainers.FromDockerfile {
	t.Helper()
	dockerfile := "FROM " + postgresImage + "\nRUN apt-get update && apt-get install -y --no-install-recommends " +
		strings.Join(packages, " ") + " && rm -rf /var/lib/apt/lists/*\n"
	return &testcontainers.FromDockerfile{
		ContextArchive: dockerfileArchive(t, dockerfile),
		Repo:           "go_boilerplate_vs-test-postgres",
		Tag:            strings.Join(packages, "-"),
		KeepImage:      true,
	}
}

func setupRolesDB(t *testing.T, image *testcontainers.FromDockerfile, networkName string) *RolesDB {
	t.Helper()
	r := startRolesContainer(t, image, networkName)
	code, out := r.RunRolesScript(t, nil)
	require.Equal(t, 0, code, out)
	r.migrate(t, RolesMigrator, rolesMigratorSecret)
	r.ConnectRoles(t)
	return r
}

// SetupSharedPostgres is a database from before decision 0025 on a Postgres
// shared with another service: migrated and owned by the superuser. The script
// has not run yet.
func SetupSharedPostgres(t *testing.T) *RolesDB {
	t.Helper()
	r := startRolesContainer(t, nil, "")
	r.migrate(t, rolesSuperuser, rolesSuperuser)
	return r
}

// rolesEnv is the .env.db of a RolesDB.
func rolesEnv() map[string]string {
	return map[string]string{
		"POSTGRES_USER":        rolesSuperuser,
		"DB_ROLE_DATABASE":     RolesDatabase,
		"DB_ROLE_PREFIX":       RolesPrefix,
		"DB_MIGRATOR_PASSWORD": rolesMigratorSecret,
		"DB_SERVICE_PASSWORD":  rolesServiceSecret,
		"DB_READONLY_PASSWORD": rolesReadonlySecret,
	}
}

// startRolesContainer starts a Postgres shared between services: made for
// another one (its POSTGRES_DB is RolesOtherDatabase, it knows none of the
// script's settings), with an empty RolesDatabase next to it. image nil = the
// pinned image as it is; networkName "" = Docker's default network only.
func startRolesContainer(t *testing.T, image *testcontainers.FromDockerfile, networkName string) *RolesDB {
	t.Helper()
	ctx := context.Background()
	req := testcontainers.ContainerRequest{Image: postgresImage}
	if image != nil {
		req = testcontainers.ContainerRequest{FromDockerfile: *image}
	}
	var networks []string
	if networkName != "" {
		networks = []string{networkName}
	}
	container, err := startContainer("postgres (roles)", func() (testcontainers.Container, error) {
		// A retry builds again from the archive's start: the attempt before read it to its end, and testcontainers
		// doesn't rewind it.
		if archive := req.ContextArchive; archive != nil {
			if _, err := archive.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
		}
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:          req.Image,
				FromDockerfile: req.FromDockerfile,
				ExposedPorts:   []string{"5432/tcp"},
				Networks:       networks,
				Env: map[string]string{
					"POSTGRES_USER":     rolesSuperuser,
					"POSTGRES_PASSWORD": rolesSuperuser,
					"POSTGRES_DB":       RolesOtherDatabase,
				},
				Files: []testcontainers.ContainerFile{{
					HostFilePath:      filepath.Join(utility.ProjectRoot(), "scripts", "postgres", "roles.sh"),
					ContainerFilePath: rolesScript,
					FileMode:          0o755,
				}},
				WaitingFor: wait.ForLog("database system is ready to accept connections").
					WithOccurrence(2).
					WithStartupTimeout(60 * time.Second),
			},
			Started: true,
		})
	})
	require.NoError(t, err, "start the roles container")
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(container) })

	host, err := container.Host(ctx)
	require.NoError(t, err)
	port, err := container.MappedPort(ctx, "5432")
	require.NoError(t, err)
	r := &RolesDB{container: container, address: fmt.Sprintf("%s:%s", host, port.Port())}
	_, err = r.OpenSuper(t, RolesOtherDatabase).Exec(`CREATE DATABASE ` + RolesDatabase)
	require.NoError(t, err)
	r.Super = r.OpenSuper(t, RolesDatabase)
	return r
}

// dsn escapes the user and password, so one with ', $, \, %, @ or : reaches the server as written.
func (r *RolesDB) dsn(user, password, database string) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Host: r.address, Path: "/" + database,
		RawQuery: "sslmode=disable"}
	return u.String()
}

// migrate runs every migration on RolesDatabase as user.
func (r *RolesDB) migrate(t *testing.T, user, password string) {
	t.Helper()
	db := r.Open(t, user, password, RolesDatabase)
	require.NoError(t, runMigrations(db, filepath.Join(utility.ProjectRoot(), "internal/platform/db/migration")),
		"migrate as %s", user)
	_ = db.Close()
}

// ConnectRoles opens a connection as each of the three roles.
func (r *RolesDB) ConnectRoles(t *testing.T) {
	t.Helper()
	r.Migrator = r.Open(t, RolesMigrator, rolesMigratorSecret, RolesDatabase)
	r.Service = r.Open(t, RolesService, rolesServiceSecret, RolesDatabase)
	r.Readonly = r.Open(t, RolesReadonly, rolesReadonlySecret, RolesDatabase)
}

// OpenSuper opens a connection to a database as the superuser.
func (r *RolesDB) OpenSuper(t *testing.T, database string) *sql.DB {
	t.Helper()
	return r.Open(t, rolesSuperuser, rolesSuperuser, database)
}

// Open opens and pings a connection pool as user / password on database,
// closed by t.Cleanup.
func (r *RolesDB) Open(t *testing.T, user, password, database string) *sql.DB {
	t.Helper()
	return r.OpenWithOptions(t, user, password, database, "")
}

// OpenWithOptions is Open with server settings in the connection string, the
// way a DB_SOURCE can carry them (libpq's options, e.g.
// "-c statement_timeout=0"); "" adds none.
func (r *RolesDB) OpenWithOptions(t *testing.T, user, password, database, options string) *sql.DB {
	t.Helper()
	dsn := r.dsn(user, password, database)
	if options != "" {
		// libpq's URL rules, which pgx follows: a space is %20 (a + stays a +), an = inside a value is %3D.
		dsn += "&options=" + strings.ReplaceAll(url.QueryEscape(options), "+", "%20")
	}
	db, err := pgdriver.Open(dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Ping(), "connect to %s as %s", database, user)
	return db
}

// TryConnect is the answer to a new login: nil when the database accepts it.
func (r *RolesDB) TryConnect(t *testing.T, user, password, database string) error {
	t.Helper()
	db, err := pgdriver.Open(r.dsn(user, password, database))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	return db.Ping()
}

// Logs is everything the Postgres server has logged so far.
func (r *RolesDB) Logs(t *testing.T) string {
	t.Helper()
	out, err := r.container.Logs(context.Background())
	require.NoError(t, err)
	defer func() { _ = out.Close() }()
	b, err := io.ReadAll(out)
	require.NoError(t, err)
	return string(b)
}

// RunRolesScript runs the script the way `make db_roles` does (read from
// standard input, the settings of .env.db in its environment) with some
// settings changed, and returns its exit code and output.
func (r *RolesDB) RunRolesScript(t *testing.T, override map[string]string) (int, string) {
	t.Helper()
	env := rolesEnv()
	for k, v := range override {
		env[k] = v
	}
	list := make([]string, 0, len(env))
	for k, v := range env {
		list = append(list, k+"="+v)
	}
	code, out, err := r.container.Exec(context.Background(), []string{"sh", "-c", "sh < " + rolesScript},
		tcexec.Multiplexed(), tcexec.WithEnv(list))
	require.NoError(t, err)
	b, err := io.ReadAll(out)
	require.NoError(t, err)
	return code, string(b)
}

// CopyFile copies a file of the repo (a path from its root) into the container, for a test of a script that runs
// next to the server (deploy/backup).
func (r *RolesDB) CopyFile(t *testing.T, repoPath, containerPath string, mode int64) {
	t.Helper()
	require.NoError(t, r.container.CopyFileToContainer(context.Background(),
		filepath.Join(utility.ProjectRoot(), repoPath), containerPath, mode))
}

// Bash runs script with bash in the container, as root, with the container's environment (POSTGRES_USER and
// the rest, as docker exec gives it), and returns its exit code and output (stdout and stderr together).
func (r *RolesDB) Bash(t *testing.T, script string) (int, string) {
	t.Helper()
	code, out, err := r.container.Exec(context.Background(), []string{"bash", "-c", script}, tcexec.Multiplexed())
	require.NoError(t, err)
	b, err := io.ReadAll(out)
	require.NoError(t, err)
	return code, string(b)
}

// OpenRole opens a connection as one of the three roles (RolesMigrator, RolesService, RolesReadonly) to database,
// with the password the script gave it.
func (r *RolesDB) OpenRole(t *testing.T, role, database string) *sql.DB {
	t.Helper()
	secrets := map[string]string{RolesMigrator: rolesMigratorSecret, RolesService: rolesServiceSecret,
		RolesReadonly: rolesReadonlySecret}
	secret, ok := secrets[role]
	require.True(t, ok, "not a role of the script: %s", role)
	return r.Open(t, role, secret, database)
}

// dockerfileArchive is a build context holding only a Dockerfile.
func dockerfileArchive(t *testing.T, dockerfile string) io.ReadSeeker {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	require.NoError(t, w.WriteHeader(&tar.Header{Name: "Dockerfile", Mode: 0o600, Size: int64(len(dockerfile))}))
	_, err := w.Write([]byte(dockerfile))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return bytes.NewReader(buf.Bytes())
}
