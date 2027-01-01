// Package pgdriver is the service's one way to open Postgres (decision 0048): database/sql through pgx's driver
// (github.com/jackc/pgx/v5/stdlib), so sqlc and the db/tx helper stay as they are.
//
// pgx, not lib/pq: it answers a query whose context was cancelled with context.Canceled at once, honours the
// context while it dials, and pings a pooled connection idle for over a second before handing it out, so one the
// server closed (a restart) is replaced instead of failing a query. A Postgres error is a *pgconn.PgError (its Code
// is the SQLSTATE). Two lib/pq behaviours are kept on purpose (Open): TLS is required unless the DSN turns it off,
// and a timestamptz is read in UTC. lib/pq is still in go.mod for pq.Array only: sqlc's database/sql code wraps array
// parameters in it (an array literal, which pgx takes like any text); its "postgres" driver is never opened
// (TestNoOtherDriver_U).
package pgdriver

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
)

// Open returns a pool that connects on first use. dsn is a URL (postgres://…) or key=value pairs, libpq's syntax, as
// DB_SOURCE has always been written; a DSN pgx can't parse is an error now, its password masked. Two things differ
// from pgx's defaults, both as lib/pq did them:
//
//   - **TLS fails closed.** pgx's default sslmode (none given) and "prefer" try TLS, then fall back to plaintext —
//     a server that drops TLS, or anyone on the path who answers Postgres' unauthenticated SSLRequest with "no",
//     would get the password and every row in clear. Open drops those plaintext fallbacks, so both act as "require"
//     (lib/pq's default; it refused "prefer"). "disable" and "allow" are an explicit choice and stay.
//   - **A timestamptz is read in UTC**, not in the process' local zone: the API's timestamps are UTC (docs/API.md),
//     and a host or developer machine with a TZ would otherwise answer with its own offset.
func Open(dsn string) (*sql.DB, error) {
	cfg, err := config(dsn)
	if err != nil {
		return nil, err
	}
	return stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(scanUTC)), nil
}

// config parses dsn and drops the plaintext fallbacks of a TLS connection (Open).
func config(dsn string) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("pgdriver: %w", err) // pgx masks the password in its parse errors
	}
	requireTLS(&cfg.Config)
	cfg.Tracer = queryTracer{} // a span per query and connection when tracing is on (decision 0049)
	return cfg, nil
}

// requireTLS removes every fallback without TLS when the first attempt uses TLS ("prefer", or no sslmode). The other
// fallbacks stay: further hosts of a multi-host DSN, each still with TLS.
func requireTLS(c *pgconn.Config) {
	if c.TLSConfig == nil {
		return // sslmode=disable or allow: the DSN asked for plaintext
	}
	kept := c.Fallbacks[:0]
	for _, f := range c.Fallbacks {
		if f.TLSConfig != nil {
			kept = append(kept, f)
		}
	}
	c.Fallbacks = kept
}

// scanUTC makes every timestamptz this connection reads a time.Time in UTC.
func scanUTC(_ context.Context, conn *pgx.Conn) error {
	conn.TypeMap().RegisterType(&pgtype.Type{
		Name:  "timestamptz",
		OID:   pgtype.TimestamptzOID,
		Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
	})
	return nil
}
