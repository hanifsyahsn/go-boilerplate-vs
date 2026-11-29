package testhelper

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// SeedLoginChallengeParams is one login_otps row. The hashes are the caller's
// (authshared.LoginCodeHash, onetimetoken.Hash): this package imports no
// feature. A zero ExpiresAt is five minutes from now; a non-empty EndReason
// ends the row now.
type SeedLoginChallengeParams struct {
	UserID      int64
	TokenHash   string
	CodeHash    string
	TrustDevice bool
	Attempts    int32
	ExpiresAt   time.Time
	EndReason   string
}

// SeedLoginChallenge inserts a login challenge and returns its id.
func SeedLoginChallenge(t *testing.T, db *sql.DB, p SeedLoginChallengeParams) uuid.UUID {
	t.Helper()
	if p.ExpiresAt.IsZero() {
		p.ExpiresAt = time.Now().Add(5 * time.Minute)
	}
	id := uuid.New()
	_, err := db.Exec(`
		INSERT INTO login_otps (id, user_id, challenge_token_hash, code_hash, trust_device, attempts, expires_at,
		                        ended_at, end_reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7,
		        CASE WHEN $8::varchar <> '' THEN now() END, NULLIF($8::varchar, ''))
	`, id, p.UserID, p.TokenHash, p.CodeHash, p.TrustDevice, p.Attempts, p.ExpiresAt, p.EndReason)
	require.NoError(t, err, "seed login challenge")
	return id
}

// SeededLoginChallenge is one login_otps row, as read back by tests.
type SeededLoginChallenge struct {
	ID          uuid.UUID
	UserID      int64
	TokenHash   string
	CodeHash    string
	TrustDevice bool
	Attempts    int32
	ResendCount int32
	LastSentAt  time.Time
	ExpiresAt   time.Time
	EndedAt     sql.NullTime
	EndReason   sql.NullString
}

// GetLoginChallenges reads every login_otps row of a user, oldest first.
func GetLoginChallenges(t *testing.T, db *sql.DB, userID int64) []SeededLoginChallenge {
	t.Helper()
	rows, err := db.Query(`
		SELECT id, user_id, challenge_token_hash, code_hash, trust_device, attempts, resend_count, last_sent_at,
		       expires_at, ended_at, end_reason
		FROM login_otps WHERE user_id = $1 ORDER BY created_at, id
	`, userID)
	require.NoError(t, err, "get login challenges of %d", userID)
	defer func() { _ = rows.Close() }()
	var out []SeededLoginChallenge
	for rows.Next() {
		var c SeededLoginChallenge
		require.NoError(t, rows.Scan(&c.ID, &c.UserID, &c.TokenHash, &c.CodeHash, &c.TrustDevice, &c.Attempts,
			&c.ResendCount, &c.LastSentAt, &c.ExpiresAt, &c.EndedAt, &c.EndReason))
		out = append(out, c)
	}
	require.NoError(t, rows.Err())
	return out
}

// CountRows counts the rows of a table (a fixed name from the test, never
// input).
func CountRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM `+table).Scan(&n), "count %s", table) // #nosec G202 -- a table name from test code
	return n
}
