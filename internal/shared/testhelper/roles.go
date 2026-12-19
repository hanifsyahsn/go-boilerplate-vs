package testhelper

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"
)

// The roles of a RolesDB: prefix "app" gives app_migrator, app_service and
// app_readonly, each with its own password.
const (
	RolesPrefix         = "app"
	RolesMigrator       = RolesPrefix + "_migrator"
	RolesService        = RolesPrefix + "_service"
	RolesReadonly       = RolesPrefix + "_readonly"
	rolesSuperuser      = "test"
	rolesScriptInImage  = "/docker-entrypoint-initdb.d/10-roles.sh"
	rolesMigratorSecret = "migrator-pw" // #nosec G101 -- a throwaway test container's password
	rolesServiceSecret  = "service-pw"
	rolesReadonlySecret = "readonly-pw"
)

// RolesDB is a Postgres container set up like a server under decision 0025:
// scripts/postgres/roles.sh ran at init (mounted where docker-compose.yml
// mounts it), then the migrations ran as the migrator. One connection per
// role.
type RolesDB struct {
	container testcontainers.Container
	dsn       func(user, password string) string
	Super     *sql.DB
	Migrator  *sql.DB
	Service   *sql.DB
	Readonly  *sql.DB
}

// SetupRolesDB starts the container (terminated by t.Cleanup); a failure
// stops the test.
func SetupRolesDB(t *testing.T) *RolesDB {
	t.Helper()
	ctx := context.Background()
	root := utility.ProjectRoot()

	container, err := startContainer("postgres (roles)", func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        postgresImage,
				ExposedPorts: []string{"5432/tcp"},
				Env: map[string]string{
					"POSTGRES_USER":        rolesSuperuser,
					"POSTGRES_PASSWORD":    rolesSuperuser,
					"POSTGRES_DB":          "test",
					"DB_ROLE_PREFIX":       RolesPrefix,
					"DB_MIGRATOR_PASSWORD": rolesMigratorSecret,
					"DB_SERVICE_PASSWORD":  rolesServiceSecret,
					"DB_READONLY_PASSWORD": rolesReadonlySecret,
				},
				Files: []testcontainers.ContainerFile{{
					HostFilePath:      filepath.Join(root, "scripts", "postgres", "roles.sh"),
					ContainerFilePath: rolesScriptInImage,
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

	r := &RolesDB{
		container: container,
		dsn: func(user, password string) string {
			return fmt.Sprintf("postgres://%s:%s@%s:%s/test?sslmode=disable", user, password, host, port.Port())
		},
	}
	r.Super = r.Open(t, rolesSuperuser, rolesSuperuser)
	r.Migrator = r.Open(t, RolesMigrator, rolesMigratorSecret)
	r.Service = r.Open(t, RolesService, rolesServiceSecret)
	r.Readonly = r.Open(t, RolesReadonly, rolesReadonlySecret)

	require.NoError(t, runMigrations(r.Migrator, filepath.Join(root, "internal/platform/db/migration")),
		"migrate as the migrator")
	return r
}

// Open opens a connection as user / password (closed by t.Cleanup) and pings it.
func (r *RolesDB) Open(t *testing.T, user, password string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", r.dsn(user, password))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.Ping(), "connect as %s", user)
	return db
}

// RunRolesScript runs the roles script again, the way an existing database is
// adopted (docker exec), and returns its exit code and output.
func (r *RolesDB) RunRolesScript(t *testing.T, env ...string) (int, string) {
	t.Helper()
	opts := []tcexec.ProcessOption{tcexec.Multiplexed()}
	if len(env) > 0 {
		opts = append(opts, tcexec.WithEnv(env))
	}
	code, out, err := r.container.Exec(context.Background(), []string{"sh", rolesScriptInImage}, opts...)
	require.NoError(t, err)
	b, err := io.ReadAll(out)
	require.NoError(t, err)
	return code, string(b)
}

// ReconnectAs opens a new connection as user / password and pings it: nil
// when the database accepts that login.
func (r *RolesDB) ReconnectAs(t *testing.T, user, password string) error {
	t.Helper()
	db, err := sql.Open("postgres", r.dsn(user, password))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	return db.Ping()
}
