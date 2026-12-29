package ratelimit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics/metricstest"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// observeStub answers Take with a fixed decision / error and records the other calls.
type observeStub struct {
	decision        Decision
	err             error
	resets, returns int
}

func (s *observeStub) Take(context.Context, string) (Decision, error) { return s.decision, s.err }
func (s *observeStub) Reset(context.Context, string) error            { s.resets++; return nil }
func (s *observeStub) Return(context.Context, string) error           { s.returns++; return nil }

func TestObserve_U(t *testing.T) {
	testCases := []struct {
		name      string
		decision  Decision
		err       error
		wantCount float64
	}{
		{name: "a refused Take is counted under the limiter's name, with the decision passed on",
			decision: Decision{Allowed: false, RetryAfter: time.Minute}, wantCount: 1},
		{name: "an allowed Take isn't counted", decision: Decision{Allowed: true}},
		{name: "an error isn't a refusal: not counted, the error passed on", err: errors.New("store down")},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &observeStub{decision: tc.decision, err: tc.err}
			l := Observe(stub, "observe_test")
			counter := metrics.RateLimitRejections.WithLabelValues("observe_test")
			before := testutil.ToFloat64(counter)

			d, err := l.Take(context.Background(), "k")

			require.Equal(t, tc.decision, d)
			require.Equal(t, tc.err, err)
			require.InDelta(t, before+tc.wantCount, testutil.ToFloat64(counter), 0)
			require.NoError(t, l.Reset(context.Background(), "k"))
			require.NoError(t, l.Return(context.Background(), "k"))
			require.Equal(t, 1, stub.resets, "Reset passes through")
			require.Equal(t, 1, stub.returns, "Return passes through")
		})
	}
}

func TestObserve_ServedFromStart_U(t *testing.T) {
	testCases := []struct{ name string }{
		{name: "a wrapped limiter is served at 0 before its first refusal, so the first one is an increase an alert sees"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			Observe(&observeStub{}, "served_from_start")
			metricstest.RequireSeriesAtStart(t, `ratelimit_rejections_total{limiter="served_from_start"}`)
		})
	}
}
