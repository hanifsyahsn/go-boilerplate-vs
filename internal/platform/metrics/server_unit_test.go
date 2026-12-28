package metrics

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// serve starts a metrics listener on a free port and returns its base URL and a stop that waits for Run to return.
func serve(t *testing.T) (string, func()) {
	t.Helper()
	srv, err := Listen(context.Background(), "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.Run(ctx); close(done) }()
	return "http://" + srv.Addr(), func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Run didn't return after its ctx was done")
		}
	}
}

func get(t *testing.T, method, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, url, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(body)
}

func TestServer_U(t *testing.T) {
	version := fmt.Sprintf("test-%d", time.Now().UnixNano()) // unique: the registry is the package's, -count=N reuses it
	require.NoError(t, RegisterBuildInfo(version))
	queued := 0
	queueName := fmt.Sprintf("test_queue_rows_%d", time.Now().UnixNano()) // this run's own: -count=N keeps the earlier ones
	require.NoError(t, RegisterQueue(queueName, "a test queue", func() int { return queued }))
	HTTPRequests.WithLabelValues("GET", "/api/notes/:id", "200").Inc()

	testCases := []struct {
		name     string
		method   string
		path     string
		wantCode int
		want     []string
		notWant  []string
	}{
		{name: "GET /metrics serves the registry: runtime, process, the app's own series and the build version",
			method: http.MethodGet, path: Path, wantCode: http.StatusOK,
			want: []string{"go_goroutines ", "process_", `http_requests_total{method="GET",route="/api/notes/:id",status="200"}`,
				`app_build_info{version="` + version + `"} 1`, "test_queue_rows_"}},
		{name: "another path is a 404: the listener serves the metrics and nothing else",
			method: http.MethodGet, path: "/healthz", wantCode: http.StatusNotFound, notWant: []string{"go_goroutines"}},
		{name: "a write to /metrics is refused", method: http.MethodPost, path: Path, wantCode: http.StatusMethodNotAllowed},
	}
	base, stop := serve(t)
	defer stop()
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := get(t, tc.method, base+tc.path)
			require.Equal(t, tc.wantCode, code)
			for _, w := range tc.want {
				require.Contains(t, body, w)
			}
			for _, n := range tc.notWant {
				require.NotContains(t, body, n)
			}
		})
	}

	t.Run("a queue gauge is read at scrape time", func(t *testing.T) {
		queued = 17
		_, body := get(t, http.MethodGet, base+Path)
		require.Contains(t, body, "\n"+queueName+" 17\n")
	})
}

func TestServer_Lifecycle_U(t *testing.T) {
	testCases := []struct {
		name string
		run  func(t *testing.T)
	}{
		{name: "a port already taken stops the start with the address in the error", run: func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer func() { _ = ln.Close() }()
			_, err = Listen(context.Background(), ln.Addr().String())
			require.ErrorContains(t, err, "metrics: listen on "+ln.Addr().String())
		}},
		{name: "Run returns once its ctx is done and the port is closed", run: func(t *testing.T) {
			base, stop := serve(t)
			code, _ := get(t, http.MethodGet, base+Path)
			require.Equal(t, http.StatusOK, code)
			stop()
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, base+Path, nil)
			require.NoError(t, err)
			resp, err := http.DefaultClient.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			require.Error(t, err, "nothing listens any more")
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.run)
	}
}

// noConnector opens a pool that never connects: the pool's statistics need no database.
type noConnector struct{}

func (noConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("no database in this test")
}
func (noConnector) Driver() driver.Driver { return nil }

// registered accepts nil, or AlreadyRegistered from an earlier -count run in this process (the registry is the
// package's).
func registered(t *testing.T, err error) {
	t.Helper()
	var dup prometheus.AlreadyRegisteredError
	if !errors.As(err, &dup) {
		require.NoError(t, err)
	}
}

func TestRegisterDB_U(t *testing.T) {
	testCases := []struct{ name string }{
		{name: "the pool's statistics are served as go_sql_* with db_name main, and a second pool under the same name is refused"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			db := sql.OpenDB(noConnector{})
			defer func() { _ = db.Close() }()
			registered(t, RegisterDB(db))

			w := httptest.NewRecorder()
			Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, Path, nil))
			require.Contains(t, w.Body.String(), `go_sql_max_open_connections{db_name="main"}`)

			var dup prometheus.AlreadyRegisteredError
			require.ErrorAs(t, RegisterDB(db), &dup, "never counted twice")
		})
	}
}

func TestServer_Errors_U(t *testing.T) {
	testCases := []struct {
		name    string
		run     func(t *testing.T, srv *Server)
		wantLog string
	}{
		{name: "a listener that fails under Run is logged as stopped and Run returns at once",
			run: func(t *testing.T, srv *Server) {
				require.NoError(t, srv.ln.Close())
				srv.Run(context.Background())
			}, wantLog: `"msg":"metrics: server stopped"`},
		{name: "a scrape still in flight past the shutdown timeout is logged and Run still returns",
			run: func(t *testing.T, srv *Server) {
				srv.shutdownTimeout = time.Millisecond
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { srv.Run(ctx); close(done) }()
				var d net.Dialer
				conn, err := d.DialContext(context.Background(), "tcp", srv.Addr())
				require.NoError(t, err)
				defer func() { _ = conn.Close() }()
				_, err = conn.Write([]byte("GET /metrics HTTP/1.1\r\n")) // headers never finished: the connection stays active
				require.NoError(t, err)
				time.Sleep(200 * time.Millisecond) // let the server read it
				cancel()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Fatal("Run didn't return")
				}
			}, wantLog: `"msg":"metrics: shutdown"`},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			srv, err := Listen(context.Background(), "127.0.0.1:0")
			require.NoError(t, err)
			tc.run(t, srv)
			require.Contains(t, buf.String(), tc.wantLog)
		})
	}
}
