package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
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
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	middlewaresqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/tracing"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/validation"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/mock/gomock"
)

// TestNewRouter_U checks each route reaches its handler behind the right
// middleware: public routes without a token, authed routes only with one,
// admin routes only for an admin.
func TestNewRouter_U(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ok := func(c *gin.Context) { c.Status(http.StatusTeapot) }

	testCases := []struct {
		name      string
		method    string
		path      string
		body      string // sent as application/json when set
		role      string // the stored role; "" => no token
		tokenRole string // the token's role claim; "" => the same as role
		expect    func(h *mocks)
		wantCode  int
		wantBody  string // exact body when set
	}{
		{name: "healthz is public and reports status + version", method: http.MethodGet, path: "/healthz", wantCode: http.StatusOK,
			wantBody: `{"jsonapi":{"version":"1.1"},"meta":{"status":"up","version":"test-version"},"links":{"self":"/healthz"}}`},
		{name: "an unknown route is a JSON:API 404", method: http.MethodGet, path: "/api/nope", wantCode: http.StatusNotFound},
		{name: "a trailing slash is a JSON:API 404, not a redirect", method: http.MethodGet, path: "/api/notes/", wantCode: http.StatusNotFound},
		{name: "a trailing slash on a write is a JSON:API 404, not a 307", method: http.MethodPost, path: "/api/auth/login/", wantCode: http.StatusNotFound},
		{name: "healthz with a trailing slash is a 404 too, not a redirect", method: http.MethodGet, path: "/healthz/", wantCode: http.StatusNotFound},
		{name: "a wrong method is a JSON:API 405", method: http.MethodPut, path: "/api/auth/login", wantCode: http.StatusMethodNotAllowed},
		{name: "a panic is a JSON:API 500", method: http.MethodGet, path: "/api/me", role: "user",
			expect:   func(h *mocks) { h.me.EXPECT().Get(gomock.Any()).Do(func(*gin.Context) { panic("boom") }) },
			wantCode: http.StatusInternalServerError},
		{name: "a non JSON:API body is a 415 before any handler", method: http.MethodPost, path: "/api/auth/login",
			body: `{}`, wantCode: http.StatusUnsupportedMediaType},
		{name: "register is public", method: http.MethodPost, path: "/api/auth/register",
			expect: func(h *mocks) { h.register.EXPECT().Register(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "login is public", method: http.MethodPost, path: "/api/auth/login",
			expect: func(h *mocks) { h.login.EXPECT().Login(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "resending a login code is public (no session exists yet)", method: http.MethodPost, path: "/api/auth/login-otp-resends",
			expect: func(h *mocks) { h.resendOTP.EXPECT().Resend(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "verifying a login code is public (no session exists yet)", method: http.MethodPost, path: "/api/auth/login-otp-verifications",
			expect: func(h *mocks) { h.loginOTP.EXPECT().Verify(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "refresh is public", method: http.MethodPost, path: "/api/auth/refresh",
			expect: func(h *mocks) { h.refresh.EXPECT().Refresh(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "forgot password is public", method: http.MethodPost, path: "/api/auth/password-reset-requests",
			expect: func(h *mocks) { h.resetReq.EXPECT().Request(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "reset password is public", method: http.MethodPost, path: "/api/auth/password-resets",
			expect: func(h *mocks) { h.reset.EXPECT().Reset(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "logout is public", method: http.MethodPost, path: "/api/auth/logout",
			expect: func(h *mocks) { h.logout.EXPECT().Logout(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "me needs a token", method: http.MethodGet, path: "/api/me", wantCode: http.StatusUnauthorized},
		{name: "me with a token", method: http.MethodGet, path: "/api/me", role: "user",
			expect: func(h *mocks) { h.me.EXPECT().Get(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "verifying an email is public", method: http.MethodPost, path: "/api/auth/email-verifications",
			expect: func(h *mocks) { h.verify.EXPECT().Verify(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "asking for a new verification link needs a token", method: http.MethodPost, path: "/api/me/email-verification-requests", wantCode: http.StatusUnauthorized},
		{name: "ask for a new verification link", method: http.MethodPost, path: "/api/me/email-verification-requests", role: "user",
			expect: func(h *mocks) { h.resend.EXPECT().Request(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "changing the password needs a token", method: http.MethodPost, path: "/api/auth/password-changes", wantCode: http.StatusUnauthorized},
		{name: "change password", method: http.MethodPost, path: "/api/auth/password-changes", role: "user",
			expect: func(h *mocks) { h.change.EXPECT().Change(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "my sessions need a token", method: http.MethodGet, path: "/api/me/sessions", wantCode: http.StatusUnauthorized},
		{name: "list my sessions", method: http.MethodGet, path: "/api/me/sessions", role: "user",
			expect: func(h *mocks) { h.sessions.EXPECT().List(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "signing a session out needs a token", method: http.MethodDelete, path: "/api/me/sessions/x", wantCode: http.StatusUnauthorized},
		{name: "sign a session out", method: http.MethodDelete, path: "/api/me/sessions/6a1f0c9e-3b52-4d8e-9a10-5c2e7f4b8d31", role: "user",
			expect: func(h *mocks) { h.revoke.EXPECT().Revoke(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "create note", method: http.MethodPost, path: "/api/notes", role: "user",
			expect: func(h *mocks) { h.create.EXPECT().Create(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "list notes", method: http.MethodGet, path: "/api/notes", role: "user",
			expect: func(h *mocks) { h.list.EXPECT().List(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "note detail", method: http.MethodGet, path: "/api/notes/1", role: "user",
			expect: func(h *mocks) { h.detail.EXPECT().Get(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "update note", method: http.MethodPatch, path: "/api/notes/1", role: "user",
			expect: func(h *mocks) { h.update.EXPECT().Update(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "delete note", method: http.MethodDelete, path: "/api/notes/1", role: "user",
			expect: func(h *mocks) { h.delete.EXPECT().Delete(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "admin route refuses a user", method: http.MethodGet, path: "/api/admin/users", role: "user", wantCode: http.StatusForbidden},
		{name: "admin route refuses a demoted admin: the token still says admin, the database says user",
			method: http.MethodGet, path: "/api/admin/users", role: "user", tokenRole: "admin", wantCode: http.StatusForbidden},
		{name: "admin route for a promoted user: the token still says user, the database says admin",
			method: http.MethodGet, path: "/api/admin/users", role: "admin", tokenRole: "user",
			expect: func(h *mocks) { h.adminUser.EXPECT().List(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "admin route for an admin", method: http.MethodGet, path: "/api/admin/users", role: "admin",
			expect: func(h *mocks) { h.adminUser.EXPECT().List(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
		{name: "admin update user refuses a user (403, the handler never runs)", method: http.MethodPatch, path: "/api/admin/users/2", role: "user",
			wantCode: http.StatusForbidden},
		{name: "admin update user", method: http.MethodPatch, path: "/api/admin/users/2", role: "admin",
			expect: func(h *mocks) { h.adminUser.EXPECT().Update(gomock.Any()).Do(ok) }, wantCode: http.StatusTeapot},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			h := newMocks(ctrl)
			if tc.expect != nil {
				tc.expect(h)
			}

			maker := jwttoken.NewMockM(ctrl)
			users := middlewaresqlc.NewMockQuerier(ctrl)
			if tc.role != "" {
				tokenRole := tc.tokenRole
				if tokenRole == "" {
					tokenRole = tc.role
				}
				maker.EXPECT().VerifyAccessToken("token").Return(
					jwt.MapClaims{"sub": float64(1), "role": tokenRole, "sid": "6a1f0c9e-3b52-4d8e-9a10-5c2e7f4b8d31"}, nil)
				users.EXPECT().GetAccessStatus(gomock.Any(), gomock.Any()).
					Return(middlewaresqlc.GetAccessStatusRow{IsActive: true, Role: tc.role, SessionLive: true}, nil)
			}

			r, err := NewRouter("test-version", maker, users, h.handlers(), Security{
				AuthIPLimit:   ratelimit.NewMemory(ratelimit.Rate{Burst: 100, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 100, Per: time.Minute}),
			})
			require.NoError(t, err)

			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.body != "" {
				req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
			}
			if tc.role != "" {
				req.Header.Set("Authorization", "Bearer token")
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			require.NotEmpty(t, w.Header().Get("X-Request-ID"), "every response carries a request id")
			for name, want := range wantSecurityHeaders {
				require.Equal(t, want, w.Header().Get(name), "every response carries %s (decision 0027)", name)
			}
			if tc.wantCode != http.StatusTeapot {
				require.Equal(t, jsonapi.MediaType, w.Header().Get("Content-Type"))
			}
			if tc.wantBody != "" {
				require.JSONEq(t, tc.wantBody, w.Body.String())
			}
		})
	}
}

// wantSecurityHeaders is decision 0027: every answer of the router, public,
// authenticated, error or panic, carries these.
var wantSecurityHeaders = map[string]string{
	"X-Content-Type-Options":  "nosniff",
	"X-Frame-Options":         "DENY",
	"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'",
	"Referrer-Policy":         "no-referrer",
	"Cache-Control":           "no-store",
}

// TestNewRouter_Security_U pins the base protection: register and login share
// one per-IP auth budget and also spend from the general per-IP budget,
// refresh and logout have none, authenticated routes aren't IP-limited, and
// the client IP comes from X-Forwarded-For only when the connection is a
// trusted proxy.
func TestNewRouter_Security_U(t *testing.T) {
	gin.SetMode(gin.TestMode)

	type call struct {
		method, path string
		remote       string // the connection's IP
		xff          string // X-Forwarded-For, "" = none
		wantCode     int
	}
	ok := func(c *gin.Context) { c.Status(http.StatusTeapot) }
	login := func(remote, xff string, want int) call {
		return call{method: http.MethodPost, path: "/api/auth/login", remote: remote, xff: xff, wantCode: want}
	}

	testCases := []struct {
		name    string
		trusted []string
		// publicBurst is the general per-IP limit (0 = 100, out of the way);
		// the auth limit is 2 per window unless authBurst is set.
		publicBurst, authBurst int
		calls                  []call
	}{
		{name: "login past the per-IP limit is a 429", calls: []call{
			login("10.0.0.1", "", http.StatusTeapot), login("10.0.0.1", "", http.StatusTeapot),
			login("10.0.0.1", "", http.StatusTooManyRequests),
		}},
		{name: "register past the per-IP limit is a 429", calls: []call{
			{method: http.MethodPost, path: "/api/auth/register", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/register", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/register", remote: "10.0.0.1", wantCode: http.StatusTooManyRequests},
		}},
		{name: "register and login share one per-IP budget", calls: []call{
			{method: http.MethodPost, path: "/api/auth/register", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/register", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			login("10.0.0.1", "", http.StatusTooManyRequests),
		}},
		{name: "register and login also spend from the general per-IP budget", publicBurst: 2, authBurst: 100, calls: []call{
			{method: http.MethodPost, path: "/api/auth/register", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			login("10.0.0.1", "", http.StatusTeapot),
			login("10.0.0.1", "", http.StatusTooManyRequests),
		}},
		{name: "forgot / reset password share the auth per-IP budget with login", calls: []call{
			{method: http.MethodPost, path: "/api/auth/password-reset-requests", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/password-resets", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			login("10.0.0.1", "", http.StatusTooManyRequests),
		}},
		{name: "resending a login code shares the auth per-IP budget with login (it sends email)", calls: []call{
			{method: http.MethodPost, path: "/api/auth/login-otp-resends", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/login-otp-resends", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			login("10.0.0.1", "", http.StatusTooManyRequests),
		}},
		{name: "verifying a login code shares the auth per-IP budget with login (it takes a credential, the code)", calls: []call{
			{method: http.MethodPost, path: "/api/auth/login-otp-verifications", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/login-otp-verifications", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			login("10.0.0.1", "", http.StatusTooManyRequests),
		}},
		{name: "verifying an email shares the auth per-IP budget with login (it takes a one-time token)", calls: []call{
			{method: http.MethodPost, path: "/api/auth/email-verifications", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/email-verifications", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			login("10.0.0.1", "", http.StatusTooManyRequests),
		}},
		{name: "the general budget is per IP", publicBurst: 1, authBurst: 100, calls: []call{
			login("10.0.0.1", "", http.StatusTeapot), login("10.0.0.1", "", http.StatusTooManyRequests),
			login("10.0.0.2", "", http.StatusTeapot),
		}},
		{name: "refresh is not limited by the general per-IP budget either", publicBurst: 1, calls: []call{
			{method: http.MethodPost, path: "/api/auth/refresh", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/refresh", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/refresh", remote: "10.0.0.1", wantCode: http.StatusTeapot},
		}},
		{name: "logout is not limited by the general per-IP budget either", publicBurst: 1, calls: []call{
			{method: http.MethodPost, path: "/api/auth/logout", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/logout", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/logout", remote: "10.0.0.1", wantCode: http.StatusTeapot},
		}},
		{name: "an authenticated route is not IP-limited (401 without a token, never 429)", publicBurst: 1, authBurst: 1, calls: []call{
			{method: http.MethodGet, path: "/api/me", remote: "10.0.0.1", wantCode: http.StatusUnauthorized},
			{method: http.MethodGet, path: "/api/me", remote: "10.0.0.1", wantCode: http.StatusUnauthorized},
			{method: http.MethodGet, path: "/api/me", remote: "10.0.0.1", wantCode: http.StatusUnauthorized},
		}},
		{name: "refresh is never IP-limited (every open tab calls it)", calls: []call{
			{method: http.MethodPost, path: "/api/auth/refresh", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/refresh", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/refresh", remote: "10.0.0.1", wantCode: http.StatusTeapot},
		}},
		{name: "logout is never IP-limited", calls: []call{
			{method: http.MethodPost, path: "/api/auth/logout", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/logout", remote: "10.0.0.1", wantCode: http.StatusTeapot},
			{method: http.MethodPost, path: "/api/auth/logout", remote: "10.0.0.1", wantCode: http.StatusTeapot},
		}},
		{name: "with no trusted proxy a forged X-Forwarded-For doesn't escape the limit", calls: []call{
			login("10.0.0.1", "1.1.1.1", http.StatusTeapot), login("10.0.0.1", "2.2.2.2", http.StatusTeapot),
			login("10.0.0.1", "3.3.3.3", http.StatusTooManyRequests),
		}},
		{name: "TRUSTED_PROXIES=none (any case) trusts no peer: a forged X-Forwarded-For doesn't escape the limit (decision 0021, amended 2026-12-31)",
			trusted: []string{" None "}, calls: []call{
				login("10.0.0.1", "1.1.1.1", http.StatusTeapot), login("10.0.0.1", "2.2.2.2", http.StatusTeapot),
				login("10.0.0.1", "3.3.3.3", http.StatusTooManyRequests),
			}},
		{name: "an untrusted peer's X-Forwarded-For is ignored even when proxies are configured", trusted: []string{"10.0.0.9"}, calls: []call{
			login("10.0.0.1", "1.1.1.1", http.StatusTeapot), login("10.0.0.1", "2.2.2.2", http.StatusTeapot),
			login("10.0.0.1", "3.3.3.3", http.StatusTooManyRequests),
		}},
		{name: "behind a trusted proxy each forwarded client has its own budget", trusted: []string{"10.0.0.0/24"}, calls: []call{
			login("10.0.0.9", "1.1.1.1", http.StatusTeapot), login("10.0.0.9", "1.1.1.1", http.StatusTeapot),
			login("10.0.0.9", "2.2.2.2", http.StatusTeapot),
			login("10.0.0.9", "1.1.1.1", http.StatusTooManyRequests),
		}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			h := newMocks(ctrl)
			h.register.EXPECT().Register(gomock.Any()).Do(ok).AnyTimes()
			h.login.EXPECT().Login(gomock.Any()).Do(ok).AnyTimes()
			h.loginOTP.EXPECT().Verify(gomock.Any()).Do(ok).AnyTimes()
			h.resendOTP.EXPECT().Resend(gomock.Any()).Do(ok).AnyTimes()
			h.refresh.EXPECT().Refresh(gomock.Any()).Do(ok).AnyTimes()
			h.logout.EXPECT().Logout(gomock.Any()).Do(ok).AnyTimes()
			h.resetReq.EXPECT().Request(gomock.Any()).Do(ok).AnyTimes()
			h.reset.EXPECT().Reset(gomock.Any()).Do(ok).AnyTimes()
			h.verify.EXPECT().Verify(gomock.Any()).Do(ok).AnyTimes()

			publicBurst, authBurst := tc.publicBurst, tc.authBurst
			if publicBurst == 0 {
				publicBurst = 100
			}
			if authBurst == 0 {
				authBurst = 2
			}
			r, err := NewRouter("test-version", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), h.handlers(),
				Security{
					TrustedProxies: tc.trusted,
					AuthIPLimit:    ratelimit.NewMemory(ratelimit.Rate{Burst: authBurst, Per: time.Minute}),
					PublicIPLimit:  ratelimit.NewMemory(ratelimit.Rate{Burst: publicBurst, Per: time.Minute}),
				})
			require.NoError(t, err)

			for i, c := range tc.calls {
				req := httptest.NewRequest(c.method, c.path, nil)
				req.RemoteAddr = c.remote + ":4321"
				if c.xff != "" {
					req.Header.Set("X-Forwarded-For", c.xff)
				}
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				require.Equal(t, c.wantCode, w.Code, "call %d: %s", i, w.Body.String())
			}
		})
	}
}

// TestNewRouter_CORS_U pins where CORS and the origin guard sit: CORS on the
// engine, so a browser preflight on an /api route (which declares no OPTIONS)
// is answered by CORS, not by the 405 handler; the guard first on /api.
func TestNewRouter_CORS_U(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testCases := []struct {
		name        string
		allowed     []string // nil = https://app.example.com listed
		method      string   // "" = a preflight (OPTIONS + Access-Control-Request-Method)
		origin      string
		contentType string // "" = application/vnd.api+json
		wantCode    int
		wantOrigin  string
		wantDetail  string
	}{
		{name: "a preflight on login from a listed origin reaches CORS (204, not 405)",
			origin: "https://app.example.com", wantCode: http.StatusNoContent, wantOrigin: "https://app.example.com"},
		{name: "a preflight on login from an unlisted origin is CORS's 403, not 405",
			origin: "https://evil.example", wantCode: http.StatusForbidden},
		{name: "the origin guard runs before media-type negotiation (an unlisted origin with a wrong Content-Type gets the 403, not the 415)",
			method: http.MethodPost, origin: "https://evil.example", contentType: "text/plain", wantCode: http.StatusForbidden,
			wantDetail: "This request didn't come from an allowed origin."},
		{name: "a write from a listed origin passes the guard and reaches the handler",
			method: http.MethodPost, origin: "https://app.example.com", wantCode: http.StatusTeapot,
			wantOrigin: "https://app.example.com"},
		{name: "ALLOWED_ORIGINS=none: a preflight is CORS's 403 with no CORS header (decision 0021)",
			allowed: []string{"none"}, origin: "https://app.example.com", wantCode: http.StatusForbidden},
		{name: "ALLOWED_ORIGINS=none: a write carrying an Origin is the guard's 403, the handler never runs",
			allowed: []string{"none"}, method: http.MethodPost, origin: "https://app.example.com", wantCode: http.StatusForbidden,
			wantDetail: "This request didn't come from an allowed origin."},
		{name: "ALLOWED_ORIGINS=none: a write without Origin (a server, curl) reaches the handler",
			allowed: []string{"none"}, method: http.MethodPost, wantCode: http.StatusTeapot},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			h := newMocks(ctrl)
			h.login.EXPECT().Login(gomock.Any()).Do(func(c *gin.Context) { c.Status(http.StatusTeapot) }).AnyTimes()
			allowed := tc.allowed
			if allowed == nil {
				allowed = []string{"https://app.example.com"}
			}
			r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), h.handlers(),
				Security{
					AuthIPLimit:    ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute}),
					PublicIPLimit:  ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute}),
					AllowedOrigins: allowed,
				})
			require.NoError(t, err)

			method, contentType := tc.method, tc.contentType
			if method == "" {
				method = http.MethodOptions
			}
			if contentType == "" {
				contentType = jsonapi.MediaType
			}
			req := httptest.NewRequest(method, "/api/auth/login", strings.NewReader(`{}`))
			if tc.origin != "" { // an empty Origin header is itself refused by the guard
				req.Header.Set("Origin", tc.origin)
			}
			req.Header.Set("Content-Type", contentType)
			if tc.method == "" {
				req.Header.Set("Access-Control-Request-Method", http.MethodPost)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			if tc.wantDetail != "" {
				require.Contains(t, w.Body.String(), tc.wantDetail)
			}
			require.Equal(t, tc.wantOrigin, w.Header().Get("Access-Control-Allow-Origin"))
			require.NotEmpty(t, w.Header().Get("X-Request-ID"), "CORS runs after RequestID")
			for name, want := range wantSecurityHeaders {
				require.Equal(t, want, w.Header().Get(name), "a CORS answer, a preflight included, carries %s (decision 0027)", name)
			}
		})
	}
}

func TestNewRouter_SecurityErrors_U(t *testing.T) {
	testCases := []struct {
		name    string
		sec     Security
		wantErr string
	}{
		{name: "no auth IP limit: refused, the auth routes must never run unlimited",
			sec: Security{}, wantErr: "AuthIPLimit is required"},
		{name: "a trusted proxy gin can't parse is refused",
			sec: Security{TrustedProxies: []string{"not-an-ip"}, AuthIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute})}, wantErr: "trusted proxies"},
		{name: "none next to a proxy is refused, not read as trust none or trust the proxy",
			sec: Security{TrustedProxies: []string{"none", "10.0.0.1"}, AuthIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute})}, wantErr: "trusted proxies"},
		{name: "none after a proxy is refused too",
			sec: Security{TrustedProxies: []string{"10.0.0.1", "none"}, AuthIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute})}, wantErr: "trusted proxies"},
		{name: "none twice is refused, not read as trust none",
			sec: Security{TrustedProxies: []string{"none", "none"}, AuthIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute})}, wantErr: "trusted proxies"},
		{name: "no general IP limit: refused, the public routes must never run unlimited",
			sec: Security{AuthIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute})}, wantErr: "PublicIPLimit is required"},
		{name: "a typed-nil auth IP limit (a nil *Memory in the interface) is refused like a missing one, not a panic later",
			sec:     Security{AuthIPLimit: (*ratelimit.Memory)(nil), PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute})},
			wantErr: "AuthIPLimit is required"},
		{name: "a typed-nil general IP limit is refused like a missing one",
			sec:     Security{AuthIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}), PublicIPLimit: (*ratelimit.Memory)(nil)},
			wantErr: "PublicIPLimit is required"},
		{name: "a negative body limit is refused, not read as no limit",
			sec: Security{AuthIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}), MaxBodyBytes: -1},
			wantErr: "Security.MaxBodyBytes -1 is negative"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), newMocks(ctrl).handlers(), tc.sec)
			require.ErrorContains(t, err, tc.wantErr)
			require.Nil(t, r)
		})
	}
	t.Run("no readiness check: refused, /readyz must never be missing or answer ready blind", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		h := newMocks(ctrl).handlers()
		h.Ready = nil
		limit := ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute})
		r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), h,
			Security{AuthIPLimit: limit, PublicIPLimit: limit})
		require.ErrorContains(t, err, "Handlers.Ready is required")
		require.Nil(t, r)
	})
}

func TestNewRouter_Readyz_U(t *testing.T) {
	cause := errors.New("dial tcp 10.0.0.9:5432: connect: connection refused")
	testCases := []struct {
		name     string
		ready    func(ctx context.Context) error
		wantCode int
		wantBody string
		wantLog  string // a substring of the log; "" = no error record
	}{
		{name: "the database answers: 200 ready", ready: func(context.Context) error { return nil },
			wantCode: http.StatusOK, wantBody: `{"jsonapi":{"version":"1.1"},"meta":{"status":"ready"},"links":{"self":"/readyz"}}`},
		{name: "the database doesn't answer: 503 not_ready, the cause in the log only", ready: func(context.Context) error { return cause },
			wantCode: http.StatusServiceUnavailable, wantLog: "connection refused"},
		{name: "the check is bounded: it gets a deadline of at most readyTimeout", ready: func(ctx context.Context) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > readyTimeout {
				return errors.New("no deadline, or a longer one")
			}
			return nil
		}, wantCode: http.StatusOK},
		{name: "a check that runs into its deadline is a 503", ready: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}, wantCode: http.StatusServiceUnavailable, wantLog: "context deadline exceeded"},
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
			h := newMocks(ctrl).handlers()
			h.Ready = tc.ready
			limit := ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute})
			r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), h,
				Security{AuthIPLimit: limit, PublicIPLimit: limit})
			require.NoError(t, err)

			ctx, cancel := context.WithTimeout(context.Background(), readyTimeout+3*time.Second)
			defer cancel()
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil).WithContext(ctx))

			require.Equal(t, tc.wantCode, w.Code)
			require.NotEmpty(t, w.Header().Get("X-Request-ID"))
			require.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
			if tc.wantBody != "" {
				require.JSONEq(t, tc.wantBody, w.Body.String())
			}
			if tc.wantCode == http.StatusServiceUnavailable {
				var doc struct {
					Errors []struct{ Status, Code, Detail string } `json:"errors"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
				require.Len(t, doc.Errors, 1)
				require.Equal(t, "503", doc.Errors[0].Status)
				require.Equal(t, "not_ready", doc.Errors[0].Code)
				require.Equal(t, NotReadyMessage, doc.Errors[0].Detail)
				require.NotContains(t, w.Body.String(), "10.0.0.9", "the cause never reaches the client")
				require.NotContains(t, w.Body.String(), "deadline")
				require.Contains(t, buf.String(), `"msg":"request failed"`)
				require.Contains(t, buf.String(), tc.wantLog)
			} else {
				require.NotContains(t, buf.String(), `"level":"ERROR"`)
			}
		})
	}
}

type mocks struct {
	register  *authregister.MockH
	login     *authlogin.MockH
	loginOTP  *authloginotpverification.MockH
	resendOTP *authloginotpresend.MockH
	refresh   *authrefresh.MockH
	logout    *authlogout.MockH
	resetReq  *authpasswordresetrequest.MockH
	reset     *authpasswordreset.MockH
	change    *authpasswordchange.MockH
	verify    *authemailverification.MockH
	resend    *authemailverificationrequest.MockH
	me        *me.MockH
	sessions  *sessionlist.MockH
	revoke    *sessionrevoke.MockH
	create    *createnote.MockH
	list      *listnote.MockH
	detail    *detailnote.MockH
	update    *updatenote.MockH
	delete    *deletenote.MockH
	adminUser *adminuser.MockH
}

func newMocks(ctrl *gomock.Controller) *mocks {
	return &mocks{
		register:  authregister.NewMockH(ctrl),
		login:     authlogin.NewMockH(ctrl),
		loginOTP:  authloginotpverification.NewMockH(ctrl),
		resendOTP: authloginotpresend.NewMockH(ctrl),
		refresh:   authrefresh.NewMockH(ctrl),
		logout:    authlogout.NewMockH(ctrl),
		resetReq:  authpasswordresetrequest.NewMockH(ctrl),
		reset:     authpasswordreset.NewMockH(ctrl),
		change:    authpasswordchange.NewMockH(ctrl),
		verify:    authemailverification.NewMockH(ctrl),
		resend:    authemailverificationrequest.NewMockH(ctrl),
		me:        me.NewMockH(ctrl),
		sessions:  sessionlist.NewMockH(ctrl),
		revoke:    sessionrevoke.NewMockH(ctrl),
		create:    createnote.NewMockH(ctrl),
		list:      listnote.NewMockH(ctrl),
		detail:    detailnote.NewMockH(ctrl),
		update:    updatenote.NewMockH(ctrl),
		delete:    deletenote.NewMockH(ctrl),
		adminUser: adminuser.NewMockH(ctrl),
	}
}

func (m *mocks) handlers() Handlers {
	return Handlers{
		Register:                 m.register,
		Login:                    m.login,
		LoginOTPVerification:     m.loginOTP,
		LoginOTPResend:           m.resendOTP,
		Refresh:                  m.refresh,
		Logout:                   m.logout,
		PasswordResetRequest:     m.resetReq,
		PasswordReset:            m.reset,
		PasswordChange:           m.change,
		EmailVerification:        m.verify,
		EmailVerificationRequest: m.resend,
		Me:                       m.me,
		ListSessions:             m.sessions,
		RevokeSession:            m.revoke,
		CreateNote:               m.create,
		ListNote:                 m.list,
		DetailNote:               m.detail,
		UpdateNote:               m.update,
		DeleteNote:               m.delete,
		AdminUser:                m.adminUser,
		Ready:                    func(context.Context) error { return nil },
	}
}

// TestNewRouter_PanicHook_U: a request's panic reaches the panic hook (main's
// ops alert) with the request's id.
func TestNewRouter_PanicHook_U(t *testing.T) {
	gin.SetMode(gin.TestMode)
	testCases := []struct {
		name string
	}{
		{name: "a handler panic: 500 to the client, the hook gets the value and the request id"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			type report struct {
				recovered any
				requestID string
			}
			got := make(chan report, 1)
			utility.SetPanicHook(func(ctx context.Context, recovered any) {
				got <- report{recovered: recovered, requestID: requestid.FromContext(ctx)}
			})
			defer utility.SetPanicHook(nil)

			ctrl := gomock.NewController(t)
			h := newMocks(ctrl)
			h.register.EXPECT().Register(gomock.Any()).Do(func(*gin.Context) { panic("boom") })
			r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), h.handlers(), Security{
				AuthIPLimit:   ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute}),
			})
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/api/auth/register", nil)
			req.Header.Set("X-Request-ID", "req-42")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, http.StatusInternalServerError, w.Code)
			rep := <-got
			require.Equal(t, "boom", rep.recovered)
			require.Equal(t, "req-42", rep.requestID)
		})
	}
}

// TestNewRouter_PanicLogsNoRequestHeaders_U: in debug mode (ENVIRONMENT=development), where gin's own recovery dumps
// the request's headers, a panic's records hold none of them: not the session cookies, not the bearer token.
func TestNewRouter_PanicLogsNoRequestHeaders_U(t *testing.T) {
	testCases := []struct {
		name     string
		mode     string
		panicked any
		wantCode int
		wantMsg  string
	}{
		{name: "debug mode: neither the log nor gin's error writer holds a header", mode: gin.DebugMode,
			panicked: "boom", wantCode: http.StatusInternalServerError, wantMsg: "panic recovered"},
		{name: "release mode: the same", mode: gin.ReleaseMode,
			panicked: "boom", wantCode: http.StatusInternalServerError, wantMsg: "panic recovered"},
		{name: "release mode, a broken pipe (gin dumps the headers there in any mode): the same", mode: gin.ReleaseMode,
			panicked: fmt.Errorf("write: %w", syscall.EPIPE), wantCode: http.StatusOK, wantMsg: "request: client connection closed"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(tc.mode)
			defer gin.SetMode(gin.TestMode)
			var ginOut bytes.Buffer
			prevErr, prevOut := gin.DefaultErrorWriter, gin.DefaultWriter
			gin.DefaultErrorWriter, gin.DefaultWriter = &ginOut, io.Discard
			defer func() { gin.DefaultErrorWriter, gin.DefaultWriter = prevErr, prevOut }()
			var logOut bytes.Buffer
			l, err := logging.New(&logOut, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prevLog := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prevLog)

			ctrl := gomock.NewController(t)
			h := newMocks(ctrl)
			h.register.EXPECT().Register(gomock.Any()).Do(func(*gin.Context) { panic(tc.panicked) })
			r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), h.handlers(), Security{
				AuthIPLimit:   ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute}),
			})
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/api/auth/register", nil)
			req.Header.Set("Cookie", "app-access-token=secret-access; app-refresh-token=secret-refresh")
			req.Header.Set("Authorization", "Bearer secret-bearer")
			req.Header.Set("X-API-Key", "secret-api-key-0123456789abcdef0123")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code)
			require.Contains(t, logOut.String(), `"msg":"`+tc.wantMsg+`"`)
			for _, out := range []string{ginOut.String(), logOut.String()} {
				for _, secret := range []string{"secret-access", "secret-refresh", "secret-bearer", "secret-api-key", "Cookie:"} {
					require.NotContains(t, out, secret)
				}
			}
		})
	}
}

// countingRecorder is an ActivityRecorder that counts rows; its nil pointer
// panics if used.
type countingRecorder struct{ rows int }

func (r *countingRecorder) Record(middleware.Activity) { r.rows++ }

func TestNewRouter_ActivityRecorder_U(t *testing.T) {
	live := &countingRecorder{}
	testCases := []struct {
		name     string
		recorder middleware.ActivityRecorder
		wantRows int
	}{
		{name: "a recorder set: every request is recorded", recorder: live, wantRows: 1},
		{name: "a typed-nil recorder reads as none: the router serves requests without an activity log, no panic",
			recorder: (*countingRecorder)(nil)},
		{name: "no recorder: no activity log", recorder: nil},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			limit := ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute})
			r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), newMocks(ctrl).handlers(),
				Security{AuthIPLimit: limit, PublicIPLimit: limit, ActivityRecorder: tc.recorder})
			require.NoError(t, err)

			w := httptest.NewRecorder()
			require.NotPanics(t, func() { r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/nowhere", nil)) })
			require.Equal(t, http.StatusNotFound, w.Code)
			if rec, ok := tc.recorder.(*countingRecorder); ok && rec != nil {
				require.Equal(t, tc.wantRows, rec.rows)
			}
		})
	}
}

func TestNewRouter_Metrics_U(t *testing.T) {
	ok := func(c *gin.Context) { c.Status(http.StatusTeapot) }
	testCases := []struct {
		name      string
		method    string
		path      string
		expect    func(h *mocks)
		wantRoute string
		wantCode  int
		wantDelta float64
	}{
		{name: "a declared route is counted under its template", method: http.MethodPost, path: "/api/auth/refresh",
			expect:    func(h *mocks) { h.refresh.EXPECT().Refresh(gomock.Any()).Do(ok) },
			wantRoute: "/api/auth/refresh", wantCode: http.StatusTeapot, wantDelta: 1},
		{name: "an unknown path is counted as unmatched, never under the path itself", method: http.MethodGet,
			path: "/api/nowhere/12345", wantRoute: middleware.UnmatchedRoute, wantCode: http.StatusNotFound, wantDelta: 1},
		{name: "/healthz isn't counted (the healthcheck's probe would dilute the error rate and latency)", method: http.MethodGet,
			path: "/healthz", wantRoute: "/healthz", wantCode: http.StatusOK, wantDelta: 0},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			limit := ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute})
			h := newMocks(ctrl)
			if tc.expect != nil {
				tc.expect(h)
			}
			r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), h.handlers(),
				Security{AuthIPLimit: limit, PublicIPLimit: limit})
			require.NoError(t, err)
			counter := metrics.HTTPRequests.WithLabelValues(tc.method, tc.wantRoute, strconv.Itoa(tc.wantCode))
			before := testutil.ToFloat64(counter)

			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("Accept", "application/vnd.api+json")
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code)
			require.InDelta(t, before+tc.wantDelta, testutil.ToFloat64(counter), 0)
		})
	}
}

func TestIsNil_U(t *testing.T) {
	var nilMemory *ratelimit.Memory
	var nilMap map[string]int
	var nilFunc func()
	testCases := []struct {
		name string
		v    any
		want bool
	}{
		{name: "untyped nil", v: nil, want: true},
		{name: "a nil pointer in an interface (typed nil)", v: nilMemory, want: true},
		{name: "a nil map", v: nilMap, want: true},
		{name: "a nil func", v: nilFunc, want: true},
		{name: "a live pointer", v: ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Minute}), want: false},
		{name: "a struct value (a kind that can't be nil)", v: struct{}{}, want: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isNil(tc.v))
		})
	}
}

// TestNewRouter_BodyLimit_U runs the real register handler behind the router:
// a body over Security.MaxBodyBytes (decision 0031) is a JSON:API 413 with every
// header the router promises, and the service never runs; 0 means the 1 MiB
// default.
func TestNewRouter_BodyLimit_U(t *testing.T) {
	gin.SetMode(gin.TestMode)
	require.NoError(t, validation.RegisterGinValidators())
	const doc = `{"data":{"type":"users","attributes":{"name":"Ann","email":"ann@example.com","password":"password123"}}}`
	// sized pads doc with leading whitespace (still valid JSON) to n bytes.
	sized := func(n int) string { return strings.Repeat(" ", n-len(doc)) + doc }

	testCases := []struct {
		name     string
		maxBody  int64
		body     string
		chunked  bool // no Content-Length, as a streamed body
		wantCode int
		// wantLimit is the limit the 413 names; 0 = the service runs.
		wantLimit int64
	}{
		{name: "a declared body over the limit: 413 naming the limit, the service never runs",
			maxBody: 2048, body: sized(4096), wantCode: http.StatusRequestEntityTooLarge, wantLimit: 2048},
		{name: "a streamed body over the limit: the same 413, the service never runs",
			maxBody: 2048, body: sized(4096), chunked: true, wantCode: http.StatusRequestEntityTooLarge, wantLimit: 2048},
		{name: "a body of exactly the limit reaches the service",
			maxBody: 2048, body: sized(2048), wantCode: http.StatusConflict},
		{name: "no limit set: 1 MiB by default, one byte over is the 413",
			body: sized(1<<20 + 1), wantCode: http.StatusRequestEntityTooLarge, wantLimit: 1 << 20},
		{name: "no limit set: a body of exactly 1 MiB reaches the service",
			body: sized(1 << 20), wantCode: http.StatusConflict},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			svc := authregister.NewMockS(ctrl)
			if tc.wantLimit == 0 {
				svc.EXPECT().Register(gomock.Any(), gomock.Any()).
					Return(apperror.New(apperror.CodeConflict, "taken", nil))
			}
			h := newMocks(ctrl).handlers()
			h.Register = authregister.NewHandler(svc)
			limit := ratelimit.NewMemory(ratelimit.Rate{Burst: 100, Per: time.Minute})
			r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), h,
				Security{AuthIPLimit: limit, PublicIPLimit: limit, MaxBodyBytes: tc.maxBody})
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", jsonapi.MediaType)
			if tc.chunked {
				req.Body = io.NopCloser(req.Body) // hides the length
				req.ContentLength = -1
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			require.Equal(t, jsonapi.MediaType, w.Header().Get("Content-Type"))
			require.NotEmpty(t, w.Header().Get("X-Request-ID"))
			for name, want := range wantSecurityHeaders {
				require.Equal(t, want, w.Header().Get(name), "%s on the 413 too (decision 0027)", name)
			}
			if tc.wantLimit == 0 {
				return
			}
			var errDoc jsonapi.ErrorDocument
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &errDoc))
			require.Len(t, errDoc.Errors, 1)
			require.Equal(t, "request_too_large", errDoc.Errors[0].Code)
			require.Equal(t, fmt.Sprintf("The request body is larger than this endpoint accepts (%d bytes).", tc.wantLimit),
				errDoc.Errors[0].Detail)
		})
	}
}

// TestNewRouter_Tracing_U: with a tracer provider every request is a span and its logs carry the trace; without one
// (OTEL_EXPORTER_OTLP_ENDPOINT unset) nothing is traced and a client's traceparent never reaches the logs (decision
// 0049).
func TestNewRouter_Tracing_U(t *testing.T) {
	const clientTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	testCases := []struct {
		name     string
		tracing  bool
		wantSpan bool
	}{
		{name: "tracing on: the request is a span, its access log carries the span's trace", tracing: true, wantSpan: true},
		{name: "tracing off: no span, and the client's trace id is in no log", tracing: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			rec := tracetest.NewSpanRecorder()
			sec := Security{AuthIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute}),
				PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: 10, Per: time.Minute})}
			if tc.tracing {
				sec.TracerProvider = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec), sdktrace.WithSampler(tracing.Sampler(1)))
			}
			ctrl := gomock.NewController(t)
			r, err := NewRouter("v", jwttoken.NewMockM(ctrl), middlewaresqlc.NewMockQuerier(ctrl), newMocks(ctrl).handlers(), sec)
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodGet, "/no/such/route", nil) // the access log writes the 404
			req.Header.Set("Traceparent", "00-"+clientTrace+"-00f067aa0ba902b7-01")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusNotFound, w.Code)

			if !tc.wantSpan {
				require.Empty(t, rec.Ended())
				require.NotContains(t, buf.String(), clientTrace)
				require.NotContains(t, buf.String(), `"trace_id"`)
				return
			}
			spans := rec.Ended()
			require.Len(t, spans, 1)
			require.Equal(t, clientTrace, spans[0].SpanContext().TraceID().String())
			require.Contains(t, buf.String(), `"trace_id":"`+clientTrace+`"`)
			require.Contains(t, buf.String(), `"span_id":"`+spans[0].SpanContext().SpanID().String()+`"`)
		})
	}
}
