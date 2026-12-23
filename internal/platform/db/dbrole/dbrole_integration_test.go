package dbrole

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

// The startup guard against real roles: only the service role passes outside
// development; in development every role starts, with a warning for the others.
func TestGuard_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := testhelper.SetupRolesDB(t)

	// A role that doesn't inherit the migrator's rights but can SET ROLE to it:
	// one statement away from owning the tables.
	_, err := r.Super.Exec(`CREATE ROLE app_member LOGIN PASSWORD 'member-pw';
		GRANT app_migrator TO app_member WITH INHERIT FALSE, SET TRUE;`)
	require.NoError(t, err)
	member := r.Open(t, "app_member", "member-pw")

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
			wantProblems: []string{"superuser", "BYPASSRLS", "CREATE on schema public", "owns 9 table(s) in schema public"},
			wantErr:      []string{`db role "test"`, "superuser", "owns 9 table(s)", "<prefix>_service"},
		},
		{
			name: "the superuser starts in development with a warning", db: func() *sql.DB { return r.Super }, development: true,
			wantProblems: []string{"superuser", "BYPASSRLS", "CREATE on schema public", "owns 9 table(s) in schema public"},
			wantWarn:     true,
		},
		{
			name: "the migrator (owner) is refused", db: func() *sql.DB { return r.Migrator },
			wantProblems: []string{"CREATE on schema public", "owns 9 table(s) in schema public"},
			wantErr:      []string{`db role "app_migrator"`, "owns 9 table(s)"},
		},
		{
			name: "a member of the migrator that can only SET ROLE to it is refused", db: func() *sql.DB { return member },
			wantProblems: []string{"owns 9 table(s) in schema public"},
			wantErr:      []string{`db role "app_member"`, "owns 9 table(s)"},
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
				require.Contains(t, buf.String(), "db role has more power than the app needs")
			} else {
				require.Empty(t, buf.String())
			}
		})
	}
}
