package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/config"
	internalsharedconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/constant"
	"github.com/stretchr/testify/require"
)

// recordingRecorder keeps what it is given.
type recordingRecorder struct {
	mu  sync.Mutex
	got []Activity
}

func (r *recordingRecorder) Record(a Activity) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, a)
}

func TestActivityLog_U(t *testing.T) {
	sid := uuid.New()
	signedIn := func(c *gin.Context) {
		c.Set(internalsharedconstant.UserIDKey, int64(7))
		c.Set(internalsharedconstant.SessionIDKey, sid)
		c.Next()
	}

	testCases := []struct {
		name      string
		method    string
		target    string
		userAgent string
		auth      bool
		apiClient string // set as APIKey sets it (a machine call)
		// panics makes the handler panic (a recovery after ActivityLog answers 500).
		panics bool
		// loginEmail makes the handler note a login attempt for this folded email.
		loginEmail string
		check      func(t *testing.T, got []Activity)
	}{
		{name: "a signed-in request carries user, session, route, status, size and the request id", method: http.MethodGet,
			target: "/api/notes/42", userAgent: "Mozilla/5.0", auth: true, check: func(t *testing.T, got []Activity) {
				require.Len(t, got, 1)
				a := got[0]
				require.Equal(t, int64(7), a.UserID)
				require.Equal(t, sid, a.SessionID)
				require.Equal(t, http.MethodGet, a.Method)
				require.Equal(t, "/api/notes/:id", a.Route)
				require.Equal(t, "/api/notes/42", a.Path)
				require.Equal(t, http.StatusTeapot, a.Status)
				require.Equal(t, len("short"), a.ResponseBytes)
				require.Equal(t, "req-1", a.RequestID)
				require.Equal(t, "Mozilla/5.0", a.UserAgent)
				require.Equal(t, "192.0.2.1", a.ClientIP)
				require.WithinDuration(t, time.Now(), a.OccurredAt, 5*time.Second)
			}},
		{name: "an anonymous request has no user, session or API client", method: http.MethodGet, target: "/api/notes/42", check: func(t *testing.T, got []Activity) {
			require.Len(t, got, 1)
			require.Zero(t, got[0].UserID)
			require.Equal(t, uuid.Nil, got[0].SessionID)
			require.Empty(t, got[0].APIClient)
		}},
		{name: "a machine call carries the API client's name, never its key", method: http.MethodGet, target: "/api/notes/42",
			apiClient: "billing", check: func(t *testing.T, got []Activity) {
				require.Len(t, got, 1)
				require.Equal(t, "billing", got[0].APIClient)
			}},
		{name: "a long API client name is cut to the column size in runes", method: http.MethodGet, target: "/api/notes/42",
			apiClient: strings.Repeat("ß", 150), check: func(t *testing.T, got []Activity) {
				require.Len(t, []rune(got[0].APIClient), 100)
			}},
		{name: "a 404 has an empty route", method: http.MethodGet, target: "/api/nope", check: func(t *testing.T, got []Activity) {
			require.Len(t, got, 1)
			require.Empty(t, got[0].Route)
			require.Equal(t, http.StatusNotFound, got[0].Status)
			require.Equal(t, "/api/nope", got[0].Path)
		}},
		{name: "the query string is not kept", method: http.MethodGet, target: "/api/notes/42?token=secret", check: func(t *testing.T, got []Activity) {
			require.Equal(t, "/api/notes/42", got[0].Path)
		}},
		{name: "long values are cut to the column size in runes", method: http.MethodGet,
			target: "/api/long/" + strings.Repeat("é", 3000), userAgent: strings.Repeat("ü", 600), check: func(t *testing.T, got []Activity) {
				require.Len(t, []rune(got[0].Path), 2048)
				require.Len(t, []rune(got[0].UserAgent), 512)
			}},
		{name: "a panic is recorded as the 500 recovery wrote", method: http.MethodGet, target: "/api/notes/42", panics: true,
			check: func(t *testing.T, got []Activity) {
				require.Len(t, got, 1)
				require.Equal(t, http.StatusInternalServerError, got[0].Status)
			}},
		{name: "a login attempt's row carries the login key of the folded email, never the email", method: http.MethodGet,
			target: "/api/notes/42", loginEmail: "jane@example.com", check: func(t *testing.T, got []Activity) {
				require.Len(t, got, 1)
				require.Equal(t, LoginKey("jane@example.com"), got[0].LoginKey)
				require.NotContains(t, got[0].LoginKey, "jane")
			}},
		{name: "a request whose code notes no login has no login key", method: http.MethodGet, target: "/api/notes/42",
			check: func(t *testing.T, got []Activity) {
				require.Len(t, got, 1)
				require.Empty(t, got[0].LoginKey)
			}},
		{name: "a login noted before a panic is still on the 500's row", method: http.MethodGet, target: "/api/notes/42",
			loginEmail: "jane@example.com", panics: true, check: func(t *testing.T, got []Activity) {
				require.Len(t, got, 1)
				require.Equal(t, http.StatusInternalServerError, got[0].Status)
				require.Equal(t, LoginKey("jane@example.com"), got[0].LoginKey)
			}},
		{name: "healthz is not recorded", method: http.MethodGet, target: "/healthz", check: func(t *testing.T, got []Activity) {
			require.Empty(t, got)
		}},
		{name: "readyz is not recorded either (a probe)", method: http.MethodGet, target: "/readyz", check: func(t *testing.T, got []Activity) {
			require.Empty(t, got)
		}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			rec := &recordingRecorder{}
			r := gin.New()
			r.Use(func(c *gin.Context) { c.Header("X-Request-ID", "req-1"); c.Next() }, ActivityLog(rec),
				gin.CustomRecovery(func(c *gin.Context, _ any) { c.AbortWithStatus(http.StatusInternalServerError) }))
			handler := func(c *gin.Context) {
				if tc.loginEmail != "" {
					NoteLoginIdentifier(c, tc.loginEmail)
				}
				if tc.panics {
					panic("boom")
				}
				c.String(http.StatusTeapot, "short")
			}
			switch {
			case tc.auth:
				r.GET("/api/notes/:id", signedIn, handler)
			case tc.apiClient != "":
				r.GET("/api/notes/:id", func(c *gin.Context) { c.Set(APIClientKey, tc.apiClient); c.Next() }, handler)
			default:
				r.GET("/api/notes/:id", handler)
			}
			r.GET("/api/long/*rest", handler)
			r.GET("/healthz", handler)
			r.GET("/readyz", handler)

			req := httptest.NewRequest(tc.method, tc.target, nil)
			req.RemoteAddr = "192.0.2.1:1234"
			if tc.userAgent != "" {
				req.Header.Set("User-Agent", tc.userAgent)
			}
			r.ServeHTTP(httptest.NewRecorder(), req)
			tc.check(t, rec.got)
		})
	}
}

func TestActivityLog_APIClientLimit_U(t *testing.T) {
	testCases := []struct {
		name string
	}{
		{name: "the activity log keeps exactly as many characters of a client name as config accepts"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, config.MaxAPIClientNameLength, apiClientMaxRunes,
				"a longer accepted name would be cut, and two names could read the same")
		})
	}
}

func TestLoginKey_U(t *testing.T) {
	testCases := []struct {
		name  string
		check func(t *testing.T)
	}{
		{name: "the key is the first 16 hex characters of the email's SHA-256", check: func(t *testing.T) {
			// echo -n jane@example.com | sha256sum
			require.Equal(t, "8c87b489ce35cf2e", LoginKey("jane@example.com"))
		}},
		{name: "two emails give two keys", check: func(t *testing.T) {
			require.NotEqual(t, LoginKey("jane@example.com"), LoginKey("john@example.com"))
		}},
		{name: "the key fits the login_key column", check: func(t *testing.T) {
			require.Len(t, LoginKey(strings.Repeat("a", 500)+"@example.com"), 16)
		}},
		{name: "noting a login without ActivityLog in front does nothing", check: func(t *testing.T) {
			require.NotPanics(t, func() { NoteLoginIdentifier(context.Background(), "jane@example.com") })
		}},
		{name: "a note found under the key is filled through a derived ctx too", check: func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			note := &ActivityNote{}
			c.Set(ActivityNoteKey, note)
			NoteLoginIdentifier(context.WithoutCancel(c), "jane@example.com")
			require.Equal(t, LoginKey("jane@example.com"), note.LoginKey())
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.check)
	}
}
