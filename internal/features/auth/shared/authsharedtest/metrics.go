package authsharedtest

import (
	"net/http"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

var results = []string{metrics.ResultOK, metrics.ResultFailed, metrics.ResultLimited, metrics.ResultError}

// ResultCounts reads every result of an auth attempt counter (metrics.AuthLogins, metrics.AuthLoginCodes).
func ResultCounts(c *prometheus.CounterVec) map[string]float64 {
	out := make(map[string]float64, len(results))
	for _, r := range results {
		out[r] = testutil.ToFloat64(c.WithLabelValues(r))
	}
	return out
}

// RequireOneResult asserts that exactly one attempt was counted on c since before, under the result an answer
// with wantCode stands for: the zero code ok, a 429 limited, another 4xx failed, the rest error.
func RequireOneResult(t *testing.T, c *prometheus.CounterVec, before map[string]float64, wantCode apperror.Code) {
	t.Helper()
	want := metrics.ResultOK
	if !wantCode.IsZero() {
		switch s := wantCode.Status(); {
		case s == http.StatusTooManyRequests:
			want = metrics.ResultLimited
		case s >= 400 && s < 500:
			want = metrics.ResultFailed
		default:
			want = metrics.ResultError
		}
	}
	after := ResultCounts(c)
	for _, r := range results {
		wantDelta := 0.0
		if r == want {
			wantDelta = 1
		}
		require.InDelta(t, before[r]+wantDelta, after[r], 0, "result %q", r)
	}
}
