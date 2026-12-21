package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// wantSecurityHeaders is decision 0027 written out, so a changed value fails
// here and not only in the list it is read from.
var wantSecurityHeaders = map[string]string{
	"X-Content-Type-Options":  "nosniff",
	"X-Frame-Options":         "DENY",
	"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'",
	"Referrer-Policy":         "no-referrer",
	"Cache-Control":           "no-store",
}

func TestSecurityHeaders_U(t *testing.T) {
	testCases := []struct {
		name      string
		path      string
		handler   gin.HandlerFunc
		wantCode  int
		wantCache string
	}{
		{name: "a successful answer carries every security header", path: "/x",
			handler: func(c *gin.Context) { c.String(http.StatusOK, "ok") }, wantCode: http.StatusOK, wantCache: "no-store"},
		{name: "an error the handler aborts with carries them too", path: "/x",
			handler: func(c *gin.Context) { c.AbortWithStatus(http.StatusForbidden) }, wantCode: http.StatusForbidden, wantCache: "no-store"},
		{name: "an unknown route carries them too", path: "/nope", wantCode: http.StatusNotFound, wantCache: "no-store"},
		{name: "a panic's 500 carries them too", path: "/x",
			handler: func(*gin.Context) { panic("boom") }, wantCode: http.StatusInternalServerError, wantCache: "no-store"},
		{name: "a handler that sets its own Cache-Control replaces no-store", path: "/x",
			handler: func(c *gin.Context) {
				c.Header("Cache-Control", "public, max-age=60")
				c.String(http.StatusOK, "ok")
			}, wantCode: http.StatusOK, wantCache: "public, max-age=60"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			r := gin.New()
			r.Use(SecurityHeaders(), gin.Recovery())
			if tc.handler != nil {
				r.GET("/x", tc.handler)
			}

			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))

			require.Equal(t, tc.wantCode, w.Code)
			for name, want := range wantSecurityHeaders {
				if name == "Cache-Control" {
					want = tc.wantCache
				}
				require.Equal(t, []string{want}, w.Header().Values(name), "%s: set once, to this value", name)
			}
		})
	}
}
