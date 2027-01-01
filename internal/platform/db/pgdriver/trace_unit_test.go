package pgdriver

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

// recordSpans makes otel's global provider a recorder for the test, and no-op again after it.
func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() {
		otel.SetTracerProvider(noop.NewTracerProvider())
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	})
	return rec
}

// TestQueryName_U: a query's span is named after sqlc's name, else its first word.
func TestQueryName_U(t *testing.T) {
	testCases := []struct{ sql, want string }{
		{"-- name: GetNoteByID :one\nSELECT 1", "GetNoteByID"},
		{"  -- name: CreateUser :one\nINSERT INTO users", "CreateUser"},
		{"begin", "begin"},
		{"SELECT 1", "select"},
		{"-- a comment\n-- another\nUPDATE x SET y = 1", "update"},
		{"COMMIT;", "commit"},
		{"", "query"},
		{"-- only a comment", "query"},
	}
	for _, tc := range testCases {
		t.Run(tc.want+" from "+strings.ReplaceAll(tc.sql, "\n", `\n`), func(t *testing.T) {
			require.Equal(t, tc.want, queryName(tc.sql))
		})
	}
}

// TestQueryTracer_U: a span per query with the SQL and never its arguments; a failure keeps its SQLSTATE or kind,
// never Postgres' message or detail (decision 0049).
func TestQueryTracer_U(t *testing.T) {
	const secret = "someone@example.test"
	sql := "-- name: CreateUser :one\nINSERT INTO users (name, email, password_hash) VALUES ($1, $2, $3)"
	testCases := []struct {
		name      string
		err       error
		wantAttrs []string // "key=value" that must be on the span
		wantError bool
	}{
		{name: "a query that succeeds keeps the rows affected", wantAttrs: []string{"db.response.returned_rows=1"}},
		{name: "a Postgres error keeps its SQLSTATE, not its detail",
			err:       &pgconn.PgError{Code: "23505", Message: "duplicate key value", Detail: "Key (lower(email))=(" + secret + ") already exists."},
			wantAttrs: []string{"db.response.status_code=23505", "error.type=23505"}, wantError: true},
		{name: "a cancelled query", err: context.Canceled, wantAttrs: []string{"error.type=canceled"}, wantError: true},
		{name: "a timeout", err: context.DeadlineExceeded, wantAttrs: []string{"error.type=deadline_exceeded"}, wantError: true},
		{name: "any other failure, its text not kept", err: errors.New("conn closed near " + secret), wantAttrs: []string{"error.type=other"}, wantError: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := recordSpans(t)
			tr := queryTracer{}
			ctx := tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: sql, Args: []any{"Some One", secret, "$2a$10$hash"}})
			tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{CommandTag: pgconn.NewCommandTag("INSERT 0 1"), Err: tc.err})

			spans := rec.Ended()
			require.Len(t, spans, 1)
			s := spans[0]
			require.Equal(t, "CreateUser", s.Name())
			all := spanText(s)
			require.Contains(t, all, "db.query.text="+sql)
			require.Contains(t, all, "db.system.name=postgresql")
			require.NotContains(t, all, secret, "no argument, message or detail on the span")
			require.NotContains(t, all, "$2a$10$hash")
			for _, want := range tc.wantAttrs {
				require.Contains(t, all, want)
			}
			if tc.wantError {
				require.Equal(t, codes.Error, s.Status().Code)
			} else {
				require.Equal(t, codes.Unset, s.Status().Code)
			}
		})
	}

	t.Run("a new connection is a span of its own, a failed one marked", func(t *testing.T) {
		rec := recordSpans(t)
		tr := queryTracer{}
		ctx := tr.TraceConnectStart(context.Background(), pgx.TraceConnectStartData{})
		tr.TraceConnectEnd(ctx, pgx.TraceConnectEndData{Err: context.DeadlineExceeded})
		spans := rec.Ended()
		require.Len(t, spans, 1)
		require.Equal(t, "db connect", spans[0].Name())
		require.Equal(t, codes.Error, spans[0].Status().Code)
	})

	t.Run("the SQL kept is cut to maxQueryText runes", func(t *testing.T) {
		require.Len(t, []rune(truncate(strings.Repeat("é", maxQueryText+10), maxQueryText)), maxQueryText)
		require.Equal(t, "short", truncate("short", maxQueryText))
	})
}

// spanText is a span's name, status and attributes as text, to search for what must not be there.
func spanText(s sdktrace.ReadOnlySpan) string {
	var b strings.Builder
	b.WriteString(s.Name() + "\n" + s.Status().Description + "\n")
	for _, a := range s.Attributes() {
		b.WriteString(string(a.Key) + "=" + a.Value.String() + "\n")
	}
	for _, e := range s.Events() {
		b.WriteString(e.Name + "\n")
		for _, a := range e.Attributes {
			b.WriteString(string(a.Key) + "=" + a.Value.String() + "\n")
		}
	}
	return b.String()
}
