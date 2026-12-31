package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/db/tx"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/handlerutil"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// lockedBuffer is a log sink the server's goroutines and the test share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// activeQueries counts the backends running a query that starts with prefix.
func activeQueries(t *testing.T, prefix string) int {
	t.Helper()
	var n int
	require.NoError(t, testDB.QueryRow(
		`SELECT count(*) FROM pg_stat_activity WHERE state = 'active' AND query LIKE $1 AND pid <> pg_backend_pid()`,
		prefix+"%").Scan(&n))
	return n
}

// TestRouter_ClientHangUp_I drives a real client hang-up through the real
// router (decision 0046): the request's work stops — the running query is
// cancelled, its transaction rolled back — and the answer is recorded as 499
// in the access log, the request metric and the activity log.
func TestRouter_ClientHangUp_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	const route = "/test/hang-up"
	const slowQuery = "SELECT pg_sleep(30) /* hang-up test */"

	testCases := []struct {
		name string
	}{
		{name: "a hang-up during a slow query in a transaction: the query stops, nothing is written, 499 everywhere"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)

			logs := &lockedBuffer{}
			l, err := logging.New(logs, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Name: "Before"})
			router, _, activity := newIntegrationRouter(t, testDB)
			drainActivity(t, activity)
			// The handler does what a slice does: a write, then a slow read, in one
			// transaction on the *gin.Context.
			router.POST(route, func(c *gin.Context) {
				err := tx.Exec(c, testDB, func(t *sql.Tx) *sql.Tx { return t }, func(t *sql.Tx) error {
					if _, err := t.ExecContext(c, `UPDATE users SET name = 'After' WHERE id = $1`, userID); err != nil {
						return err
					}
					_, err := t.ExecContext(c, slowQuery)
					return err
				})
				handlerutil.WriteError(c, err, "Hang-up Test Handler")
			})
			srv := httptest.NewServer(router)
			defer srv.Close()

			counter := metrics.HTTPRequests.WithLabelValues(http.MethodPost, route, "499")
			before := testutil.ToFloat64(counter)

			ctx, hangUp := context.WithCancel(context.Background())
			defer hangUp()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+route, strings.NewReader(""))
			require.NoError(t, err)
			clientDone := make(chan error, 1)
			go func() {
				res, err := http.DefaultClient.Do(req)
				if res != nil {
					_ = res.Body.Close()
				}
				clientDone <- err
			}()

			require.Eventually(t, func() bool { return activeQueries(t, "SELECT pg_sleep(30)") == 1 },
				10*time.Second, 20*time.Millisecond, "the slow query is running")
			hangUp()
			require.Error(t, <-clientDone, "the client gave up")

			require.Eventually(t, func() bool { return activeQueries(t, "SELECT pg_sleep(30)") == 0 },
				time.Second, 20*time.Millisecond, "the query stops within a second, not at the 30 s sleep")
			require.Eventually(t, func() bool { return testutil.ToFloat64(counter) == before+1 },
				5*time.Second, 20*time.Millisecond, "http_requests_total{status=499}")

			require.Equal(t, "Before", testhelper.GetUser(t, testDB, userID).Name, "the transaction rolled back: nothing written")

			var access map[string]any
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				var rec map[string]any
				if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == "request" && rec["path"] == route {
					access = rec
				}
			}
			require.NotNil(t, access, "an access log record: %s", logs.String())
			require.Equal(t, float64(499), access["status"])
			require.Equal(t, true, access["cancelled"])
			require.Contains(t, logs.String(), `"msg":"request cancelled"`)
			require.NotContains(t, logs.String(), `"msg":"request failed"`, "a hang-up is not a server error")

			flushActivity(activity)
			var status int
			require.NoError(t, testDB.QueryRow(`SELECT status FROM api_activity_logs WHERE path = $1`, route).Scan(&status))
			require.Equal(t, 499, status, "the activity row")
		})
	}
}
