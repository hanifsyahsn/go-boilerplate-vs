package migration_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

// TestMigrations_RoundTrip_I runs every migration of this folder on an empty
// database, one step at a time: each down file must take the schema back to
// exactly what it was before its up file (a rollback that leaves a column, an
// index or a function behind, or drops one it didn't make, fails here), and
// each up file must run again after its down file and build the same schema
// as the first time. The schema is compared as a catalog snapshot (catalog).
// It needs no change for a new migration: it reads the folder.
func TestMigrations_RoundTrip_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := testhelper.SetupEmptyDB(t)
	m := newMigrate(t, db)
	names := migrationNames(t)
	require.NotEmpty(t, names)
	empty := catalog(t, db)

	testCases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "each down file takes the schema back to exactly what it was before its up file, and the up file then builds the same schema again", run: func(t *testing.T) {
			requireRan(t, m.Down(), "start from an empty database")
			for _, name := range names {
				ok := t.Run(name, func(t *testing.T) {
					before := catalog(t, db)
					require.NoError(t, m.Steps(1), "up")
					after := catalog(t, db)
					require.NoError(t, m.Steps(-1), "down")
					require.Equal(t, before, catalog(t, db), "the down file left the schema different from before the up file")
					require.NoError(t, m.Steps(1), "up again")
					require.Equal(t, after, catalog(t, db), "the up file, run again after its down file, built a different schema")
				})
				if !ok {
					return // the database is dirty now: the later steps would only repeat the error
				}
			}
			version, dirty, err := m.Version()
			require.NoError(t, err)
			require.False(t, dirty)
			require.Equal(t, migrationVersion(t, names[len(names)-1]), version)
		}},
		{name: "the down files from the top take the database back to an empty schema, and the up files build the same schema again", run: func(t *testing.T) {
			requireRan(t, m.Up(), "up to the top")
			top := catalog(t, db)
			require.NoError(t, m.Down())
			require.Equal(t, empty, catalog(t, db), "the down files left something behind")
			_, _, err := m.Version()
			require.ErrorIs(t, err, migrate.ErrNilVersion, "no version left")
			require.NoError(t, m.Up())
			require.Equal(t, top, catalog(t, db), "the up files built a different schema the second time")
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.run)
	}
}

// requireRan accepts a migrate run that did something or had nothing to do.
func requireRan(t *testing.T, err error, msg string) {
	t.Helper()
	if !errors.Is(err, migrate.ErrNoChange) {
		require.NoError(t, err, msg)
	}
}

// newMigrate is a migrate instance over db and this folder. It is never
// closed: closing it closes db, which SetupEmptyDB's cleanup does.
func newMigrate(t *testing.T, db *sql.DB) *migrate.Migrate {
	t.Helper()
	dir, err := filepath.Abs(".")
	require.NoError(t, err)
	driver, err := pgxmigrate.WithInstance(db, &pgxmigrate.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithDatabaseInstance("file://"+filepath.ToSlash(dir), "pgx5", driver)
	require.NoError(t, err)
	return m
}

// migrationNames lists the migrations of this folder in migrate's order (by
// version number, not by name: an unpadded 10_ comes after 2_), by the name of
// their up file without ".up.sql".
func migrationNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".up.sql"); ok {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool { return migrationVersion(t, names[i]) < migrationVersion(t, names[j]) })
	return names
}

// migrationVersion is the version number a migration's name starts with.
func migrationVersion(t *testing.T, name string) uint {
	t.Helper()
	number, _, _ := strings.Cut(name, "_")
	v, err := strconv.ParseUint(number, 10, 64)
	require.NoError(t, err, "migration %q", name)
	return uint(v)
}

// catalog is the schema as sorted lines: schemas, extensions, relations (row
// level security, persistence, replica identity, storage parameters), columns
// (type, nullability, default, identity, generated, collation, comment), table
// comments, constraints, indexes, triggers, functions, sequences and what owns
// them, views, policies, enum and domain types (with their NOT NULL and
// default). golang-migrate's own schema_migrations table is left out.
//
// Columns are compared by name, not by position: Postgres can only add a
// column at the end, so a migration that drops a column and a down file that
// adds it back leave the same columns in another order — the same schema for
// every query that names its columns (sqlc expands * when it generates).
func catalog(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(catalogQuery)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var lines []string
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		lines = append(lines, line)
	}
	require.NoError(t, rows.Err())
	sort.Strings(lines)
	return lines
}

const catalogQuery = `
WITH rels AS (
    SELECT c.oid, c.relname, c.relkind, c.relrowsecurity, c.relforcerowsecurity, c.relpersistence, c.relreplident,
           c.reloptions
    FROM pg_class c
    JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = 'public' AND c.relname NOT IN ('schema_migrations', 'schema_migrations_pkey')
)
SELECT 'schema ' || nspname
FROM pg_namespace
WHERE nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema'
UNION ALL
SELECT 'extension ' || extname || ' ' || extversion
FROM pg_extension
UNION ALL
SELECT 'relation ' || relname || ' kind=' || relkind::text || ' rls=' || relrowsecurity || ' force_rls=' || relforcerowsecurity
           || ' persistence=' || relpersistence::text || ' replica_identity=' || relreplident::text
           || coalesce(' options=' || array_to_string(reloptions, ','), '')
FROM rels
WHERE relkind <> 'i'
UNION ALL
SELECT 'column ' || r.relname || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
           || CASE WHEN a.attnotnull THEN ' not null' ELSE '' END
           || coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
           || CASE WHEN a.attidentity <> '' THEN ' identity=' || a.attidentity::text ELSE '' END
           || CASE WHEN a.attgenerated <> '' THEN ' generated=' || a.attgenerated::text ELSE '' END
           || coalesce(' collate ' || NULLIF(a.attcollation, ty.typcollation)::regcollation::text, '')
           || coalesce(' comment ' || col_description(a.attrelid, a.attnum), '')
FROM rels r
JOIN pg_attribute a ON a.attrelid = r.oid AND a.attnum > 0 AND NOT a.attisdropped
JOIN pg_type ty ON ty.oid = a.atttypid
LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE r.relkind IN ('r', 'p', 'v', 'm', 'f', 'c')
UNION ALL
SELECT 'comment ' || relname || ' ' || obj_description(oid, 'pg_class')
FROM rels
WHERE obj_description(oid, 'pg_class') IS NOT NULL
UNION ALL
SELECT 'constraint ' || r.relname || ' ' || co.conname || ' ' || pg_get_constraintdef(co.oid)
FROM pg_constraint co
JOIN rels r ON r.oid = co.conrelid
UNION ALL
SELECT 'index ' || pg_get_indexdef(i.indexrelid)
FROM pg_index i
JOIN rels r ON r.oid = i.indrelid
UNION ALL
SELECT 'trigger ' || pg_get_triggerdef(tg.oid) || ' enabled=' || tg.tgenabled::text
FROM pg_trigger tg
JOIN rels r ON r.oid = tg.tgrelid
WHERE NOT tg.tgisinternal
UNION ALL
SELECT 'function ' || pg_get_functiondef(p.oid)
FROM pg_proc p
JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname = 'public' AND p.prokind IN ('f', 'p')
UNION ALL
SELECT 'sequence ' || sequencename || ' ' || data_type || ' start=' || start_value || ' increment=' || increment_by
           || ' min=' || min_value || ' max=' || max_value || ' cycle=' || cycle
FROM pg_sequences
WHERE schemaname = 'public'
UNION ALL
SELECT 'sequence ' || s.relname || ' owned by ' || tbl.relname || '.' || att.attname
FROM pg_depend dep
JOIN pg_class s ON s.oid = dep.objid AND s.relkind = 'S'
JOIN pg_namespace n ON n.oid = s.relnamespace AND n.nspname = 'public'
JOIN pg_class tbl ON tbl.oid = dep.refobjid
JOIN pg_attribute att ON att.attrelid = dep.refobjid AND att.attnum = dep.refobjsubid
WHERE dep.classid = 'pg_class'::regclass AND dep.refclassid = 'pg_class'::regclass AND dep.deptype IN ('a', 'i')
UNION ALL
SELECT 'view ' || relname || ' ' || pg_get_viewdef(oid)
FROM rels
WHERE relkind IN ('v', 'm')
UNION ALL
SELECT 'policy ' || tablename || ' ' || policyname || ' ' || permissive || ' ' || array_to_string(roles, ',') || ' ' || cmd
           || ' using ' || coalesce(qual, '') || ' check ' || coalesce(with_check, '')
FROM pg_policies
WHERE schemaname = 'public'
UNION ALL
SELECT 'type ' || ty.typname || ' ' || ty.typtype::text
           || coalesce(' labels ' || (SELECT string_agg(e.enumlabel, ',' ORDER BY e.enumsortorder)
                                      FROM pg_enum e WHERE e.enumtypid = ty.oid), '')
           || CASE WHEN ty.typtype = 'd' THEN ' base ' || format_type(ty.typbasetype, ty.typtypmod)
                       || CASE WHEN ty.typnotnull THEN ' not null' ELSE '' END
                       || coalesce(' default ' || ty.typdefault, '') ELSE '' END
FROM pg_type ty
JOIN pg_namespace n ON n.oid = ty.typnamespace
WHERE n.nspname = 'public' AND ty.typtype IN ('e', 'd')
UNION ALL
SELECT 'domain constraint ' || ty.typname || ' ' || co.conname || ' ' || pg_get_constraintdef(co.oid)
FROM pg_constraint co
JOIN pg_type ty ON ty.oid = co.contypid
JOIN pg_namespace n ON n.oid = ty.typnamespace
WHERE n.nspname = 'public'
`
