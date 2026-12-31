package passwordchange

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordchange/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/password"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestService_Change_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	const (
		composed   = "caf\u00e9-Passw0rd"
		decomposed = "cafe\u0301-Passw0rd"
	)

	testCases := []struct {
		name     string
		legacy   string // set: the stored hash is bcrypt of these bytes as sent (made before decision 0019)
		current  string
		next     string // the new password; "" = "N3w-Passw0rd"
		signsIn  string // a form the new password must match; "" = next
		wantCode apperror.Code
	}{
		{name: "the right current password: the new one works, the other devices are signed out, this one stays", current: testhelper.DefaultPassword},
		{name: "a wrong current password: 422 and nothing changes", current: "nope", wantCode: CodeWrongPassword},
		{name: "a current password whose hash predates NFC (decomposed bytes) is accepted",
			legacy: decomposed, current: decomposed},
		{name: "a new password set decomposed (a Mac) signs in composed (another device)",
			current: testhelper.DefaultPassword, next: decomposed, signsIn: composed},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
			if tc.legacy != "" {
				b, err := bcrypt.GenerateFromPassword([]byte(tc.legacy), bcrypt.MinCost)
				require.NoError(t, err)
				_, err = testDB.Exec(`UPDATE users SET password_hash = $1 WHERE id = $2`, string(b), userID)
				require.NoError(t, err)
			}
			if tc.next == "" {
				tc.next = "N3w-Passw0rd"
			}
			if tc.signsIn == "" {
				tc.signsIn = tc.next
			}
			mine := testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: uuid.New(), UserID: userID})
			other := testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: uuid.New(), UserID: userID})
			fake := &mailer.Fake{}
			svc := NewService(sqlc.New(testDB), NewStore(testDB), ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: 15 * time.Minute}),
				authshared.Emailer{Mailer: fake, Jobs: workpool.Inline(), Codes: workpool.Inline()})

			err := svc.Change(context.Background(), userID, mine, Request{CurrentPassword: tc.current, Password: tc.next})

			user := testhelper.GetUser(t, testDB, userID)
			if !tc.wantCode.IsZero() {
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, tc.wantCode, appErr.Code)
				require.True(t, password.Check(user.PasswordHash, testhelper.DefaultPassword))
				require.False(t, testhelper.GetSession(t, testDB, other).RevokedAt.Valid)
				require.Empty(t, fake.Sent())
				return
			}
			require.NoError(t, err)
			require.Equal(t, password.Match{OK: true}, password.Verify(user.PasswordHash, tc.signsIn), "stored in NFC")
			require.False(t, testhelper.GetSession(t, testDB, mine).RevokedAt.Valid, "the caller stays signed in")
			require.Equal(t, authshared.RevokeReasonPasswordChanged, testhelper.GetSession(t, testDB, other).RevokeReason.String)
			require.Equal(t, []mailer.Message{authshared.PasswordChangedEmail("jane@example.com")}, fake.Sent())
		})
	}
}

func newChangeService() S {
	return NewService(sqlc.New(testDB), NewStore(testDB), ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: 15 * time.Minute}),
		authshared.Emailer{Mailer: &mailer.Fake{}, Jobs: workpool.Inline(), Codes: workpool.Inline()})
}

// TestService_Change_EndsLoginChallenges_I: a code sent to a login started
// with the old password can't sign in after the change (decision 0023, item 13).
func TestService_Change_EndsLoginChallenges_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	testCases := []struct {
		name      string
		current   string
		wantEnded bool
	}{
		{name: "a change ends every pending login challenge of the user (password_changed), keeps an already ended one's reason, leaves another user's alone",
			current: testhelper.DefaultPassword, wantEnded: true},
		{name: "a refused change (wrong current password) leaves the pending login challenges live", current: "nope"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})
			otherID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})
			mine := testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: uuid.New(), UserID: userID})
			testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: userID, TokenHash: "h1", CodeHash: "c"})
			testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: userID, TokenHash: "h4", CodeHash: "c"})
			testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: userID, TokenHash: "h2", CodeHash: "c",
				EndReason: authshared.ChallengeEndTooManyAttempts})
			testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: otherID, TokenHash: "h3", CodeHash: "c"})

			err := newChangeService().Change(context.Background(), userID, mine,
				Request{CurrentPassword: tc.current, Password: "N3w-Passw0rd"})

			challenges := testhelper.GetLoginChallenges(t, testDB, userID)
			require.Len(t, challenges, 3)
			require.Equal(t, authshared.ChallengeEndTooManyAttempts, challenges[2].EndReason.String, "an ended challenge keeps its reason")
			require.False(t, testhelper.GetLoginChallenges(t, testDB, otherID)[0].EndedAt.Valid, "another user's challenge stays live")
			if !tc.wantEnded {
				require.Error(t, err)
				for _, c := range challenges[:2] {
					require.False(t, c.EndedAt.Valid, "nothing changed")
				}
				return
			}
			require.NoError(t, err)
			for _, c := range challenges[:2] {
				require.Equal(t, authshared.ChallengeEndPasswordChanged, c.EndReason.String)
			}
		})
	}
}

// TestService_Change_VerifyInFlight_I: the lock order with a login-code
// verification (challenge, then users). The change ends the challenges before
// it writes users, so it waits for the verification instead of deadlocking it.
func TestService_Change_VerifyInFlight_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	testCases := []struct {
		name string
	}{
		{name: "a change while a verification holds the challenge waits for it, then both commit: the challenge stays verified, the password is changed"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})
			mine := testhelper.SeedRefreshToken(t, testDB, testhelper.SeedRefreshTokenParams{Jti: uuid.New(), UserID: userID})
			challengeID := testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: userID, TokenHash: "h1", CodeHash: "c"})
			svc := newChangeService()

			verification := testhelper.BeginVerification(t, testDB, challengeID, userID)
			done := testhelper.Async(func() error {
				return svc.Change(context.Background(), userID, mine, Request{CurrentPassword: testhelper.DefaultPassword, Password: "N3w-Passw0rd"})
			})
			testhelper.RequireBlocked(t, done, 300*time.Millisecond)
			verification.Finish(t)
			require.NoError(t, testhelper.Await(t, done))

			require.Equal(t, authshared.ChallengeEndVerified, testhelper.GetLoginChallenges(t, testDB, userID)[0].EndReason.String)
			require.True(t, testhelper.GetSession(t, testDB, verification.FamilyID).RevokedAt.Valid, "the session the verification started is revoked")
			require.True(t, testhelper.GetRefreshToken(t, testDB, verification.JTI).RevokedAt.Valid, "and its refresh token")
			require.True(t, password.Check(testhelper.GetUser(t, testDB, userID).PasswordHash, "N3w-Passw0rd"))
		})
	}
}
