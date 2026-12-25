package dbrole

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"

	"github.com/stretchr/testify/require"
)

// The startup guard against real roles: only the service role passes outside
// development (the script gave it its timeouts); in development every role
// starts, with a warning for the others.
func TestGuard_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := testhelper.SetupRolesDB(t)

	// Logins that don't inherit a stronger role's rights but can SET ROLE to it:
	// one statement away from its powers.
	_, err := r.Super.Exec(`CREATE ROLE schema_creator; GRANT CREATE ON SCHEMA public TO schema_creator`)
	require.NoError(t, err)
	memberOf := func(role string) func() *sql.DB {
		login := "member_of_" + role
		_, err := r.Super.Exec(fmt.Sprintf(`CREATE ROLE %[1]s LOGIN PASSWORD 'member-pw';
			GRANT CONNECT ON DATABASE app_db TO %[1]s;
			GRANT %[2]s TO %[1]s WITH INHERIT FALSE, SET TRUE;`, login, role))
		require.NoError(t, err)
		db := r.Open(t, login, "member-pw", testhelper.RolesDatabase)
		return func() *sql.DB { return db }
	}
	tables := queryInt64(t, r.Super, `SELECT count(*) FROM pg_tables WHERE schemaname = 'public'`)
	ownsAll := fmt.Sprintf("owns %d table(s) in schema public", tables)
	noTimeouts := []string{"no statement_timeout", "no idle_in_transaction_session_timeout"}
	with := func(problems ...string) []string { return append(problems, noTimeouts...) }
	// A login the script didn't set up: no power, but none of the timeouts either.
	_, err = r.Super.Exec(`CREATE ROLE plain_login LOGIN PASSWORD 'plain-pw'; GRANT CONNECT ON DATABASE app_db TO plain_login`)
	require.NoError(t, err)
	plain := r.Open(t, "plain_login", "plain-pw", testhelper.RolesDatabase)
	// The service role with one timeout turned off by its connection string (a DB_SOURCE with options): the guard
	// reads the session's value, not the role's setting.
	serviceWith := func(options string) func() *sql.DB {
		db := r.OpenWithOptions(t, testhelper.RolesService, "service-pw", testhelper.RolesDatabase, options)
		return func() *sql.DB { return db }
	}

	testCases := []struct {
		name         string
		db           func() *sql.DB
		development  bool
		wantProblems []string
		wantErr      []string // substrings of the error; nil = starts
		wantWarn     bool
	}{
		{name: "the service role starts outside development", db: func() *sql.DB { return r.Service }},
		{name: "the service role starts in development, no warning", db: func() *sql.DB { return r.Service }, development: true},
		{
			name: "the superuser is refused outside development", db: func() *sql.DB { return r.Super },
			wantProblems: with("superuser", "BYPASSRLS", "CREATE on schema public", ownsAll),
			wantErr:      []string{`db role "test"`, "superuser", ownsAll, "no statement_timeout", "<prefix>_service", "make db_roles"},
		},
		{
			name: "the superuser starts in development with a warning", db: func() *sql.DB { return r.Super }, development: true,
			wantProblems: with("superuser", "BYPASSRLS", "CREATE on schema public", ownsAll),
			wantWarn:     true,
		},
		{
			name: "the migrator (owner, no timeouts) is refused", db: func() *sql.DB { return r.Migrator },
			wantProblems: with("CREATE on schema public", ownsAll),
			wantErr:      []string{`db role "app_migrator"`, ownsAll},
		},
		{
			name: "a member of the migrator that can only SET ROLE to it is refused", db: memberOf("app_migrator"),
			wantProblems: with("CREATE on schema public", ownsAll),
			wantErr:      []string{`db role "member_of_app_migrator"`, ownsAll},
		},
		{
			name: "a member of a superuser that can only SET ROLE to it is refused", db: memberOf("test"),
			wantProblems: with("superuser", "BYPASSRLS", "CREATE on schema public"),
			wantErr:      []string{`db role "member_of_test"`, "superuser"},
		},
		{
			name: "a member of the read-only role is refused (it can bypass RLS)", db: memberOf("app_readonly"),
			wantProblems: with("BYPASSRLS"),
			wantErr:      []string{`db role "member_of_app_readonly"`, "BYPASSRLS"},
		},
		{
			name: "a member of a role with CREATE on public that can only SET ROLE to it is refused", db: memberOf("schema_creator"),
			wantProblems: with("CREATE on schema public"),
			wantErr:      []string{`db role "member_of_schema_creator"`, "CREATE on schema public"},
		},
		{
			name: "the service role with statement_timeout off in its connection string is refused",
			db:   serviceWith("-c statement_timeout=0"), wantProblems: []string{"no statement_timeout"},
			wantErr: []string{`db role "app_service"`, "no statement_timeout"},
		},
		{
			name: "the service role with the idle-in-transaction timeout off in its connection string is refused",
			db:   serviceWith("-c idle_in_transaction_session_timeout=0"), wantProblems: []string{"no idle_in_transaction_session_timeout"},
			wantErr: []string{`db role "app_service"`, "no idle_in_transaction_session_timeout"},
		},
		{
			name: "a login without the script's timeouts is refused", db: func() *sql.DB { return plain },
			wantProblems: noTimeouts,
			wantErr:      []string{`db role "plain_login"`, "no statement_timeout; no idle_in_transaction_session_timeout"},
		},
		{
			name: "a login without the script's timeouts starts in development with a warning", db: func() *sql.DB { return plain },
			development: true, wantProblems: noTimeouts, wantWarn: true,
		},
		{
			name: "the read-only role is refused (it bypasses RLS)", db: func() *sql.DB { return r.Readonly },
			wantProblems: []string{"BYPASSRLS"},
			wantErr:      []string{`db role "app_readonly"`, "BYPASSRLS"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Check(context.Background(), tc.db())
			require.NoError(t, err)
			require.Equal(t, tc.wantProblems, res.Problems)

			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			err = Guard(context.Background(), tc.db(), tc.development)
			if tc.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				for _, s := range tc.wantErr {
					require.Contains(t, err.Error(), s)
				}
			}
			if tc.wantWarn {
				require.Contains(t, buf.String(), `"level":"WARN"`)
				require.Contains(t, buf.String(), "db role is not set up the way the app needs")
			} else {
				require.Empty(t, buf.String())
			}
		})
	}
}
