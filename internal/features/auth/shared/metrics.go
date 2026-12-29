package shared

import (
	"errors"
	"net/http"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
)

// Outcome names an auth attempt's result for the metrics (decision 0038 item 2) from the error its service
// returned: nil → ok, a 429 → limited, any other 4xx → failed (the caller's mistake: wrong credentials, a wrong
// code, an ended challenge, an inactive account), anything else → error.
func Outcome(err error) string {
	if err == nil {
		return metrics.ResultOK
	}
	var appErr *apperror.AppError
	if errors.As(err, &appErr) {
		status := appErr.Code.Status()
		switch {
		case status == http.StatusTooManyRequests:
			return metrics.ResultLimited
		case status >= 400 && status < 500:
			return metrics.ResultFailed
		}
	}
	return metrics.ResultError
}

// Every revoke reason is served at 0 from the start, so the first session ended under it is an increase to
// Prometheus (see metrics' init).
func init() {
	for _, reason := range []string{RevokeReasonLogout, RevokeReasonSignedOutRemotely, RevokeReasonPasswordChanged,
		RevokeReasonPasswordReset, RevokeReasonTokenReused, RevokeReasonDeactivated} {
		metrics.AuthSessionsRevoked.WithLabelValues(reason)
	}
}

// CountSessionsRevoked adds n ended sessions under reason (a RevokeReason* constant). Call it only after the
// transaction that revoked them committed: a rolled-back revoke ended nothing.
func CountSessionsRevoked(reason string, n int64) {
	if n > 0 {
		metrics.AuthSessionsRevoked.WithLabelValues(reason).Add(float64(n))
	}
}
