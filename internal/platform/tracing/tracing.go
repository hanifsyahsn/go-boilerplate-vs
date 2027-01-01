// Package tracing is the service's OpenTelemetry tracing (decision 0049): off unless OTEL_EXPORTER_OTLP_ENDPOINT is
// set, then spans for every request (middleware.Tracing), query (pgdriver) and Redis command (RedisHook) go by OTLP
// over HTTP to that endpoint (the stack's Tempo), a parent-based ratio of them (OTEL_TRACES_SAMPLER_ARG, 10% by
// default). Every log record written inside a sampled trace carries its trace_id (logging).
//
// Nothing a client controls decides what is kept: an incoming traceparent continues its trace, but its "sampled"
// flag is not obeyed (Sampler), and no span records a query string, a header, a query's parameters or a Redis key.
package tracing

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// DefaultSampleRatio is the share of new traces kept when OTEL_TRACES_SAMPLER_ARG is unset.
const DefaultSampleRatio = 0.1

// Name is the instrumentation scope of every span this service makes.
const Name = "github.com/hanifsyahsn/go_boilerplate_vs"

// FlushTimeout bounds the export of the spans still queued at shutdown (main, after the background work).
const FlushTimeout = 2 * time.Second

// exportErrorInterval is how often at most a failed export is logged: the batcher retries every few seconds, and a
// Tempo that is down must not fill the log.
const exportErrorInterval = time.Minute

// Config is what Setup needs; main fills it from the config.
type Config struct {
	Endpoint    string  // OTEL_EXPORTER_OTLP_ENDPOINT, the collector's base URL (http[s]://host[:port]); "" = off
	SampleRatio float64 // OTEL_TRACES_SAMPLER_ARG, 0 to 1
	Service     string  // service.name
	Version     string  // service.version (the build's)
	Environment string  // deployment.environment.name
}

// Setup installs the global tracer provider and the W3C trace-context propagator when cfg.Endpoint is set, and
// returns what flushes and stops it (call it once, at shutdown, with a deadline). With no endpoint it changes nothing
// (otel's globals stay no-op: spans cost nothing and carry no trace id) and returns a no-op.
func Setup(ctx context.Context, cfg Config) (shutdown func(context.Context) error, err error) {
	if cfg.Endpoint == "" {
		return func(context.Context) error { return nil }, nil
	}
	if cfg.SampleRatio < 0 || cfg.SampleRatio > 1 {
		return nil, fmt.Errorf("tracing: sample ratio %v is not between 0 and 1", cfg.SampleRatio)
	}
	// WithEndpointURL takes the scheme too (http → no TLS); the OTLP path is the spec's. The other
	// OTEL_EXPORTER_OTLP_* variables (headers, timeout, certificate) still apply.
	exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(strings.TrimRight(cfg.Endpoint, "/")+"/v1/traces"))
	if err != nil {
		return nil, fmt.Errorf("tracing: exporter: %w", err)
	}
	res, err := resource.New(ctx, resource.WithAttributes(
		attribute.String("service.name", cfg.Service),
		attribute.String("service.version", cfg.Version),
		attribute.String("deployment.environment.name", cfg.Environment),
	))
	if err != nil {
		return nil, fmt.Errorf("tracing: resource: %w", err)
	}
	tp := sdktrace.NewTracerProvider(
		// The batcher's queue is bounded (2048 spans): past it spans are dropped, never memory spent.
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(Sampler(cfg.SampleRatio)),
		// A panic through a span would put its text (anything) on the span as an event: never.
		sdktrace.WithoutPanicRecording(),
	)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(Propagator())
	otel.SetErrorHandler(newErrorHandler(exportErrorInterval))
	return tp.Shutdown, nil
}

// Sampler keeps ratio of the new traces, and every span of a trace this process keeps (a local parent). A parent from
// another process (an incoming traceparent) is not obeyed: its trace id is kept, but a random draw at the ratio
// decides on it (clientParent), so a client can't have every request it sends traced (a flood of sampled
// traceparents would be a flood of spans) — nor, when it says "not sampled", keep its requests out of the ratio.
//
// A new trace is decided by its id (TraceIDRatioBased): the SDK made it at random. A client's trace id is not
// random to us — the client chose it, and the id-based ratio keeps an id whose low bits are small every time.
func Sampler(ratio float64) sdktrace.Sampler {
	fromClient := clientParent{ratio: ratio}
	return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio),
		sdktrace.WithRemoteParentSampled(fromClient),
		sdktrace.WithRemoteParentNotSampled(fromClient),
	)
}

// clientParent decides a span whose parent came from a client by a fresh random draw at ratio, never from the trace
// id or the client's flags. A kept span does not carry the client's tracestate (up to 32 entries of the client's own
// data) into Tempo.
type clientParent struct{ ratio float64 }

func (s clientParent) ShouldSample(sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if randomFraction() < s.ratio {
		return sdktrace.SamplingResult{Decision: sdktrace.RecordAndSample}
	}
	return sdktrace.SamplingResult{Decision: sdktrace.Drop}
}

func (s clientParent) Description() string { return fmt.Sprintf("ClientParentRandom{%g}", s.ratio) }

// randomFraction is a uniform draw in [0, 1) from crypto/rand (a client can't predict it; it never fails).
func randomFraction() float64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return float64(binary.BigEndian.Uint64(b[:])>>11) / (1 << 53)
}

// Propagator reads and writes the W3C traceparent / tracestate headers only. No baggage: a client's baggage is
// arbitrary data the service has no use for.
func Propagator() propagation.TextMapPropagator {
	return propagation.TraceContext{}
}

// Tracer is the tracer of this service's spans, from otel's global provider at each call: no-op until Setup ran.
func Tracer() trace.Tracer {
	return otel.GetTracerProvider().Tracer(Name)
}

// errorHandler logs otel's errors (a failed export, mostly) at most once per interval, with how many were not logged.
type errorHandler struct {
	interval time.Duration
	now      func() time.Time

	mu         sync.Mutex
	last       time.Time
	suppressed int
}

func newErrorHandler(interval time.Duration) *errorHandler {
	return &errorHandler{interval: interval, now: time.Now}
}

func (h *errorHandler) Handle(err error) {
	if err == nil {
		return
	}
	h.mu.Lock()
	now := h.now()
	if !h.last.IsZero() && now.Sub(h.last) < h.interval {
		h.suppressed++
		h.mu.Unlock()
		return
	}
	suppressed := h.suppressed
	h.last, h.suppressed = now, 0
	h.mu.Unlock()
	// The exporter's error names the endpoint's URL, never a header (OTEL_EXPORTER_OTLP_HEADERS).
	slog.Warn("tracing: export failed", "err", err, "not_logged_since", suppressed)
}
