package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/tracing"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Tracing opens a server span per request (decision 0049) and puts it on the request's context, so the spans of its
// queries and Redis calls are its children and its log records carry its trace_id. It runs right after RequestID,
// before the access log. An incoming traceparent continues its trace (prop); whether the trace is kept is the
// sampler's choice, not the client's (tracing.Sampler).
//
// The span is named "<METHOD> <route template>" ("GET /api/notes/:id"; the method alone for an unmatched path) and
// keeps the method, the route, the path without its query string (cut to the activity log's 2048 runes), the status and the request id — never a query
// string, a header or a body. A 5xx is an error, a 499 (the client left) is not. The probes are not traced.
//
// main mounts it only when tracing is on: with no tracer provider, reading a client's traceparent would put the
// client's trace id into our logs.
func Tracing(tp trace.TracerProvider, prop propagation.TextMapPropagator) gin.HandlerFunc {
	tracer := tp.Tracer(tracing.Name)
	return func(c *gin.Context) {
		if isProbe(c.Request.URL.Path) {
			c.Next()
			return
		}
		ctx := prop.Extract(c.Request.Context(), propagation.HeaderCarrier(c.Request.Header))

		method := c.Request.Method
		if !knownMethods[method] {
			method = OtherMethod
		}
		route := c.FullPath()
		name := method
		attrs := []attribute.KeyValue{
			attribute.String("http.request.method", method),
			attribute.String("url.path", utility.TruncateRunes(c.Request.URL.Path, pathMaxRunes)),
			attribute.String("request.id", requestid.FromContext(c)),
		}
		if route != "" {
			name += " " + route
			attrs = append(attrs, attribute.String("http.route", route))
		}
		ctx, span := tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(attrs...))
		defer span.End()
		c.Request = c.Request.WithContext(ctx)

		c.Next()

		status := c.Writer.Status()
		span.SetAttributes(attribute.Int("http.response.status_code", status))
		if status >= http.StatusInternalServerError { // a 499 (the client left) is below: not the server's error
			span.SetStatus(codes.Error, http.StatusText(status))
		}
	}
}
