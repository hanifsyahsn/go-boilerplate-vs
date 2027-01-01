package testhelper

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/db/pgdriver"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// postgresImage is pinned to a patch release on a Debian release: the email
// fold tests (*_FoldedLikeTheLookup_I) need lower() to know Unicode 16
// (glibc ≥ 2.41, trixie), which a floating tag rebuilt on another base could
// drop. Bump it on purpose and re-run those tests.
const postgresImage = "postgres:17.9-trixie@sha256:2a0d0fe14825b0939f78a8cad5cd4e6aa68bf94d0e5dd96e24b6d23af4315545"

// SetupTestDB starts a migrated Postgres container; a failed start is retried
// (startContainer — the packages of one `go test ./...` race for the Ryuk
// reaper).
func SetupTestDB(ctx context.Context, migrationPath string) (*sql.DB, func()) {
	container, dsn, err := startPostgres(ctx)
	if err != nil {
		log.Fatalf("failed to start container: %v", err)
	}

	db, err := pgdriver.Open(dsn)
	if err != nil {
		log.Fatalf("failed to open db: %v", err)
	}

	if err := runMigrations(db, migrationPath); err != nil {
		log.Fatalf("failed to run migrations: %v", err)
	}

	cleanup := func() {
		if err := container.Terminate(ctx); err != nil {
			log.Fatalf("failed to terminate container: %v", err)
		}
	}

	return db, cleanup
}

// SetupEmptyDB starts a Postgres container whose database no migration has
// touched, for a test of the migrations themselves. The connection pool and
// the container are closed by t.Cleanup; a failure stops the test.
func SetupEmptyDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	container, dsn, err := startPostgres(ctx)
	require.NoError(t, err, "start the postgres container")
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(container) })

	db, err := pgdriver.Open(dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.PingContext(ctx))
	return db
}

// startPostgres starts a Postgres container (postgresImage, retried by
// startContainer) and returns it with the connection string of its database.
func startPostgres(ctx context.Context) (testcontainers.Container, string, error) {
	container, err := startContainer("postgres", func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        postgresImage,
				ExposedPorts: []string{"5432/tcp"},
				Env: map[string]string{
					"POSTGRES_USER":     "test",
					"POSTGRES_PASSWORD": "test",
					"POSTGRES_DB":       "test",
				},
				WaitingFor: wait.ForLog("database system is ready to accept connections").
					WithOccurrence(2).
					WithStartupTimeout(60 * time.Second),
			},
			Started: true,
		})
	})
	if err != nil {
		return nil, "", err
	}

	host, err := container.Host(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("container host: %w", err)
	}

	port, err := container.MappedPort(ctx, "5432")
	if err != nil {
		return nil, "", fmt.Errorf("container port: %w", err)
	}

	return container, fmt.Sprintf("postgres://test:test@%s:%s/test?sslmode=disable", host, port.Port()), nil
}

func runMigrations(db *sql.DB, migrationPath string) error {
	driver, err := pgxmigrate.WithInstance(db, &pgxmigrate.Config{})
	if err != nil {
		return fmt.Errorf("failed to create migration driver: %w", err)
	}

	sourceURL := "file://" + filepath.ToSlash(migrationPath)

	m, err := migrate.NewWithDatabaseInstance(sourceURL, "pgx5", driver)
	if err != nil {
		return fmt.Errorf("failed to create migrator: %w", err)
	}

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("failed to run migrations: %w", err)
	}

	return nil
}
