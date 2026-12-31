package tx

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

// TestTx_Exec_I runs Exec against a real Postgres: what fn writes is
// committed when it returns nil and rolled back, as a whole, when it fails.
func TestTx_Exec_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	identityFactory := func(tx *sql.Tx) *sql.Tx { return tx }
	errBoom := errors.New("boom")

	// insertNote writes one note through the transaction.
	insertNote := func(ctx context.Context, tx *sql.Tx, userID int64, title string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO notes (title, body, created_by) VALUES ($1, '', $2)`, title, userID)
		return err
	}

	testCases := []struct {
		name      string
		fn        func(ctx context.Context, userID int64) func(tx *sql.Tx) error
		wantErr   error
		wantNotes int
	}{
		{
			name: "fn succeeds: both writes are committed",
			fn: func(ctx context.Context, userID int64) func(tx *sql.Tx) error {
				return func(tx *sql.Tx) error {
					if err := insertNote(ctx, tx, userID, "one"); err != nil {
						return err
					}
					return insertNote(ctx, tx, userID, "two")
				}
			},
			wantNotes: 2,
		},
		{
			name: "fn fails after a write: the write is rolled back",
			fn: func(ctx context.Context, userID int64) func(tx *sql.Tx) error {
				return func(tx *sql.Tx) error {
					if err := insertNote(ctx, tx, userID, "one"); err != nil {
						return err
					}
					return errBoom
				}
			},
			wantErr:   errBoom,
			wantNotes: 0,
		},
		{
			name: "a failing statement (FK violation) rolls back the earlier write",
			fn: func(ctx context.Context, userID int64) func(tx *sql.Tx) error {
				return func(tx *sql.Tx) error {
					if err := insertNote(ctx, tx, userID, "one"); err != nil {
						return err
					}
					return insertNote(ctx, tx, userID+1000, "orphan")
				}
			},
			wantNotes: 0,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			ctx := context.Background()
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})

			err := Exec(ctx, testDB, identityFactory, tc.fn(ctx, userID))
			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
			case tc.wantNotes == 0:
				require.Error(t, err)
			default:
				require.NoError(t, err)
			}

			var count int
			require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM notes`).Scan(&count))
			require.Equal(t, tc.wantNotes, count)
		})
	}
}

// TestTx_Exec_Panic_I: a panic inside fn rolls the transaction back and gives
// its connection back to the pool before the panic goes on. database/sql ends a
// transaction by itself only when its ctx is cancelled, and a panic cancels
// neither ctx a transaction runs on here: a request's *gin.Context (it falls
// back to the request's ctx, live until the client hangs up — decision 0046)
// and a background job's (requestid.Detach, never cancelled).
// Without the rollback every such panic would keep one connection out of the
// pool for good, and the write's locks held.
func TestTx_Exec_Panic_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	identityFactory := func(tx *sql.Tx) *sql.Tx { return tx }

	testCases := []struct {
		name      string
		ctx       func(t *testing.T) context.Context
		panicWith any
	}{
		{
			name: "a background job's ctx: after a panic past a write the write is rolled back, the panic goes on, the connection is free again",
			ctx: func(*testing.T) context.Context {
				return requestid.Detach(requestid.With(context.Background(), "req-1"))
			},
			panicWith: "boom",
		},
		{
			name: "a request's *gin.Context (its request's ctx cancellable, as on a live server): after a panic past a write the write is rolled back, the panic goes on, the connection is free again",
			ctx: func(t *testing.T) context.Context {
				reqCtx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				c, engine := gin.CreateTestContext(httptest.NewRecorder())
				engine.ContextWithFallback = true // as server.NewRouter sets it
				c.Request = httptest.NewRequest(http.MethodPost, "/api/notes", nil).WithContext(reqCtx)
				require.NotNil(t, c.Request.Context().Done(), "the request's own ctx can be cancelled")
				return c
			},
			panicWith: "boom",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})

			inUse := testDB.Stats().InUse
			ctx := tc.ctx(t)
			require.NoError(t, ctx.Err(), "this ctx is live through the panic, so database/sql won't end the transaction")
			var pid int
			require.PanicsWithValue(t, tc.panicWith, func() {
				_ = Exec(ctx, testDB, identityFactory, func(tx *sql.Tx) error {
					if _, err := tx.ExecContext(ctx, `INSERT INTO notes (title, body, created_by) VALUES ('one', '', $1)`, userID); err != nil {
						return err
					}
					if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
						return err
					}
					panic(tc.panicWith)
				})
			})

			require.Equal(t, inUse, testDB.Stats().InUse, "the panicking transaction's connection is still out of the pool")
			// The server side: the transaction's session is idle again, closed
			// by the pool, or the very connection this check runs on (back in
			// the pool and reused) — never left "idle in transaction" holding
			// the write and its locks.
			readCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var state string
			require.NoError(t, testDB.QueryRowContext(readCtx,
				`SELECT CASE WHEN $1::int = pg_backend_pid() THEN 'reused'
				             ELSE coalesce((SELECT state FROM pg_stat_activity WHERE pid = $1::int), 'closed') END`,
				pid).Scan(&state))
			require.Contains(t, []string{"idle", "closed", "reused"}, state)
			var count int
			require.NoError(t, testDB.QueryRowContext(readCtx, `SELECT count(*) FROM notes`).Scan(&count))
			require.Zero(t, count)
		})
	}
}
