package pgdriver_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

// TestPgx_I: what decision 0048 counts on from the driver, on a real Postgres (testhelper opens it through
// pgdriver).
func TestPgx_I(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := testhelper.SetupEmptyDB(t)
	ctx := context.Background()
	db.SetMaxIdleConns(10)

	testCases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "after Postgres ended every pooled connection (a restart), a query on one idle over a second still succeeds", run: func(t *testing.T) {
			conns := make([]*sql.Conn, 0, 8)
			for range 8 {
				c, err := db.Conn(ctx)
				require.NoError(t, err)
				require.NoError(t, c.PingContext(ctx))
				conns = append(conns, c)
			}
			killer, err := db.Conn(ctx)
			require.NoError(t, err)
			for _, c := range conns {
				require.NoError(t, c.Close()) // back to the pool, idle
			}
			var ended int
			require.NoError(t, killer.QueryRowContext(ctx, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
				WHERE datname = current_database() AND pid <> pg_backend_pid() AND backend_type = 'client backend'`).Scan(&ended))
			require.Equal(t, 8, ended)
			_ = killer.Raw(func(any) error { return driver.ErrBadConn }) // dropped, not returned: only dead ones stay idle
			_ = killer.Close()
			time.Sleep(1100 * time.Millisecond) // the backends exit; idle over a second, pgx pings before reuse
			require.Equal(t, 8, db.Stats().Idle)
			for i := range 10 {
				_, err := db.ExecContext(ctx, "SELECT 1")
				require.NoError(t, err, "query %d after the connections ended", i)
			}
		}},
		{name: "a query whose context is cancelled ends at once with context.Canceled, and the pool goes on", run: func(t *testing.T) {
			cctx, cancel := context.WithCancel(ctx)
			time.AfterFunc(200*time.Millisecond, cancel)
			start := time.Now()
			_, err := db.ExecContext(cctx, "SELECT pg_sleep(10)")
			require.ErrorIs(t, err, context.Canceled)
			require.Less(t, time.Since(start), 3*time.Second)
			_, err = db.ExecContext(ctx, "SELECT 1")
			require.NoError(t, err)
		}},
		{name: "a timestamptz reads as UTC even when the process' local zone isn't (the API's timestamps are UTC)", run: func(t *testing.T) {
			prev := time.Local
			time.Local = time.FixedZone("WIB", 7*60*60)
			defer func() { time.Local = prev }()
			var at time.Time
			var null sql.NullTime
			require.NoError(t, db.QueryRowContext(ctx, `SELECT '2026-10-09 10:12:59.318351+00'::timestamptz, now()`).Scan(&at, &null))
			require.Equal(t, time.UTC, at.Location())
			require.Equal(t, time.UTC, null.Time.Location())
			b, err := at.MarshalJSON()
			require.NoError(t, err)
			require.Equal(t, `"2026-10-09T10:12:59.318351Z"`, string(b))
		}},
		{name: "with tracing on, a query through database/sql is a child span of the caller's, named after sqlc's query", run: func(t *testing.T) {
			rec := tracetest.NewSpanRecorder()
			otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
			defer otel.SetTracerProvider(noop.NewTracerProvider())
			parentCtx, parent := otel.Tracer("test").Start(ctx, "request")
			var one int
			require.NoError(t, db.QueryRowContext(parentCtx, "-- name: PickOne :one\nSELECT $1::int", 1).Scan(&one))
			parent.End()
			var child sdktrace.ReadOnlySpan
			for _, s := range rec.Ended() {
				if s.Name() == "PickOne" {
					child = s
				}
			}
			require.NotNil(t, child, "a span named after the query")
			require.Equal(t, parent.SpanContext().TraceID(), child.SpanContext().TraceID())
			require.Equal(t, parent.SpanContext().SpanID(), child.Parent().SpanID())
		}},
		{name: "a Postgres error is a *pgconn.PgError with its SQLSTATE", run: func(t *testing.T) {
			_, err := db.ExecContext(ctx, "SELECT 1/0")
			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr)
			require.Equal(t, "22012", pgErr.Code)
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.run)
	}
}
