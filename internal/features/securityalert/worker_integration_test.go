package securityalert

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/securityalert/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

// row is one api_activity_logs row to seed; zero values are an anonymous GET.
type row struct {
	ago      time.Duration // before the run's now
	method   string
	route    string
	path     string
	status   int
	ip       string
	userID   int64 // 0 = anonymous
	loginKey string
}

// seed inserts n copies of r, occurred ago before now.
func seed(t *testing.T, db *sql.DB, now time.Time, n int, r row) {
	t.Helper()
	if r.method == "" {
		r.method = "GET"
	}
	if r.path == "" {
		r.path = r.route
	}
	for range n {
		_, err := db.Exec(`
			INSERT INTO api_activity_logs (occurred_at, user_id, method, route, path, status, latency_ms, response_bytes,
			                               client_ip, login_key)
			VALUES ($1, NULLIF($2, 0), $3, $4, $5, $6, 1, 1, $7, $8)`,
			now.Add(-r.ago), r.userID, r.method, r.route, r.path, r.status, r.ip, r.loginKey)
		require.NoError(t, err)
	}
}

// newTestWorker runs over the test DB at a fixed now, alerting into alerts.
func newTestWorker(th Thresholds, now time.Time, alerts notifier.Notifier) *Worker {
	w := NewWorker(sqlc.New(testDB), th)
	w.SetNotifier(alerts)
	w.now = func() time.Time { return now }
	return w
}

func titles(alerts []notifier.Alert) []string {
	out := make([]string, 0, len(alerts))
	for _, a := range alerts {
		out = append(out, a.Title)
	}
	return out
}

// TestWorker_Rules_I: what each rule counts, against real rows.
func TestWorker_Rules_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	now := time.Now().UTC().Truncate(time.Second)
	jane := middleware.LoginKey("jane@example.com")

	testCases := []struct {
		name       string
		thresholds Thresholds
		arrange    func(t *testing.T)
		want       []string
		check      func(t *testing.T, alerts []notifier.Alert)
	}{
		{name: "20 × 401 from one IP in 10 min alerts for that IP", thresholds: onlyIP,
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 12, row{ago: time.Minute, route: "/api/me", status: 401, ip: "203.0.113.7"})
				seed(t, testDB, now, 8, row{ago: 9 * time.Minute, route: "/api/notes", status: 401, ip: "203.0.113.7"})
			},
			want: []string{"security: unauthorized_per_ip 203.0.113.7"},
			check: func(t *testing.T, alerts []notifier.Alert) {
				require.Equal(t, "20 × 401 from IP 203.0.113.7 in the last 10m0s (threshold 20), on 2 routes.", alerts[0].Text)
			}},
		{name: "19 × 401 stays quiet (under the threshold)", thresholds: onlyIP,
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 19, row{ago: time.Minute, route: "/api/me", status: 401, ip: "203.0.113.7"})
			}},
		{name: "401s older than the window don't count", thresholds: onlyIP,
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 19, row{ago: time.Minute, route: "/api/me", status: 401, ip: "203.0.113.7"})
				seed(t, testDB, now, 5, row{ago: 11 * time.Minute, route: "/api/me", status: 401, ip: "203.0.113.7"})
			}},
		{name: "401s from two IPs are counted apart, and other statuses don't count", thresholds: onlyIP,
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 10, row{ago: time.Minute, route: "/api/me", status: 401, ip: "203.0.113.7"})
				seed(t, testDB, now, 10, row{ago: time.Minute, route: "/api/me", status: 401, ip: "203.0.113.8"})
				seed(t, testDB, now, 30, row{ago: time.Minute, route: "/api/me", status: 403, ip: "203.0.113.7"})
			}},
		{name: "10 failed logins (401 and 429) on one account alert for its login key, with the IPs counted",
			thresholds: Thresholds{LoginFailuresPerIdentifier: Threshold{Count: 10, Window: 15 * time.Minute}},
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 5, row{ago: 14 * time.Minute, method: "POST", route: "/api/auth/login", status: 401, ip: "203.0.113.7", loginKey: jane})
				seed(t, testDB, now, 3, row{ago: time.Minute, method: "POST", route: "/api/auth/login", status: 429, ip: "203.0.113.8", loginKey: jane})
				seed(t, testDB, now, 2, row{ago: time.Minute, method: "POST", route: "/api/auth/login", status: 429, ip: "198.51.100.1", loginKey: jane})
			},
			want: []string{"security: login_failures_per_identifier " + jane},
			check: func(t *testing.T, alerts []notifier.Alert) {
				require.Contains(t, alerts[0].Text, "10 failed logins (401 / 429) on login key "+jane+" in the last 15m0s (threshold 10), from 3 IPs.")
				require.NotContains(t, alerts[0].Text, "jane@", "never the email")
			}},
		{name: "a successful login (202) on the account doesn't count as a failure",
			thresholds: Thresholds{LoginFailuresPerIdentifier: Threshold{Count: 10, Window: 15 * time.Minute}},
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 9, row{ago: time.Minute, method: "POST", route: "/api/auth/login", status: 401, ip: "203.0.113.7", loginKey: jane})
				seed(t, testDB, now, 5, row{ago: time.Minute, method: "POST", route: "/api/auth/login", status: 202, ip: "203.0.113.7", loginKey: jane})
			}},
		{name: "50 × 404 on resource-by-id routes from one user alert for that user",
			thresholds: Thresholds{NotFoundPerUser: Threshold{Count: 50, Window: 10 * time.Minute}},
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 30, row{ago: time.Minute, route: "/api/notes/:id", path: "/api/notes/9", status: 404, userID: 42})
				seed(t, testDB, now, 20, row{ago: time.Minute, method: "DELETE", route: "/api/sessions/:id", path: "/api/sessions/x", status: 404, userID: 42})
			},
			want: []string{"security: not_found_per_user 42"},
			check: func(t *testing.T, alerts []notifier.Alert) {
				require.Equal(t, "50 × 404 on resource-by-id routes by user 42 in the last 10m0s (threshold 50), on 2 paths.", alerts[0].Text)
			}},
		{name: "404s on unmatched paths or from anonymous callers don't count as enumeration",
			thresholds: Thresholds{NotFoundPerUser: Threshold{Count: 50, Window: 10 * time.Minute}},
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 60, row{ago: time.Minute, route: "", path: "/api/nope", status: 404, userID: 42})
				seed(t, testDB, now, 60, row{ago: time.Minute, route: "/api/notes/:id", path: "/api/notes/9", status: 404})
				seed(t, testDB, now, 60, row{ago: time.Minute, route: "/api/notes", status: 404, userID: 42})
			}},
		{name: "30 admin writes from one user alert for that user",
			thresholds: Thresholds{AdminWritesPerUser: Threshold{Count: 30, Window: 10 * time.Minute}},
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 20, row{ago: time.Minute, method: "PATCH", route: "/api/admin/users/:userId", path: "/api/admin/users/5", status: 200, userID: 1})
				seed(t, testDB, now, 10, row{ago: time.Minute, method: "PATCH", route: "/api/admin/users/:userId", path: "/api/admin/users/6", status: 422, userID: 1})
			},
			want: []string{"security: admin_writes_per_user 1"}},
		{name: "admin reads (GET) don't count as admin writes",
			thresholds: Thresholds{AdminWritesPerUser: Threshold{Count: 30, Window: 10 * time.Minute}},
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 29, row{ago: time.Minute, method: "PATCH", route: "/api/admin/users/:userId", path: "/api/admin/users/5", status: 200, userID: 1})
				seed(t, testDB, now, 50, row{ago: time.Minute, route: "/api/admin/users", status: 200, userID: 1})
			}},
		{name: "HEAD and OPTIONS on admin routes don't count as admin writes",
			thresholds: Thresholds{AdminWritesPerUser: Threshold{Count: 30, Window: 10 * time.Minute}},
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 29, row{ago: time.Minute, method: "PATCH", route: "/api/admin/users/:userId", path: "/api/admin/users/5", status: 200, userID: 1})
				seed(t, testDB, now, 50, row{ago: time.Minute, method: "HEAD", route: "/api/admin/users", status: 200, userID: 1})
				seed(t, testDB, now, 50, row{ago: time.Minute, method: "OPTIONS", route: "/api/admin/users/:userId", path: "/api/admin/users/5", status: 204, userID: 1})
			}},
		{name: "admin writes from anonymous callers (refused before the role check) don't alert for anyone",
			thresholds: Thresholds{AdminWritesPerUser: Threshold{Count: 30, Window: 10 * time.Minute}},
			arrange: func(t *testing.T) {
				seed(t, testDB, now, 60, row{ago: time.Minute, method: "PATCH", route: "/api/admin/users/:userId", path: "/api/admin/users/5", status: 401})
			}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			tc.arrange(t)
			alerts := &recordingNotifier{}
			newTestWorker(tc.thresholds, now, alerts).RunOnce(context.Background())
			got := alerts.alerts()
			if tc.want == nil {
				require.Empty(t, got)
				return
			}
			require.Equal(t, tc.want, titles(got))
			if tc.check != nil {
				tc.check(t, got)
			}
		})
	}
}

// TestWorker_OncePerWindow_I: a subject alerts once per window, across runs
// and across replicas.
func TestWorker_OncePerWindow_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	now := time.Now().UTC().Truncate(time.Second)
	burst := func(t *testing.T, at time.Time) {
		seed(t, testDB, at, 20, row{route: "/api/me", status: 401, ip: "203.0.113.7"})
	}

	testCases := []struct {
		name string
		run  func(t *testing.T) []notifier.Alert
		want int
	}{
		{name: "a second run in the same window doesn't repeat the alert", want: 1, run: func(t *testing.T) []notifier.Alert {
			burst(t, now)
			alerts := &recordingNotifier{}
			newTestWorker(onlyIP, now, alerts).RunOnce(context.Background())
			newTestWorker(onlyIP, now.Add(time.Minute), alerts).RunOnce(context.Background())
			return alerts.alerts()
		}},
		{name: "a new burst after the window has passed alerts again", want: 2, run: func(t *testing.T) []notifier.Alert {
			burst(t, now)
			alerts := &recordingNotifier{}
			newTestWorker(onlyIP, now, alerts).RunOnce(context.Background())
			later := now.Add(11 * time.Minute)
			burst(t, later)
			newTestWorker(onlyIP, later, alerts).RunOnce(context.Background())
			return alerts.alerts()
		}},
		{name: "five replicas running at once send one alert", want: 1, run: func(t *testing.T) []notifier.Alert {
			burst(t, now)
			alerts := &recordingNotifier{}
			var wg sync.WaitGroup
			for range 5 {
				wg.Go(func() { newTestWorker(onlyIP, now, alerts).RunOnce(context.Background()) })
			}
			wg.Wait()
			return alerts.alerts()
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			got := tc.run(t)
			require.Len(t, got, tc.want)
			for _, a := range got {
				require.Equal(t, "security: unauthorized_per_ip 203.0.113.7", a.Title)
			}
			var n int
			require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM security_alerts WHERE rule = 'unauthorized_per_ip' AND subject = '203.0.113.7'`).Scan(&n))
			require.Equal(t, 1, n, "one claim row per rule and subject")
		})
	}
}
