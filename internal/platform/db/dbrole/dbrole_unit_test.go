package dbrole

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

// A check that can't run stops the app in every environment: the guard never
// lets an unchecked role through.
func TestGuard_CheckFails_U(t *testing.T) {
	testCases := []struct {
		name        string
		development bool
	}{
		{name: "outside development"},
		{name: "in development", development: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mock.ExpectQuery("SELECT r.rolname").WillReturnError(errors.New("connection reset"))

			err = Guard(context.Background(), db, tc.development)

			require.EqualError(t, err, "check db role: connection reset")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// Each power, and each missing timeout, maps to one problem, in a fixed order.
func TestCheck_Problems_U(t *testing.T) {
	testCases := []struct {
		name  string
		row   []driver.Value
		wantP []string
	}{
		{name: "nothing extra, both timeouts", row: []driver.Value{"svc", false, false, false, 0, true, true}, wantP: nil},
		{name: "every power, no timeout", row: []driver.Value{"root", true, true, true, 3, false, false}, wantP: []string{
			"superuser", "BYPASSRLS", "CREATE on schema public", "owns 3 table(s) in schema public",
			"no statement_timeout", "no idle_in_transaction_session_timeout"}},
		{name: "only owns a table", row: []driver.Value{"own", false, false, false, 1, true, true}, wantP: []string{"owns 1 table(s) in schema public"}},
		{name: "only no statement timeout", row: []driver.Value{"svc", false, false, false, 0, false, true}, wantP: []string{"no statement_timeout"}},
		{name: "only no idle-in-transaction timeout", row: []driver.Value{"svc", false, false, false, 0, true, false}, wantP: []string{"no idle_in_transaction_session_timeout"}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mock.ExpectQuery("SELECT r.rolname").WillReturnRows(
				sqlmock.NewRows([]string{"rolname", "rolsuper", "rolbypassrls", "create", "owned", "statement_timeout", "idle_timeout"}).
					AddRow(tc.row...))

			res, err := Check(context.Background(), db)

			require.NoError(t, err)
			require.Equal(t, tc.row[0], res.Role)
			require.Equal(t, tc.wantP, res.Problems)
		})
	}
}
