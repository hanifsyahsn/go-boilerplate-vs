// Package securityalert watches the API activity log for signs of an attack
// (decision 0029): a guesser's 401s from one IP, failed logins on one
// account, id enumeration by one user, a burst of admin writes. Each subject
// over its rule's threshold is sent once per window through the ops Notifier
// (decision 0011). No endpoint; main runs the Worker in its background group.
package securityalert

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/securityalert/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
)

const (
	// Interval is the time between two runs (the first one too).
	Interval = time.Minute
	// MaxAlertsPerRule subjects alert at most per rule and run; past it one
	// summary alert says how many more are over the threshold (they alert in
	// the next runs), so a flood of IPs can't fill the alert queue.
	MaxAlertsPerRule = 5
	// fetchLimit subjects are read at most per rule and run.
	fetchLimit = 100
)

// Rule names a check; it is the security_alerts.rule value and part of every
// alert's title.
type Rule string

const (
	RuleUnauthorizedPerIP          Rule = "unauthorized_per_ip"
	RuleLoginFailuresPerIdentifier Rule = "login_failures_per_identifier"
	RuleNotFoundPerUser            Rule = "not_found_per_user"
	RuleAdminWritesPerUser         Rule = "admin_writes_per_user"
)

// Threshold is Count matching requests within Window. Count 0 turns the rule
// off.
type Threshold struct {
	Count  int
	Window time.Duration
}

// Thresholds is one Threshold per rule (config SECURITY_ALERT_*).
type Thresholds struct {
	UnauthorizedPerIP          Threshold
	LoginFailuresPerIdentifier Threshold
	NotFoundPerUser            Threshold
	AdminWritesPerUser         Threshold
}

// hit is one subject over a threshold: how many matching requests, and over
// how many different routes / paths / IPs.
type hit struct {
	subject      string
	hits, spread int64
}

// check is one rule: its threshold, its read and the alert text of one hit.
type check struct {
	rule      Rule
	threshold Threshold
	read      func(ctx context.Context, since time.Time, minHits int64, lim int32) ([]hit, error)
	text      func(h hit, t Threshold) string
}

// Worker runs the checks every Interval. Every replica runs it: a subject's
// alert is claimed in security_alerts first, so it goes out once per window
// whatever the replica count.
type Worker struct {
	querier sqlc.Querier
	checks  []check
	alerts  notifier.Notifier

	// Seams for tests.
	interval time.Duration
	now      func() time.Time
}

// Every rule is served at 0 from the start in both counters, so the first alert or failure of a rule is an
// increase to Prometheus (see metrics' init).
func init() {
	for _, rule := range []Rule{RuleUnauthorizedPerIP, RuleLoginFailuresPerIdentifier, RuleNotFoundPerUser, RuleAdminWritesPerUser} {
		metrics.SecurityAlerts.WithLabelValues(string(rule))
		metrics.SecurityAlertFailures.WithLabelValues(string(rule))
	}
}

// NewWorker builds the worker over the thresholds; a rule whose Count is 0
// never runs.
func NewWorker(querier sqlc.Querier, t Thresholds) *Worker {
	q := querier
	return &Worker{
		querier: querier,
		alerts:  notifier.NewNoop(),
		checks: []check{
			{rule: RuleUnauthorizedPerIP, threshold: t.UnauthorizedPerIP,
				read: func(ctx context.Context, since time.Time, minHits int64, lim int32) ([]hit, error) {
					rows, err := q.UnauthorizedByIP(ctx, sqlc.UnauthorizedByIPParams{Since: since, MinHits: minHits, Lim: lim})
					out := make([]hit, len(rows))
					for i, r := range rows {
						out[i] = hit{r.Subject, r.Hits, r.Spread}
					}
					return out, err
				},
				text: func(h hit, t Threshold) string {
					return fmt.Sprintf("%d × 401 from IP %s in the last %s (threshold %d), on %d routes.",
						h.hits, h.subject, t.Window, t.Count, h.spread)
				}},
			{rule: RuleLoginFailuresPerIdentifier, threshold: t.LoginFailuresPerIdentifier,
				read: func(ctx context.Context, since time.Time, minHits int64, lim int32) ([]hit, error) {
					rows, err := q.LoginFailuresByKey(ctx, sqlc.LoginFailuresByKeyParams{Since: since, MinHits: minHits, Lim: lim})
					out := make([]hit, len(rows))
					for i, r := range rows {
						out[i] = hit{r.Subject, r.Hits, r.Spread}
					}
					return out, err
				},
				text: func(h hit, t Threshold) string {
					return fmt.Sprintf("%d failed logins (401 / 429) on login key %s in the last %s (threshold %d), from %d IPs. "+
						"The key is in api_activity_logs.login_key (a hash of the account's email).",
						h.hits, h.subject, t.Window, t.Count, h.spread)
				}},
			{rule: RuleNotFoundPerUser, threshold: t.NotFoundPerUser,
				read: func(ctx context.Context, since time.Time, minHits int64, lim int32) ([]hit, error) {
					rows, err := q.NotFoundByUser(ctx, sqlc.NotFoundByUserParams{Since: since, MinHits: minHits, Lim: lim})
					out := make([]hit, len(rows))
					for i, r := range rows {
						out[i] = hit{r.Subject, r.Hits, r.Spread}
					}
					return out, err
				},
				text: func(h hit, t Threshold) string {
					return fmt.Sprintf("%d × 404 on resource-by-id routes by user %s in the last %s (threshold %d), on %d paths.",
						h.hits, h.subject, t.Window, t.Count, h.spread)
				}},
			{rule: RuleAdminWritesPerUser, threshold: t.AdminWritesPerUser,
				read: func(ctx context.Context, since time.Time, minHits int64, lim int32) ([]hit, error) {
					rows, err := q.AdminWritesByUser(ctx, sqlc.AdminWritesByUserParams{Since: since, MinHits: minHits, Lim: lim})
					out := make([]hit, len(rows))
					for i, r := range rows {
						out[i] = hit{r.Subject, r.Hits, r.Spread}
					}
					return out, err
				},
				text: func(h hit, t Threshold) string {
					return fmt.Sprintf("%d admin writes by user %s in the last %s (threshold %d), on %d paths.",
						h.hits, h.subject, t.Window, t.Count, h.spread)
				}},
		},
		interval: Interval,
		now:      time.Now,
	}
}

// SetNotifier is where the alerts go (decision 0011); without it they are
// only logged.
func (w *Worker) SetNotifier(n notifier.Notifier) { w.alerts = n }

// Run runs the checks every Interval until ctx is done.
func (w *Worker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.RunOnce(ctx)
		}
	}
}

// RunOnce runs every rule that is on and returns how many subjects alerted.
// One rule's error is logged and alerted, and the others still run; a done
// ctx stops it quietly.
func (w *Worker) RunOnce(ctx context.Context) int {
	sent := 0
	for _, c := range w.checks {
		if c.threshold.Count <= 0 || ctx.Err() != nil {
			continue
		}
		sent += w.runCheck(ctx, c)
	}
	return sent
}

// runCheck reads the subjects over c's threshold, claims and alerts each (at
// most MaxAlertsPerRule, then one summary), and returns how many alerted.
func (w *Worker) runCheck(ctx context.Context, c check) int {
	now := w.now()
	since := now.Add(-c.threshold.Window)
	hits, err := c.read(ctx, since, int64(c.threshold.Count), fetchLimit)
	if err != nil {
		w.failed(ctx, c.rule, err)
		return 0
	}

	sent, more := 0, 0
	for _, h := range hits {
		if sent >= MaxAlertsPerRule {
			more++
			continue
		}
		claimed, err := w.querier.ClaimAlert(ctx, sqlc.ClaimAlertParams{Rule: string(c.rule), Subject: h.subject, Now: now, NotAfter: since})
		if err != nil {
			w.failed(ctx, c.rule, err)
			return sent
		}
		if claimed == 0 {
			continue // alerted already in this window, here or on another replica
		}
		sent++
		metrics.SecurityAlerts.WithLabelValues(string(c.rule)).Inc()
		slog.WarnContext(ctx, "security alert", "rule", string(c.rule), "subject", h.subject, "hits", h.hits,
			"window", c.threshold.Window.String())
		w.alerts.Notify(ctx, notifier.Alert{Level: notifier.LevelWarn, Title: fmt.Sprintf("security: %s %s", c.rule, h.subject),
			Text: c.text(h, c.threshold)})
	}
	if more > 0 {
		slog.WarnContext(ctx, "security alert: more subjects over the threshold", "rule", string(c.rule), "more", more)
		w.alerts.Notify(ctx, notifier.Alert{Level: notifier.LevelWarn, Title: fmt.Sprintf("security: %s more", c.rule),
			Text: fmt.Sprintf("%d more subjects over the threshold (%d in %s); each alerts in a later run unless it already did in this window.",
				more, c.threshold.Count, c.threshold.Window)})
	}
	return sent
}

// failed logs and alerts a rule's error, unless the ctx was cancelled
// (shutdown).
func (w *Worker) failed(ctx context.Context, rule Rule, err error) {
	if ctx.Err() != nil {
		return
	}
	slog.ErrorContext(ctx, "worker run failed", "worker", "securityalert", "rule", string(rule), "err", err)
	metrics.SecurityAlertFailures.WithLabelValues(string(rule)).Inc()
	w.alerts.Notify(ctx, notifier.Alert{Level: notifier.LevelError, Title: "security alert failed: " + string(rule), Text: err.Error()})
}
