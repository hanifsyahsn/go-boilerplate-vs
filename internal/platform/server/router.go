package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/gin-gonic/gin"
	adminuser "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/admin/user"
	authemailverification "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/emailverification"
	authemailverificationrequest "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/emailverificationrequest"
	authlogin "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/login"
	authloginotpresend "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpresend"
	authloginotpverification "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpverification"
	authlogout "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/logout"
	authpasswordchange "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordchange"
	authpasswordreset "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordreset"
	authpasswordresetrequest "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordresetrequest"
	authrefresh "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/refresh"
	authregister "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/register"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/me"
	createnote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/create"
	deletenote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/delete"
	detailnote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/detail"
	listnote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/list"
	updatenote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/update"
	sessionlist "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/session/list"
	sessionrevoke "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/session/revoke"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/config"
	platformconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/tracing"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/enum"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/handlerutil"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
	"go.opentelemetry.io/otel/trace"
)

// Handlers is every feature slice's handler, wired in cmd/api/main.go. A new
// slice adds its field here and one Route call in NewRouter.
type Handlers struct {
	Register             authregister.H
	Login                authlogin.H
	LoginOTPVerification authloginotpverification.H
	LoginOTPResend       authloginotpresend.H
	Refresh              authrefresh.H
	Logout               authlogout.H

	PasswordResetRequest     authpasswordresetrequest.H
	PasswordReset            authpasswordreset.H
	PasswordChange           authpasswordchange.H
	EmailVerification        authemailverification.H
	EmailVerificationRequest authemailverificationrequest.H

	Me me.H

	ListSessions  sessionlist.H
	RevokeSession sessionrevoke.H

	CreateNote createnote.H
	ListNote   listnote.H
	DetailNote detailnote.H
	UpdateNote updatenote.H
	DeleteNote deletenote.H

	AdminUser adminuser.H

	// Ready is GET /readyz's check (decision 0042): nil when the service can serve, the reason when it can't. main
	// passes a SELECT 1 through the DB pool (DBReady). It runs one at a time, on its own context bounded by
	// readyTimeout, its result shared for readyCacheTTL (readiness). Required.
	Ready func(ctx context.Context) error
}

// readyTimeout bounds GET /readyz's check and its answer: a probe that hangs on a database that stopped answering is
// as useless as one that fails, and a load balancer's probe gives up after a few seconds anyway.
const readyTimeout = 2 * time.Second

// DBReady is main's Handlers.Ready: a SELECT 1 through the pool, tried once more for every connection that was idle
// when it started; ctx bounds them all. After Postgres restarted every idle connection of the pool is dead. pgx pings
// a connection idle for over a second before handing it out and drops a dead one (driver.ErrBadConn, decision 0048),
// but one used within the last second goes out unchecked: the query is written, the read fails, and that error is
// not one database/sql may retry (the query might have run). Each failed try here drops one such connection; one try
// would answer not-ready while the database is back. Not db.PingContext: database/sql never retries a ping itself.
func DBReady(db *sql.DB) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		var err error
		for range db.Stats().Idle + 1 {
			if _, err = db.ExecContext(ctx, "SELECT 1"); err == nil || ctx.Err() != nil {
				return err
			}
		}
		return err
	}
}

// CodeNotReady is GET /readyz's 503: the service is up but can't serve (its database can't be reached).
var CodeNotReady = apperror.NewCode("not_ready", http.StatusServiceUnavailable)

// NotReadyMessage is the 503's detail; the cause goes to the log only.
const NotReadyMessage = "The service can't reach its database."

// Security is the router's base protection, wired in cmd/api/main.go.
type Security struct {
	// TrustedProxies (TRUSTED_PROXIES) are the only peers whose
	// X-Forwarded-For / X-Real-IP set c.ClientIP(); empty, or
	// platformconstant.NoTrustedProxies alone, trusts none, so a client can't
	// spoof its IP past the per-IP limit.
	TrustedProxies []string
	// AuthIPLimit caps register / login per client IP. Required.
	AuthIPLimit ratelimit.Limiter
	// PublicIPLimit caps every public route per client IP, a flood guard
	// generous enough for an office NAT; refresh and logout are left out
	// (they run on every open tab). Required.
	PublicIPLimit ratelimit.Limiter
	// AllowedOrigins (ALLOWED_ORIGINS, normalised) are the browser origins
	// CORS answers and the origin guard lets write. Empty turns both off
	// (config allows it in development only); ["none"] keeps both on with no
	// origin allowed (decision 0021).
	AllowedOrigins []string
	// MaxBodyBytes (MAX_REQUEST_BODY_BYTES) caps every request body
	// (middleware.MaxBody, decision 0031): over it, a JSON:API 413. 0 is
	// config.DefaultMaxRequestBodyBytes (router tests); main always sets it.
	MaxBodyBytes int64
	// ActivityRecorder takes one record per request (the API activity log,
	// decision 0008). nil records nothing (router tests); main always sets it.
	ActivityRecorder middleware.ActivityRecorder
	// TracerProvider makes the request spans (middleware.Tracing, decision 0049). nil, as when
	// OTEL_EXPORTER_OTLP_ENDPOINT is unset, mounts no tracing at all: no span, and no client traceparent read.
	TracerProvider trace.TracerProvider
}

// The limiters' key prefixes: one bucket per name and client IP.
const (
	authIPLimitName   = "auth"
	publicIPLimitName = "public"
)

// EnvironmentDevelopment is the ENVIRONMENT value that keeps gin in debug mode.
const EnvironmentDevelopment = "development"

// GinMode is the gin mode for an ENVIRONMENT: debug (route list, gin's
// warnings on stdout) only in development, release everywhere else so a
// deployed server doesn't print its routes or run gin's debug paths.
func GinMode(environment string) string {
	if environment == EnvironmentDevelopment {
		return gin.DebugMode
	}
	return gin.ReleaseMode
}

// NewRouter mounts three groups under /api, all behind the origin guard
// (middleware.OriginGuard: a write from an unlisted Origin is a 403), then
// JSON:API content negotiation (middleware.JSONAPIMediaType):
//
//	public   no auth: refresh / logout with no IP limit (every open tab
//	         calls them); every other public route behind the general per-IP
//	         limit (Security.PublicIPLimit), and register / login also behind
//	         the auth one (Security.AuthIPLimit)
//	authed   AccessTokenMiddleware (any active user)
//	/admin   AccessTokenMiddleware + RequireRole(admin)
//
// Every route (404 / 405 / panic included) runs RequestID → Tracing (when
// Security.TracerProvider is set, decision 0049) → SecurityHeaders →
// MaxBody → AccessLog → Metrics → ActivityLog (when Security.ActivityRecorder is
// set) → recovery → CORS first, so every response carries X-Request-ID and the
// security headers (decision 0027) and gets one access log record and one count
// in the metrics (decision 0038, by route template), every body
// is capped at Security.MaxBodyBytes (decision 0031; a route that takes bigger
// bodies mounts middleware.MaxBody again with its own limit), and a browser
// preflight (an OPTIONS no route declares) is answered by CORS instead of a
// 405.
//
// There's also an unauthenticated GET /healthz liveness probe that reports the build
// version, and GET /readyz, the readiness probe: 200 while Handlers.Ready passes (the
// database answers), else a JSON:API 503 not_ready (decision 0042). Unknown routes (404, a trailing "/" included: never redirected), a
// wrong method (405) and a panic (500) answer with JSON:API errors too.
//
// It fails on a Security it can't apply: a TrustedProxies entry gin rejects,
// no AuthIPLimit / PublicIPLimit, a negative MaxBodyBytes, or no Handlers.Ready.
func NewRouter(version string, tokenMaker jwttoken.M, accessStatus middleware.AccessStatusReader, h Handlers, sec Security) (*gin.Engine, error) {
	if isNil(sec.AuthIPLimit) {
		return nil, errors.New("server.NewRouter(): Security.AuthIPLimit is required")
	}
	if isNil(sec.PublicIPLimit) {
		return nil, errors.New("server.NewRouter(): Security.PublicIPLimit is required")
	}
	if h.Ready == nil {
		return nil, errors.New("server.NewRouter(): Handlers.Ready is required")
	}

	maxBody := sec.MaxBodyBytes
	switch {
	case maxBody < 0:
		return nil, fmt.Errorf("server.NewRouter(): Security.MaxBodyBytes %d is negative", maxBody)
	case maxBody == 0:
		maxBody = config.DefaultMaxRequestBodyBytes
	}

	r := gin.New()
	// A client that hangs up cancels its request's work (decision 0046): the
	// *gin.Context a service gets as its ctx takes Done / Err / Deadline / Value
	// from the request's context, which net/http cancels on a hang-up, so its
	// queries, Redis calls and transactions stop (a transaction not yet
	// committing rolls back whole). What must finish anyway runs on
	// context.WithoutCancel in the service that owns it.
	r.ContextWithFallback = true
	// gin trusts every proxy by default, which lets any client set its own
	// IP through X-Forwarded-For. nil trusts none: no list, or none alone.
	trusted := sec.TrustedProxies
	if len(trusted) == 0 || (len(trusted) == 1 && platformconstant.IsNoTrustedProxies(trusted[0])) {
		trusted = nil
	}
	if err := r.SetTrustedProxies(trusted); err != nil {
		return nil, fmt.Errorf("server.NewRouter(): trusted proxies: %w", err)
	}
	r.Use(middleware.RequestID())
	if !isNil(sec.TracerProvider) {
		// Right after the request id, so every log record of the request carries its trace_id (decision 0049).
		r.Use(middleware.Tracing(sec.TracerProvider, tracing.Propagator()))
	}
	r.Use(middleware.SecurityHeaders(), middleware.MaxBody(maxBody), middleware.AccessLog(), middleware.Metrics())
	if !isNil(sec.ActivityRecorder) {
		// Outside recovery, so a panic is recorded as the 500 it became.
		r.Use(middleware.ActivityLog(sec.ActivityRecorder))
	}
	// Our own recovery, not gin's: gin's prints the request's headers (the session cookies) in debug mode and on a
	// broken connection.
	r.Use(middleware.Recovery(), middleware.CORS(sec.AllowedOrigins))
	r.HandleMethodNotAllowed = true
	// gin answers a path with an extra or missing "/" with a bare 301 / 307
	// written before any middleware runs: no security headers, no request id,
	// no log record. Off, it is the JSON:API 404 of an unknown route (decision
	// 0027).
	r.RedirectTrailingSlash = false
	r.NoRoute(func(c *gin.Context) {
		jsonapi.WriteErrorsContext(handlerutil.RequestContext(c), c.Writer, apperror.New(apperror.CodeNotFound, "That resource doesn't exist.", nil))
	})
	r.NoMethod(func(c *gin.Context) {
		jsonapi.WriteErrorsContext(handlerutil.RequestContext(c), c.Writer, apperror.New(apperror.CodeMethodNotAllowed,
			fmt.Sprintf("%s isn't allowed on this resource.", c.Request.Method), nil))
	})

	r.GET("/healthz", func(c *gin.Context) {
		jsonapi.WriteMeta(c.Writer, c.Request, http.StatusOK, gin.H{"status": "up", "version": version})
	})
	ready := newReadiness(h.Ready)
	r.GET("/readyz", func(c *gin.Context) {
		ctx := handlerutil.RequestContext(c)
		// The answer comes within readyTimeout whatever the check does (it may hang: readiness).
		waitCtx, cancel := context.WithTimeout(ctx, readyTimeout)
		defer cancel()
		if err := ready.ready(waitCtx); err != nil {
			jsonapi.WriteErrorsContext(ctx, c.Writer, apperror.New(CodeNotReady, NotReadyMessage,
				fmt.Errorf("readyz: %w", err)))
			return
		}
		jsonapi.WriteMeta(c.Writer, c.Request, http.StatusOK, gin.H{"status": "ready"})
	})

	// The origin guard first: a cross-site write is refused before anything
	// else looks at it.
	api := r.Group("/api", middleware.OriginGuard(sec.AllowedOrigins), middleware.JSONAPIMediaType())

	// Refresh and logout work off the refresh cookie and run on every open
	// tab, so they aren't IP-limited (an office or a mobile carrier puts many
	// users behind one IP, and a forged token fails the signature check before
	// the DB). Every other public route is behind the general per-IP limit,
	// a flood guard; register and login also behind the auth one, on top of
	// login's own failure limits. A new public route goes into guarded (or
	// limited when it touches credentials or sends email).
	public := api.Group("")
	{
		authrefresh.Route(public, h.Refresh)
		authlogout.Route(public, h.Logout)
	}
	guarded := public.Group("")
	guarded.Use(middleware.RateLimitByIP(sec.PublicIPLimit, publicIPLimitName))
	limited := guarded.Group("")
	limited.Use(middleware.RateLimitByIP(sec.AuthIPLimit, authIPLimitName))
	{
		authregister.Route(limited, h.Register)
		authlogin.Route(limited, h.Login)
		authloginotpverification.Route(limited, h.LoginOTPVerification)
		authloginotpresend.Route(limited, h.LoginOTPResend)
		authpasswordresetrequest.Route(limited, h.PasswordResetRequest)
		authpasswordreset.Route(limited, h.PasswordReset)
		authemailverification.Route(limited, h.EmailVerification)
	}

	authed := api.Group("")
	authed.Use(middleware.AccessTokenMiddleware(tokenMaker, accessStatus))
	{
		me.Route(authed, h.Me)
		authpasswordchange.Route(authed, h.PasswordChange)
		authemailverificationrequest.Route(authed, h.EmailVerificationRequest)
		sessionlist.Route(authed, h.ListSessions)
		sessionrevoke.Route(authed, h.RevokeSession)
		createnote.Route(authed, h.CreateNote)
		listnote.Route(authed, h.ListNote)
		detailnote.Route(authed, h.DetailNote)
		updatenote.Route(authed, h.UpdateNote)
		deletenote.Route(authed, h.DeleteNote)
	}

	admin := api.Group("/admin")
	admin.Use(
		middleware.AccessTokenMiddleware(tokenMaker, accessStatus),
		middleware.RequireRole(enum.RoleAdmin),
	)
	{
		adminuser.Route(admin, h.AdminUser)
	}

	return r, nil
}

// isNil reports whether v is nil, a nil pointer (or map, slice, func, chan)
// stored in an interface included: a typed nil (`var m *ratelimit.Memory`)
// passes `== nil` and would panic on first use.
func isNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan, reflect.Interface:
		return rv.IsNil()
	default:
		return false
	}
}
