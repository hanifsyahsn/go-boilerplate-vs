package tx

import (
	"context"
	"database/sql"
	"errors"
	"runtime"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestTx_Executor_U(t *testing.T) {
	errFn := errors.New("something went wrong")
	errRollback := errors.New("rollback failed")

	// identity factory: Q = *sql.Tx, so the "queries" object IS the tx itself.
	// Keeps this test self-contained without depending on any generated sqlc package.
	identityFactory := func(tx *sql.Tx) *sql.Tx {
		return tx
	}

	testCases := []struct {
		name           string
		callSetup      func(t *testing.T, ctx context.Context, db DBExecutor) error
		mockSetup      func(sqlmock.Sqlmock)
		expectedResult func(t *testing.T, err error)
	}{
		{
			name: "success - execute transaction",
			callSetup: func(t *testing.T, ctx context.Context, db DBExecutor) error {
				return Exec(
					ctx,
					db,
					identityFactory,
					func(tx *sql.Tx) error {
						return nil
					},
				)
			},
			mockSetup: func(sqlMock sqlmock.Sqlmock) {
				sqlMock.ExpectBegin()
				sqlMock.ExpectCommit()
			},
			expectedResult: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
		},
		{
			name: "failed - db.BeginTx() fails",
			callSetup: func(t *testing.T, ctx context.Context, db DBExecutor) error {
				return Exec(
					ctx,
					db,
					identityFactory,
					func(tx *sql.Tx) error {
						return nil
					},
				)
			},
			mockSetup: func(sqlMock sqlmock.Sqlmock) {
				sqlMock.ExpectBegin().WillReturnError(sql.ErrConnDone)
			},
			expectedResult: func(t *testing.T, err error) {
				require.ErrorContains(t, err, "connection is already closed")
			},
		},
		{
			name: "failed - fn(tx) failed, rollback succeeds",
			callSetup: func(t *testing.T, ctx context.Context, db DBExecutor) error {
				return Exec(
					ctx,
					db,
					identityFactory,
					func(tx *sql.Tx) error {
						return errors.New("something went wrong")
					},
				)
			},
			mockSetup: func(sqlMock sqlmock.Sqlmock) {
				sqlMock.ExpectBegin()
				sqlMock.ExpectRollback()
			},
			expectedResult: func(t *testing.T, err error) {
				require.EqualError(t, err, "something went wrong")
			},
		},
		{
			name: "fn and rollback both fail: the error still wraps both, so errors.Is finds the fn error",
			callSetup: func(t *testing.T, ctx context.Context, db DBExecutor) error {
				return Exec(
					ctx,
					db,
					identityFactory,
					func(tx *sql.Tx) error {
						return errFn
					},
				)
			},
			mockSetup: func(sqlMock sqlmock.Sqlmock) {
				sqlMock.ExpectBegin()
				sqlMock.ExpectRollback().WillReturnError(errRollback)
			},
			expectedResult: func(t *testing.T, err error) {
				require.EqualError(t, err, "tx err: something went wrong, rb err: rollback failed")
				require.ErrorIs(t, err, errFn)
				require.ErrorIs(t, err, errRollback)
			},
		},
		{
			name: "fn panics and the rollback fails too: the panic still goes on with its own value",
			callSetup: func(t *testing.T, ctx context.Context, db DBExecutor) error {
				require.PanicsWithValue(t, "boom", func() {
					_ = Exec(ctx, db, identityFactory, func(tx *sql.Tx) error { panic("boom") })
				})
				return nil
			},
			mockSetup: func(sqlMock sqlmock.Sqlmock) {
				sqlMock.ExpectBegin()
				sqlMock.ExpectRollback().WillReturnError(errRollback)
			},
			expectedResult: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
		},
		{
			name: "the queries factory panics: the transaction is rolled back and fn never runs",
			callSetup: func(t *testing.T, ctx context.Context, db DBExecutor) error {
				ran := false
				require.PanicsWithValue(t, "factory", func() {
					_ = Exec(ctx, db, func(*sql.Tx) *sql.Tx { panic("factory") }, func(tx *sql.Tx) error {
						ran = true
						return nil
					})
				})
				require.False(t, ran)
				return nil
			},
			mockSetup: func(sqlMock sqlmock.Sqlmock) {
				sqlMock.ExpectBegin()
				sqlMock.ExpectRollback()
			},
			expectedResult: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
		},
		{
			name: "fn ends its goroutine (runtime.Goexit, as t.FailNow does): the transaction is rolled back",
			callSetup: func(t *testing.T, ctx context.Context, db DBExecutor) error {
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = Exec(ctx, db, identityFactory, func(tx *sql.Tx) error {
						runtime.Goexit()
						return nil
					})
				}()
				<-done
				return nil
			},
			mockSetup: func(sqlMock sqlmock.Sqlmock) {
				sqlMock.ExpectBegin()
				sqlMock.ExpectRollback()
			},
			expectedResult: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
		},
		{
			name: "fn panics: the transaction is rolled back, then the panic goes on",
			callSetup: func(t *testing.T, ctx context.Context, db DBExecutor) error {
				require.PanicsWithValue(t, "boom", func() {
					_ = Exec(ctx, db, identityFactory, func(tx *sql.Tx) error { panic("boom") })
				})
				return nil
			},
			mockSetup: func(sqlMock sqlmock.Sqlmock) {
				sqlMock.ExpectBegin()
				sqlMock.ExpectRollback()
			},
			expectedResult: func(t *testing.T, err error) {
				require.NoError(t, err)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			db, sqlMock, err := sqlmock.New()
			require.NoError(t, err)

			ctx := context.Background()

			tc.mockSetup(sqlMock)

			err = tc.callSetup(t, ctx, db)
			tc.expectedResult(t, err)
			require.NoError(t, sqlMock.ExpectationsWereMet())
		})
	}
}
