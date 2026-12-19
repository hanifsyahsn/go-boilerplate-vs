package dbrole

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	_ "github.com/golang-migrate/migrate/v4/source/file"
)

// mustDeny asserts Postgres refused the statement for lack of privilege
// (42501 insufficient_privilege, which includes "must be owner").
func mustDeny(t *testing.T, err error) {
	t.Helper()
	var pqErr *pq.Error
	require.ErrorAs(t, err, &pqErr, "want a Postgres error")
	require.Equal(t, pq.ErrorCode("42501"), pqErr.Code, "want insufficient_privilege, got %v", err)
}

// What each role can and can't do on a database set up by roles.sh at init
// and migrated by the migrator (a fresh server).
func TestRolesScript_FreshDatabase_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := testhelper.SetupRolesDB(t)

	var userID int64
	require.NoError(t, r.Service.QueryRow(`
		INSERT INTO users (name, email, password_hash, created_at, updated_at)
		VALUES ('A', 'a@example.com', 'x', now() - interval '1 day', now() - interval '1 day')
		RETURNING id`).Scan(&userID))

	testCases := []struct {
		name  string
		db    func() *sql.DB
		query string
		allow bool
	}{
		{name: "the app reads rows", db: func() *sql.DB { return r.Service }, query: `SELECT count(*) FROM users`, allow: true},
		{name: "the app updates rows", db: func() *sql.DB { return r.Service }, query: `UPDATE users SET name = 'B'`, allow: true},
		{name: "the app inserts through a sequence", db: func() *sql.DB { return r.Service }, query: `INSERT INTO notes (title, created_by) SELECT 'n', id FROM users LIMIT 1`, allow: true},
		{name: "the app deletes rows", db: func() *sql.DB { return r.Service }, query: `DELETE FROM notes`, allow: true},
		{name: "the app can't drop a table", db: func() *sql.DB { return r.Service }, query: `DROP TABLE notes`},
		{name: "the app can't alter a table", db: func() *sql.DB { return r.Service }, query: `ALTER TABLE users ADD COLUMN x int`},
		{name: "the app can't disable a trigger", db: func() *sql.DB { return r.Service }, query: `ALTER TABLE users DISABLE TRIGGER users_updated_at`},
		{name: "the app can't truncate", db: func() *sql.DB { return r.Service }, query: `TRUNCATE users CASCADE`},
		{name: "the app can't create a table", db: func() *sql.DB { return r.Service }, query: `CREATE TABLE x (id int)`},
		{name: "the app can't reset a sequence", db: func() *sql.DB { return r.Service }, query: `SELECT setval('users_id_seq', 1)`},
		{name: "the app can't read the migration version", db: func() *sql.DB { return r.Service }, query: `SELECT version FROM schema_migrations`},
		{name: "the app can't mark a migration dirty", db: func() *sql.DB { return r.Service }, query: `UPDATE schema_migrations SET dirty = true`},
		{name: "the read-only role reads rows", db: func() *sql.DB { return r.Readonly }, query: `SELECT count(*) FROM users`, allow: true},
		{name: "the read-only role reads the migration version", db: func() *sql.DB { return r.Readonly }, query: `SELECT version FROM schema_migrations`, allow: true},
		{name: "the read-only role can't insert", db: func() *sql.DB { return r.Readonly }, query: `INSERT INTO notes (title, created_by) VALUES ('n', 1)`},
		{name: "the read-only role can't update", db: func() *sql.DB { return r.Readonly }, query: `UPDATE users SET name = 'C'`},
		{name: "the read-only role can't draw from a sequence", db: func() *sql.DB { return r.Readonly }, query: `SELECT nextval('users_id_seq')`},
		{name: "the read-only role can't create a table", db: func() *sql.DB { return r.Readonly }, query: `CREATE TABLE x (id int)`},
		{name: "the migrator changes the schema", db: func() *sql.DB { return r.Migrator }, query: `ALTER TABLE notes ADD COLUMN migrator_probe int`, allow: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.db().Exec(tc.query)
			if tc.allow {
				require.NoError(t, err)
				return
			}
			mustDeny(t, err)
		})
	}

	t.Run("the updated_at trigger still fires for the app", func(t *testing.T) {
		var updatedAt time.Time
		require.NoError(t, r.Service.QueryRow(`SELECT updated_at FROM users WHERE id = $1`, userID).Scan(&updatedAt))
		require.WithinDuration(t, time.Now(), updatedAt, time.Minute)
	})

	t.Run("the migrator owns every table, and the migrations' version table", func(t *testing.T) {
		var others []string
		rows, err := r.Super.Query(`SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tableowner <> $1`,
			testhelper.RolesMigrator)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var name string
			require.NoError(t, rows.Scan(&name))
			others = append(others, name)
		}
		require.NoError(t, rows.Err())
		require.Empty(t, others)
	})

	t.Run("role attributes: only the read-only role bypasses RLS, none is superuser", func(t *testing.T) {
		got := map[string][2]bool{}
		rows, err := r.Super.Query(`SELECT rolname, rolsuper, rolbypassrls FROM pg_roles WHERE rolname LIKE 'app\_%'`)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var name string
			var super, bypass bool
			require.NoError(t, rows.Scan(&name, &super, &bypass))
			got[name] = [2]bool{super, bypass}
		}
		require.NoError(t, rows.Err())
		require.Equal(t, map[string][2]bool{
			testhelper.RolesMigrator: {false, false},
			testhelper.RolesService:  {false, false},
			testhelper.RolesReadonly: {false, true},
		}, got)
	})
}

// A database that already has data, owned by the superuser (a server before
// 0025): running the script by hand adopts it, and running it again changes
// nothing but what was granted by hand.
func TestRolesScript_ExistingDatabase_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := testhelper.SetupRolesDB(t)

	// Objects the superuser made, as before 0025.
	_, err := r.Super.Exec(`
		CREATE TYPE legacy_state AS ENUM ('a', 'b');
		CREATE DOMAIN legacy_name AS text CHECK (VALUE <> '');
		CREATE TABLE legacy (id bigserial PRIMARY KEY, state legacy_state NOT NULL DEFAULT 'a', name legacy_name);
		CREATE SEQUENCE legacy_counter;
		CREATE VIEW legacy_view AS SELECT id FROM legacy;
		CREATE FUNCTION legacy_fn() RETURNS int LANGUAGE sql AS 'SELECT 1';
		CREATE TABLE legacy_part (id int, k int NOT NULL) PARTITION BY RANGE (k);
		CREATE TABLE legacy_part_1 PARTITION OF legacy_part FOR VALUES FROM (0) TO (10);
		ALTER TABLE users OWNER TO test;
		GRANT TRUNCATE ON legacy TO app_service;
		GRANT MAINTAIN ON legacy TO app_service;
		GRANT CREATE ON SCHEMA public TO app_service, app_readonly;
		GRANT SELECT ON legacy TO app_readonly WITH GRANT OPTION;
		GRANT app_migrator TO app_service;`)
	require.NoError(t, err)
	_, err = r.Service.Exec(`SELECT count(*) FROM legacy`)
	mustDeny(t, err)

	owners := func(t *testing.T) map[string]string {
		t.Helper()
		got := map[string]string{}
		rows, err := r.Super.Query(`
			SELECT c.relname, c.relowner::regrole::text FROM pg_class c
			WHERE c.relnamespace = 'public'::regnamespace AND c.relname LIKE 'legacy%' AND c.relkind <> 'i'
			UNION ALL SELECT t.typname, t.typowner::regrole::text FROM pg_type t
			WHERE t.typnamespace = 'public'::regnamespace AND t.typname IN ('legacy_state', 'legacy_name')
			UNION ALL SELECT 'legacy_fn()', p.proowner::regrole::text FROM pg_proc p WHERE p.proname = 'legacy_fn'
			UNION ALL SELECT 'users', tableowner FROM pg_tables WHERE tablename = 'users'`)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var name, owner string
			require.NoError(t, rows.Scan(&name, &owner))
			got[name] = owner
		}
		require.NoError(t, rows.Err())
		return got
	}
	grants := func(t *testing.T) string {
		t.Helper()
		var s string
		require.NoError(t, r.Super.QueryRow(`
			SELECT coalesce(string_agg(x, ',' ORDER BY x), '') FROM (
			  SELECT c.relname || ':' || c.relacl::text AS x FROM pg_class c
			  WHERE c.relnamespace = 'public'::regnamespace AND c.relacl IS NOT NULL
			  UNION ALL SELECT 'default:' || defaclobjtype::text || ':' || defaclacl::text FROM pg_default_acl
			  UNION ALL SELECT 'member:' || roleid::regrole::text || '>' || member::regrole::text FROM pg_auth_members
			  WHERE member::regrole::text LIKE 'app\_%') g`).Scan(&s))
		return s
	}

	code, out := r.RunRolesScript(t)
	require.Equal(t, 0, code, out)

	t.Run("every object of the superuser now belongs to the migrator", func(t *testing.T) {
		want := map[string]string{}
		for _, name := range []string{"legacy", "legacy_id_seq", "legacy_counter", "legacy_view",
			"legacy_state", "legacy_name", "legacy_fn()", "legacy_part", "legacy_part_1", "users"} {
			want[name] = testhelper.RolesMigrator
		}
		require.Equal(t, want, owners(t))
	})
	t.Run("the app reads and writes the adopted table", func(t *testing.T) {
		_, err := r.Service.Exec(`INSERT INTO legacy (name) VALUES ('x')`)
		require.NoError(t, err)
		_, err = r.Service.Exec(`SELECT nextval('legacy_counter')`)
		require.NoError(t, err)
	})
	t.Run("a privilege granted by hand is taken back", func(t *testing.T) {
		_, err := r.Service.Exec(`TRUNCATE legacy`)
		mustDeny(t, err)
		require.NotContains(t, grants(t), "member:")
		var maintain, createService, createReadonly, grantOption bool
		require.NoError(t, r.Super.QueryRow(`SELECT
			has_table_privilege('app_service', 'legacy', 'MAINTAIN'),
			has_schema_privilege('app_service', 'public', 'CREATE'),
			has_schema_privilege('app_readonly', 'public', 'CREATE'),
			has_table_privilege('app_readonly', 'legacy', 'SELECT WITH GRANT OPTION')`).
			Scan(&maintain, &createService, &createReadonly, &grantOption))
		require.Equal(t, [4]bool{}, [4]bool{maintain, createService, createReadonly, grantOption},
			"MAINTAIN, CREATE on public (service, readonly), GRANT OPTION all taken back")
		_, err = r.Service.Exec(`CREATE TABLE x (id int)`)
		mustDeny(t, err)
	})
	t.Run("the migrator alters the adopted partition", func(t *testing.T) {
		_, err := r.Migrator.Exec(`ALTER TABLE legacy_part_1 ADD CONSTRAINT legacy_part_1_id CHECK (id > 0)`)
		require.NoError(t, err)
	})
	t.Run("running it again changes nothing", func(t *testing.T) {
		before := grants(t)
		code, out := r.RunRolesScript(t)
		require.Equal(t, 0, code, out)
		require.Equal(t, before, grants(t))
	})
	t.Run("a table the migrator creates later is the app's to use at once", func(t *testing.T) {
		_, err := r.Migrator.Exec(`CREATE TABLE later (id bigserial PRIMARY KEY, v text)`)
		require.NoError(t, err)
		_, err = r.Service.Exec(`INSERT INTO later (v) VALUES ('x')`)
		require.NoError(t, err)
		var n int
		require.NoError(t, r.Readonly.QueryRow(`SELECT count(*) FROM later`).Scan(&n))
		require.Equal(t, 1, n)
		_, err = r.Readonly.Exec(`DELETE FROM later`)
		mustDeny(t, err)
	})
	t.Run("a new password takes effect on the next run", func(t *testing.T) {
		code, out := r.RunRolesScript(t, "DB_READONLY_PASSWORD=rotated-pw")
		require.Equal(t, 0, code, out)
		require.Error(t, r.ReconnectAs(t, testhelper.RolesReadonly, "readonly-pw"))
		require.NoError(t, r.ReconnectAs(t, testhelper.RolesReadonly, "rotated-pw"))
	})
}

// The script refuses to run on bad input and changes nothing.
func TestRolesScript_BadInput_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := testhelper.SetupRolesDB(t)

	testCases := []struct {
		name    string
		env     []string
		wantOut string
	}{
		{name: "a missing password", env: []string{"DB_SERVICE_PASSWORD="}, wantOut: "DB_SERVICE_PASSWORD is required"},
		{name: "a missing prefix", env: []string{"DB_ROLE_PREFIX="}, wantOut: "DB_ROLE_PREFIX is required"},
		{name: "a prefix that isn't a plain identifier", env: []string{"DB_ROLE_PREFIX=App-1"}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
		{name: "a prefix with a quote", env: []string{`DB_ROLE_PREFIX=a"b`}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
		{name: "a prefix with a second line", env: []string{"DB_ROLE_PREFIX=app\nx"}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
		{name: "a prefix that starts with a digit", env: []string{"DB_ROLE_PREFIX=1app"}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
		{name: "a prefix over 41 characters", env: []string{"DB_ROLE_PREFIX=" + strings.Repeat("a", 42)}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			code, out := r.RunRolesScript(t, tc.env...)
			require.Equal(t, 1, code, out)
			require.Contains(t, out, tc.wantOut)
			var n int
			require.NoError(t, r.Super.QueryRow(`SELECT count(*) FROM pg_roles WHERE rolname NOT LIKE 'pg\_%'`).Scan(&n))
			require.Equal(t, 4, n, "only test + the three app roles")
		})
	}
}
