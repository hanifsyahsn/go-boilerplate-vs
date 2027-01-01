package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/securityalert"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/config"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/server"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/tracing"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	internalshareddto "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/dto"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/enum"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// fakeSender behaves like notifier.Telegram.Run: it sends while its ctx is
// live, and on cancel sends what is queued, then returns.
type fakeSender struct {
	queue chan string
	mu    sync.Mutex
	sent  []string
}

func (f *fakeSender) Run(ctx context.Context) {
	for {
		select {
		case a := <-f.queue:
			f.send(a)
		case <-ctx.Done():
			for {
				select {
				case a := <-f.queue:
					f.send(a)
				default:
					return
				}
			}
		}
	}
}

func (f *fakeSender) send(a string) { f.mu.Lock(); defer f.mu.Unlock(); f.sent = append(f.sent, a) }

func (f *fakeSender) Sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

func TestStopBackground_U(t *testing.T) {
	testCases := []struct {
		name string
	}{
		{name: "an alert raised by a job while it shuts down is still sent"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			jobsCtx, stopJobs := context.WithCancel(context.Background())
			alertCtx, stopAlerts := context.WithCancel(context.Background())
			var jobs, alertSender utility.Group
			sender := &fakeSender{queue: make(chan string, 10)}
			alertSender.Go(alertCtx, sender.Run)
			jobs.Go(jobsCtx, func(ctx context.Context) {
				<-ctx.Done()
				time.Sleep(50 * time.Millisecond) // the last flush takes a while, then fails
				sender.queue <- "activity log: write failed"
			})

			stopBackground(stopJobs, &jobs, stopAlerts, &alertSender, 5*time.Second, 5*time.Second)

			require.Equal(t, []string{"activity log: write failed"}, sender.Sent())
		})
	}
}

func TestStopBackground_DrainBounded_U(t *testing.T) {
	testCases := []struct {
		name string
	}{
		{name: "an alert sender that can't finish (Telegram down) doesn't hold shutdown past the drain limit"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			_, stopJobs := context.WithCancel(context.Background())
			alertCtx, stopAlerts := context.WithCancel(context.Background())
			var jobs, alertSender utility.Group
			release := make(chan struct{})
			defer close(release)
			// each send hangs, like a 5 s timeout against an unreachable API
			alertSender.Go(alertCtx, func(ctx context.Context) { <-ctx.Done(); <-release })

			start := time.Now()
			stopBackground(stopJobs, &jobs, stopAlerts, &alertSender, 5*time.Second, 100*time.Millisecond)

			// generous: a full make check starves goroutines for a second or more;
			// the regression this guards is waiting for ever
			require.Less(t, time.Since(start), 3*time.Second, "shutdown went on after the drain limit")
			require.Contains(t, buf.String(), "notifier: alerts not sent before shutdown")
		})
	}
}

func TestStopBackground_Deadline_U(t *testing.T) {
	testCases := []struct {
		name string
		// job runs in the jobs group; release ends whatever still blocks after the test.
		job        func(ctx context.Context, release <-chan struct{})
		sender     func(ctx context.Context, release <-chan struct{})
		total      time.Duration
		alertDrain time.Duration
		wantMax    time.Duration // stopBackground returns before this; a regression waits ≥ 5 s or for ever
		wantLogs   []string
		wantNoLogs []string
	}{
		{
			name:       "a job that ignores its cancel is given up at the deadline, warned, and shutdown goes on",
			job:        func(_ context.Context, release <-chan struct{}) { <-release },
			sender:     func(ctx context.Context, _ <-chan struct{}) { <-ctx.Done() },
			total:      100 * time.Millisecond,
			alertDrain: 5 * time.Second,
			wantMax:    3 * time.Second,
			wantLogs:   []string{"background: jobs not finished before shutdown", `"waited":"100ms"`},
			// the deadline is gone, yet a sender that finishes at once is seen finished (minWait)
			wantNoLogs: []string{"notifier: alerts not sent before shutdown"},
		},
		{
			name: "the alerts get only what the jobs left of the deadline, not their full drain limit",
			job: func(ctx context.Context, _ <-chan struct{}) {
				<-ctx.Done()
				time.Sleep(60 * time.Millisecond) // a slow last flush
			},
			sender:     func(ctx context.Context, release <-chan struct{}) { <-ctx.Done(); <-release }, // Telegram down
			total:      time.Second,                                                                    // the 60 ms flush fits even on a starved make check; full drain would be 5 s
			alertDrain: 5 * time.Second,
			wantMax:    3 * time.Second,
			wantLogs:   []string{"notifier: alerts not sent before shutdown"},
			wantNoLogs: []string{"background: jobs not finished before shutdown"},
		},
		{
			name:       "jobs that used up the whole deadline leave the alerts nothing: both are warned, no extra drain",
			job:        func(_ context.Context, release <-chan struct{}) { <-release },
			sender:     func(ctx context.Context, release <-chan struct{}) { <-ctx.Done(); <-release },
			total:      100 * time.Millisecond,
			alertDrain: 5 * time.Second,
			wantMax:    3 * time.Second,
			wantLogs:   []string{"background: jobs not finished before shutdown", "notifier: alerts not sent before shutdown", `"waited":"0s"`},
		},
		{
			name:       "jobs and alerts that finish in time: no warning",
			job:        func(ctx context.Context, _ <-chan struct{}) { <-ctx.Done() },
			sender:     func(ctx context.Context, _ <-chan struct{}) { <-ctx.Done() },
			total:      5 * time.Second,
			alertDrain: 5 * time.Second,
			wantMax:    3 * time.Second,
			wantNoLogs: []string{"not finished before shutdown", "not sent before shutdown"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			jobsCtx, stopJobs := context.WithCancel(context.Background())
			alertCtx, stopAlerts := context.WithCancel(context.Background())
			release := make(chan struct{})
			defer close(release)
			var jobs, alertSender utility.Group
			jobs.Go(jobsCtx, func(ctx context.Context) { tc.job(ctx, release) })
			alertSender.Go(alertCtx, func(ctx context.Context) { tc.sender(ctx, release) })

			start := time.Now()
			stopBackground(stopJobs, &jobs, stopAlerts, &alertSender, tc.total, tc.alertDrain)
			elapsed := time.Since(start)

			require.Less(t, elapsed, tc.wantMax, "shutdown waited past its deadline")
			for _, want := range tc.wantLogs {
				require.Contains(t, buf.String(), want)
			}
			for _, not := range tc.wantNoLogs {
				require.NotContains(t, buf.String(), not)
			}
		})
	}
}

func TestLogAllowedOrigins_U(t *testing.T) {
	testCases := []struct {
		name      string
		origins   []string
		wantLevel string // "" = no record at all
		wantMsg   string
	}{
		{name: "empty origins (development only) warn that CORS and the origin guard are off",
			origins: nil, wantLevel: "WARN", wantMsg: "ALLOWED_ORIGINS is empty: CORS and the origin guard are off"},
		{name: "none says at info that no browser origin is allowed",
			origins: []string{"none"}, wantLevel: "INFO",
			wantMsg: "ALLOWED_ORIGINS=none: no browser origin is allowed, writes with an Origin header are refused"},
		{name: "a single origin logs nothing (only none is announced)",
			origins: []string{"https://app.example.com"}},
		{name: "a list of origins logs nothing",
			origins: []string{"https://app.example.com", "http://localhost:5173"}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			logAllowedOrigins(context.Background(), tc.origins)

			if tc.wantLevel == "" {
				require.Empty(t, buf.String())
				return
			}
			var rec map[string]any
			require.NoError(t, json.Unmarshal(buf.Bytes(), &rec), "exactly one JSON record: %s", buf.String())
			require.Equal(t, tc.wantLevel, rec["level"])
			require.Equal(t, tc.wantMsg, rec["msg"])
		})
	}
}

// noopAlerts is a notifier the test can compare by identity.
type noopAlerts struct{ id int }

func (noopAlerts) Notify(context.Context, notifier.Alert) {}

func TestTestAccountNotifier_U(t *testing.T) {
	alerts := &noopAlerts{id: 1}
	testCases := []struct {
		name        string
		environment string
		want        notifier.Notifier
	}{
		{name: "development: no alert (only the log line)", environment: "development", want: nil},
		{name: "production: the ops alerts", environment: "production", want: alerts},
		{name: "staging counts as outside development: the ops alerts", environment: "staging", want: alerts},
		{name: "any spelling of production (free text) still alerts", environment: "Prod", want: alerts},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, testAccountNotifier(tc.environment, alerts))
		})
	}
}

func TestLogTestAccounts_U(t *testing.T) {
	testCases := []struct {
		name    string
		n       int
		wantLog bool
	}{
		{name: "test accounts configured: one warning with the count", n: 2, wantLog: true},
		{name: "none: nothing logged", n: 0},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			logTestAccounts(context.Background(), tc.n)
			if !tc.wantLog {
				require.Empty(t, buf.String())
				return
			}
			var rec map[string]any
			require.NoError(t, json.Unmarshal(buf.Bytes(), &rec), "exactly one JSON record: %s", buf.String())
			require.Equal(t, "WARN", rec["level"])
			require.Equal(t, "login otp: test accounts configured, they sign in with a fixed code", rec["msg"])
			require.InDelta(t, 2, rec["count"], 0)
		})
	}
}

func TestWaitFor_U(t *testing.T) {
	testCases := []struct {
		name    string
		running bool
		d       time.Duration
		want    bool
	}{
		{name: "a finished group is reported finished even with no time left", running: false, d: 0, want: true},
		{name: "a running group with no time left is waited for only minWait", running: true, d: -time.Second, want: false},
		{name: "a running group is waited for d (longer than minWait), then reported unfinished", running: true, d: 200 * time.Millisecond, want: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var g utility.Group
			release := make(chan struct{})
			defer close(release)
			if tc.running {
				g.Go(context.Background(), func(context.Context) { <-release })
			}
			start := time.Now()
			got := waitFor(&g, tc.d)
			elapsed := time.Since(start)
			require.Equal(t, tc.want, got)
			if tc.running {
				require.GreaterOrEqual(t, elapsed, max(tc.d, minWait), "waited less than d / minWait")
			}
			require.Less(t, elapsed, max(tc.d, minWait)+3*time.Second)
		})
	}
}

func TestSecurityThresholds_U(t *testing.T) {
	testCases := []struct {
		name string
		in   config.SecurityAlerts
		want securityalert.Thresholds
	}{
		{name: "each SECURITY_ALERT_* rule reaches the worker's rule of the same name",
			in: config.SecurityAlerts{
				UnauthorizedPerIP:          config.AlertThreshold{Count: 1, Window: time.Minute},
				LoginFailuresPerIdentifier: config.AlertThreshold{Count: 2, Window: 2 * time.Minute},
				NotFoundPerUser:            config.AlertThreshold{Count: 3, Window: 3 * time.Minute},
				AdminWritesPerUser:         config.AlertThreshold{Count: 4, Window: 4 * time.Minute},
			},
			want: securityalert.Thresholds{
				UnauthorizedPerIP:          securityalert.Threshold{Count: 1, Window: time.Minute},
				LoginFailuresPerIdentifier: securityalert.Threshold{Count: 2, Window: 2 * time.Minute},
				NotFoundPerUser:            securityalert.Threshold{Count: 3, Window: 3 * time.Minute},
				AdminWritesPerUser:         securityalert.Threshold{Count: 4, Window: 4 * time.Minute},
			}},
		{name: "a rule that is off stays off", in: config.SecurityAlerts{}, want: securityalert.Thresholds{}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, securityThresholds(tc.in))
		})
	}
}

// refusing is a limit that refuses every Take.
type refusing struct{}

func (refusing) Take(context.Context, string) (ratelimit.Decision, error) {
	return ratelimit.Decision{}, nil
}
func (refusing) Reset(context.Context, string) error  { return nil }
func (refusing) Return(context.Context, string) error { return nil }

func TestObserveLimiters_U(t *testing.T) {
	l := observeLimiters(limiters{authIP: refusing{}, publicIP: refusing{}, loginEmail: refusing{}, loginIP: refusing{},
		resetRecipient: refusing{}, passwordChange: refusing{}, verifyResend: refusing{}, registerRecipient: refusing{},
		loginCodeSend: refusing{}, loginCodeFailure: refusing{}})
	testCases := []struct {
		name    string
		limiter ratelimit.Limiter
		label   string
	}{
		{name: "the auth per-IP limit's refusals are counted as auth", limiter: l.authIP, label: "auth"},
		{name: "the general per-IP limit's refusals are counted as public", limiter: l.publicIP, label: "public"},
		{name: "the login per-email limit's refusals are counted as login", limiter: l.loginEmail, label: "login"},
		{name: "the login per-IP limit's refusals are counted as loginip", limiter: l.loginIP, label: "loginip"},
		{name: "the reset per-recipient limit's refusals are counted as reset", limiter: l.resetRecipient, label: "reset"},
		{name: "the password change limit's refusals are counted as pwchange", limiter: l.passwordChange, label: "pwchange"},
		{name: "the verification resend limit's refusals are counted as verify", limiter: l.verifyResend, label: "verify"},
		{name: "the register per-recipient limit's refusals are counted as register", limiter: l.registerRecipient, label: "register"},
		{name: "the login code send limit's refusals are counted as otpsend", limiter: l.loginCodeSend, label: "otpsend"},
		{name: "the login code failure limit's refusals are counted as otp", limiter: l.loginCodeFailure, label: "otp"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			counter := metrics.RateLimitRejections.WithLabelValues(tc.label)
			before := testutil.ToFloat64(counter)
			d, err := tc.limiter.Take(context.Background(), "k")
			require.NoError(t, err)
			require.False(t, d.Allowed)
			require.InDelta(t, before+1, testutil.ToFloat64(counter), 0)
		})
	}
}

func TestNewLimiters_Memory_Observed_U(t *testing.T) {
	testCases := []struct{ name string }{{name: "the in-memory limits are counted too"}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			l, rdb := newLimiters(context.Background(), "")
			require.Nil(t, rdb)
			counter := metrics.RateLimitRejections.WithLabelValues("pwchange")
			before := testutil.ToFloat64(counter)
			for range 50 { // past any burst of the password change limit
				_, err := l.passwordChange.Take(context.Background(), "user-1")
				require.NoError(t, err)
			}
			require.Greater(t, testutil.ToFloat64(counter), before)
		})
	}
}

// noConnector opens a pool that never connects: its statistics need no database.
type noConnector struct{}

func (noConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("no database in this test")
}
func (noConnector) Driver() driver.Driver { return nil }

func TestRegisterMetrics_U(t *testing.T) {
	testCases := []struct{ name string }{
		{name: "the release, the DB pool and the activity log queue are served; a second registration is refused, never doubled"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			db := sql.OpenDB(noConnector{})
			defer func() { _ = db.Close() }()
			queue := func() int { return 7 }
			var dup prometheus.AlreadyRegisteredError
			if err := registerMetrics(db, queue); !errors.As(err, &dup) { // AlreadyRegistered: an earlier -count run
				require.NoError(t, err)
			}

			w := httptest.NewRecorder()
			metrics.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, metrics.Path, nil))
			require.Contains(t, w.Body.String(), `app_build_info{version="`+Version+`"} 1`)
			require.Contains(t, w.Body.String(), `go_sql_max_open_connections{db_name="main"}`)
			require.Contains(t, w.Body.String(), "activitylog_queue_rows 7")

			err := registerMetrics(db, queue)
			require.ErrorAs(t, err, &dup)
			require.Equal(t, 3, strings.Count(err.Error(), "duplicate metrics collector registration attempted"), "all three refused")
		})
	}
}

func TestRegisterPoolMetrics_U(t *testing.T) {
	testCases := []struct{ name string }{
		{name: "each pool's queue length is served under its pool label; a second registration is refused, never doubled"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			jobs := workpool.New(metrics.PoolJobs, 1, 5)
			loginCodes := workpool.New(metrics.PoolLoginCodes, 1, 5)
			for range 2 {
				s, err := jobs.Reserve("test")
				require.NoError(t, err)
				s.Go(context.Background(), func(context.Context) {})
			}
			var dup prometheus.AlreadyRegisteredError
			if err := registerPoolMetrics(jobs, loginCodes); !errors.As(err, &dup) { // AlreadyRegistered: an earlier -count run
				require.NoError(t, err)
				w := httptest.NewRecorder()
				metrics.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, metrics.Path, nil))
				require.Contains(t, w.Body.String(), `background_queue_jobs{pool="jobs"} 2`)
				require.Contains(t, w.Body.String(), `background_queue_jobs{pool="login_codes"} 0`)
			}

			err := registerPoolMetrics(jobs, loginCodes)
			require.ErrorAs(t, err, &dup)
			require.Equal(t, 2, strings.Count(err.Error(), "duplicate metrics collector registration attempted"), "both refused")
		})
	}
}

// TestShutdownBudget_U: decisions 0005, 0022 item 11 — deploy.sh and compose wait at least as long as the app's own
// worst-case shutdown (the server's drain, then the background group, then a margin to close the pools and exit)
// before they SIGKILL it, so a deploy never cuts a request or the last background work short.
func TestShutdownBudget_U(t *testing.T) {
	root := utility.ProjectRoot()
	script, err := os.ReadFile(filepath.Join(root, "deploy.sh"))
	require.NoError(t, err)
	compose, err := os.ReadFile(filepath.Join(root, "docker-compose.yml"))
	require.NoError(t, err)

	testCases := []struct {
		name    string
		pattern string
		in      []byte
	}{
		{name: "deploy.sh's TIMEOUT (recreate and blue-green stops)", pattern: `(?m)^TIMEOUT=(\d+)\s`, in: script},
		{name: "compose's stop_grace_period (every other stop: compose down, the daemon)", pattern: `(?m)^  stop_grace_period: (\d+)s\r?$`, in: compose},
	}
	const exitMargin = 3 * time.Second // close the pools and exit
	need := server.ShutdownTimeout + backgroundStopTimeout + tracing.FlushTimeout + exitMargin
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			m := regexp.MustCompile(tc.pattern).FindSubmatch(tc.in)
			require.NotNil(t, m, "not found")
			seconds, err := strconv.Atoi(string(m[1]))
			require.NoError(t, err)
			require.GreaterOrEqual(t, time.Duration(seconds)*time.Second, need,
				"server drain %s + background %s + span flush %s + exit %s", server.ShutdownTimeout, backgroundStopTimeout,
				tracing.FlushTimeout, exitMargin)
		})
	}
}

var testDTOUser = internalshareddto.User{ID: 1, Name: "Jane", Email: "jane@example.com", Role: enum.RoleUser}

// writeKeyPair writes a fresh P-256 pair as PEM files into dir and returns
// their paths and the public key's id.
func writeKeyPair(t *testing.T, dir, name string) (privatePath, publicPath, kid string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	privDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	privatePath = filepath.Join(dir, name+"-private.pem")
	publicPath = filepath.Join(dir, name+"-public.pem")
	require.NoError(t, os.WriteFile(privatePath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: privDER}), 0o600))
	require.NoError(t, os.WriteFile(publicPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), 0o600))
	kid, err = jwttoken.KeyID(&key.PublicKey)
	require.NoError(t, err)
	return privatePath, publicPath, kid
}

func TestNewTokenMaker_U(t *testing.T) {
	dir := t.TempDir()
	curPriv, curPub, curID := writeKeyPair(t, dir, "current")
	_, old1Pub, old1ID := writeKeyPair(t, dir, "old1")
	old2Priv, old2Pub, old2ID := writeKeyPair(t, dir, "old2")
	missing := filepath.Join(dir, "missing.pem")
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)
	p384DER, err := x509.MarshalPKIXPublicKey(&p384.PublicKey)
	require.NoError(t, err)
	p384Pub := filepath.Join(dir, "p384-public.pem")
	require.NoError(t, os.WriteFile(p384Pub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: p384DER}), 0o600))

	testCases := []struct {
		name         string
		private      string
		public       string
		previous     []string
		wantErr      string
		wantPrevious []any
	}{
		{name: "the pair alone: the signing kid logged, no previous kid", private: curPriv, public: curPub, wantPrevious: []any{}},
		{name: "previous keys: their kids logged in the listed order", private: curPriv, public: curPub,
			previous: []string{old2Pub, old1Pub}, wantPrevious: []any{old2ID, old1ID}},
		{name: "an unreadable private key names EC_PRIVATE_KEY_PATH", private: missing, public: curPub, wantErr: "EC_PRIVATE_KEY_PATH"},
		{name: "an unreadable public key names EC_PUBLIC_KEY_PATH", private: curPriv, public: missing, wantErr: "EC_PUBLIC_KEY_PATH"},
		{name: "an unreadable previous key names its path", private: curPriv, public: curPub,
			previous: []string{old1Pub, missing}, wantErr: "EC_PUBLIC_KEY_PATHS_PREVIOUS " + strconv.Quote(missing)},
		{name: "a previous key that isn't P-256 names its path", private: curPriv, public: curPub,
			previous: []string{p384Pub}, wantErr: "EC_PUBLIC_KEY_PATHS_PREVIOUS " + strconv.Quote(p384Pub) + ": not a P-256 key"},
		{name: "a previous path holding a private key is refused", private: curPriv, public: curPub,
			previous: []string{old2Priv}, wantErr: "EC_PUBLIC_KEY_PATHS_PREVIOUS"},
		{name: "the current public key listed as previous is refused", private: curPriv, public: curPub,
			previous: []string{curPub}, wantErr: "is the current key or listed twice"},
		{name: "a public key of another pair is refused", private: curPriv, public: old1Pub, wantErr: "not the private key's public half"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			conf := config.Config{ECPrivateKeyPath: tc.private, ECPublicKeyPath: tc.public, ECPublicKeyPathsPrevious: tc.previous,
				ClientID: "client", TokenIssuer: "issuer"}
			maker, err := newTokenMaker(context.Background(), conf)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, maker)
				require.Empty(t, buf.String(), "nothing logged for keys that didn't load")
				return
			}
			require.NoError(t, err)

			var rec map[string]any
			require.NoError(t, json.Unmarshal(buf.Bytes(), &rec), "exactly one JSON record: %s", buf.String())
			require.Equal(t, "INFO", rec["level"])
			require.Equal(t, "jwt keys", rec["msg"])
			require.Equal(t, curID, rec["signing_kid"])
			require.Equal(t, tc.wantPrevious, rec["previous_kids"])
			require.NotContains(t, buf.String(), "PRIVATE KEY", "never a key in the log")

			// The maker signs with the current key and verifies what it signs.
			token, _, err := maker.GenerateAccessToken(testDTOUser, uuid.New(), time.Minute)
			require.NoError(t, err)
			_, err = maker.VerifyAccessToken(token)
			require.NoError(t, err)

			// A token signed with a key loaded from EC_PUBLIC_KEY_PATHS_PREVIOUS verifies: the files reach the maker.
			old2, err := jwttoken.LoadECPrivateKey(old2Priv)
			require.NoError(t, err)
			oldMaker, err := jwttoken.NewTokenMakerES256(old2, &old2.PublicKey, nil, "client", "issuer")
			require.NoError(t, err)
			oldToken, _, err := oldMaker.GenerateAccessToken(testDTOUser, uuid.New(), time.Minute)
			require.NoError(t, err)
			_, err = maker.VerifyAccessToken(oldToken)
			if slices.Contains(tc.previous, old2Pub) {
				require.NoError(t, err, "a previous key's token verifies")
			} else {
				require.ErrorIs(t, err, jwttoken.ErrUnknownKeyID, "a key that isn't listed doesn't")
			}
		})
	}
}
