package dbrole

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	_ "github.com/golang-migrate/migrate/v4/source/file"
)

// mustDeny asserts Postgres refused the statement (or the login) for lack of
// privilege (42501 insufficient_privilege, which includes "must be owner").
func mustDeny(t *testing.T, err error) {
	t.Helper()
	requirePGCode(t, err, "42501")
}

// requirePGCode asserts err is a Postgres error with that SQLSTATE.
func requirePGCode(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, "want a Postgres error")
	require.Equal(t, code, pgErr.Code, "want SQLSTATE %s, got %v", code, err)
}

// queryStrings runs a query that returns one text column.
func queryStrings(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// queryInt64 runs a query that returns one integer.
func queryInt64(t *testing.T, db *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.QueryRow(query, args...).Scan(&n))
	return n
}

// rowsFingerprint is a hash of every row of every table in public, per table.
func rowsFingerprint(t *testing.T, db *sql.DB) []string {
	t.Helper()
	var out []string
	for _, table := range queryStrings(t, db, `SELECT tablename::text FROM pg_tables WHERE schemaname = 'public' ORDER BY 1`) {
		var sum string
		require.NoError(t, db.QueryRow(`SELECT coalesce(md5(string_agg(x::text, '|' ORDER BY x::text)), '') FROM `+
			pgx.Identifier{table}.Sanitize()+` x`).Scan(&sum))
		out = append(out, table+" "+sum)
	}
	return out
}

// attributes are the app roles' attributes, connection limits and session
// settings (per database, * = every database, each sorted).
func attributes(t *testing.T, r *testhelper.RolesDB) []string {
	t.Helper()
	return queryStrings(t, r.Super, `SELECT rolname || ' login=' || rolcanlogin || ' super=' || rolsuper || ' createdb=' || rolcreatedb
		|| ' createrole=' || rolcreaterole || ' replication=' || rolreplication || ' bypassrls=' || rolbypassrls
		|| ' connlimit=' || rolconnlimit || ' settings=' || coalesce((
		  SELECT string_agg(coalesce(d.datname::text, '*') || ':'
		                    || (SELECT string_agg(c, ',' ORDER BY c) FROM unnest(s.setconfig) c), ' ' ORDER BY d.datname NULLS FIRST)
		  FROM pg_db_role_setting s LEFT JOIN pg_database d ON d.oid = s.setdatabase
		  WHERE s.setrole = pg_roles.oid), '')
		FROM pg_roles WHERE rolname LIKE 'app\_%' ORDER BY rolname`)
}

// What each role can and can't do on a new, empty database: the script first,
// then the migrations as the migrator.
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

	service := func() *sql.DB { return r.Service }
	readonly := func() *sql.DB { return r.Readonly }
	migrator := func() *sql.DB { return r.Migrator }
	testCases := []struct {
		name  string
		db    func() *sql.DB
		query string
		allow bool
	}{
		{name: "the app reads rows", db: service, query: `SELECT count(*) FROM users`, allow: true},
		{name: "the app updates rows", db: service, query: `UPDATE users SET name = 'B'`, allow: true},
		{name: "the app inserts through a sequence", db: service, query: `INSERT INTO notes (title, created_by) SELECT 'n', id FROM users LIMIT 1`, allow: true},
		{name: "the app deletes rows", db: service, query: `DELETE FROM notes`, allow: true},
		{name: "the app can't drop a table", db: service, query: `DROP TABLE notes`},
		{name: "the app can't alter a table", db: service, query: `ALTER TABLE users ADD COLUMN x int`},
		{name: "the app can't disable a trigger", db: service, query: `ALTER TABLE users DISABLE TRIGGER users_updated_at`},
		{name: "the app can't truncate", db: service, query: `TRUNCATE users CASCADE`},
		{name: "the app can't create a table", db: service, query: `CREATE TABLE x (id int)`},
		{name: "the app can't create a temporary table", db: service, query: `CREATE TEMP TABLE x (id int)`},
		{name: "the app can't create a schema", db: service, query: `CREATE SCHEMA x`},
		{name: "the app can't reset a sequence", db: service, query: `SELECT setval('users_id_seq', 1)`},
		{name: "the app can't read the migration version", db: service, query: `SELECT version FROM schema_migrations`},
		{name: "the app can't mark a migration dirty", db: service, query: `UPDATE schema_migrations SET dirty = true`},
		{name: "the read-only role reads rows", db: readonly, query: `SELECT count(*) FROM users`, allow: true},
		{name: "the read-only role reads the migration version", db: readonly, query: `SELECT version FROM schema_migrations`, allow: true},
		{name: "the read-only role can't insert", db: readonly, query: `INSERT INTO notes (title, created_by) VALUES ('n', 1)`},
		{name: "the read-only role can't update", db: readonly, query: `UPDATE users SET name = 'C'`},
		{name: "the read-only role can't draw from a sequence", db: readonly, query: `SELECT nextval('users_id_seq')`},
		{name: "the read-only role can't create a table", db: readonly, query: `CREATE TABLE x (id int)`},
		{name: "the migrator changes the schema", db: migrator, query: `ALTER TABLE notes ADD COLUMN migrator_probe int`, allow: true},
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
		require.Empty(t, queryStrings(t, r.Super,
			`SELECT tablename::text FROM pg_tables WHERE schemaname = 'public' AND tableowner <> $1`, testhelper.RolesMigrator))
	})
	t.Run("the superuser owns the database", func(t *testing.T) {
		require.Equal(t, []string{"test"}, queryStrings(t, r.Super,
			`SELECT datdba::regrole::text FROM pg_database WHERE datname = current_database()`))
	})
	t.Run("the roles: login only, BYPASSRLS for the read-only one, the default connection limits and timeouts", func(t *testing.T) {
		require.Equal(t, []string{
			"app_migrator login=true super=false createdb=false createrole=false replication=false bypassrls=false connlimit=5 settings=app_db:idle_in_transaction_session_timeout=0,statement_timeout=0",
			"app_readonly login=true super=false createdb=false createrole=false replication=false bypassrls=true connlimit=10 settings=app_db:idle_in_transaction_session_timeout=5min,statement_timeout=5min",
			"app_service login=true super=false createdb=false createrole=false replication=false bypassrls=false connlimit=30 settings=app_db:idle_in_transaction_session_timeout=30s,statement_timeout=20s",
		}, attributes(t, r))
	})
	t.Run("a database named exactly the prefix is accepted and set up", func(t *testing.T) {
		_, err := r.Super.Exec(`CREATE DATABASE ` + testhelper.RolesPrefix)
		require.NoError(t, err)

		code, out := r.RunRolesScript(t, map[string]string{"DB_ROLE_DATABASE": testhelper.RolesPrefix})
		require.Equal(t, 0, code, out)
		require.Equal(t, []string{"test test=CTc/test,app_migrator=c/test,app_service=c/test,app_readonly=c/test"},
			queryStrings(t, r.Super, `SELECT datdba::regrole::text || ' ' || array_to_string(datacl, ',')
				FROM pg_database WHERE datname = $1`, testhelper.RolesPrefix))
		require.NoError(t, r.TryConnect(t, testhelper.RolesService, "service-pw", testhelper.RolesPrefix))
	})
	// The app roles' settings in one database, per role.
	settingsIn := func(t *testing.T, database string) []string {
		t.Helper()
		return queryStrings(t, r.Super, `SELECT r.rolname || ' ' || array_to_string(ARRAY(SELECT c FROM unnest(s.setconfig) c ORDER BY c), ',')
			FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole JOIN pg_database d ON d.oid = s.setdatabase
			WHERE d.datname = $1 ORDER BY r.rolname`, database)
	}
	t.Run("setting up another database of the service (a restored copy) leaves the timeouts of the first", func(t *testing.T) {
		const restored = testhelper.RolesPrefix + "_restore"
		code, out := r.RunRolesScript(t, nil)
		require.Equal(t, 0, code, out)
		live := settingsIn(t, testhelper.RolesDatabase)
		require.Len(t, live, 3)
		_, err := r.Super.Exec(`CREATE DATABASE ` + restored)
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = r.Super.Exec(`DROP DATABASE IF EXISTS ` + restored + ` WITH (FORCE)`) })

		code, out = r.RunRolesScript(t, map[string]string{"DB_ROLE_DATABASE": restored})
		require.Equal(t, 0, code, out)
		require.Equal(t, live, settingsIn(t, testhelper.RolesDatabase))
		require.Equal(t, live, settingsIn(t, restored))
		// The app on the first database still starts: a new session has its timeouts.
		service := r.Open(t, testhelper.RolesService, "service-pw", testhelper.RolesDatabase)
		require.NoError(t, Guard(context.Background(), service, false))
	})
	t.Run("a run keeps the settings in the service's other databases, even one set by hand, and takes back those in a database that only shares the prefix's letters", func(t *testing.T) {
		databases := []struct {
			name string
			kept bool
		}{
			{name: testhelper.RolesPrefix, kept: true},
			{name: testhelper.RolesPrefix + "_restore", kept: true},
			{name: "application"},
		}
		for _, db := range databases {
			if queryInt64(t, r.Super, `SELECT count(*) FROM pg_database WHERE datname = $1`, db.name) == 0 {
				_, err := r.Super.Exec(`CREATE DATABASE ` + db.name)
				require.NoError(t, err)
				t.Cleanup(func() { _, _ = r.Super.Exec(`DROP DATABASE IF EXISTS ` + db.name + ` WITH (FORCE)`) })
			}
			_, err := r.Super.Exec(`ALTER ROLE ` + testhelper.RolesService + ` IN DATABASE ` + db.name + ` SET work_mem = '64MB'`)
			require.NoError(t, err)
		}
		before := map[string][]string{}
		for _, db := range databases {
			before[db.name] = settingsIn(t, db.name)
		}

		code, out := r.RunRolesScript(t, nil)
		require.Equal(t, 0, code, out)
		for _, db := range databases {
			t.Run(db.name, func(t *testing.T) {
				if db.kept {
					require.Equal(t, before[db.name], settingsIn(t, db.name))
					require.Contains(t, strings.Join(settingsIn(t, db.name), " "), "work_mem=64MB")
					return
				}
				require.Empty(t, settingsIn(t, db.name))
			})
		}
	})
	t.Run("a superuser whose name needs quotes (capitals, a hyphen) sets up the database and owns it", func(t *testing.T) {
		const superuser, database = "Ops-Admin", testhelper.RolesPrefix + "_ops"
		_, err := r.Super.Exec(`CREATE ROLE "` + superuser + `" SUPERUSER LOGIN`)
		require.NoError(t, err)
		_, err = r.Super.Exec(`CREATE DATABASE ` + database)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, _ = r.Super.Exec(`DROP DATABASE IF EXISTS ` + database + ` WITH (FORCE)`)
			_, _ = r.Super.Exec(`DROP ROLE IF EXISTS "` + superuser + `"`)
		})

		// The first run moves the database to it; the second finds it the owner already.
		for run := 1; run <= 2; run++ {
			code, out := r.RunRolesScript(t, map[string]string{"POSTGRES_USER": superuser, "DB_ROLE_DATABASE": database})
			require.Equal(t, 0, code, "run %d: %s", run, out)
			require.Equal(t, []string{`"` + superuser + `" "` + superuser + `"=CTc/"` + superuser +
				`",app_migrator=c/"` + superuser + `",app_service=c/"` + superuser + `",app_readonly=c/"` + superuser + `"`},
				queryStrings(t, r.Super, `SELECT datdba::regrole::text || ' ' || array_to_string(datacl, ',')
					FROM pg_database WHERE datname = $1`, database), "run %d", run)
			require.NoError(t, r.TryConnect(t, testhelper.RolesService, "service-pw", database), "run %d", run)
		}
	})
}

// A server: Postgres is shared with another service and the database already
// has data, owned by the superuser. Bad settings change nothing; the script
// then adopts the database, leaves the other service's alone, and running it
// again changes nothing but what was granted by hand.
func TestRolesScript_SharedPostgres_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := testhelper.SetupSharedPostgres(t)
	other := r.OpenSuper(t, testhelper.RolesOtherDatabase)

	_, err := other.Exec(`
		CREATE ROLE other_service LOGIN PASSWORD 'other-pw';
		CREATE ROLE other_granted LOGIN PASSWORD 'other-pw';
		CREATE TABLE other_table (id int);
		CREATE TABLE other_owned (id int);
		ALTER TABLE other_owned OWNER TO other_service;`)
	require.NoError(t, err)
	owner := testhelper.SeedUser(t, r.Super, testhelper.SeedUserParams{})
	testhelper.SeedNote(t, r.Super, testhelper.SeedNoteParams{CreatedBy: owner})
	// Objects of kinds the migrations don't have (yet), as made by the superuser.
	_, err = r.Super.Exec(`
		CREATE TYPE legacy_state AS ENUM ('a', 'b');
		CREATE DOMAIN legacy_name AS text CHECK (VALUE <> '');
		CREATE TABLE legacy (id bigserial PRIMARY KEY, state legacy_state NOT NULL DEFAULT 'a', name legacy_name);
		CREATE SEQUENCE legacy_counter;
		CREATE VIEW legacy_view AS SELECT id FROM legacy;
		CREATE FUNCTION legacy_fn() RETURNS int LANGUAGE sql AS 'SELECT 1';
		CREATE TABLE legacy_part (id int, k int NOT NULL) PARTITION BY RANGE (k);
		CREATE TABLE legacy_part_1 PARTITION OF legacy_part FOR VALUES FROM (0) TO (10);
		CREATE TABLE legacy_identity (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, v text);
		CREATE EXTENSION citext;
		CREATE EXTENSION tablefunc;
		CREATE TABLE legacy_ci (email citext);
		GRANT CONNECT ON DATABASE app_db TO other_granted WITH GRANT OPTION;`)
	require.NoError(t, err)

	// Everything in public with its owner and grants (sorted: their stored order means nothing), the default
	// privileges, the app roles' memberships and the database's owner and grants, of one database.
	state := func(t *testing.T, db *sql.DB) []string {
		t.Helper()
		return queryStrings(t, db, `
			SELECT x FROM (
			  SELECT 'relation ' || relname || ' ' || relowner::regrole || ' ' || (SELECT coalesce(string_agg(a::text, ',' ORDER BY a::text), '') FROM unnest(relacl) a) AS x
			  FROM pg_class WHERE relnamespace = 'public'::regnamespace AND relkind <> 'i'
			  UNION ALL SELECT 'column ' || attrelid::regclass::text || '.' || attname || ' ' || (SELECT string_agg(a::text, ',' ORDER BY a::text) FROM unnest(attacl) a)
			  FROM pg_attribute WHERE attacl IS NOT NULL AND attrelid IN (SELECT oid FROM pg_class WHERE relnamespace = 'public'::regnamespace)
			  UNION ALL SELECT 'type ' || typname || ' ' || typowner::regrole FROM pg_type
			  WHERE typnamespace = 'public'::regnamespace AND typtype IN ('e', 'd')
			  UNION ALL SELECT 'function ' || proname || ' ' || proowner::regrole FROM pg_proc WHERE pronamespace = 'public'::regnamespace
			  UNION ALL SELECT 'schema ' || (SELECT coalesce(string_agg(a::text, ',' ORDER BY a::text), '') FROM unnest(nspacl) a) FROM pg_namespace WHERE nspname = 'public'
			  UNION ALL SELECT 'default ' || defaclobjtype::text || ' ' || (SELECT coalesce(string_agg(a::text, ',' ORDER BY a::text), '') FROM unnest(defaclacl) a) FROM pg_default_acl
			  UNION ALL SELECT 'member ' || roleid::regrole || ' > ' || member::regrole FROM pg_auth_members
			  WHERE member::regrole::text LIKE 'app\_%'
			  UNION ALL SELECT 'database ' || datdba::regrole || ' ' || (SELECT coalesce(string_agg(a::text, ',' ORDER BY a::text), '') FROM unnest(datacl) a) FROM pg_database
			  WHERE datname = current_database()) s ORDER BY x`)
	}
	appRoles := func(t *testing.T) int64 {
		t.Helper()
		return queryInt64(t, r.Super, `SELECT count(*) FROM pg_roles WHERE rolname LIKE 'app%'`)
	}

	badInput := []struct {
		name    string
		env     map[string]string
		wantOut string
	}{
		{name: "no database named (the container's own is another service's)", env: map[string]string{"DB_ROLE_DATABASE": ""}, wantOut: "DB_ROLE_DATABASE is required"},
		{name: "another service's database", env: map[string]string{"DB_ROLE_DATABASE": testhelper.RolesOtherDatabase}, wantOut: "DB_ROLE_DATABASE must be app or start with app_"},
		{name: "a database that only shares the prefix's letters", env: map[string]string{"DB_ROLE_DATABASE": "application"}, wantOut: "DB_ROLE_DATABASE must be app or start with app_"},
		{name: "a connection string for a database", env: map[string]string{"DB_ROLE_DATABASE": "app_db dbname=other_db"}, wantOut: "DB_ROLE_DATABASE must be app or start with app_"},
		{name: "a missing password", env: map[string]string{"DB_SERVICE_PASSWORD": ""}, wantOut: "DB_SERVICE_PASSWORD is required"},
		{name: "a missing prefix", env: map[string]string{"DB_ROLE_PREFIX": ""}, wantOut: "DB_ROLE_PREFIX is required"},
		{name: "a missing superuser name", env: map[string]string{"POSTGRES_USER": ""}, wantOut: "POSTGRES_USER is required"},
		{name: "a prefix that isn't a plain identifier", env: map[string]string{"DB_ROLE_PREFIX": "App-1"}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
		{name: "a prefix with a quote", env: map[string]string{"DB_ROLE_PREFIX": `a"b`}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
		{name: "a prefix with a second line", env: map[string]string{"DB_ROLE_PREFIX": "app\nx"}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
		{name: "a prefix that starts with a digit", env: map[string]string{"DB_ROLE_PREFIX": "1app"}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
		{name: "a prefix over 41 characters", env: map[string]string{"DB_ROLE_PREFIX": strings.Repeat("a", 42)}, wantOut: "DB_ROLE_PREFIX must be lowercase"},
		{name: "a connection limit of 0 (the role locked out)", env: map[string]string{"DB_SERVICE_CONNECTION_LIMIT": "0"}, wantOut: "DB_SERVICE_CONNECTION_LIMIT must be a whole number from 1 to 9999"},
		{name: "no connection limit at all (-1)", env: map[string]string{"DB_MIGRATOR_CONNECTION_LIMIT": "-1"}, wantOut: "DB_MIGRATOR_CONNECTION_LIMIT must be a whole number from 1 to 9999"},
		{name: "a connection limit that isn't a number", env: map[string]string{"DB_READONLY_CONNECTION_LIMIT": "10; DROP"}, wantOut: "DB_READONLY_CONNECTION_LIMIT must be a whole number from 1 to 9999"},
		{name: "a connection limit over 9999", env: map[string]string{"DB_SERVICE_CONNECTION_LIMIT": "10000"}, wantOut: "DB_SERVICE_CONNECTION_LIMIT must be a whole number from 1 to 9999"},
		{name: "a connection limit with a leading zero", env: map[string]string{"DB_SERVICE_CONNECTION_LIMIT": "050"}, wantOut: "DB_SERVICE_CONNECTION_LIMIT must be a whole number from 1 to 9999"},
		{name: "a timeout of 0 (no timeout at all)", env: map[string]string{"DB_SERVICE_STATEMENT_TIMEOUT": "0"}, wantOut: "DB_SERVICE_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a timeout of 0 with a unit", env: map[string]string{"DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT": "0s"}, wantOut: "DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a timeout without a unit", env: map[string]string{"DB_READONLY_STATEMENT_TIMEOUT": "20"}, wantOut: "DB_READONLY_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a timeout with a unit Postgres doesn't know", env: map[string]string{"DB_SERVICE_STATEMENT_TIMEOUT": "20sec"}, wantOut: "DB_SERVICE_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a timeout with a space", env: map[string]string{"DB_SERVICE_STATEMENT_TIMEOUT": "20 s"}, wantOut: "DB_SERVICE_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a negative timeout", env: map[string]string{"DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT": "-1s"}, wantOut: "DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a fractional timeout", env: map[string]string{"DB_SERVICE_STATEMENT_TIMEOUT": "1.5s"}, wantOut: "DB_SERVICE_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a timeout with a leading zero", env: map[string]string{"DB_SERVICE_STATEMENT_TIMEOUT": "020s"}, wantOut: "DB_SERVICE_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a timeout that isn't only a duration", env: map[string]string{"DB_SERVICE_STATEMENT_TIMEOUT": "20s'; DROP TABLE users; --s"}, wantOut: "DB_SERVICE_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a timeout with a second line", env: map[string]string{"DB_SERVICE_STATEMENT_TIMEOUT": "20\ns"}, wantOut: "DB_SERVICE_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a timeout over 24h", env: map[string]string{"DB_READONLY_STATEMENT_TIMEOUT": "1441min"}, wantOut: "DB_READONLY_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
		{name: "a timeout with more than four digits", env: map[string]string{"DB_SERVICE_STATEMENT_TIMEOUT": "10000ms"}, wantOut: "DB_SERVICE_STATEMENT_TIMEOUT must be a whole number from 1 to 9999 and a unit"},
	}
	for _, tc := range badInput {
		t.Run("refused, nothing changed: "+tc.name, func(t *testing.T) {
			before, otherBefore := state(t, r.Super), state(t, other)
			code, out := r.RunRolesScript(t, tc.env)
			require.Equal(t, 1, code, out)
			require.Contains(t, out, tc.wantOut)
			require.Zero(t, appRoles(t))
			require.Equal(t, before, state(t, r.Super))
			require.Equal(t, otherBefore, state(t, other))
		})
	}

	require.NoError(t, r.TryConnect(t, "other_service", "other-pw", testhelper.RolesDatabase), "open to every login before the script")
	rows, otherBefore := rowsFingerprint(t, r.Super), state(t, other)

	code, out := r.RunRolesScript(t, nil)
	require.Equal(t, 0, code, out)
	r.ConnectRoles(t)

	t.Run("no row of the adopted database changes", func(t *testing.T) {
		require.Equal(t, rows, rowsFingerprint(t, r.Super))
	})
	t.Run("everything the superuser owned in the database, an identity column's sequence too, now belongs to the migrator", func(t *testing.T) {
		require.Empty(t, queryStrings(t, r.Super, `
			SELECT x FROM (
			  SELECT relname::text AS x, relowner AS o FROM pg_class c WHERE relnamespace = 'public'::regnamespace
			    AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.deptype = 'e'
			                    AND ((d.classid = 'pg_class'::regclass AND d.objid = c.oid)
			                         OR (d.classid = 'pg_type'::regclass AND d.objid = c.reltype)))
			  UNION ALL SELECT typname::text, typowner FROM pg_type t WHERE typnamespace = 'public'::regnamespace
			    AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.deptype = 'e'
			                    AND d.classid = 'pg_type'::regclass AND d.objid = t.oid)
			  UNION ALL SELECT proname::text, proowner FROM pg_proc p WHERE pronamespace = 'public'::regnamespace
			    AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.deptype = 'e'
			                    AND d.classid = 'pg_proc'::regclass AND d.objid = p.oid)) s
			WHERE o <> $1::regrole`, testhelper.RolesMigrator))
		require.Equal(t, []string{testhelper.RolesMigrator}, queryStrings(t, r.Super,
			`SELECT relowner::regrole::text FROM pg_class WHERE oid = pg_get_serial_sequence('legacy_identity', 'id')::regclass`))
	})
	t.Run("an extension's functions and types stay with the extension's owner and still work for the app", func(t *testing.T) {
		// Every function and type of an extension in public, with its owner.
		members := queryStrings(t, r.Super, `
			SELECT x FROM (
			  SELECT 'function ' || p.oid::regprocedure::text || ' ' || p.proowner::regrole::text AS x FROM pg_proc p
			  JOIN pg_depend d ON d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e'
			  WHERE p.pronamespace = 'public'::regnamespace
			  UNION ALL SELECT 'type ' || t.oid::regtype::text || ' ' || t.typtype::text || ' ' || t.typowner::regrole::text
			  FROM pg_type t
			  JOIN pg_depend d ON d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype = 'e'
			  WHERE t.typnamespace = 'public'::regnamespace) s ORDER BY x`)
		for _, m := range members {
			require.True(t, strings.HasSuffix(m, " test"), "an extension object is no longer the superuser's: %s", m)
		}
		require.Contains(t, members, "type citext b test")
		require.Contains(t, members, "type tablefunc_crosstab_2 c test", "a composite type of an extension")
		require.Contains(t, members, "function normal_rand(integer,double precision,double precision) test")

		_, err := r.Service.Exec(`INSERT INTO legacy_ci (email) VALUES ('Ada@Example.test')`)
		require.NoError(t, err)
		require.Equal(t, int64(1), queryInt64(t, r.Service, `SELECT count(*) FROM legacy_ci WHERE email = 'ada@example.test'`))
		require.Equal(t, int64(3), queryInt64(t, r.Readonly, `SELECT count(*) FROM normal_rand(3, 0, 1)`))
	})
	t.Run("the other service's database is untouched and still its own", func(t *testing.T) {
		require.Equal(t, otherBefore, state(t, other))
		require.NoError(t, r.TryConnect(t, "other_service", "other-pw", testhelper.RolesOtherDatabase))
	})
	t.Run("another service's login can't connect to the database", func(t *testing.T) {
		mustDeny(t, r.TryConnect(t, "other_service", "other-pw", testhelper.RolesDatabase))
	})
	t.Run("a login let in by hand can't connect any more", func(t *testing.T) {
		mustDeny(t, r.TryConnect(t, "other_granted", "other-pw", testhelper.RolesDatabase))
	})
	t.Run("a person's own login in the read-only role connects and reads", func(t *testing.T) {
		_, err := r.Super.Exec(`CREATE ROLE person LOGIN PASSWORD 'person-pw' IN ROLE app_readonly`)
		require.NoError(t, err)
		person := r.Open(t, "person", "person-pw", testhelper.RolesDatabase)
		require.Positive(t, queryInt64(t, person, `SELECT count(*) FROM users`))
		_, err = person.Exec(`DELETE FROM notes`)
		mustDeny(t, err)
	})
	t.Run("the app reads and writes the adopted tables", func(t *testing.T) {
		_, err := r.Service.Exec(`UPDATE users SET name = 'Renamed'`)
		require.NoError(t, err)
		_, err = r.Service.Exec(`INSERT INTO legacy (name) VALUES ('x')`)
		require.NoError(t, err)
		_, err = r.Service.Exec(`SELECT nextval('legacy_counter')`)
		require.NoError(t, err)
		_, err = r.Service.Exec(`INSERT INTO legacy_identity (v) VALUES ('x')`)
		require.NoError(t, err)
		require.Equal(t, int64(1), queryInt64(t, r.Readonly, `SELECT count(*) FROM legacy_identity`))
	})
	t.Run("the migrator alters an adopted table and partition", func(t *testing.T) {
		_, err := r.Migrator.Exec(`ALTER TABLE notes ADD COLUMN migrator_probe int; ALTER TABLE legacy_part_1 ADD CHECK (id > 0);
			ALTER TABLE legacy_identity ALTER COLUMN id RESTART WITH 100`)
		require.NoError(t, err)
	})
	t.Run("a table the migrator creates later is the app's to use at once", func(t *testing.T) {
		_, err := r.Migrator.Exec(`CREATE TABLE later (id bigserial PRIMARY KEY, v text)`)
		require.NoError(t, err)
		_, err = r.Service.Exec(`INSERT INTO later (v) VALUES ('x')`)
		require.NoError(t, err)
		require.Equal(t, int64(1), queryInt64(t, r.Readonly, `SELECT count(*) FROM later`))
		_, err = r.Readonly.Exec(`DELETE FROM later`)
		mustDeny(t, err)
	})

	settled := state(t, r.Super)
	t.Run("running it again changes nothing", func(t *testing.T) {
		code, out := r.RunRolesScript(t, nil)
		require.Equal(t, 0, code, out)
		require.Equal(t, settled, state(t, r.Super))
	})
	_, err = r.Super.Exec(`CREATE ROLE ops; CREATE ROLE "Ops-Team"; GRANT app_migrator TO ops; GRANT ops TO person WITH ADMIN OPTION`)
	require.NoError(t, err)
	byHand := []struct{ name, grant string }{
		{"a privilege on a table, the schema or the version table", `
			GRANT TRUNCATE, MAINTAIN ON legacy TO app_service;
			GRANT CREATE ON SCHEMA public TO app_service, app_readonly;
			GRANT UPDATE ON schema_migrations TO app_service`},
		{"a privilege on a column only, to a role with no grant on its table", `
			GRANT UPDATE (dirty) ON schema_migrations TO app_service, person;
			GRANT UPDATE (name) ON legacy TO person, PUBLIC`},
		{"the database, to another login or as its owner", `
			GRANT ALL ON DATABASE app_db TO other_service;
			ALTER DATABASE app_db OWNER TO app_service`},
		{"a privilege for everybody (PUBLIC)", `
			GRANT CREATE ON SCHEMA public TO PUBLIC;
			GRANT ALL ON ALL TABLES IN SCHEMA public TO PUBLIC;
			GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO PUBLIC`},
		{"a privilege one of the roles passed on to another login", `
			GRANT SELECT ON legacy TO app_readonly WITH GRANT OPTION;
			GRANT USAGE ON SEQUENCE legacy_counter TO app_service WITH GRANT OPTION;
			GRANT CREATE ON SCHEMA public TO app_service WITH GRANT OPTION;
			SET ROLE app_readonly; GRANT SELECT ON legacy TO other_granted; RESET ROLE;
			SET ROLE app_service; GRANT USAGE ON SEQUENCE legacy_counter TO other_granted;
			GRANT CREATE ON SCHEMA public TO other_granted; RESET ROLE`},
		{"the schema's USAGE with a grant option, and what was passed on with it", `
			GRANT USAGE ON SCHEMA public TO app_migrator, app_service, app_readonly WITH GRANT OPTION;
			SET ROLE app_service; GRANT USAGE ON SCHEMA public TO other_granted; RESET ROLE`},
		{"a privilege passed on by a role that isn't the app's, to the app and to PUBLIC", `
			CREATE ROLE grantor;
			GRANT USAGE, CREATE ON SCHEMA public TO grantor WITH GRANT OPTION;
			GRANT ALL ON legacy TO grantor WITH GRANT OPTION;
			GRANT ALL ON SEQUENCE legacy_counter TO grantor WITH GRANT OPTION;
			SET ROLE grantor;
			GRANT CREATE ON SCHEMA public TO app_service, PUBLIC;
			GRANT USAGE ON SCHEMA public TO app_readonly WITH GRANT OPTION;
			GRANT TRUNCATE ON legacy TO app_service; GRANT DELETE ON legacy TO PUBLIC;
			GRANT UPDATE ON SEQUENCE legacy_counter TO app_readonly;
			RESET ROLE`},
		{"a privilege for a person's own login in the read-only role", `
			GRANT CREATE ON SCHEMA public TO person;
			GRANT INSERT ON legacy TO person;
			GRANT USAGE ON SEQUENCE legacy_counter TO person;
			ALTER DEFAULT PRIVILEGES FOR ROLE app_migrator IN SCHEMA public GRANT INSERT ON TABLES TO person;
			ALTER DEFAULT PRIVILEGES FOR ROLE app_migrator GRANT USAGE ON SEQUENCES TO person`},
		{"more on the tables of future migrations", `
			ALTER DEFAULT PRIVILEGES FOR ROLE app_migrator IN SCHEMA public GRANT ALL ON TABLES TO app_service, PUBLIC;
			ALTER DEFAULT PRIVILEGES FOR ROLE app_migrator IN SCHEMA public GRANT ALL ON SEQUENCES TO app_readonly`},
		{"more on the tables of future migrations, in every schema", `
			ALTER DEFAULT PRIVILEGES FOR ROLE app_migrator GRANT INSERT ON TABLES TO app_readonly, PUBLIC;
			ALTER DEFAULT PRIVILEGES FOR ROLE app_migrator GRANT ALL ON SEQUENCES TO app_service`},
		{"membership in the migrator", `GRANT app_migrator TO app_service`},
		{"membership in a superuser, a built-in role or a group", `
			GRANT test, pg_write_all_data, ops, "Ops-Team" TO app_service;
			GRANT pg_read_all_data TO app_readonly`},
		{"membership given by someone other than the superuser", `
			SET ROLE person; GRANT ops TO app_service; RESET ROLE`},
		{"session settings of the roles: off, role-wide, in another database, another setting", `
			ALTER ROLE app_service IN DATABASE app_db SET statement_timeout = 0;
			ALTER ROLE app_readonly IN DATABASE app_db RESET idle_in_transaction_session_timeout;
			ALTER ROLE app_service SET search_path = other, public;
			ALTER ROLE app_migrator IN DATABASE other_db SET statement_timeout = '1s';
			ALTER ROLE app_readonly IN DATABASE app_db SET work_mem = '1GB'`},
		{"attributes and connection limits of the roles", `
			ALTER ROLE app_service SUPERUSER CREATEDB CREATEROLE REPLICATION BYPASSRLS CONNECTION LIMIT -1;
			ALTER ROLE app_migrator SUPERUSER CREATEDB CREATEROLE REPLICATION BYPASSRLS CONNECTION LIMIT 500;
			ALTER ROLE app_readonly SUPERUSER CREATEDB CREATEROLE REPLICATION NOBYPASSRLS CONNECTION LIMIT 0`},
	}
	for _, tc := range byHand {
		t.Run("given by hand, taken back on the next run: "+tc.name, func(t *testing.T) {
			settledAttributes := attributes(t, r)
			_, err := r.Super.Exec(tc.grant)
			require.NoError(t, err)
			require.NotEqual(t, slices.Concat(settled, settledAttributes), slices.Concat(state(t, r.Super), attributes(t, r)))

			code, out := r.RunRolesScript(t, nil)
			require.Equal(t, 0, code, out)
			require.Equal(t, settled, state(t, r.Super))
			require.Equal(t, settledAttributes, attributes(t, r))
			mustDeny(t, r.TryConnect(t, "other_service", "other-pw", testhelper.RolesDatabase))
		})
	}
	t.Run("the roles have no attribute beyond login, BYPASSRLS for the read-only one, the default limits and timeouts", func(t *testing.T) {
		require.Equal(t, []string{
			"app_migrator login=true super=false createdb=false createrole=false replication=false bypassrls=false connlimit=5 settings=app_db:idle_in_transaction_session_timeout=0,statement_timeout=0",
			"app_readonly login=true super=false createdb=false createrole=false replication=false bypassrls=true connlimit=10 settings=app_db:idle_in_transaction_session_timeout=5min,statement_timeout=5min",
			"app_service login=true super=false createdb=false createrole=false replication=false bypassrls=false connlimit=30 settings=app_db:idle_in_transaction_session_timeout=30s,statement_timeout=20s",
		}, attributes(t, r))
	})
	t.Run("connection limits from .env.db take effect on the next run", func(t *testing.T) {
		code, out := r.RunRolesScript(t, map[string]string{
			"DB_MIGRATOR_CONNECTION_LIMIT": "2", "DB_SERVICE_CONNECTION_LIMIT": "120", "DB_READONLY_CONNECTION_LIMIT": "3",
		})
		require.Equal(t, 0, code, out)
		require.Equal(t, []string{"app_migrator 2", "app_readonly 3", "app_service 120"}, queryStrings(t, r.Super,
			`SELECT rolname || ' ' || rolconnlimit FROM pg_roles WHERE rolname LIKE 'app\_%' ORDER BY rolname`))
	})
	t.Run("a new password takes effect on the next run, exactly as written", func(t *testing.T) {
		// Each case rotates from the one before it: the old password stops working, the new one works.
		previous := "readonly-pw"
		passwords := []struct{ name, password string }{
			{name: "a plain one", password: "rotated-pw"},
			{name: "single quotes", password: `it's 'quoted''`},
			{name: "shell expansions", password: `$HOME $(id) ${x:-y} ` + "`id`"},
			{name: "backslashes, one at the end", password: `back\slash \\ \n \'\`},
			{name: "psql variable syntax", password: `:prefix :'prefix' :"prefix" \getenv`},
			{name: "double quotes and SQL", password: `"x"; DROP ROLE app_service; --`},
			{name: "URL and connection string characters", password: `p@ss:w/rd?x=1&y=%20 dbname=other_db`},
		}
		for _, tc := range passwords {
			t.Run(tc.name, func(t *testing.T) {
				code, out := r.RunRolesScript(t, map[string]string{"DB_READONLY_PASSWORD": tc.password})
				require.Equal(t, 0, code, out)
				require.Error(t, r.TryConnect(t, testhelper.RolesReadonly, previous, testhelper.RolesDatabase))
				require.NoError(t, r.TryConnect(t, testhelper.RolesReadonly, tc.password, testhelper.RolesDatabase))
				require.Equal(t, int64(1), queryInt64(t, r.Super, `SELECT count(*) FROM pg_roles WHERE rolname = $1`,
					testhelper.RolesService), "the service role is still there")
				previous = tc.password
			})
		}
	})
	t.Run("no password reaches a server log that records every statement", func(t *testing.T) {
		for _, setting := range []string{"log_statement = 'all'", "log_min_duration_statement = 0", "log_transaction_sample_rate = 1"} {
			_, err := r.Super.Exec(`ALTER SYSTEM SET ` + setting)
			require.NoError(t, err)
		}
		_, err := r.Super.Exec(`SELECT pg_reload_conf()`)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			return queryStrings(t, r.Super, `SELECT current_setting('log_statement')`)[0] == "all"
		}, 10*time.Second, 50*time.Millisecond)
		secrets := map[string]string{
			"DB_MIGRATOR_PASSWORD": "secret-migrator", "DB_SERVICE_PASSWORD": "secret-service", "DB_READONLY_PASSWORD": "secret-readonly",
		}

		code, out := r.RunRolesScript(t, secrets)
		require.Equal(t, 0, code, out)
		// A statement that fails is logged on its own account (log_min_error_statement).
		secrets["PGOPTIONS"] = "-c default_transaction_read_only=on"
		code, failed := r.RunRolesScript(t, secrets)
		require.NotEqual(t, 0, code)
		require.Contains(t, failed, "read-only transaction")

		// The control: this server does log a password sent in a statement.
		_, err = r.Super.Exec(`ALTER ROLE other_service PASSWORD 'secret-control'`)
		require.NoError(t, err)
		var logs string
		require.Eventually(t, func() bool {
			logs = r.Logs(t)
			return strings.Contains(logs, "secret-control")
		}, 10*time.Second, 100*time.Millisecond)
		for _, secret := range []string{"secret-migrator", "secret-service", "secret-readonly"} {
			require.NotContains(t, logs+out+failed, secret)
		}
	})
}

// A role at its connection limit gets no more connections (SQLSTATE 53300);
// the superuser still gets in. The limit counts the role's sessions on the
// whole instance.
func TestRolesScript_ConnectionLimit_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := testhelper.SetupRolesDB(t)
	code, out := r.RunRolesScript(t, map[string]string{"DB_SERVICE_CONNECTION_LIMIT": "2"})
	require.Equal(t, 0, code, out)
	// The setup's own pool as the service role lets go of its connection.
	require.NoError(t, r.Service.Close())
	sessions := func() int64 {
		return queryInt64(t, r.Super, `SELECT count(*) FROM pg_stat_activity WHERE usename = $1`, testhelper.RolesService)
	}
	require.Eventually(t, func() bool { return sessions() == 0 }, 10*time.Second, 50*time.Millisecond)

	pool := r.Open(t, testhelper.RolesService, "service-pw", testhelper.RolesDatabase)
	testCases := []struct {
		name    string
		connect func() error
		wantErr string // a SQLSTATE; "" = connects
	}{
		{name: "the first connection under the limit", connect: func() error { return hold(t, pool) }},
		{name: "the second connection, at the limit", connect: func() error { return hold(t, pool) }},
		{name: "a third connection is refused", connect: func() error {
			return r.TryConnect(t, testhelper.RolesService, "service-pw", testhelper.RolesDatabase)
		}, wantErr: "53300"},
		{name: "a third one to another database counts too", connect: func() error {
			return r.TryConnect(t, testhelper.RolesService, "service-pw", testhelper.RolesOtherDatabase)
		}, wantErr: "53300"},
		{name: "the superuser still connects", connect: func() error {
			return r.TryConnect(t, "test", "test", testhelper.RolesDatabase)
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.connect()
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			requirePGCode(t, err, tc.wantErr)
		})
	}
	require.Equal(t, int64(2), sessions())
}

// hold takes a connection out of pool and keeps it until the test ends.
func hold(t *testing.T, pool *sql.DB) error {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn.PingContext(ctx)
}

// The timeouts the script gives each role in this database (decision 0025,
// amended 2026-12-25): a slow query of the app or of a person is cancelled, a
// transaction left open is ended and lets go of its locks, the migrator is
// never cut short, and a database-wide default changes none of it. The app can
// still raise its own for one transaction.
func TestRolesScript_Timeouts_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := testhelper.SetupRolesDB(t)
	code, out := r.RunRolesScript(t, map[string]string{
		"DB_SERVICE_STATEMENT_TIMEOUT": "1s", "DB_SERVICE_IDLE_IN_TRANSACTION_TIMEOUT": "1s",
		"DB_READONLY_STATEMENT_TIMEOUT": "500ms", "DB_READONLY_IDLE_IN_TRANSACTION_TIMEOUT": "1s",
	})
	require.Equal(t, 0, code, out)
	// A database-wide default that would cut every query at 200 ms: each role's own setting wins over it.
	_, err := r.Super.Exec(`ALTER DATABASE ` + testhelper.RolesDatabase + ` SET statement_timeout = '200ms'`)
	require.NoError(t, err)
	// New sessions: a role's settings are read when it connects.
	service := r.Open(t, testhelper.RolesService, "service-pw", testhelper.RolesDatabase)
	readonly := r.Open(t, testhelper.RolesReadonly, "readonly-pw", testhelper.RolesDatabase)
	migrator := r.Open(t, testhelper.RolesMigrator, "migrator-pw", testhelper.RolesDatabase)
	userID := testhelper.SeedUser(t, r.Super, testhelper.SeedUserParams{})
	show := func(t *testing.T, db *sql.DB) []string {
		t.Helper()
		return queryStrings(t, db, `SELECT current_setting('statement_timeout') || ' ' ||
			current_setting('idle_in_transaction_session_timeout')`)
	}

	testCases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "each role's session has its timeouts from .env.db, the migrator none", run: func(t *testing.T) {
			require.Equal(t, []string{"1s 1s"}, show(t, service))
			require.Equal(t, []string{"500ms 1s"}, show(t, readonly))
			require.Equal(t, []string{"0 0"}, show(t, migrator))
		}},
		{name: "an app query over its statement timeout is cancelled (57014)", run: func(t *testing.T) {
			_, err := service.Exec(`SELECT pg_sleep(2)`)
			requirePGCode(t, err, "57014")
		}},
		{name: "an app query under its own timeout runs, though over the database-wide one", run: func(t *testing.T) {
			_, err := service.Exec(`SELECT pg_sleep(0.3)`)
			require.NoError(t, err)
		}},
		{name: "the app raises its own timeout for one transaction (SET LOCAL), and only for it", run: func(t *testing.T) {
			conn, err := service.Conn(context.Background())
			require.NoError(t, err)
			defer func() { _ = conn.Close() }()
			tx, err := conn.BeginTx(context.Background(), nil)
			require.NoError(t, err)
			_, err = tx.Exec(`SET LOCAL statement_timeout = '3s'`)
			require.NoError(t, err)
			_, err = tx.Exec(`SELECT pg_sleep(1.5)`)
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
			_, err = conn.ExecContext(context.Background(), `SELECT pg_sleep(2)`)
			requirePGCode(t, err, "57014")
		}},
		{name: "a transaction the app leaves idle is ended and lets go of its row lock", run: func(t *testing.T) {
			tx, err := service.Begin()
			require.NoError(t, err)
			_, err = tx.Exec(`SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID)
			require.NoError(t, err)
			lock := func() error {
				_, err := r.Super.Exec(`SELECT 1 FROM users WHERE id = $1 FOR UPDATE NOWAIT`, userID)
				return err
			}
			requirePGCode(t, lock(), "55P03") // held while the transaction lives
			require.Eventually(t, func() bool { return lock() == nil }, 10*time.Second, 100*time.Millisecond)
			_, err = tx.Exec(`SELECT 1`)
			require.Error(t, err, "the ended transaction can't go on")
			_ = tx.Rollback()
		}},
		{name: "a person's query over the read-only timeout is cancelled (57014)", run: func(t *testing.T) {
			_, err := readonly.Exec(`SELECT pg_sleep(2)`)
			requirePGCode(t, err, "57014")
		}},
		{name: "a migration runs past the database-wide timeout", run: func(t *testing.T) {
			_, err := migrator.Exec(`SELECT pg_sleep(0.5)`)
			require.NoError(t, err)
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.run)
	}
}
