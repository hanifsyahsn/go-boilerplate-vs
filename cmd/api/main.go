package main

import (
	"context"
	"crypto/ecdsa"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/activitylog"
	activitylogsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/activitylog/sqlc"
	adminusersvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/admin/user"
	adminusersqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/admin/user/sqlc"
	authemailverificationsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/emailverification"
	authemailverificationrequestsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/emailverificationrequest"
	authemailverificationrequestsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/emailverificationrequest/sqlc"
	authloginsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/login"
	authloginsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/login/sqlc"
	authloginotpresendsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpresend"
	authloginotpverificationsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpverification"
	authlogoutsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/logout"
	authlogoutsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/logout/sqlc"
	authpasswordchangesvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordchange"
	authpasswordchangesqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordchange/sqlc"
	authpasswordresetsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordreset"
	authpasswordresetrequestsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordresetrequest"
	authrefreshsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/refresh"
	authregistersvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/register"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/cleanup"
	cleanupsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/cleanup/sqlc"
	mesvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/me"
	mesqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/me/sqlc"
	createnotesvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/create"
	createnotesqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/create/sqlc"
	deletenotesvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/delete"
	detailnotesvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/detail"
	listnotesvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/list"
	listnotesqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/list/sqlc"
	notesharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/shared/sqlc"
	updatenotesvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/update"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/securityalert"
	securityalertsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/securityalert/sqlc"
	sessionlistsvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/session/list"
	sessionlistsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/session/list/sqlc"
	sessionrevokesvc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/session/revoke"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/config"
	platformconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/db/dbrole"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/db/pgdriver"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/memlimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	middlewaresqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/server"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/tracing"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/validation"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

// Version is set at build time (-ldflags "-X main.Version=...").
var Version = "dev"

// Rate limits: token buckets, in memory, one instance (see
// internal/platform/ratelimit).
var (
	// authIPRate caps register + login together per client IP. Generous on
	// purpose: an office behind one NAT shares an IP.
	authIPRate = ratelimit.Rate{Burst: 300, Per: 15 * time.Minute}
	// publicIPRate caps every public route but refresh / logout per client
	// IP: a flood guard only, generous because an office NAT or a mobile
	// carrier puts many users behind one IP.
	publicIPRate = ratelimit.Rate{Burst: 300, Per: time.Minute}
	// loginFailureRate caps failed logins per email: 5 at once, then one
	// more every 3 minutes.
	loginFailureRate = ratelimit.Rate{Burst: 5, Per: 15 * time.Minute}
	// loginIPFailureRate caps failed logins per client IP across every email
	// (credential stuffing tries each email once): 100 at once, then one more
	// every 3.6 minutes. Only failures count, so a NAT full of people who
	// type their password right never reaches it.
	loginIPFailureRate = ratelimit.Rate{Burst: 100, Per: 6 * time.Hour}
	// loginCodeSendRate caps login codes emailed per user, login and resend
	// together (decision 0023).
	loginCodeSendRate = ratelimit.Rate{Burst: 5, Per: 15 * time.Minute}
	// loginCodeFailureRate caps wrong login codes per user across challenges
	// (decision 0023): 10 an hour.
	loginCodeFailureRate = ratelimit.Rate{Burst: 10, Per: time.Hour}
	// resetRecipientRate caps forgot-password emails per address, so the
	// endpoint can't flood an inbox through our SMTP.
	resetRecipientRate = ratelimit.Rate{Burst: 3, Per: time.Hour}
	// registerRecipientRate caps the "account already exists" emails per
	// account (decision 0033), for the same reason.
	registerRecipientRate = ratelimit.Rate{Burst: 3, Per: time.Hour}
	// passwordChangeRate caps wrong current passwords per user (a stolen
	// access token can't brute-force the password): 5 at once, then one every
	// 3 minutes.
	passwordChangeRate = ratelimit.Rate{Burst: 5, Per: 15 * time.Minute}
	// verifyResendRate caps new verification links per user.
	verifyResendRate = ratelimit.Rate{Burst: 3, Per: time.Hour}
)

// Background pools (decision 0047): fixed workers and a bounded queue, so a
// flood answers 503 + Retry-After instead of growing goroutines without end.
const (
	// jobWorkers run register (a bcrypt each: 4 at once is a whole CPU), the
	// password reset request and the auth notices; jobQueue waits behind them.
	jobWorkers = 4
	jobQueue   = 500
	// loginCodeWorkers send the login codes, mostly waiting on SMTP; their own
	// pool, so the jobs above can't hold up a sign-in.
	loginCodeWorkers = 8
	loginCodeQueue   = 200
)

// serviceName names this service in its alerts and traces.
const serviceName = "go_boilerplate_vs"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	conf, err := config.LoadConfig(".")
	if err != nil {
		logging.Fatal("load config failed", "err", err)
	}
	if err = logging.Setup(conf.LogFormat, conf.LogLevel); err != nil {
		logging.Fatal("setup logging failed", "err", err)
	}

	slog.InfoContext(ctx, "starting go_boilerplate_vs", "version", Version, "environment", conf.Environment)
	// The Go heap's soft limit below the container's (compose's APP_MEMORY_LIMIT), so the collector works harder
	// before the kernel kills the container (decision 0022 item 13).
	if limit, source, err := memlimit.Apply(os.Getenv, "/sys/fs/cgroup"); err != nil {
		slog.WarnContext(ctx, "memory limit: container limit unreadable, none set", "err", err)
	} else {
		slog.InfoContext(ctx, "memory limit", "limit_bytes", limit, "source", source)
	}
	logAllowedOrigins(ctx, conf.AllowedOrigins)

	// Before the pool, so its connections trace their queries (decision 0049); off without an endpoint.
	shutdownTracing, err := tracing.Setup(ctx, tracing.Config{
		Endpoint: conf.OTLPEndpoint, SampleRatio: conf.TraceSampleRatio,
		Service: serviceName, Version: Version, Environment: conf.Environment,
	})
	if err != nil {
		logging.Fatal("setup tracing failed", "err", err)
	}
	var tracerProvider trace.TracerProvider // nil = no request spans (server.Security)
	if conf.OTLPEndpoint != "" {
		tracerProvider = otel.GetTracerProvider()
		slog.InfoContext(ctx, "tracing on", "endpoint", conf.OTLPEndpoint, "sample_ratio", conf.TraceSampleRatio)
	}

	conn, err := pgdriver.Open(conf.DBSource)
	if err != nil {
		logging.Fatal("open db failed", "err", err)
	}
	defer func() { _ = conn.Close() }()

	conn.SetMaxOpenConns(25)
	conn.SetMaxIdleConns(25)
	conn.SetConnMaxLifetime(30 * time.Minute)
	conn.SetConnMaxIdleTime(5 * time.Minute)

	if err = conn.PingContext(ctx); err != nil {
		logging.Fatal("ping db failed", "err", err)
	}
	// The app's role reads and writes rows, nothing more (decision 0025).
	if err = dbrole.Guard(ctx, conn, conf.Environment == config.EnvironmentDevelopment); err != nil {
		logging.Fatal("db role check failed", "err", err)
	}

	// Background work (workers, emails, the activity recorder) lives past the
	// signal: bgCtx is cancelled only after the server stopped (below), and
	// main waits for bg before the DB pool closes.
	bgCtx, stopBg := context.WithCancel(context.WithoutCancel(ctx))
	defer stopBg()
	var bg utility.Group

	// Ops alerts (decision 0011): Telegram when configured, else none. Every
	// recovered panic (a request's or a background goroutine's) is one. The
	// sender has its own ctx and group, stopped after bg (stopBackground): a
	// job still finishing, e.g. a failed last activity-log flush, can alert.
	alertCtx, stopAlerts := context.WithCancel(context.WithoutCancel(ctx))
	defer stopAlerts()
	var alertSender utility.Group
	var alerts notifier.Notifier = notifier.NewNoop()
	if conf.TelegramBotToken != "" {
		telegram := notifier.NewTelegram(conf.TelegramBotToken, conf.TelegramChatID, conf.Environment, serviceName)
		alertSender.Go(alertCtx, telegram.Run)
		alerts = telegram
	}
	utility.SetPanicHook(func(ctx context.Context, recovered any) {
		alerts.Notify(ctx, notifier.Alert{Level: notifier.LevelError, Title: "panic", Text: fmt.Sprint(recovered),
			RequestID: requestid.FromContext(ctx)})
	})

	// The API activity log: queued by the middleware, written in batches by
	// the recorder, flushed at shutdown (decision 0008).
	activity := activitylog.NewRecorder(activitylogsqlc.New(conn))
	activity.SetNotifier(alerts)
	bg.Go(bgCtx, activity.Run)

	// Metrics (decision 0038): counted always, served only on METRICS_ADDRESS,
	// a listener of its own. In the background group, so it stops after the
	// API drained: the last scrape sees the final counts.
	if err = registerMetrics(conn, activity.QueueLen); err != nil {
		logging.Fatal("register metrics failed", "err", err)
	}
	if conf.MetricsAddress != "" {
		metricsServer, err := metrics.Listen(bgCtx, conf.MetricsAddress)
		if err != nil {
			logging.Fatal("start metrics failed", "err", err)
		}
		bg.Go(bgCtx, metricsServer.Run)
	}
	// Expired tokens, dead sessions, old activity rows: a minute after start,
	// then daily, on every replica (the deletes are idempotent).
	cleaner := cleanup.NewWorker(cleanupsqlc.New(conn), conf.ActivityLogRetention)
	cleaner.SetNotifier(alerts)
	bg.Go(bgCtx, cleaner.Run)

	// Security alerts from the activity log (decision 0029): every replica
	// runs it; security_alerts keeps one alert per rule + subject per window.
	watcher := securityalert.NewWorker(securityalertsqlc.New(conn), securityThresholds(conf.SecurityAlerts))
	watcher.SetNotifier(alerts)
	bg.Go(bgCtx, watcher.Run)

	if err = validation.RegisterGinValidators(); err != nil {
		logging.Fatal("register validators failed", "err", err)
	}

	tokenMaker, err := newTokenMaker(ctx, conf)
	if err != nil {
		logging.Fatal("load jwt keys failed", "err", err)
	}

	cookies := authshared.CookieConfig{Secure: conf.CookieSecure, Domain: conf.CookieDomain}

	// Rate limits: in memory, or in Redis when REDIS_URL is set so every
	// replica counts together (decision 0003). Auth limits fall back to
	// memory when Redis is down (never fail open); the general per-IP limit
	// lets requests through instead.
	limits, rdb := newLimiters(ctx, conf.RedisURL)

	// Emails go out off the request path, through the pools below. No
	// SMTP_HOST (development only) logs them.
	var mail mailer.Mailer = mailer.NewLog()
	if conf.SMTPHost != "" {
		mail = mailer.NewSMTP(mailer.SMTPConfig{Host: conf.SMTPHost, Port: conf.SMTPPort,
			Username: conf.SMTPUsername, Password: conf.SMTPPassword, From: conf.SMTPFrom})
	} else {
		// The recipient and subject only, never the body (decision 0040).
		slog.WarnContext(ctx, "SMTP_HOST is empty: emails are logged, not sent")
	}
	// In main's background group: at shutdown each pool runs what it queued,
	// within the stop deadline (decision 0047).
	jobs := workpool.New(metrics.PoolJobs, jobWorkers, jobQueue)
	loginCodes := workpool.New(metrics.PoolLoginCodes, loginCodeWorkers, loginCodeQueue)
	if err = registerPoolMetrics(jobs, loginCodes); err != nil {
		logging.Fatal("register metrics failed", "err", err)
	}
	bg.Go(bgCtx, jobs.Run)
	bg.Go(bgCtx, loginCodes.Run)
	emailer := authshared.Emailer{Mailer: mail, Jobs: jobs, Codes: loginCodes, AppBaseURL: conf.AppBaseURL, Alerts: alerts}

	// Login OTP test accounts (decision 0023): a fixed code, no email. Every
	// sign-in of one is logged, and alerted outside development.
	testAccountAlerts := testAccountNotifier(conf.Environment, alerts)
	logTestAccounts(ctx, conf.LoginOTPTestAccounts.Len())

	// Queriers shared by more than one slice.
	authSharedQuerier := authsharedsqlc.New(conn)
	noteSharedQuerier := notesharedsqlc.New(conn)

	// Wiring per slice: sqlc.New(conn) → NewStore(conn) (tx slices only) →
	// NewService(...) → NewHandler(service).
	handlers := server.Handlers{
		Register: authregistersvc.NewHandler(authregistersvc.NewService(authregistersvc.NewStore(conn), authSharedQuerier,
			limits.registerRecipient, emailer)),
		Login: authloginsvc.NewHandler(authloginsvc.NewService(authloginsqlc.New(conn), authSharedQuerier, emailer,
			authloginsvc.Limiters{Email: limits.loginEmail, IP: limits.loginIP, Send: limits.loginCodeSend}, conf.LoginOTPTestAccounts)),
		LoginOTPResend: authloginotpresendsvc.NewHandler(authloginotpresendsvc.NewService(authloginotpresendsvc.NewStore(conn),
			emailer, limits.loginCodeSend, conf.LoginOTPTestAccounts)),
		LoginOTPVerification: authloginotpverificationsvc.NewHandler(
			authloginotpverificationsvc.NewService(authloginotpverificationsvc.NewStore(conn), tokenMaker,
				conf.AccessTokenDuration, conf.RefreshTokenDuration, conf.UntrustedSessionDuration, limits.loginCodeFailure, conf.LoginOTPTestAccounts, testAccountAlerts),
			cookies,
		),
		Refresh: authrefreshsvc.NewHandler(
			authrefreshsvc.NewService(authrefreshsvc.NewStore(conn), tokenMaker,
				conf.AccessTokenDuration, conf.RefreshTokenDuration),
			cookies,
		),
		PasswordResetRequest: authpasswordresetrequestsvc.NewHandler(authpasswordresetrequestsvc.NewService(
			authSharedQuerier, authpasswordresetrequestsvc.NewStore(conn),
			limits.resetRecipient, emailer)),
		EmailVerification: authemailverificationsvc.NewHandler(authemailverificationsvc.NewService(authemailverificationsvc.NewStore(conn))),
		EmailVerificationRequest: authemailverificationrequestsvc.NewHandler(authemailverificationrequestsvc.NewService(
			authemailverificationrequestsqlc.New(conn), authemailverificationrequestsvc.NewStore(conn),
			limits.verifyResend, emailer)),
		PasswordChange: authpasswordchangesvc.NewHandler(authpasswordchangesvc.NewService(authpasswordchangesqlc.New(conn),
			authpasswordchangesvc.NewStore(conn), limits.passwordChange, emailer)),
		PasswordReset: authpasswordresetsvc.NewHandler(authpasswordresetsvc.NewService(authpasswordresetsvc.NewStore(conn), emailer)),
		Logout:        authlogoutsvc.NewHandler(authlogoutsvc.NewService(authlogoutsqlc.New(conn), authlogoutsvc.NewStore(conn), tokenMaker), cookies),

		Me: mesvc.NewHandler(mesvc.NewService(mesqlc.New(conn))),

		ListSessions:  sessionlistsvc.NewHandler(sessionlistsvc.NewService(sessionlistsqlc.New(conn))),
		RevokeSession: sessionrevokesvc.NewHandler(sessionrevokesvc.NewService(sessionrevokesvc.NewStore(conn)), cookies),

		CreateNote: createnotesvc.NewHandler(createnotesvc.NewService(noteSharedQuerier, createnotesqlc.New(conn))),
		ListNote:   listnotesvc.NewHandler(listnotesvc.NewService(listnotesqlc.New(conn))),
		DetailNote: detailnotesvc.NewHandler(detailnotesvc.NewService(noteSharedQuerier)),
		UpdateNote: updatenotesvc.NewHandler(updatenotesvc.NewService(updatenotesvc.NewStore(conn))),
		DeleteNote: deletenotesvc.NewHandler(deletenotesvc.NewService(deletenotesvc.NewStore(conn))),

		AdminUser: adminusersvc.NewHandler(adminusersvc.NewService(adminusersqlc.New(conn), adminusersvc.NewStore(conn))),
		// GET /readyz (decision 0042): ready while the pool reaches the database.
		Ready: server.DBReady(conn),
	}

	gin.SetMode(server.GinMode(conf.Environment))
	srv, err := server.NewServer(conf, Version, tokenMaker, middlewaresqlc.New(conn), handlers, server.Security{
		TrustedProxies: conf.TrustedProxies,
		AuthIPLimit:    limits.authIP,
		PublicIPLimit:  limits.publicIP,
		AllowedOrigins: conf.AllowedOrigins,
		MaxBodyBytes:   conf.MaxRequestBodyBytes,

		ActivityRecorder: activity,
		TracerProvider:   tracerProvider,
	})
	if err != nil {
		logging.Fatal("build server failed", "err", err)
	}
	runErr := srv.Run(ctx) // returns once in-flight requests are drained
	// Only now: a request that finished during the drain has queued its
	// background work, which gets the cancel and flushes before the DB pool
	// (deferred above) closes.
	stopBackground(stopBg, &bg, stopAlerts, &alertSender, backgroundStopTimeout, alertDrainTimeout)
	if rdb != nil {
		_ = rdb.Close() // after every request and background job is done with it
	}
	// The spans still queued, within tracing.FlushTimeout of the stop budget (TestShutdownBudget_U).
	flushCtx, cancelFlush := context.WithTimeout(context.Background(), tracing.FlushTimeout)
	if err := shutdownTracing(flushCtx); err != nil {
		slog.Warn("tracing: spans not flushed before shutdown", "err", err)
	}
	cancelFlush()
	if runErr != nil {
		logging.Fatal("server run failed", "err", runErr)
	}
}

// registerMetrics adds what only main knows to the metrics registry: the
// release, the DB pool and the activity log's queue.
func registerMetrics(conn *sql.DB, activityQueue func() int) error {
	return errors.Join(
		metrics.RegisterBuildInfo(Version),
		metrics.RegisterDB(conn),
		metrics.RegisterQueue("activitylog_queue_rows", "Activity log rows queued, not yet written (the queue holds 4096).",
			activityQueue),
	)
}

// registerPoolMetrics adds each pool's queue gauge (background_queue_jobs).
func registerPoolMetrics(jobs, loginCodes *workpool.Pool) error {
	return errors.Join(
		metrics.RegisterPoolQueue(metrics.PoolJobs, jobs.Len),
		metrics.RegisterPoolQueue(metrics.PoolLoginCodes, loginCodes.Len),
	)
}

// securityThresholds maps the SECURITY_ALERT_* config onto the worker's rules.
func securityThresholds(c config.SecurityAlerts) securityalert.Thresholds {
	th := func(a config.AlertThreshold) securityalert.Threshold {
		return securityalert.Threshold{Count: a.Count, Window: a.Window}
	}
	return securityalert.Thresholds{
		UnauthorizedPerIP:          th(c.UnauthorizedPerIP),
		LoginFailuresPerIdentifier: th(c.LoginFailuresPerIdentifier),
		NotFoundPerUser:            th(c.NotFoundPerUser),
		AdminWritesPerUser:         th(c.AdminWritesPerUser),
	}
}

// testAccountNotifier is what the login-code verification alerts a test
// account's sign-in to: the ops alerts in every environment but development
// (decision 0021's split — ENVIRONMENT is free text, so "production only"
// couldn't be told apart reliably), nil (no alert) in development.
func testAccountNotifier(environment string, alerts notifier.Notifier) notifier.Notifier {
	if environment == server.EnvironmentDevelopment {
		return nil
	}
	return alerts
}

// newTokenMaker loads the JWT keys (decision 0044): the signing pair and the
// public keys of earlier signing keys (EC_PUBLIC_KEY_PATHS_PREVIOUS), and
// logs at start the key ids it signs and verifies with — never a key. An
// error names the file it is about.
func newTokenMaker(ctx context.Context, conf config.Config) (jwttoken.M, error) {
	privateKey, err := jwttoken.LoadECPrivateKey(conf.ECPrivateKeyPath)
	if err != nil {
		return nil, fmt.Errorf("EC_PRIVATE_KEY_PATH: %w", err)
	}
	publicKey, err := jwttoken.LoadECPublicKey(conf.ECPublicKeyPath)
	if err != nil {
		return nil, fmt.Errorf("EC_PUBLIC_KEY_PATH: %w", err)
	}
	previous := make([]*ecdsa.PublicKey, 0, len(conf.ECPublicKeyPathsPrevious))
	previousIDs := make([]string, 0, len(conf.ECPublicKeyPathsPrevious))
	for _, path := range conf.ECPublicKeyPathsPrevious {
		key, err := jwttoken.LoadECPublicKey(path)
		if err != nil {
			return nil, fmt.Errorf("EC_PUBLIC_KEY_PATHS_PREVIOUS %q: %w", path, err)
		}
		id, err := jwttoken.KeyID(key)
		if err != nil {
			return nil, fmt.Errorf("EC_PUBLIC_KEY_PATHS_PREVIOUS %q: %w", path, err)
		}
		previous = append(previous, key)
		previousIDs = append(previousIDs, id)
	}

	maker, err := jwttoken.NewTokenMakerES256(privateKey, publicKey, previous, conf.ClientID, conf.TokenIssuer)
	if err != nil {
		return nil, err
	}
	currentID, _ := jwttoken.KeyID(publicKey) // the maker just derived it without an error
	slog.InfoContext(ctx, "jwt keys", "signing_kid", currentID, "previous_kids", previousIDs)
	return maker, nil
}

// logTestAccounts warns at start how many login-OTP test accounts sign in with
// a fixed code (never which ones, never the codes); none logs nothing.
func logTestAccounts(ctx context.Context, n int) {
	if n > 0 {
		slog.WarnContext(ctx, "login otp: test accounts configured, they sign in with a fixed code", "count", n)
	}
}

// logAllowedOrigins says at start when CORS and the origin guard aren't
// guarding browser origins (decision 0021): empty (config allows it in
// development only) turns both off — a warning; none keeps both on with no
// origin allowed — info. A list of origins logs nothing.
func logAllowedOrigins(ctx context.Context, origins []string) {
	switch {
	case len(origins) == 0:
		slog.WarnContext(ctx, "ALLOWED_ORIGINS is empty: CORS and the origin guard are off")
	case len(origins) == 1 && platformconstant.IsNoBrowserOrigins(origins[0]):
		slog.InfoContext(ctx, "ALLOWED_ORIGINS=none: no browser origin is allowed, writes with an Origin header are refused")
	}
}

// backgroundStopTimeout bounds stopBackground as a whole, jobs then alerts:
// deploy.sh (and compose's stop_grace_period) force-stop 55 s after SIGTERM,
// the server drain takes up to 30 s, this 20 s, which leaves 5 s: the queued
// spans' flush (tracing.FlushTimeout, 2 s, decision 0049), then 3 s to close
// the pools and exit (decisions 0005, 0022 item 11).
const backgroundStopTimeout = 20 * time.Second

// alertDrainTimeout bounds how long shutdown waits for the last alerts: with
// Telegram down each send takes its 5 s timeout, and up to 100 can be queued.
// It is at most what's left of backgroundStopTimeout after the jobs.
const alertDrainTimeout = 10 * time.Second

// stopBackground ends the background work once the server has drained: the
// jobs first (they flush what the last requests queued, and a failure there
// may raise an alert), then the alert sender, which sends what is queued
// before it returns, so those last alerts still go out. Everything shares one
// deadline, total from the call: a job that ignores its cancel is given up
// (warned) at the deadline, not waited for, and the alerts get what's left —
// at most alertDrain — then are given up (warned) too.
func stopBackground(stopJobs context.CancelFunc, jobs *utility.Group, stopAlerts context.CancelFunc, alertSender *utility.Group,
	total, alertDrain time.Duration) {
	deadline := time.Now().Add(total)
	stopJobs()
	if !waitFor(jobs, total) {
		slog.Warn("background: jobs not finished before shutdown", "waited", total.String())
	}
	stopAlerts()
	drain := min(alertDrain, time.Until(deadline))
	if !waitFor(alertSender, drain) {
		slog.Warn("notifier: alerts not sent before shutdown", "waited", max(drain, 0).String())
	}
}

// minWait is the least waitFor waits, even past the deadline: long enough for
// a group that has already finished to be seen finished (its Wait runs in a
// goroutine), far inside the 5 s backgroundStopTimeout leaves.
const minWait = 50 * time.Millisecond

// waitFor waits for g at most d (minWait when d is shorter) and says whether
// g finished. A group still running is left to the process exit.
func waitFor(g *utility.Group, d time.Duration) bool {
	done := make(chan struct{})
	go func() { g.Wait(); close(done) }()
	timer := time.NewTimer(max(d, minWait))
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// limiters are every rate limit of the API.
type limiters struct {
	authIP, publicIP                ratelimit.Limiter
	loginEmail, loginIP             ratelimit.Limiter
	resetRecipient, passwordChange  ratelimit.Limiter
	verifyResend, registerRecipient ratelimit.Limiter
	loginCodeSend, loginCodeFailure ratelimit.Limiter
}

// newLimiters builds the limits in memory, or in Redis when redisURL is set
// (the client is returned to be closed at shutdown). An unreachable Redis at
// start is only a warning: the fallbacks cover it until it comes back.
func newLimiters(ctx context.Context, redisURL string) (limiters, *redis.Client) {
	if redisURL == "" {
		return observeLimiters(limiters{
			authIP: ratelimit.NewMemory(authIPRate), publicIP: ratelimit.NewMemory(publicIPRate),
			loginEmail: ratelimit.NewMemory(loginFailureRate), loginIP: ratelimit.NewMemory(loginIPFailureRate),
			resetRecipient: ratelimit.NewMemory(resetRecipientRate), passwordChange: ratelimit.NewMemory(passwordChangeRate),
			verifyResend: ratelimit.NewMemory(verifyResendRate), registerRecipient: ratelimit.NewMemory(registerRecipientRate),
			loginCodeSend: ratelimit.NewMemory(loginCodeSendRate), loginCodeFailure: ratelimit.NewMemory(loginCodeFailureRate),
		}), nil
	}

	opts, err := redis.ParseURL(redisURL) // checked by config.Validate
	if err != nil {
		logging.Fatal("parse REDIS_URL failed")
	}
	rdb := redis.NewClient(opts)
	rdb.AddHook(tracing.RedisHook{}) // a span per command when tracing is on, no key or argument (decision 0049)
	pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err = rdb.Ping(pingCtx).Err(); err != nil {
		slog.WarnContext(ctx, "redis unreachable at start, limits use their fallback", "err", err)
	}

	auth := func(rate ratelimit.Rate, name string) ratelimit.Limiter {
		return ratelimit.WithFallback(ratelimit.NewRedis(rdb, rate, name), ratelimit.NewMemory(rate), name)
	}
	return observeLimiters(limiters{
		authIP:            auth(authIPRate, "auth"),
		publicIP:          ratelimit.FailOpen(ratelimit.NewRedis(rdb, publicIPRate, "public"), "public"),
		loginEmail:        auth(loginFailureRate, "login"),
		loginIP:           auth(loginIPFailureRate, "loginip"),
		resetRecipient:    auth(resetRecipientRate, "reset"),
		passwordChange:    auth(passwordChangeRate, "pwchange"),
		verifyResend:      auth(verifyResendRate, "verify"),
		registerRecipient: auth(registerRecipientRate, "register"),
		loginCodeSend:     auth(loginCodeSendRate, "otpsend"),
		loginCodeFailure:  auth(loginCodeFailureRate, "otp"),
	}), rdb
}

// observeLimiters wraps every limit so its refusals are counted in
// ratelimit_rejections_total (decision 0038), under the name its Redis keys
// use, in memory or in Redis alike.
func observeLimiters(l limiters) limiters {
	return limiters{
		authIP:            ratelimit.Observe(l.authIP, "auth"),
		publicIP:          ratelimit.Observe(l.publicIP, "public"),
		loginEmail:        ratelimit.Observe(l.loginEmail, "login"),
		loginIP:           ratelimit.Observe(l.loginIP, "loginip"),
		resetRecipient:    ratelimit.Observe(l.resetRecipient, "reset"),
		passwordChange:    ratelimit.Observe(l.passwordChange, "pwchange"),
		verifyResend:      ratelimit.Observe(l.verifyResend, "verify"),
		registerRecipient: ratelimit.Observe(l.registerRecipient, "register"),
		loginCodeSend:     ratelimit.Observe(l.loginCodeSend, "otpsend"),
		loginCodeFailure:  ratelimit.Observe(l.loginCodeFailure, "otp"),
	}
}
