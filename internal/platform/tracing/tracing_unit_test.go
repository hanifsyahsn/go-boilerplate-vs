package tracing

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// keepGlobals leaves otel's globals as tracing-off does after a test that sets them: a no-op provider, no
// propagator, errors dropped. (otel's first globals can't be put back: setting one installs a delegate for good.)
func keepGlobals(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		otel.SetTracerProvider(noop.NewTracerProvider())
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
		otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
	})
}

// TestSetup_U: tracing is off without an endpoint, and on with one the spans reach it over OTLP/HTTP (decision 0049).
func TestSetup_U(t *testing.T) {
	t.Run("no endpoint: nothing installed, a span records nothing, shutdown is a no-op", func(t *testing.T) {
		keepGlobals(t)
		otel.SetTracerProvider(noop.NewTracerProvider()) // as main starts: nothing set
		before := otel.GetTracerProvider()
		shutdown, err := Setup(context.Background(), Config{SampleRatio: 1})
		require.NoError(t, err)
		require.Equal(t, before, otel.GetTracerProvider(), "the provider is left as it was")
		_, span := Tracer().Start(context.Background(), "x")
		require.False(t, span.SpanContext().IsValid(), "a no-op span has no trace id")
		span.End()
		require.NoError(t, shutdown(context.Background()))
	})

	t.Run("an endpoint: a kept span is exported to <endpoint>/v1/traces by shutdown, with the service's resource", func(t *testing.T) {
		keepGlobals(t)
		var mu sync.Mutex
		var paths []string
		var bodies [][]byte
		collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			paths, bodies = append(paths, r.URL.Path), append(bodies, b)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/x-protobuf")
		}))
		defer collector.Close()

		shutdown, err := Setup(context.Background(), Config{Endpoint: collector.URL + "/", SampleRatio: 1,
			Service: "svc-name", Version: "1.2.3", Environment: "staging"})
		require.NoError(t, err)
		_, span := Tracer().Start(context.Background(), "the-span")
		require.True(t, span.SpanContext().IsSampled())
		span.End()
		func() { // a panic through a span: its text is not recorded on it
			defer func() { _ = recover() }()
			_, panicking := Tracer().Start(context.Background(), "panicking-span")
			defer panicking.End()
			panic("secret-panic-text")
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, shutdown(ctx))

		mu.Lock()
		defer mu.Unlock()
		require.NotEmpty(t, paths)
		require.Equal(t, "/v1/traces", paths[0])
		body := string(bytes.Join(bodies, nil))
		for _, want := range []string{"the-span", "svc-name", "1.2.3", "staging", "panicking-span"} {
			require.Contains(t, body, want)
		}
		require.NotContains(t, body, "secret-panic-text", "no panic event on a span")
		_, isW3C := otel.GetTextMapPropagator().(propagation.TraceContext)
		require.True(t, isW3C, "the W3C propagator, no baggage")
	})

	t.Run("a ratio outside 0..1 is refused", func(t *testing.T) {
		_, err := Setup(context.Background(), Config{Endpoint: "http://127.0.0.1:1", SampleRatio: 1.5})
		require.ErrorContains(t, err, "between 0 and 1")
	})
}

// TestSampler_U: the ratio decides a new trace and a client's trace alike; a trace this process keeps is kept whole.
func TestSampler_U(t *testing.T) {
	traceID := trace.TraceID{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1} // high: a ratio below 1 drops it
	parent := func(sampled, remote bool) context.Context {
		flags := trace.TraceFlags(0)
		if sampled {
			flags = trace.FlagsSampled
		}
		sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: trace.SpanID{1}, TraceFlags: flags, Remote: remote})
		return trace.ContextWithSpanContext(context.Background(), sc)
	}
	testCases := []struct {
		name  string
		ratio float64
		ctx   context.Context
		want  bool
	}{
		{name: "ratio 1 keeps a new trace", ratio: 1, ctx: context.Background(), want: true},
		{name: "ratio 0 drops a new trace", ratio: 0, ctx: context.Background(), want: false},
		{name: "a client's sampled traceparent doesn't force a trace the ratio drops", ratio: 0, ctx: parent(true, true), want: false},
		{name: "a client's not-sampled traceparent doesn't keep a trace out of the ratio", ratio: 1, ctx: parent(false, true), want: true},
		{name: "a child of a span this process kept is kept whatever the ratio", ratio: 0, ctx: parent(true, false), want: true},
		{name: "a child of a span this process dropped is dropped", ratio: 1, ctx: parent(false, false), want: false},
	}
	t.Run("at a ratio between 0 and 1, a client's trace id doesn't choose the outcome: a random draw does", func(t *testing.T) {
		const draws = 2000                                                                                              // at 0.1: 200 expected, a standard deviation of ~13
		low := trace.TraceID{0xab, 0xcd, 8: 0, 15: 1}                                                                   // low bits ~0: the id-based ratio keeps it every time
		high := trace.TraceID{0xab, 0xcd, 8: 0xff, 9: 0xff, 10: 0xff, 11: 0xff, 12: 0xff, 13: 0xff, 14: 0xff, 15: 0xff} // the id-based ratio drops it every time
		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(Sampler(0.1)))
		for _, c := range []struct {
			name  string
			id    trace.TraceID
			flags trace.TraceFlags
		}{{"a low id sent as sampled", low, trace.FlagsSampled}, {"a high id sent as not sampled", high, 0}} {
			kept := 0
			for range draws {
				sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: c.id, SpanID: trace.SpanID{1}, TraceFlags: c.flags, Remote: true})
				_, span := tp.Tracer("t").Start(trace.ContextWithSpanContext(context.Background(), sc), "s")
				if span.SpanContext().IsSampled() {
					kept++
				}
				span.End()
			}
			require.InDelta(t, 200, kept, 100, "%s: kept %d of %d", c.name, kept, draws)
		}
	})

	t.Run("a kept span doesn't carry the client's tracestate", func(t *testing.T) {
		state, err := trace.ParseTraceState("vendor=client-data-secret")
		require.NoError(t, err)
		sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled, TraceState: state, Remote: true})
		tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(Sampler(1)))
		ctx, span := tp.Tracer("t").Start(trace.ContextWithSpanContext(context.Background(), sc), "s")
		_, child := tp.Tracer("t").Start(ctx, "child")
		require.True(t, span.SpanContext().IsSampled())
		require.Equal(t, 0, span.SpanContext().TraceState().Len())
		require.Equal(t, 0, child.SpanContext().TraceState().Len())
		child.End()
		span.End()
	})

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(Sampler(tc.ratio)))
			_, span := tp.Tracer("t").Start(tc.ctx, "s")
			defer span.End()
			require.Equal(t, tc.want, span.SpanContext().IsSampled())
			if tc.ctx != context.Background() {
				require.Equal(t, traceID, span.SpanContext().TraceID(), "the parent's trace continues")
			}
		})
	}
}

// TestErrorHandler_U: a failing export is logged once per interval, with the count of the ones not logged.
func TestErrorHandler_U(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	now := time.Unix(1000, 0)
	h := newErrorHandler(time.Minute)
	h.now = func() time.Time { return now }
	h.Handle(io.ErrUnexpectedEOF)
	h.Handle(io.ErrUnexpectedEOF)
	h.Handle(io.ErrUnexpectedEOF)
	h.Handle(nil)
	require.Equal(t, 1, strings.Count(buf.String(), "tracing: export failed"), "one line in the first minute")
	now = now.Add(time.Minute)
	h.Handle(io.ErrUnexpectedEOF)
	require.Equal(t, 2, strings.Count(buf.String(), "tracing: export failed"))
	require.Contains(t, buf.String(), "not_logged_since=2")
}
