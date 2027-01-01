package pgdriver

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/stretchr/testify/require"
)

// TestNoOtherDriver_U: every Go file opens Postgres through this package, never lib/pq's "postgres" driver, which
// stays linked for pq.Array in sqlc's generated code only (decision 0048).
func TestNoOtherDriver_U(t *testing.T) {
	testCases := []struct {
		name  string
		re    *regexp.Regexp
		allow func(path string) bool // a file where the pattern is fine
	}{
		// sql.OpenDB over a test's fake connector is fine; a driver by name or pgx's pool is not.
		{name: "no sql.Open or stdlib.OpenDB outside pgdriver.Open", re: regexp.MustCompile(`\b(sql\.Open|stdlib\.OpenDB)\(`),
			allow: func(path string) bool { return filepath.Base(path) == "pgdriver.go" }},
		{name: "no lib/pq import outside sqlc's generated code (pq.Array)", re: regexp.MustCompile(`"github\.com/lib/pq"`),
			allow: func(path string) bool { return filepath.Base(filepath.Dir(path)) == "sqlc" }},
		{name: "no lib/pq error type", re: regexp.MustCompile(`\bpq\.(Error|ErrorCode|QuoteIdentifier)\b`)},
		{name: "no golang-migrate postgres driver (it opens lib/pq): pgx/v5", re: regexp.MustCompile(`"github\.com/golang-migrate/migrate/v4/database/postgres"`)},
	}
	root := utility.ProjectRoot()
	var files []string
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "pgdriver_unit_test.go") {
			files = append(files, path)
		}
		return nil
	}))
	require.NotEmpty(t, files)
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			for _, f := range files {
				b, err := os.ReadFile(f) // #nosec G304 -- the repo's own files
				require.NoError(t, err)
				if tc.allow != nil && tc.allow(f) {
					continue
				}
				require.False(t, tc.re.Match(b), "%s", f)
			}
		})
	}

	t.Run("Open gives a pool without connecting", func(t *testing.T) {
		db, err := Open("postgres://nobody@127.0.0.1:1/nothing")
		require.NoError(t, err)
		require.NoError(t, db.Close())
	})
}

// TestConfig_U: TLS fails closed like lib/pq's (no plaintext fallback unless the DSN turns TLS off), and a DSN pgx
// can't parse is an error that doesn't quote the password (decision 0048).
func TestConfig_U(t *testing.T) {
	t.Setenv("PGSSLMODE", "") // the DSN alone decides
	testCases := []struct {
		name      string
		dsn       string
		wantTLS   bool // the first attempt uses TLS
		fallbacks int  // how many fallbacks stay (each with TLS when wantTLS)
	}{
		{name: "no sslmode (pgx's prefer): TLS required, no plaintext fallback", dsn: "postgres://u:p@db.example:5432/app",
			wantTLS: true},
		{name: "sslmode=prefer: TLS required, no plaintext fallback", dsn: "postgres://u:p@db.example/app?sslmode=prefer",
			wantTLS: true},
		{name: "sslmode=require: TLS, no fallback", dsn: "postgres://u:p@db.example/app?sslmode=require", wantTLS: true},
		{name: "key=value without sslmode: TLS required too", dsn: "host=db.example user=u password=p dbname=app",
			wantTLS: true},
		{name: "two hosts without sslmode: the second host stays, with TLS", dsn: "postgres://u:p@db1.example,db2.example/app",
			wantTLS: true, fallbacks: 1},
		{name: "sslmode=disable: plaintext as asked", dsn: "postgres://u:p@localhost/app?sslmode=disable"},
		{name: "sslmode=allow: plaintext first as asked, TLS kept as its fallback", dsn: "postgres://u:p@localhost/app?sslmode=allow",
			fallbacks: 1},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config(tc.dsn)
			require.NoError(t, err)
			require.Equal(t, tc.wantTLS, cfg.TLSConfig != nil, "TLS on the first attempt")
			require.Len(t, cfg.Fallbacks, tc.fallbacks)
			for _, f := range cfg.Fallbacks {
				if tc.wantTLS {
					require.NotNil(t, f.TLSConfig, "a fallback to %s without TLS", f.Host)
				}
			}
		})
	}

	t.Run("a DSN pgx can't parse is an error without the password", func(t *testing.T) {
		_, err := Open("postgres://svc:s3cret-pw@db.example:notaport/app")
		require.Error(t, err)
		require.NotContains(t, err.Error(), "s3cret-pw")
	})
}
