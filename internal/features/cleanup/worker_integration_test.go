package cleanup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/cleanup/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

func countRows(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM `+table).Scan(&n)) // #nosec G202 -- a table name from the test itself
	return n
}

func exists(t *testing.T, query string, arg any) bool {
	t.Helper()
	var ok bool
	require.NoError(t, testDB.QueryRow(`SELECT EXISTS (`+query+`)`, arg).Scan(&ok)) // #nosec G202 -- a query from the test itself
	return ok
}

func TestWorker_RunOnce_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	hourAgo, inAnHour := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)

	testCases := []struct {
		name      string
		retention time.Duration
		batchSize int32
		run       func(t *testing.T, w *Worker, userID int64)
	}{
		{name: "refresh tokens: expired and past-cap ones deleted, a live one and a revoked-but-unexpired one kept",
			retention: 0, batchSize: 10_000, run: func(t *testing.T, w *Worker, userID int64) {
				expired, capped, live, revoked := uuid.New(), uuid.New(), uuid.New(), uuid.New()
				expiredUnderCap, liveUnderCap := uuid.New(), uuid.New()
				testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: expired, UserID: userID, ExpiresAt: hourAgo})
				testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: capped, UserID: userID, SessionExpiresAt: &hourAgo})
				testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: live, UserID: userID})
				testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: revoked, UserID: userID, RevokedAt: &hourAgo})
				// An untrusted session's tokens: the earlier of the token's expiry and the session's cap decides.
				testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: expiredUnderCap, UserID: userID, ExpiresAt: hourAgo, SessionExpiresAt: &inAnHour})
				testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: liveUnderCap, UserID: userID, SessionExpiresAt: &inAnHour})

				res := w.RunOnce(context.Background())
				require.Equal(t, int64(3), res.RefreshTokens)
				const q = `SELECT 1 FROM refresh_tokens WHERE jti = $1`
				require.False(t, exists(t, q, expired))
				require.False(t, exists(t, q, capped))
				require.False(t, exists(t, q, expiredUnderCap), "an expired token goes even while its session's cap is ahead")
				require.True(t, exists(t, q, live))
				require.True(t, exists(t, q, liveUnderCap), "a live token under a cap still ahead is kept")
				require.True(t, exists(t, q, revoked), "reuse detection still needs a spent token's row")
				require.Equal(t, int64(3), res.AuthSessions, "the three sessions left without a token go too")
			}},
		{name: "sessions: one whose family has no token left is deleted, one with a token kept",
			retention: 0, batchSize: 10_000, run: func(t *testing.T, w *Worker, userID int64) {
				orphan := testhelper.SeedSession(t, testDB, testhelper.SeedSessionParams{UserID: userID})
				kept := testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: uuid.New(), UserID: userID})

				res := w.RunOnce(context.Background())
				require.Equal(t, int64(1), res.AuthSessions)
				const q = `SELECT 1 FROM auth_sessions WHERE family_id = $1`
				require.False(t, exists(t, q, orphan))
				require.True(t, exists(t, q, kept))
			}},
		{name: "one-time tokens: expired ones deleted (used or not), unexpired kept",
			retention: 0, batchSize: 10_000, run: func(t *testing.T, w *Worker, userID int64) {
				old := testhelper.SeedAuthToken(t, testDB, testhelper.SeedAuthTokenParams{UserID: userID, Plain: "a", ExpiresAt: hourAgo})
				usedOld := testhelper.SeedAuthToken(t, testDB, testhelper.SeedAuthTokenParams{UserID: userID, Plain: "b", ExpiresAt: hourAgo, Used: true})
				fresh := testhelper.SeedAuthToken(t, testDB, testhelper.SeedAuthTokenParams{UserID: userID, Plain: "c", ExpiresAt: inAnHour})

				res := w.RunOnce(context.Background())
				require.Equal(t, int64(2), res.AuthTokens)
				const q = `SELECT 1 FROM auth_tokens WHERE id = $1`
				require.False(t, exists(t, q, old))
				require.False(t, exists(t, q, usedOld))
				require.True(t, exists(t, q, fresh))
			}},
		{name: "login challenges: expired ones deleted (ended or not), unexpired kept",
			retention: 0, batchSize: 10_000, run: func(t *testing.T, w *Worker, userID int64) {
				old := testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: userID, TokenHash: "a", CodeHash: "a", ExpiresAt: hourAgo})
				endedOld := testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: userID, TokenHash: "b", CodeHash: "b",
					ExpiresAt: hourAgo, EndReason: "verified"})
				fresh := testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: userID, TokenHash: "c", CodeHash: "c", ExpiresAt: inAnHour})

				res := w.RunOnce(context.Background())
				require.Equal(t, int64(2), res.LoginOTPs)
				const q = `SELECT 1 FROM login_otps WHERE id = $1`
				require.False(t, exists(t, q, old))
				require.False(t, exists(t, q, endedOld))
				require.True(t, exists(t, q, fresh))
			}},
		{name: "activity rows older than the retention deleted, newer kept",
			retention: 24 * time.Hour, batchSize: 10_000, run: func(t *testing.T, w *Worker, _ int64) {
				seedActivity(t, time.Now().Add(-48*time.Hour), 3)
				seedActivity(t, time.Now().Add(-time.Hour), 2)

				res := w.RunOnce(context.Background())
				require.Equal(t, int64(3), res.ActivityLogs)
				require.Equal(t, 2, countRows(t, "api_activity_logs"))
			}},
		{name: "a retention of 0 keeps every activity row",
			retention: 0, batchSize: 10_000, run: func(t *testing.T, w *Worker, _ int64) {
				seedActivity(t, time.Now().Add(-100000*time.Hour), 3)

				res := w.RunOnce(context.Background())
				require.Zero(t, res.ActivityLogs)
				require.Equal(t, 3, countRows(t, "api_activity_logs"))
			}},
		{name: "security alert claims older than the longest window (24 h) deleted, newer kept",
			retention: 0, batchSize: 10_000, run: func(t *testing.T, w *Worker, _ int64) {
				_, err := testDB.Exec(`INSERT INTO security_alerts (rule, subject, alerted_at) VALUES
					('unauthorized_per_ip', 'old', now() - interval '25 hours'),
					('unauthorized_per_ip', 'fresh', now() - interval '23 hours')`)
				require.NoError(t, err)

				res := w.RunOnce(context.Background())
				require.Equal(t, int64(1), res.SecurityAlerts)
				const q = `SELECT 1 FROM security_alerts WHERE subject = $1`
				require.False(t, exists(t, q, "old"))
				require.True(t, exists(t, q, "fresh"), "a claim inside the longest window still holds its alert back")
			}},
		{name: "more than one batch is deleted fully",
			retention: time.Hour, batchSize: 2, run: func(t *testing.T, w *Worker, _ int64) {
				seedActivity(t, time.Now().Add(-48*time.Hour), 5)

				res := w.RunOnce(context.Background())
				require.Equal(t, int64(5), res.ActivityLogs)
				require.Zero(t, countRows(t, "api_activity_logs"))
			}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})
			w := NewWorker(sqlc.New(testDB), tc.retention)
			w.batchSize = tc.batchSize
			tc.run(t, w, userID)
		})
	}
}

// seedActivity inserts n activity rows at occurredAt.
func seedActivity(t *testing.T, occurredAt time.Time, n int) {
	t.Helper()
	for range n {
		_, err := testDB.Exec(`INSERT INTO api_activity_logs (occurred_at, method, path, status, latency_ms, response_bytes)
			VALUES ($1, 'GET', '/api/x', 200, 1, 0)`, occurredAt)
		require.NoError(t, err)
	}
}

// TestWorker_SecurityAlertClaimRace_I: a stale claim the securityalert worker
// takes again (the upsert moves its alerted_at to now) while the cleanup
// DELETE is waiting on that row must survive: the DELETE re-checks the age on
// the updated row (Postgres re-evaluates only the outer WHERE on a row changed
// under it), so a live claim is never deleted and its subject can't alert
// twice in one window.
func TestWorker_SecurityAlertClaimRace_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	testCases := []struct {
		name string
	}{
		{name: "a claim renewed while the cleanup waits on its row is kept"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := testDB.ExecContext(ctx, `INSERT INTO security_alerts (rule, subject, alerted_at)
				VALUES ('unauthorized_per_ip', '203.0.113.7', now() - interval '25 hours')`)
			require.NoError(t, err)

			// the securityalert worker renews the stale claim, not yet committed
			claim, err := testDB.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = claim.Rollback() }()
			_, err = claim.ExecContext(ctx, `UPDATE security_alerts SET alerted_at = now()
				WHERE rule = 'unauthorized_per_ip' AND subject = '203.0.113.7'`)
			require.NoError(t, err)

			// the cleanup starts meanwhile: its snapshot still sees the old row, so it waits on the row lock
			w := NewWorker(sqlc.New(testDB), 0)
			deleted := make(chan int64, 1)
			go func() {
				n, _ := sqlc.New(testDB).DeleteOldSecurityAlerts(ctx, sqlc.DeleteOldSecurityAlertsParams{
					Before: w.now().Add(-securityAlertKeep), BatchSize: 10})
				deleted <- n
			}()
			require.Eventually(t, func() bool {
				var waiting bool
				require.NoError(t, testDB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE wait_event_type = 'Lock' AND query LIKE '%DELETE FROM security_alerts%')`).Scan(&waiting))
				return waiting
			}, 10*time.Second, 20*time.Millisecond, "the cleanup DELETE never waited on the claimed row")

			require.NoError(t, claim.Commit())
			require.Zero(t, <-deleted, "the renewed claim was deleted")
			require.True(t, exists(t, `SELECT 1 FROM security_alerts WHERE subject = $1`, "203.0.113.7"))
		})
	}
}

// cleanupDeletes cuts query/queries.sql into its named statements, with each sqlc.arg replaced by a value Postgres
// can plan (EXPLAIN takes no parameters).
func cleanupDeletes(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("query", "queries.sql"))
	require.NoError(t, err)
	args := strings.NewReplacer("sqlc.arg(batch_size)::int", "10000", "sqlc.arg(before)::timestamptz", "now()")
	out := map[string]string{}
	for _, part := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "-- name: ")[1:] {
		name, body, _ := strings.Cut(part, " ")
		_, sql, _ := strings.Cut(body, "\n")
		out[name] = args.Replace(sql)
	}
	return out
}

// TestCleanup_DeletesUseAnIndex_I (migrations 000013, 000014): each time-bounded cleanup delete can find its rows
// through an index, so a run's batches — and its last, short one — don't read the whole table. With sequential scans
// priced out, a plan that still reads the table means no index matches the query's condition (an index on
// expires_at alone can't serve an OR with session_expires_at; refresh_tokens_expiry_idx is on LEAST(...)).
func TestCleanup_DeletesUseAnIndex_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	deletes := cleanupDeletes(t)
	testCases := []struct {
		name  string
		query string
		table string
		index string // the index the condition is served by
	}{
		{name: "refresh tokens past their expiry or their session's cap", query: "DeleteExpiredRefreshTokens", table: "refresh_tokens", index: "refresh_tokens_expiry_idx"},
		{name: "one-time email tokens past their expiry", query: "DeleteExpiredAuthTokens", table: "auth_tokens", index: "auth_tokens_expires_at_idx"},
		{name: "login challenges past their expiry", query: "DeleteExpiredLoginChallenges", table: "login_otps", index: "login_otps_expires_at_idx"},
		{name: "activity rows older than the retention", query: "DeleteOldActivityLogs", table: "api_activity_logs", index: "api_activity_logs_occurred_at_idx"},
		{name: "security alert claims older than the longest window", query: "DeleteOldSecurityAlerts", table: "security_alerts", index: "security_alerts_alerted_at_idx"},
	}
	// Every delete of the file is listed here but the orphan sessions' (it has no time bound: NOT EXISTS over
	// refresh_tokens' family index), so a new one fails this test until it says which index serves it.
	t.Run("every time-bounded delete of query/queries.sql is checked", func(t *testing.T) {
		listed := map[string]bool{"DeleteOrphanSessions": true}
		for _, tc := range testCases {
			listed[tc.query] = true
		}
		for name := range deletes {
			require.True(t, listed[name], "%s has no case here: add it with the index that serves its condition", name)
		}
	})
	for _, tc := range testCases {
		t.Run(tc.name+" are found through an index", func(t *testing.T) {
			sql, ok := deletes[tc.query]
			require.True(t, ok, "%s not in query/queries.sql", tc.query)
			tx, err := testDB.Begin()
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			_, err = tx.Exec(`SET LOCAL enable_seqscan = off`)
			require.NoError(t, err)
			rows, err := tx.Query(`EXPLAIN ` + sql) // #nosec G202 -- the repository's own query file
			require.NoError(t, err)
			defer func() { _ = rows.Close() }()
			var plan []string
			for rows.Next() {
				var line string
				require.NoError(t, rows.Scan(&line))
				plan = append(plan, line)
			}
			require.NoError(t, rows.Err())
			text := strings.Join(plan, "\n")
			require.NotRegexp(t, `Seq Scan on `+tc.table+`\b`, text, "no index serves the delete's condition:\n%s", text)
			require.Regexp(t, `Index (Only )?Scan (using|on) `+tc.index+`\b`, text, "the condition isn't served by %s:\n%s", tc.index, text)
		})
	}
}
