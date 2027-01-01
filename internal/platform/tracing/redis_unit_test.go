package tracing

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// recordSpans makes otel's global provider a recorder for the test.
func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	keepGlobals(t)
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	return rec
}

// TestRedisHook_U: one client span per command named after the command, with no key or argument on it; redis.Nil is
// not a failure, other errors are kept as a kind, never their text (decision 0049).
func TestRedisHook_U(t *testing.T) {
	const secretKey = "rl:login:someone@example.test"
	testCases := []struct {
		name      string
		err       error
		wantError string // error.type; "" = not failed
	}{
		{name: "a command that succeeds", err: nil},
		{name: "no such key (redis.Nil) is an answer, not a failure", err: redis.Nil},
		{name: "a network failure", err: &net.OpError{Op: "read", Err: errors.New("reset by " + secretKey)}, wantError: "network"},
		{name: "a cancelled call", err: context.Canceled, wantError: "canceled"},
		{name: "a server error, its text not kept", err: errors.New("ERR wrong key " + secretKey), wantError: "redis"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := recordSpans(t)
			cmd := redis.NewCmd(context.Background(), "evalsha", "abc123", 1, secretKey, "5", "900")
			err := RedisHook{}.ProcessHook(func(context.Context, redis.Cmder) error { return tc.err })(context.Background(), cmd)
			require.ErrorIs(t, err, tc.err)

			spans := rec.Ended()
			require.Len(t, spans, 1)
			s := spans[0]
			require.Equal(t, "redis evalsha", s.Name())
			for _, a := range s.Attributes() {
				require.NotContains(t, a.Value.String(), "someone@example.test", "attribute %s", a.Key)
			}
			require.NotContains(t, s.Status().Description, "someone@example.test")
			if tc.wantError == "" {
				require.Equal(t, codes.Unset, s.Status().Code)
				return
			}
			require.Equal(t, codes.Error, s.Status().Code)
			require.Contains(t, attrs(s), "error.type="+tc.wantError)
		})
	}

	t.Run("a pipeline is one span with its size, a dial one span", func(t *testing.T) {
		rec := recordSpans(t)
		cmds := []redis.Cmder{redis.NewCmd(context.Background(), "get", secretKey), redis.NewCmd(context.Background(), "del", secretKey)}
		require.NoError(t, RedisHook{}.ProcessPipelineHook(func(context.Context, []redis.Cmder) error { return nil })(context.Background(), cmds))
		_, err := RedisHook{}.DialHook(func(context.Context, string, string) (net.Conn, error) { return nil, context.DeadlineExceeded })(
			context.Background(), "tcp", "redis:6379")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		spans := rec.Ended()
		require.Len(t, spans, 2)
		require.Equal(t, "redis pipeline", spans[0].Name())
		require.Contains(t, attrs(spans[0]), "db.operation.batch.size=2")
		require.Equal(t, "redis dial", spans[1].Name())
		require.Contains(t, attrs(spans[1]), "error.type=deadline_exceeded")
	})
}

// attrs renders a span's attributes as "key=value" lines.
func attrs(s sdktrace.ReadOnlySpan) string {
	var b strings.Builder
	for _, a := range s.Attributes() {
		b.WriteString(string(a.Key) + "=" + a.Value.String() + "\n")
	}
	return b.String()
}
