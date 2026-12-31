package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestuser"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
)

// secretCookie is what a request carries that must never reach a log.
const secretCookie = "app-access-token=eyJ.secret-access.token; app-refresh-token=secret-refresh-token"

func TestRecovery_U(t *testing.T) {
	testCases := []struct {
		name       string
		handler    gin.HandlerFunc
		wantStatus int
		wantBody   string // a 500: a substring; else the whole body
		wantLevel  string
		wantMsg    string
		wantStack  bool
		wantHook   bool
		// clientGone cancels the request's ctx before the handler runs (the client hung up).
		clientGone bool
	}{
		{name: "a request with no panic passes through untouched: its answer, no log record, no alert",
			handler:    func(c *gin.Context) { c.String(http.StatusOK, "ok") },
			wantStatus: http.StatusOK, wantBody: "ok"},
		{name: "a handler panic is a JSON:API 500, logged once with its stack and reported",
			handler:    func(*gin.Context) { panic("boom") },
			wantStatus: http.StatusInternalServerError, wantBody: `"code":"internal_error"`,
			wantLevel: "ERROR", wantMsg: "panic recovered", wantStack: true, wantHook: true},
		{name: "a handler panic on a request whose client hung up is still a 500, not 499: a server bug (decision 0046)",
			handler:    func(*gin.Context) { panic("boom") },
			clientGone: true,
			wantStatus: http.StatusInternalServerError, wantBody: `"status":"500"`,
			wantLevel: "ERROR", wantMsg: "panic recovered", wantStack: true, wantHook: true},
		{name: "a panic with an error value is the same 500",
			handler:    func(*gin.Context) { panic(fmt.Errorf("nil map")) },
			wantStatus: http.StatusInternalServerError, wantBody: `"code":"internal_error"`,
			wantLevel: "ERROR", wantMsg: "panic recovered", wantStack: true, wantHook: true},
		{name: "a panic after the response started adds nothing to it, still logged and reported",
			handler: func(c *gin.Context) {
				c.String(http.StatusOK, "partial")
				panic("late")
			},
			wantStatus: http.StatusOK, wantBody: "partial",
			wantLevel: "ERROR", wantMsg: "panic recovered", wantStack: true, wantHook: true},
		{name: "a client that hung up (broken pipe) is a warning: nothing written, no stack, no alert",
			handler:    func(*gin.Context) { panic(fmt.Errorf("write: %w", syscall.EPIPE)) },
			wantStatus: http.StatusOK, wantBody: "",
			wantLevel: "WARN", wantMsg: "request: client connection closed"},
		{name: "a connection reset by the client is the same warning",
			handler:    func(*gin.Context) { panic(fmt.Errorf("read: %w", syscall.ECONNRESET)) },
			wantStatus: http.StatusOK, wantBody: "",
			wantLevel: "WARN", wantMsg: "request: client connection closed"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			hooked := make(chan string, 1)
			utility.SetPanicHook(func(ctx context.Context, _ any) { hooked <- requestid.FromContext(ctx) })
			defer utility.SetPanicHook(nil)

			// Debug mode: gin's own recovery dumps the request's headers in it.
			gin.SetMode(gin.DebugMode)
			defer gin.SetMode(gin.TestMode)
			r := gin.New()
			r.Use(RequestID(), func(c *gin.Context) {
				// The signed-in caller, as AccessTokenMiddleware puts it on the request context.
				c.Request = c.Request.WithContext(requestuser.With(c.Request.Context(), 42))
			}, Recovery())
			r.GET("/x", tc.handler)

			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			req.Header.Set("X-Request-ID", "req-7")
			req.Header.Set("Cookie", secretCookie)
			req.Header.Set("Authorization", "Bearer secret-bearer-token")
			req.Header.Set("X-API-Key", "secret-api-key-0123456789abcdef0123")
			if tc.clientGone {
				gone, hangUp := context.WithCancel(req.Context())
				hangUp()
				req = req.WithContext(gone)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantStatus, w.Code)
			if tc.wantStatus == http.StatusInternalServerError {
				require.Contains(t, w.Body.String(), tc.wantBody)
				require.Equal(t, "application/vnd.api+json", w.Header().Get("Content-Type"))
			} else {
				require.Equal(t, tc.wantBody, w.Body.String(), "nothing is added to what was written")
			}
			if tc.wantStatus == http.StatusInternalServerError {
				require.NotContains(t, w.Body.String(), "boom", "the panic value never reaches the client")
				require.NotContains(t, w.Body.String(), "nil map")
			}

			if tc.wantMsg == "" {
				require.Empty(t, buf.String())
				require.Empty(t, hooked)
				return
			}
			lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
			require.Len(t, lines, 1, "one record per panic: %s", buf.String())
			var rec map[string]any
			require.NoError(t, json.Unmarshal([]byte(lines[0]), &rec))
			require.Equal(t, tc.wantLevel, rec["level"])
			require.Equal(t, tc.wantMsg, rec["msg"])
			require.Equal(t, "req-7", rec["request_id"])
			require.EqualValues(t, 42, rec["user_id"], "the record names the caller")
			_, hasStack := rec["stack"]
			require.Equal(t, tc.wantStack, hasStack)
			for _, secret := range []string{"secret-access", "secret-refresh-token", "secret-bearer-token", "secret-api-key", "Cookie"} {
				require.NotContains(t, buf.String(), secret, "no request header reaches the log")
			}

			if tc.wantHook {
				require.Equal(t, "req-7", <-hooked)
			} else {
				require.Empty(t, hooked, "a hung-up client sends no alert")
			}
		})
	}
}

// TestRecovery_AbortHandler_U: http.ErrAbortHandler is net/http's way for a handler to cut its response off on purpose.
// Recovery hands it back to the server unchanged, so the client sees an interrupted response, never a clean 200.
func TestRecovery_AbortHandler_U(t *testing.T) {
	testCases := []struct {
		name    string
		handler gin.HandlerFunc
	}{
		{name: "an abort before anything was written: the client gets no answer, not an empty 200",
			handler: func(*gin.Context) { panic(http.ErrAbortHandler) }},
		{name: "an abort in the middle of a body: the client sees the body cut off, not a complete 200",
			handler: func(c *gin.Context) {
				c.Header("Content-Type", "text/plain")
				c.Status(http.StatusOK)
				_, _ = c.Writer.WriteString("partial")
				c.Writer.Flush()
				panic(http.ErrAbortHandler)
			}},
		{name: "a wrapped abort is handed back as net/http's own value (the server compares it with ==)",
			handler: func(*gin.Context) { panic(fmt.Errorf("upstream gone: %w", http.ErrAbortHandler)) }},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)
			hooked := make(chan any, 2) // room for both subtests, so a wrong call fails instead of blocking
			utility.SetPanicHook(func(_ context.Context, v any) { hooked <- v })
			defer utility.SetPanicHook(nil)

			r := gin.New()
			r.Use(Recovery())
			r.GET("/x", tc.handler)

			t.Run("in process: the exact sentinel comes out of the engine", func(t *testing.T) {
				require.PanicsWithValue(t, http.ErrAbortHandler, func() {
					r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
				})
			})
			t.Run("over a real connection: the client's read fails", func(t *testing.T) {
				srv := httptest.NewServer(r)
				defer srv.Close()
				resp, err := srv.Client().Get(srv.URL + "/x")
				if err == nil {
					_, err = io.ReadAll(resp.Body)
					_ = resp.Body.Close()
				}
				require.Error(t, err, "an aborted response must not read as complete")
			})
			require.Empty(t, buf.String(), "no record: net/http's abort is no error")
			require.Empty(t, hooked, "no alert")
		})
	}
}
