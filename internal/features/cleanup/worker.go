// Package cleanup deletes rows of no further use (decision 0005): expired
// refresh tokens, sessions left without tokens, expired one-time email
// tokens, expired login challenges, activity-log rows past their retention and security alert claims
// older than the longest alert window. No endpoint; main runs
// the Worker in its background group.
package cleanup

import (
	"context"
	"log/slog"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/cleanup/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
)

const (
	// Interval is the time between two runs.
	Interval = 24 * time.Hour
	// firstRunDelay lets the service settle after a start (a deploy) first.
	firstRunDelay = time.Minute
	// batchSize rows at most per DELETE, so no run holds a long lock.
	batchSize = 10_000
	// securityAlertKeep is how long a security alert claim is kept: the
	// longest window a rule may have (config.MaxSecurityAlertWindow, decision
	// 0029); an older claim holds no alert back.
	securityAlertKeep = 24 * time.Hour
)

// Result is how many rows a run deleted, per table.
type Result struct {
	RefreshTokens, AuthSessions, AuthTokens, LoginOTPs, ActivityLogs, SecurityAlerts int64
}

// Worker deletes expired rows. Every replica runs it; the deletes are
// idempotent, so two replicas at once only share the work.
type Worker struct {
	querier           sqlc.Querier
	activityRetention time.Duration
	alerts            notifier.Notifier
	runFailed         bool // a table's step failed in the run under way (Run is the only caller, one at a time)

	// Seams for tests.
	batchSize     int32
	firstRunDelay time.Duration
	interval      time.Duration
	now           func() time.Time
}

// NewWorker builds the worker; activityRetention 0 keeps the activity log
// forever.
func NewWorker(querier sqlc.Querier, activityRetention time.Duration) *Worker {
	return &Worker{
		querier:           querier,
		activityRetention: activityRetention,
		alerts:            notifier.NewNoop(),
		batchSize:         batchSize,
		firstRunDelay:     firstRunDelay,
		interval:          Interval,
		now:               time.Now,
	}
}

// SetNotifier makes a table's failure an ops alert too (decision 0011).
func (w *Worker) SetNotifier(n notifier.Notifier) { w.alerts = n }

// Run waits firstRunDelay, runs once, then once every Interval, until ctx is
// done.
func (w *Worker) Run(ctx context.Context) {
	timer := time.NewTimer(w.firstRunDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			w.RunOnce(ctx)
			timer.Reset(w.interval)
		}
	}
}

// RunOnce deletes, table by table, in batches until a batch comes back short.
// One table's error is logged and the others still run; a done ctx stops it
// between batches. A run that got to the end is counted in metrics
// (cleanup_runs_total, ok or failed when any table failed; decision 0038); one
// a shutdown stopped isn't.
func (w *Worker) RunOnce(ctx context.Context) Result {
	start := w.now()
	var res Result
	w.runFailed = false
	res.RefreshTokens = w.deleteAll(ctx, "refresh_tokens", w.querier.DeleteExpiredRefreshTokens)
	res.AuthSessions = w.deleteAll(ctx, "auth_sessions", w.querier.DeleteOrphanSessions)
	res.AuthTokens = w.deleteAll(ctx, "auth_tokens", w.querier.DeleteExpiredAuthTokens)
	res.LoginOTPs = w.deleteAll(ctx, "login_otps", w.querier.DeleteExpiredLoginChallenges)
	if w.activityRetention > 0 {
		before := w.now().Add(-w.activityRetention)
		res.ActivityLogs = w.deleteAll(ctx, "api_activity_logs", func(ctx context.Context, n int32) (int64, error) {
			return w.querier.DeleteOldActivityLogs(ctx, sqlc.DeleteOldActivityLogsParams{Before: before, BatchSize: n})
		})
	}

	securityBefore := w.now().Add(-securityAlertKeep)
	res.SecurityAlerts = w.deleteAll(ctx, "security_alerts", func(ctx context.Context, n int32) (int64, error) {
		return w.querier.DeleteOldSecurityAlerts(ctx, sqlc.DeleteOldSecurityAlertsParams{Before: securityBefore, BatchSize: n})
	})

	slog.InfoContext(ctx, "cleanup done", "refresh_tokens", res.RefreshTokens, "auth_sessions", res.AuthSessions,
		"auth_tokens", res.AuthTokens, "login_otps", res.LoginOTPs, "api_activity_logs", res.ActivityLogs,
		"security_alerts", res.SecurityAlerts, "duration_ms", w.now().Sub(start).Milliseconds())
	if ctx.Err() == nil {
		result := metrics.ResultOK
		if w.runFailed {
			result = metrics.ResultFailed
		}
		metrics.CleanupRuns.WithLabelValues(result).Inc()
	}
	return res
}

// deleteAll repeats del until a batch deletes fewer than the batch size, an
// error (logged) or ctx is done; it returns the rows deleted.
func (w *Worker) deleteAll(ctx context.Context, table string, del func(context.Context, int32) (int64, error)) int64 {
	var total int64
	for ctx.Err() == nil {
		n, err := del(ctx, w.batchSize)
		if err != nil {
			slog.ErrorContext(ctx, "cleanup failed", "table", table, "err", err)
			w.alerts.Notify(ctx, notifier.Alert{Level: notifier.LevelError, Title: "cleanup failed: " + table, Text: err.Error()})
			w.runFailed = true
			return total
		}
		total += n
		metrics.CleanupDeletedRows.WithLabelValues(table).Add(float64(n))
		if n < int64(w.batchSize) {
			return total
		}
	}
	return total
}
