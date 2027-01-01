package tracing

import (
	"context"
	"errors"
	"net"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// RedisHook makes a client span per Redis command (and per pipeline, and per dial), named after the command only:
// a rate limit's key holds a client IP or a folded email, so no argument, key or script ever goes on a span.
// main adds it to the client (rdb.AddHook); with tracing off its spans are no-ops.
type RedisHook struct{}

var _ redis.Hook = RedisHook{}

var redisSystem = attribute.String("db.system.name", "redis")

// DialHook spans a new connection to Redis.
func (RedisHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		ctx, span := Tracer().Start(ctx, "redis dial", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(redisSystem))
		defer span.End()
		conn, err := next(ctx, network, addr)
		recordRedisError(span, err)
		return conn, err
	}
}

// ProcessHook spans one command: "redis evalsha", "redis del", …
func (RedisHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		ctx, span := Tracer().Start(ctx, "redis "+cmd.Name(), trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(redisSystem, attribute.String("db.operation.name", cmd.Name())))
		defer span.End()
		err := next(ctx, cmd)
		recordRedisError(span, err)
		return err
	}
}

// ProcessPipelineHook spans a pipeline as one span with its size.
func (RedisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		ctx, span := Tracer().Start(ctx, "redis pipeline", trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(redisSystem, attribute.Int("db.operation.batch.size", len(cmds))))
		defer span.End()
		err := next(ctx, cmds)
		recordRedisError(span, err)
		return err
	}
}

// recordRedisError marks the span failed; redis.Nil (no such key) is an answer, not a failure. Only the error's type
// of failure is kept: go-redis' error text can quote the server's reply.
func recordRedisError(span trace.Span, err error) {
	if err == nil || errors.Is(err, redis.Nil) {
		return
	}
	span.SetStatus(codes.Error, "redis command failed")
	span.SetAttributes(attribute.String("error.type", errorType(err)))
}

// errorType names a failure without its text: the context's two errors, a network error, else "redis".
func errorType(err error) string {
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.As(err, &netErr):
		return "network"
	default:
		return "redis"
	}
}
