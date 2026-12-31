package middleware

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	internalsharedconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/enum"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestuser"
	"github.com/stretchr/testify/require"
)

// TestMiddleware_ErrorLogContext_U: RequireRole and JSONAPIMediaType log their
// refusals with the request's own context, so the "request rejected" record
// carries the request id and the caller that AccessTokenMiddleware put on it —
// a refused admin call names who was refused (logging.md: errors are written
// with handlerutil.RequestContext).
func TestMiddleware_ErrorLogContext_U(t *testing.T) {
	testCases := []struct {
		name       string
		mw         gin.HandlerFunc
		header     map[string]string
		body       string
		wantStatus int
		wantCode   string
	}{
		{name: "RequireRole's 403 names the refused caller", mw: RequireRole(enum.RoleAdmin),
			wantStatus: http.StatusForbidden, wantCode: "forbidden"},
		{name: "JSONAPIMediaType's 406 carries the request id and caller", mw: JSONAPIMediaType(),
			header: map[string]string{"Accept": "application/vnd.api+json; ext=x"}, wantStatus: http.StatusNotAcceptable, wantCode: "not_acceptable"},
		{name: "JSONAPIMediaType's 415 carries the request id and caller", mw: JSONAPIMediaType(),
			header: map[string]string{"Content-Type": "application/json"}, body: `{}`, wantStatus: http.StatusUnsupportedMediaType, wantCode: "unsupported_media_type"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			gin.SetMode(gin.TestMode)
			r := gin.New()
			// What RequestID and AccessTokenMiddleware leave behind, on the request's context only (no
			// X-Request-ID response header to fall back to).
			r.Use(func(c *gin.Context) {
				ctx := requestuser.With(requestid.With(c.Request.Context(), "req-42"), 7)
				c.Request = c.Request.WithContext(ctx)
				c.Set(internalsharedconstant.UserRoleKey, string(enum.RoleUser))
				c.Next()
			})
			r.Use(tc.mw)
			r.POST("/x", func(c *gin.Context) { c.Status(http.StatusTeapot) })

			req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(tc.body))
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantStatus, w.Code, w.Body.String())
			var rec map[string]any
			require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec), buf.String())
			require.Equal(t, "WARN", rec["level"])
			require.Equal(t, "request rejected", rec["msg"])
			require.Equal(t, tc.wantCode, rec["code"])
			require.Equal(t, "req-42", rec[requestid.Key], "the request id from the request's context")
			require.InDelta(t, 7, rec["user_id"], 0, "the caller from the request's context")
		})
	}
}
