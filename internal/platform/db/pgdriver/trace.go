package pgdriver

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/tracing"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// maxQueryText caps the SQL kept on a span, in runes.
const maxQueryText = 2048

var postgresSystem = attribute.String("db.system.name", "postgresql")

// queryTracer makes a client span per query and per new connection (decision 0049), under the caller's span (the
// request's, through database/sql's ctx). A span keeps the SQL text — sqlc's, with $n placeholders — and never its
// arguments; a failure keeps its SQLSTATE, never the message or detail (Postgres' detail quotes values: "Key
// (email)=(…) already exists"). With tracing off the spans are no-ops.
type queryTracer struct{}

var (
	_ pgx.QueryTracer   = queryTracer{}
	_ pgx.ConnectTracer = queryTracer{}
)

// TraceQueryStart opens the query's span, named after the sqlc query ("GetNoteByID") or the statement's first word.
func (queryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx, _ = tracing.Tracer().Start(ctx, queryName(data.SQL), trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(postgresSystem, attribute.String("db.query.text", truncate(data.SQL, maxQueryText))))
	return ctx
}

// TraceQueryEnd closes it, with the rows affected or the failure.
func (queryTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	span := trace.SpanFromContext(ctx)
	defer span.End()
	if data.Err != nil {
		recordError(span, data.Err)
		return
	}
	span.SetAttributes(attribute.Int64("db.response.returned_rows", data.CommandTag.RowsAffected()))
}

// TraceConnectStart opens the span of a new connection (the dial, TLS and the login).
func (queryTracer) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	ctx, _ = tracing.Tracer().Start(ctx, "db connect", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(postgresSystem))
	return ctx
}

// TraceConnectEnd closes it.
func (queryTracer) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	span := trace.SpanFromContext(ctx)
	defer span.End()
	if data.Err != nil {
		recordError(span, data.Err)
	}
}

// recordError marks span failed with the SQLSTATE of a Postgres error, else the kind of failure, never the text.
func recordError(span trace.Span, err error) {
	span.SetStatus(codes.Error, "query failed")
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr):
		span.SetAttributes(attribute.String("db.response.status_code", pgErr.Code), attribute.String("error.type", pgErr.Code))
	case errors.Is(err, context.Canceled):
		span.SetAttributes(attribute.String("error.type", "canceled"))
	case errors.Is(err, context.DeadlineExceeded):
		span.SetAttributes(attribute.String("error.type", "deadline_exceeded"))
	default:
		span.SetAttributes(attribute.String("error.type", "other"))
	}
}

// queryName is sqlc's name for the query (its first line is "-- name: GetNoteByID :one"), else the statement's
// first word in lower case ("begin", "commit", "select"), else "query".
func queryName(sql string) string {
	s := strings.TrimSpace(sql)
	if rest, ok := strings.CutPrefix(s, "-- name: "); ok {
		if name, _, found := strings.Cut(rest, " "); found && name != "" {
			return name
		}
	}
	for strings.HasPrefix(s, "--") { // skip leading comment lines
		_, s, _ = strings.Cut(s, "\n")
		s = strings.TrimSpace(s)
	}
	if word := strings.Fields(s); len(word) > 0 {
		return strings.ToLower(strings.TrimRight(word[0], ";"))
	}
	return "query"
}

// truncate cuts s to at most n runes.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
