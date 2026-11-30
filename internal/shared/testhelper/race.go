package testhelper

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Rotation is a refresh caught mid-flight, the way auth/refresh runs it: in
// one open transaction it has locked the session row, then the token row,
// inserted the successor and spent the old token. Nothing is visible to
// others until Commit. Tests use it to start a revoke while a refresh holds
// its locks.
type Rotation struct {
	NewJTI uuid.UUID
	tx     *sql.Tx
}

// BeginRotation starts a Rotation of oldJTI (a live token of familyID).
func BeginRotation(t *testing.T, db *sql.DB, familyID, oldJTI uuid.UUID, userID int64) *Rotation {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() }) // a no-op after Commit

	r := &Rotation{NewJTI: uuid.New(), tx: tx}
	_, err = tx.Exec(`SELECT 1 FROM auth_sessions WHERE family_id = $1 FOR UPDATE`, familyID)
	require.NoError(t, err)
	_, err = tx.Exec(`SELECT 1 FROM refresh_tokens WHERE jti = $1 FOR UPDATE`, oldJTI)
	require.NoError(t, err)
	_, err = tx.Exec(`INSERT INTO refresh_tokens (jti, user_id, family_id, expires_at)
		VALUES ($1, $2, $3, now() + interval '1 hour')`, r.NewJTI, userID, familyID)
	require.NoError(t, err)
	_, err = tx.Exec(`UPDATE refresh_tokens SET revoked_at = now(), replaced_by = $2 WHERE jti = $1`, oldJTI, r.NewJTI)
	require.NoError(t, err)
	return r
}

// Commit ends the Rotation: the successor becomes visible.
func (r *Rotation) Commit(t *testing.T) {
	t.Helper()
	require.NoError(t, r.tx.Commit())
}

// LockSessionRow opens a transaction holding the session row of familyID
// (FOR UPDATE), the way every revoke starts. The caller finishes it (revoke
// in it, then commit); it is rolled back at cleanup otherwise.
func LockSessionRow(t *testing.T, db *sql.DB, familyID uuid.UUID) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.Exec(`SELECT 1 FROM auth_sessions WHERE family_id = $1 FOR UPDATE`, familyID)
	require.NoError(t, err)
	return tx
}

// Async runs fn in a goroutine and delivers its error.
func Async(fn func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- fn() }()
	return done
}

// RequireBlocked asserts that done delivers nothing for d: the call behind it
// is waiting on a lock.
func RequireBlocked(t *testing.T, done <-chan error, d time.Duration) {
	t.Helper()
	select {
	case err := <-done:
		require.FailNow(t, "the call returned instead of waiting for the lock", "err: %v", err)
	case <-time.After(d):
	}
}

// Await returns what done delivers, failing the test after 10 s (a deadlock
// Postgres didn't break, or a lock never released).
func Await(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the call never returned")
		return nil
	}
}

// Verification is a login-code verification caught mid-flight, the way
// auth/loginotpverification runs it: in one open transaction it has locked
// the challenge row (FOR UPDATE). Finish does the rest in that order — ends
// the challenge (verified), writes the users row (email verified), starts the
// session (FamilyID) with its first refresh token (JTI) — and commits. Tests
// use it to start a password reset / change while a verification holds the
// challenge.
type Verification struct {
	FamilyID    uuid.UUID
	JTI         uuid.UUID
	challengeID uuid.UUID
	userID      int64
	tx          *sql.Tx
}

// BeginVerification starts a Verification of a live challenge of userID.
func BeginVerification(t *testing.T, db *sql.DB, challengeID uuid.UUID, userID int64) *Verification {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() }) // a no-op after Commit
	_, err = tx.Exec(`SELECT 1 FROM login_otps WHERE id = $1 FOR UPDATE`, challengeID)
	require.NoError(t, err)
	return &Verification{FamilyID: uuid.New(), JTI: uuid.New(), challengeID: challengeID, userID: userID, tx: tx}
}

// Finish ends the challenge, writes the users row, starts the session and
// commits. An error here
// (a deadlock Postgres broke) means the other transaction took the users row
// before the challenge.
func (v *Verification) Finish(t *testing.T) {
	t.Helper()
	_, err := v.tx.Exec(`UPDATE login_otps SET ended_at = now(), end_reason = 'verified' WHERE id = $1`, v.challengeID)
	require.NoError(t, err)
	_, err = v.tx.Exec(`UPDATE users SET email_verified_at = COALESCE(email_verified_at, now()) WHERE id = $1`, v.userID)
	require.NoError(t, err, "the users row was held: a password write took it before the challenges")
	_, err = v.tx.Exec(`
		WITH session AS (INSERT INTO auth_sessions (family_id, user_id, trusted) VALUES ($1, $2, false))
		INSERT INTO refresh_tokens (jti, user_id, family_id, expires_at) VALUES ($3, $2, $1, now() + interval '1 hour')
	`, v.FamilyID, v.userID, v.JTI)
	require.NoError(t, err)
	require.NoError(t, v.tx.Commit())
}
