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

// Each power maps to one problem, in a fixed order.
func TestCheck_Problems_U(t *testing.T) {
	testCases := []struct {
		name  string
		row   []driver.Value
		wantP []string
	}{
		{name: "nothing extra", row: []driver.Value{"svc", false, false, false, 0}, wantP: nil},
		{name: "every power", row: []driver.Value{"root", true, true, true, 3}, wantP: []string{
			"superuser", "BYPASSRLS", "CREATE on schema public", "owns 3 table(s) in schema public"}},
		{name: "only owns a table", row: []driver.Value{"own", false, false, false, 1}, wantP: []string{"owns 1 table(s) in schema public"}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mock.ExpectQuery("SELECT r.rolname").WillReturnRows(
				sqlmock.NewRows([]string{"rolname", "rolsuper", "rolbypassrls", "create", "owned"}).AddRow(tc.row...))

			res, err := Check(context.Background(), db)

			require.NoError(t, err)
			require.Equal(t, tc.row[0], res.Role)
			require.Equal(t, tc.wantP, res.Problems)
		})
	}
}
