package metrics_test

import (
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics/metricstest"
)

func TestKnownLabelsServedFromStart_U(t *testing.T) {
	testCases := []struct {
		name   string
		series []string
	}{
		{name: "every activity log drop reason is served before the first drop, so the first one is an increase an alert sees",
			series: []string{`activitylog_rows_dropped_total{reason="queue_full"}`, `activitylog_rows_dropped_total{reason="write_failed"}`}},
		{name: "both cleanup results are served before the first run",
			series: []string{`cleanup_runs_total{result="ok"}`, `cleanup_runs_total{result="failed"}`}},
		{name: "both background pools' refusals are served before the first one (decision 0047)",
			series: []string{`background_jobs_refused_total{pool="jobs"}`, `background_jobs_refused_total{pool="login_codes"}`}},
		{name: "every result of both login steps is served before the first attempt",
			series: []string{
				`auth_login_attempts_total{result="ok"}`, `auth_login_attempts_total{result="failed"}`,
				`auth_login_attempts_total{result="limited"}`, `auth_login_attempts_total{result="error"}`,
				`auth_login_code_verifications_total{result="ok"}`, `auth_login_code_verifications_total{result="failed"}`,
				`auth_login_code_verifications_total{result="limited"}`, `auth_login_code_verifications_total{result="error"}`,
			}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			metricstest.RequireSeriesAtStart(t, tc.series...)
		})
	}
}
