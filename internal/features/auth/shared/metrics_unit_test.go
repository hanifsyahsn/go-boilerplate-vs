package shared

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics/metricstest"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

func TestOutcome_U(t *testing.T) {
	testCases := []struct {
		name string
		err  error
		want string
	}{
		{name: "no error is ok", want: metrics.ResultOK},
		{name: "a 429 is limited", err: apperror.New(apperror.CodeTooManyRequests, "slow down", errors.New("x")), want: metrics.ResultLimited},
		{name: "a 401 is failed", err: apperror.New(apperror.CodeUnauthorized, "no", errors.New("x")), want: metrics.ResultFailed},
		{name: "a 422 is failed", err: apperror.New(apperror.CodeUnprocessableEntity, "no", errors.New("x")), want: metrics.ResultFailed},
		{name: "a wrapped 4xx is still failed", err: fmt.Errorf("wrap: %w", apperror.New(apperror.NewCode("wrong_code", http.StatusUnprocessableEntity), "no", nil)),
			want: metrics.ResultFailed},
		{name: "a 500 is error", err: apperror.New(apperror.CodeInternal, "oops", errors.New("x")), want: metrics.ResultError},
		{name: "a plain error is error", err: errors.New("boom"), want: metrics.ResultError},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, Outcome(tc.err))
		})
	}
}

func TestCountSessionsRevoked_U(t *testing.T) {
	testCases := []struct {
		name string
		n    int64
	}{
		{name: "every session ended is counted under its reason", n: 3},
		{name: "a single ended session is counted", n: 1},
		{name: "nothing ended adds nothing", n: 0},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c := metrics.AuthSessionsRevoked.WithLabelValues(RevokeReasonLogout)
			before := testutil.ToFloat64(c)
			CountSessionsRevoked(RevokeReasonLogout, tc.n)
			require.InDelta(t, before+float64(tc.n), testutil.ToFloat64(c), 0)
		})
	}
}

func TestSessionsRevokedServedFromStart_U(t *testing.T) {
	testCases := []struct{ name string }{
		{name: "every revoke reason is served before the first session ends, so the first one is an increase an alert sees"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			metricstest.RequireSeriesAtStart(t,
				`auth_sessions_revoked_total{reason="logout"}`, `auth_sessions_revoked_total{reason="signed_out_remotely"}`,
				`auth_sessions_revoked_total{reason="password_changed"}`, `auth_sessions_revoked_total{reason="password_reset"}`,
				`auth_sessions_revoked_total{reason="token_reused"}`, `auth_sessions_revoked_total{reason="deactivated"}`)
		})
	}
}
