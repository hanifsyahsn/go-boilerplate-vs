package middleware

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/tracing"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestTracing_U: one server span per request, named after the route, with no query string or header on it; its
// trace on the request's context (the logs carry it); the client's traceparent continued but not obeyed; the probes
// untraced (decision 0049).
func TestTracing_U(t *testing.T) {
	const clientTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	testCases := []struct {
		name       string
		method     string
		target     string
		header     http.Header
		ratio      float64
		wantSpan   bool
		wantName   string
		wantRoute  string // "" = no http.route attribute
		wantStatus int
		wantError  bool
		wantTrace  string // the span's trace id when it must be the client's
		wantMethod string // "" = the request's method
	}{
		{name: "a request is a span named after its route, the path kept without its query string", method: http.MethodGet,
			target: "/api/notes/42?filter[q]=my+secret+search&page[size]=5", ratio: 1,
			wantSpan: true, wantName: "GET /api/notes/:id", wantRoute: "/api/notes/:id", wantStatus: http.StatusOK},
		{name: "a path no route declares is named after the method alone", method: http.MethodGet, target: "/wp-admin/x.php",
			ratio: 1, wantSpan: true, wantName: "GET", wantStatus: http.StatusNotFound},
		{name: "a 5xx is an error", method: http.MethodGet, target: "/api/boom", ratio: 1,
			wantSpan: true, wantName: "GET /api/boom", wantRoute: "/api/boom", wantStatus: http.StatusInternalServerError, wantError: true},
		{name: "a 499 (the client left) is not an error", method: http.MethodGet, target: "/api/gone", ratio: 1,
			wantSpan: true, wantName: "GET /api/gone", wantRoute: "/api/gone", wantStatus: jsonapi.StatusClientClosedRequest},
		{name: "a client's traceparent is continued: the span is in the client's trace", method: http.MethodGet, target: "/api/notes/1",
			header: http.Header{"Traceparent": {"00-" + clientTrace + "-00f067aa0ba902b7-01"}}, ratio: 1,
			wantSpan: true, wantName: "GET /api/notes/:id", wantRoute: "/api/notes/:id", wantStatus: http.StatusOK, wantTrace: clientTrace},
		{name: "a client's 'sampled' traceparent doesn't force a trace the ratio drops", method: http.MethodGet, target: "/api/notes/1",
			header: http.Header{"Traceparent": {"00-" + clientTrace + "-00f067aa0ba902b7-01"}}, ratio: 0, wantStatus: http.StatusOK},
		{name: "a very long path is kept cut to 2048 runes", method: http.MethodGet, target: "/" + strings.Repeat("a", 5000), ratio: 1,
			wantSpan: true, wantName: "GET", wantStatus: http.StatusNotFound},
		{name: "an unknown method is named OTHER, not after itself", method: "BREW", target: "/api/notes/1", ratio: 1,
			wantSpan: true, wantName: OtherMethod, wantMethod: OtherMethod, wantStatus: http.StatusNotFound},
		{name: "the liveness probe is not traced", method: http.MethodGet, target: healthzPath, ratio: 1, wantStatus: http.StatusOK},
		{name: "the readiness probe is not traced", method: http.MethodGet, target: readyzPath, ratio: 1, wantStatus: http.StatusOK},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			l, err := logging.New(&logs, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			rec := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(tracing.Sampler(tc.ratio)))
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.Use(RequestID(), Tracing(tp, tracing.Propagator()))
			ok := func(c *gin.Context) {
				slog.InfoContext(c.Request.Context(), "handler ran")
				c.Status(http.StatusOK)
			}
			r.GET("/api/notes/:id", ok)
			r.GET(healthzPath, ok)
			r.GET(readyzPath, ok)
			r.GET("/api/boom", func(c *gin.Context) { c.Status(http.StatusInternalServerError) })
			r.GET("/api/gone", func(c *gin.Context) { c.Status(jsonapi.StatusClientClosedRequest) })

			req := httptest.NewRequest(tc.method, tc.target, nil)
			for k, v := range tc.header {
				req.Header[k] = v
			}
			req.Header.Set("Authorization", "Bearer a-secret-token")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, tc.wantStatus, w.Code)

			spans := rec.Ended()
			if !tc.wantSpan {
				require.Empty(t, spans)
				if logs.Len() > 0 {
					require.NotContains(t, logs.String(), `"trace_id"`, "no trace id in the logs of an untraced request")
				}
				return
			}
			require.Len(t, spans, 1)
			s := spans[0]
			require.Equal(t, tc.wantName, s.Name())
			attrs := map[string]string{}
			for _, a := range s.Attributes() {
				attrs[string(a.Key)] = a.Value.String()
				require.NotContains(t, a.Value.String(), "secret", "attribute %s", a.Key)
			}
			require.Equal(t, utility.TruncateRunes(strings.SplitN(tc.target, "?", 2)[0], 2048), attrs["url.path"])
			wantMethod := tc.method
			if tc.wantMethod != "" {
				wantMethod = tc.wantMethod
			}
			require.Equal(t, wantMethod, attrs["http.request.method"])
			require.Equal(t, w.Header().Get(requestid.Header), attrs["request.id"])
			require.Equal(t, tc.wantRoute, attrs["http.route"])
			require.Contains(t, s.Attributes(), httpStatusAttr(tc.wantStatus))
			if tc.wantError {
				require.Equal(t, codes.Error, s.Status().Code)
			} else {
				require.Equal(t, codes.Unset, s.Status().Code)
			}
			if tc.wantTrace != "" {
				require.Equal(t, tc.wantTrace, s.SpanContext().TraceID().String())
			}

			if tc.wantRoute == "/api/notes/:id" {
				var line map[string]any
				require.NoError(t, json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &line))
				require.Equal(t, s.SpanContext().TraceID().String(), line["trace_id"], "the handler's log carries the span's trace")
				require.Equal(t, s.SpanContext().SpanID().String(), line["span_id"])
			}
		})
	}
}

// httpStatusAttr is the status attribute a span must carry.
func httpStatusAttr(status int) attribute.KeyValue {
	return attribute.Int("http.response.status_code", status)
}
