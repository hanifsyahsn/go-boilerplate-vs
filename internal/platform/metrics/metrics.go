// Package metrics holds the service's Prometheus metrics (decision 0038): one registry of its own, served on a
// listener of its own (METRICS_ADDRESS, never the API's port, never behind nginx). The collectors are package
// variables so a component counts with one line, no constructor change; tests read them with
// prometheus/testutil and compare against the value before the call.
//
// Labels hold bounded values only: a route template (never a path), a method from a fixed list, a status code, a
// limiter / rule / table / reason name from the code. Never a user id, an email, an IP or a path.
package metrics

import (
	"database/sql"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Registry is every metric of the service; the default registry of client_golang isn't used, so a library can't
// add metrics behind our back.
var Registry = prometheus.NewRegistry()

var factory = promauto.With(Registry)

// HTTP, recorded by middleware.Metrics on every request.
var (
	HTTPRequests = factory.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total",
		Help: "Requests answered, by method, route template (unmatched for a 404 / 405 no route declares) and status.",
	}, []string{"method", "route", "status"})
	HTTPDuration = factory.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "Time from the request reaching the router to the answer written, by method and route template.",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
	}, []string{"method", "route"})
	HTTPInFlight = factory.NewGauge(prometheus.GaugeOpts{
		Name: "http_requests_in_flight",
		Help: "Requests being handled now.",
	})
)

// RateLimitRejections counts the refusals of every rate limit, recorded by ratelimit.Observe.
var RateLimitRejections = factory.NewCounterVec(prometheus.CounterOpts{
	Name: "ratelimit_rejections_total",
	Help: "Requests refused by a rate limit (a Take that wasn't allowed), by limiter.",
}, []string{"limiter"})

// The reasons of ActivityLogDropped.
const (
	DropQueueFull   = "queue_full"
	DropWriteFailed = "write_failed"
)

// The results of CleanupRuns (ok / failed) and of the auth attempts (all four).
const (
	ResultOK      = "ok"
	ResultFailed  = "failed"
	ResultLimited = "limited"
	ResultError   = "error"
)

// Background work.
var (
	ActivityLogDropped = factory.NewCounterVec(prometheus.CounterOpts{
		Name: "activitylog_rows_dropped_total",
		Help: "Activity log rows lost, by reason: queue_full (the 4096 queue was full) or write_failed (a batch insert failed).",
	}, []string{"reason"})
	CleanupRuns = factory.NewCounterVec(prometheus.CounterOpts{
		Name: "cleanup_runs_total",
		Help: "Cleanup worker runs, by result: ok, or failed when any table's step failed.",
	}, []string{"result"})
	CleanupDeletedRows = factory.NewCounterVec(prometheus.CounterOpts{
		Name: "cleanup_deleted_rows_total",
		Help: "Rows deleted by the cleanup worker, by table.",
	}, []string{"table"})
	SecurityAlerts = factory.NewCounterVec(prometheus.CounterOpts{
		Name: "security_alerts_total",
		Help: "Security alerts raised by this replica (claimed and sent), by rule.",
	}, []string{"rule"})
	SecurityAlertFailures = factory.NewCounterVec(prometheus.CounterOpts{
		Name: "security_alert_failures_total",
		Help: "Security alert rule runs that failed (the query or the claim), by rule.",
	}, []string{"rule"})
	NotifierAlertsDropped = factory.NewCounter(prometheus.CounterOpts{
		Name: "notifier_alerts_dropped_total",
		Help: "Ops alerts dropped because the sender's queue was full.",
	})
	NotifierSendFailures = factory.NewCounter(prometheus.CounterOpts{
		Name: "notifier_send_failures_total",
		Help: "Ops alerts the sender failed to deliver.",
	})
)

// The pools of background work (decision 0047): the label of BackgroundRefused and background_queue_jobs.
const (
	PoolJobs       = "jobs"        // register, the password reset request, the auth emails but the login codes
	PoolLoginCodes = "login_codes" // the login-code emails: their own workers, so other work can't hold up a sign-in
)

// BackgroundRefused counts the requests answered 503 because their pool's queue was full, by pool (decision 0047).
var BackgroundRefused = factory.NewCounterVec(prometheus.CounterOpts{
	Name: "background_jobs_refused_total",
	Help: "Requests refused with a 503 before any work because their background pool's queue was full, by pool.",
}, []string{"pool"})

// Auth (decision 0038 item 2): counts only, never who. A spike of failed or limited is the dashboard's sign of
// guessing; the activity log and the security alerts say against which account or from which IP.
var (
	AuthLogins = factory.NewCounterVec(prometheus.CounterOpts{
		Name: "auth_login_attempts_total",
		Help: "Login step 1 (email + password), by result: ok (a code was sent), failed (wrong credentials, an inactive account, a 4xx), limited (429) or error.",
	}, []string{"result"})
	AuthLoginCodes = factory.NewCounterVec(prometheus.CounterOpts{
		Name: "auth_login_code_verifications_total",
		Help: "Login step 2 (the emailed code), by result: ok (a session started), failed (a wrong code, an ended or unknown challenge, an inactive account), limited (429) or error.",
	}, []string{"result"})
	AuthRefreshReuse = factory.NewCounter(prometheus.CounterOpts{
		Name: "auth_refresh_token_reuse_total",
		Help: "Spent refresh tokens presented again outside the grace window: each ended its session (token_reused).",
	})
	AuthSessionsRevoked = factory.NewCounterVec(prometheus.CounterOpts{
		Name: "auth_sessions_revoked_total",
		Help: "Sessions ended, by reason (auth_sessions.revoke_reason), counted after the transaction committed.",
	}, []string{"reason"})
)

func init() {
	Registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	// Every known label value is served at 0 from the start: a series that first appears at 1 is no increase to
	// Prometheus (increase() / rate() need two samples), so the first dropped row or failed run would never alert.
	for _, reason := range []string{DropQueueFull, DropWriteFailed} {
		ActivityLogDropped.WithLabelValues(reason)
	}
	for _, result := range []string{ResultOK, ResultFailed} {
		CleanupRuns.WithLabelValues(result)
	}
	for _, pool := range []string{PoolJobs, PoolLoginCodes} {
		BackgroundRefused.WithLabelValues(pool)
	}
	for _, result := range []string{ResultOK, ResultFailed, ResultLimited, ResultError} {
		AuthLogins.WithLabelValues(result)
		AuthLoginCodes.WithLabelValues(result)
	}
}

// RegisterDB adds the pool's statistics (open / in use / idle connections, waits, closes) as go_sql_* with
// db_name="main". Called once, by main.
func RegisterDB(db *sql.DB) error {
	return Registry.Register(collectors.NewDBStatsCollector(db, "main"))
}

// RegisterBuildInfo adds app_build_info{version} = 1, so a dashboard can show which release a replica runs.
func RegisterBuildInfo(version string) error {
	g := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        "app_build_info",
		Help:        "Always 1; the version label is the running release (the one /healthz reports).",
		ConstLabels: prometheus.Labels{"version": version},
	})
	g.Set(1)
	return Registry.Register(g)
}

// RegisterQueue adds a gauge read at scrape time, e.g. the activity log queue's length.
func RegisterQueue(name, help string, length func() int) error {
	return Registry.Register(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: help},
		func() float64 { return float64(length()) }))
}

// RegisterPoolQueue adds background_queue_jobs{pool} read at scrape time: the jobs a background pool has queued
// and not yet started (decision 0047). Called once per pool, by main.
func RegisterPoolQueue(pool string, length func() int) error {
	return Registry.Register(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name:        "background_queue_jobs",
		Help:        "Jobs a background pool has queued and not yet started, by pool; at the pool's capacity, requests get a 503.",
		ConstLabels: prometheus.Labels{"pool": pool},
	}, func() float64 { return float64(length()) }))
}

// Handler serves the registry in the Prometheus text format.
func Handler() http.Handler {
	return promhttpHandler()
}
