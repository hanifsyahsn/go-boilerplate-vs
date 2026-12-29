package securityalert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/securityalert/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics/metricstest"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// recordingNotifier keeps the alerts it is given.
type recordingNotifier struct {
	mu  sync.Mutex
	got []notifier.Alert
}

func (r *recordingNotifier) Notify(_ context.Context, a notifier.Alert) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, a)
}

func (r *recordingNotifier) alerts() []notifier.Alert {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]notifier.Alert(nil), r.got...)
}

func records(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &rec))
		out = append(out, rec)
	}
	return out
}

// onlyIP turns every rule off but 401s per IP (20 in 10 min).
var onlyIP = Thresholds{UnauthorizedPerIP: Threshold{Count: 20, Window: 10 * time.Minute}}

// allRules are the defaults of the decision.
var allRules = Thresholds{
	UnauthorizedPerIP:          Threshold{Count: 20, Window: 10 * time.Minute},
	LoginFailuresPerIdentifier: Threshold{Count: 10, Window: 15 * time.Minute},
	NotFoundPerUser:            Threshold{Count: 50, Window: 10 * time.Minute},
	AdminWritesPerUser:         Threshold{Count: 30, Window: 10 * time.Minute},
}

func ipRows(n int) []sqlc.UnauthorizedByIPRow {
	rows := make([]sqlc.UnauthorizedByIPRow, n)
	for i := range rows {
		rows[i] = sqlc.UnauthorizedByIPRow{Subject: fmt.Sprintf("203.0.113.%d", i+1), Hits: int64(40 - i), Spread: 2}
	}
	return rows
}

func TestWorker_RunOnce_U(t *testing.T) {
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	since := now.Add(-10 * time.Minute)
	claim := func(subject string) sqlc.ClaimAlertParams {
		return sqlc.ClaimAlertParams{Rule: string(RuleUnauthorizedPerIP), Subject: subject, Now: now, NotAfter: since}
	}

	testCases := []struct {
		name       string
		thresholds Thresholds
		cancelled  bool
		stub       func(q *sqlc.MockQuerier)
		wantSent   int
		check      func(t *testing.T, alerts []notifier.Alert, logs []map[string]any)
	}{
		{name: "a subject over the threshold alerts once, claimed for the window first", thresholds: onlyIP,
			stub: func(q *sqlc.MockQuerier) {
				gomock.InOrder(
					q.EXPECT().UnauthorizedByIP(gomock.Any(), sqlc.UnauthorizedByIPParams{Since: since, MinHits: 20, Lim: fetchLimit}).
						Return([]sqlc.UnauthorizedByIPRow{{Subject: "203.0.113.7", Hits: 25, Spread: 3}}, nil),
					q.EXPECT().ClaimAlert(gomock.Any(), claim("203.0.113.7")).Return(int64(1), nil),
				)
			}, wantSent: 1,
			check: func(t *testing.T, alerts []notifier.Alert, logs []map[string]any) {
				require.Equal(t, []notifier.Alert{{Level: notifier.LevelWarn, Title: "security: unauthorized_per_ip 203.0.113.7",
					Text: "25 × 401 from IP 203.0.113.7 in the last 10m0s (threshold 20), on 3 routes."}}, alerts)
				require.Len(t, logs, 1)
				require.Equal(t, "security alert", logs[0]["msg"])
				require.Equal(t, "WARN", logs[0]["level"])
				require.Equal(t, "unauthorized_per_ip", logs[0]["rule"])
				require.Equal(t, "203.0.113.7", logs[0]["subject"])
				require.InDelta(t, 25, logs[0]["hits"], 0)
			}},
		{name: "a subject that alerted already in this window (here or on another replica) stays quiet", thresholds: onlyIP,
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().UnauthorizedByIP(gomock.Any(), gomock.Any()).Return([]sqlc.UnauthorizedByIPRow{{Subject: "203.0.113.7", Hits: 25}}, nil)
				q.EXPECT().ClaimAlert(gomock.Any(), claim("203.0.113.7")).Return(int64(0), nil)
			},
			check: func(t *testing.T, alerts []notifier.Alert, logs []map[string]any) {
				require.Empty(t, alerts)
				require.Empty(t, logs)
			}},
		{name: "nothing over the threshold sends nothing", thresholds: onlyIP,
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().UnauthorizedByIP(gomock.Any(), gomock.Any()).Return([]sqlc.UnauthorizedByIPRow{}, nil)
			},
			check: func(t *testing.T, alerts []notifier.Alert, _ []map[string]any) { require.Empty(t, alerts) }},
		{name: "a rule whose count is 0 is off and never reads", thresholds: Thresholds{},
			stub:  func(*sqlc.MockQuerier) {}, // no call expected
			check: func(t *testing.T, alerts []notifier.Alert, _ []map[string]any) { require.Empty(t, alerts) }},
		{name: "past the per-rule cap the rest is one summary alert and isn't claimed (they alert in a later run)", thresholds: onlyIP,
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().UnauthorizedByIP(gomock.Any(), gomock.Any()).Return(ipRows(MaxAlertsPerRule+3), nil)
				q.EXPECT().ClaimAlert(gomock.Any(), gomock.Any()).Return(int64(1), nil).Times(MaxAlertsPerRule)
			}, wantSent: MaxAlertsPerRule,
			check: func(t *testing.T, alerts []notifier.Alert, _ []map[string]any) {
				require.Len(t, alerts, MaxAlertsPerRule+1)
				require.Equal(t, "security: unauthorized_per_ip 203.0.113.1", alerts[0].Title, "the most hits first")
				require.Equal(t, notifier.Alert{Level: notifier.LevelWarn, Title: "security: unauthorized_per_ip more",
					Text: "3 more subjects over the threshold (20 in 10m0s); each alerts in a later run unless it already did in this window."},
					alerts[MaxAlertsPerRule])
			}},
		{name: "subjects claimed already don't count against the cap", thresholds: onlyIP,
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().UnauthorizedByIP(gomock.Any(), gomock.Any()).Return(ipRows(MaxAlertsPerRule+1), nil)
				q.EXPECT().ClaimAlert(gomock.Any(), claim("203.0.113.1")).Return(int64(0), nil)
				q.EXPECT().ClaimAlert(gomock.Any(), gomock.Any()).Return(int64(1), nil).Times(MaxAlertsPerRule)
			}, wantSent: MaxAlertsPerRule,
			check: func(t *testing.T, alerts []notifier.Alert, _ []map[string]any) {
				require.Len(t, alerts, MaxAlertsPerRule, "no summary: every new subject alerted")
			}},
		{name: "a failed read is logged and alerted, and the other rules still run", thresholds: allRules,
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().UnauthorizedByIP(gomock.Any(), gomock.Any()).Return(nil, errors.New("db down"))
				q.EXPECT().LoginFailuresByKey(gomock.Any(), gomock.Any()).Return([]sqlc.LoginFailuresByKeyRow{}, nil)
				q.EXPECT().NotFoundByUser(gomock.Any(), gomock.Any()).Return([]sqlc.NotFoundByUserRow{}, nil)
				q.EXPECT().AdminWritesByUser(gomock.Any(), gomock.Any()).Return([]sqlc.AdminWritesByUserRow{}, nil)
			},
			check: func(t *testing.T, alerts []notifier.Alert, logs []map[string]any) {
				require.Equal(t, []notifier.Alert{{Level: notifier.LevelError, Title: "security alert failed: unauthorized_per_ip", Text: "db down"}}, alerts)
				require.Len(t, logs, 1)
				require.Equal(t, "worker run failed", logs[0]["msg"])
				require.Equal(t, "securityalert", logs[0]["worker"])
				require.Equal(t, "unauthorized_per_ip", logs[0]["rule"])
				require.Equal(t, "db down", logs[0]["err"])
			}},
		{name: "a failed claim is logged and alerted and ends that rule's run (no alert unclaimed)", thresholds: onlyIP,
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().UnauthorizedByIP(gomock.Any(), gomock.Any()).Return(ipRows(2), nil)
				q.EXPECT().ClaimAlert(gomock.Any(), claim("203.0.113.1")).Return(int64(0), errors.New("db down"))
			},
			check: func(t *testing.T, alerts []notifier.Alert, logs []map[string]any) {
				require.Equal(t, []notifier.Alert{{Level: notifier.LevelError, Title: "security alert failed: unauthorized_per_ip", Text: "db down"}}, alerts)
				require.Len(t, logs, 1)
				require.Equal(t, "worker run failed", logs[0]["msg"])
			}},
		{name: "on shutdown (ctx done) nothing runs and nothing is reported", thresholds: allRules, cancelled: true,
			stub: func(*sqlc.MockQuerier) {},
			check: func(t *testing.T, alerts []notifier.Alert, logs []map[string]any) {
				require.Empty(t, alerts)
				require.Empty(t, logs)
			}},
		{name: "every rule reads with its own window and count, and names its subject in its alert", thresholds: allRules,
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().UnauthorizedByIP(gomock.Any(), sqlc.UnauthorizedByIPParams{Since: now.Add(-10 * time.Minute), MinHits: 20, Lim: fetchLimit}).
					Return([]sqlc.UnauthorizedByIPRow{}, nil)
				q.EXPECT().LoginFailuresByKey(gomock.Any(), sqlc.LoginFailuresByKeyParams{Since: now.Add(-15 * time.Minute), MinHits: 10, Lim: fetchLimit}).
					Return([]sqlc.LoginFailuresByKeyRow{{Subject: "8c87b489ce35cf2e", Hits: 12, Spread: 3}}, nil)
				q.EXPECT().NotFoundByUser(gomock.Any(), sqlc.NotFoundByUserParams{Since: now.Add(-10 * time.Minute), MinHits: 50, Lim: fetchLimit}).
					Return([]sqlc.NotFoundByUserRow{{Subject: "42", Hits: 57, Spread: 57}}, nil)
				q.EXPECT().AdminWritesByUser(gomock.Any(), sqlc.AdminWritesByUserParams{Since: now.Add(-10 * time.Minute), MinHits: 30, Lim: fetchLimit}).
					Return([]sqlc.AdminWritesByUserRow{{Subject: "1", Hits: 31, Spread: 31}}, nil)
				q.EXPECT().ClaimAlert(gomock.Any(), sqlc.ClaimAlertParams{Rule: string(RuleLoginFailuresPerIdentifier), Subject: "8c87b489ce35cf2e",
					Now: now, NotAfter: now.Add(-15 * time.Minute)}).Return(int64(1), nil)
				q.EXPECT().ClaimAlert(gomock.Any(), sqlc.ClaimAlertParams{Rule: string(RuleNotFoundPerUser), Subject: "42",
					Now: now, NotAfter: now.Add(-10 * time.Minute)}).Return(int64(1), nil)
				q.EXPECT().ClaimAlert(gomock.Any(), sqlc.ClaimAlertParams{Rule: string(RuleAdminWritesPerUser), Subject: "1",
					Now: now, NotAfter: now.Add(-10 * time.Minute)}).Return(int64(1), nil)
			}, wantSent: 3,
			check: func(t *testing.T, alerts []notifier.Alert, _ []map[string]any) {
				require.Equal(t, []notifier.Alert{
					{Level: notifier.LevelWarn, Title: "security: login_failures_per_identifier 8c87b489ce35cf2e",
						Text: "12 failed logins (401 / 429) on login key 8c87b489ce35cf2e in the last 15m0s (threshold 10), from 3 IPs. " +
							"The key is in api_activity_logs.login_key (a hash of the account's email)."},
					{Level: notifier.LevelWarn, Title: "security: not_found_per_user 42",
						Text: "57 × 404 on resource-by-id routes by user 42 in the last 10m0s (threshold 50), on 57 paths."},
					{Level: notifier.LevelWarn, Title: "security: admin_writes_per_user 1",
						Text: "31 admin writes by user 1 in the last 10m0s (threshold 30), on 31 paths."},
				}, alerts)
			}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			tc.stub(q)
			alerts := &recordingNotifier{}
			w := NewWorker(q, tc.thresholds)
			w.SetNotifier(alerts)
			w.now = func() time.Time { return now }

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			sentBefore, failedBefore := ruleCounts()
			require.Equal(t, tc.wantSent, w.RunOnce(ctx))
			tc.check(t, alerts.alerts(), records(t, buf.String()))

			// Metrics (decision 0038): every alert sent is counted under its rule, every failure reported too.
			sentAfter, failedAfter := ruleCounts()
			wantFailed := 0
			for _, a := range alerts.alerts() {
				if a.Level == notifier.LevelError {
					wantFailed++
				}
			}
			require.InDelta(t, sentBefore+float64(tc.wantSent), sentAfter, 0, "security_alerts_total grows by the alerts sent")
			require.InDelta(t, failedBefore+float64(wantFailed), failedAfter, 0, "security_alert_failures_total grows by the failures reported")
		})
	}
}

// ruleCounts sums security_alerts_total and security_alert_failures_total over every rule.
func ruleCounts() (sent, failed float64) {
	for _, r := range []Rule{RuleUnauthorizedPerIP, RuleLoginFailuresPerIdentifier, RuleNotFoundPerUser, RuleAdminWritesPerUser} {
		sent += testutil.ToFloat64(metrics.SecurityAlerts.WithLabelValues(string(r)))
		failed += testutil.ToFloat64(metrics.SecurityAlertFailures.WithLabelValues(string(r)))
	}
	return sent, failed
}

func TestWorker_FailedOnShutdown_U(t *testing.T) {
	testCases := []struct {
		name string
	}{
		{name: "a read cut off by shutdown is neither logged nor alerted"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			ctx, cancel := context.WithCancel(context.Background())
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			q.EXPECT().UnauthorizedByIP(gomock.Any(), gomock.Any()).DoAndReturn(
				func(context.Context, sqlc.UnauthorizedByIPParams) ([]sqlc.UnauthorizedByIPRow, error) {
					cancel() // shutdown while the query runs
					return nil, context.Canceled
				})
			alerts := &recordingNotifier{}
			w := NewWorker(q, onlyIP)
			w.SetNotifier(alerts)

			_, failedBefore := ruleCounts()
			require.Zero(t, w.RunOnce(ctx))
			require.Empty(t, alerts.alerts())
			require.Empty(t, strings.TrimSpace(buf.String()))
			_, failedAfter := ruleCounts()
			require.InDelta(t, failedBefore, failedAfter, 0, "a shutdown isn't a failure in the metrics either")
		})
	}
}

func TestWorker_Run_U(t *testing.T) {
	testCases := []struct {
		name string
	}{
		{name: "Run checks on every tick and returns when its ctx is done"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			ran := make(chan struct{}, 10)
			q.EXPECT().UnauthorizedByIP(gomock.Any(), gomock.Any()).DoAndReturn(
				func(context.Context, sqlc.UnauthorizedByIPParams) ([]sqlc.UnauthorizedByIPRow, error) {
					ran <- struct{}{}
					return []sqlc.UnauthorizedByIPRow{}, nil
				}).MinTimes(2)
			w := NewWorker(q, onlyIP)
			w.interval = 10 * time.Millisecond

			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { w.Run(ctx); close(done) }()
			for range 2 {
				select {
				case <-ran:
				case <-time.After(5 * time.Second):
					t.Fatal("no run within 5 s")
				}
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Run didn't return after cancel")
			}
		})
	}
}

func TestRulesServedFromStart_U(t *testing.T) {
	testCases := []struct{ name string }{
		{name: "every rule is served in both counters before its first alert or failure, so the first one is an increase an alert sees"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var series []string
			for _, rule := range []string{"unauthorized_per_ip", "login_failures_per_identifier", "not_found_per_user", "admin_writes_per_user"} {
				series = append(series, `security_alerts_total{rule="`+rule+`"}`, `security_alert_failures_total{rule="`+rule+`"}`)
			}
			metricstest.RequireSeriesAtStart(t, series...)
		})
	}
}
