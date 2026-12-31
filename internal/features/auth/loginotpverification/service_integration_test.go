package loginotpverification

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"strconv"
	"testing"
	"time"

	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	platformconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

const (
	testToken = "challenge-token-of-the-test"
	testCode  = "246810"
)

// seedChallenge stores a challenge for testToken / testCode.
func seedChallenge(t *testing.T, p testhelper.SeedLoginChallengeParams) {
	t.Helper()
	if p.TokenHash == "" {
		p.TokenHash = onetimetoken.Hash(testToken)
	}
	p.CodeHash = authshared.LoginCodeHash(testToken, testCode)
	testhelper.SeedLoginChallenge(t, testDB, p)
}

func codeOf(err error) apperror.Code {
	var appErr *apperror.AppError
	if errors.As(err, &appErr) {
		return appErr.Code
	}
	return apperror.Code{}
}

func TestService_Verify_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	maker, err := jwttoken.NewTokenMakerES256(key, &key.PublicKey, nil, "client", "issuer")
	require.NoError(t, err)
	const untrustedTTL = 30 * time.Minute
	newService := func(failures ratelimit.Limiter) S {
		return NewService(NewStore(testDB), maker, time.Minute, time.Hour, untrustedTTL, failures, testaccount.Accounts{}, nil)
	}
	roomy := func() ratelimit.Limiter { return ratelimit.NewMemory(ratelimit.Rate{Burst: 100, Per: time.Hour}) }
	client := Client{IP: "203.0.113.7", UserAgent: "Mozilla/5.0 (test)"}

	testCases := []struct {
		name string
		run  func(t *testing.T, userID int64)
	}{
		{name: "the right code, trusted at login: a trusted session with no cap, the challenge ended as verified, the email verified",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID, TrustDevice: true})
				got, err := newService(roomy()).Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.NoError(t, err)

				claims, err := maker.VerifyAccessToken(got.Tokens.AccessToken)
				require.NoError(t, err)
				require.Equal(t, float64(userID), claims[platformconstant.SubKey])
				require.Equal(t, "admin", claims[platformconstant.RoleKey])
				stored := testhelper.GetRefreshToken(t, testDB, got.Tokens.RefreshTokenID)
				require.Equal(t, stored.FamilyID.String(), claims[platformconstant.SessionIDKey], "the access token's sid is the session")
				require.False(t, stored.SessionExpiresAt.Valid, "a trusted session has no cap")
				session := testhelper.GetSession(t, testDB, stored.FamilyID)
				require.Equal(t, userID, session.UserID)
				require.True(t, session.Trusted)
				require.Equal(t, "Mozilla/5.0 (test)", session.UserAgent)
				require.Equal(t, "203.0.113.7", session.ClientIP)

				ch := testhelper.GetLoginChallenges(t, testDB, userID)[0]
				require.True(t, ch.EndedAt.Valid)
				require.Equal(t, authshared.ChallengeEndVerified, ch.EndReason.String)
				require.True(t, testhelper.GetUser(t, testDB, userID).EmailVerifiedAt.Valid, "the code proved the inbox")
			}},
		{name: "untrusted at login: the session is capped",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID})
				got, err := newService(roomy()).Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.NoError(t, err)
				stored := testhelper.GetRefreshToken(t, testDB, got.Tokens.RefreshTokenID)
				require.True(t, stored.SessionExpiresAt.Valid)
				require.WithinDuration(t, time.Now().Add(untrustedTTL), stored.SessionExpiresAt.Time, 5*time.Second)
				require.False(t, testhelper.GetSession(t, testDB, stored.FamilyID).Trusted)
			}},
		{name: "an email verified earlier keeps its first verification time",
			run: func(t *testing.T, userID int64) {
				_, err := testDB.Exec(`UPDATE users SET email_verified_at = '2026-01-01T00:00:00Z' WHERE id = $1`, userID)
				require.NoError(t, err)
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID})
				_, err = newService(roomy()).Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.NoError(t, err)
				require.Equal(t, 2026, testhelper.GetUser(t, testDB, userID).EmailVerifiedAt.Time.Year())
				require.Equal(t, time.January, testhelper.GetUser(t, testDB, userID).EmailVerifiedAt.Time.Month())
			}},
		{name: "a code works once: the same right code again is invalid_challenge, and only one session exists",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID})
				svc := newService(roomy())
				_, err := svc.Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.NoError(t, err)
				_, err = svc.Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.Equal(t, authshared.CodeInvalidChallenge, codeOf(err))
				require.Equal(t, 1, testhelper.CountRows(t, testDB, "auth_sessions"))
			}},
		{name: "a wrong code from a client that hung up is still counted on the challenge and in the limiter (decision 0046)",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID})
				failures := ratelimit.NewMemory(ratelimit.Rate{Burst: 1, Per: time.Hour})
				gone, hangUp := context.WithCancel(context.Background())
				hangUp()
				_, err := newService(failures).Verify(gone, Request{ChallengeToken: testToken, Code: "135791"}, client)
				require.Equal(t, authshared.CodeWrongCode, codeOf(err))
				require.Equal(t, int32(1), testhelper.GetLoginChallenges(t, testDB, userID)[0].Attempts, "the guess was counted")
				d, err := failures.Take(context.Background(), "otp:"+strconv.FormatInt(userID, 10))
				require.NoError(t, err)
				require.False(t, d.Allowed, "the limiter token stayed taken: no free guess")
			}},
		{name: "the right code from a client that hung up still ends the challenge and starts one session",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID})
				gone, hangUp := context.WithCancel(context.Background())
				hangUp()
				_, err := newService(roomy()).Verify(gone, Request{ChallengeToken: testToken, Code: testCode}, client)
				require.NoError(t, err)
				require.Equal(t, authshared.ChallengeEndVerified, testhelper.GetLoginChallenges(t, testDB, userID)[0].EndReason.String)
				require.Equal(t, 1, testhelper.CountRows(t, testDB, "auth_sessions"))
			}},
		{name: "five wrong codes: four wrong_code, the fifth ends the challenge (too_many_attempts); then even the right code is invalid_challenge",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID})
				svc := newService(roomy())
				for i := 1; i <= 5; i++ {
					_, err := svc.Verify(context.Background(), Request{ChallengeToken: testToken, Code: "000000"}, client)
					want := authshared.CodeWrongCode
					if i == 5 {
						want = authshared.CodeInvalidChallenge
					}
					require.Equal(t, want, codeOf(err), "wrong code %d", i)
					require.Equal(t, int32(i), testhelper.GetLoginChallenges(t, testDB, userID)[0].Attempts, "wrong code %d is counted", i)
				}
				ch := testhelper.GetLoginChallenges(t, testDB, userID)[0]
				require.Equal(t, authshared.ChallengeEndTooManyAttempts, ch.EndReason.String)
				_, err := svc.Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.Equal(t, authshared.CodeInvalidChallenge, codeOf(err))
				require.Zero(t, testhelper.CountRows(t, testDB, "auth_sessions"))
			}},
		{name: "wrong codes are counted per user across challenges: past the budget the next challenge is a 429, the right code included",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID, TokenHash: onetimetoken.Hash("first")})
				svc := newService(ratelimit.NewMemory(ratelimit.Rate{Burst: 2, Per: time.Hour}))
				for range 2 {
					_, err := svc.Verify(context.Background(), Request{ChallengeToken: "first", Code: "000000"}, client)
					require.Equal(t, authshared.CodeWrongCode, codeOf(err))
				}
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID})
				_, err := svc.Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.Equal(t, apperror.CodeTooManyRequests, codeOf(err))
				require.False(t, testhelper.GetLoginChallenges(t, testDB, userID)[1].EndedAt.Valid, "a refused attempt changes nothing")
			}},
		{name: "an expired challenge: invalid_challenge, nothing changes",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID, ExpiresAt: time.Now().Add(-time.Second)})
				_, err := newService(roomy()).Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.Equal(t, authshared.CodeInvalidChallenge, codeOf(err))
				require.False(t, testhelper.GetLoginChallenges(t, testDB, userID)[0].EndedAt.Valid)
				require.Zero(t, testhelper.CountRows(t, testDB, "auth_sessions"))
			}},
		{name: "a challenge superseded by a newer login: invalid_challenge",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID, EndReason: authshared.ChallengeEndSuperseded})
				_, err := newService(roomy()).Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.Equal(t, authshared.CodeInvalidChallenge, codeOf(err))
			}},
		{name: "an account deactivated while its challenge waited: account_inactive, the challenge stays as it was, no session",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID})
				_, err := testDB.Exec(`UPDATE users SET is_active = false WHERE id = $1`, userID)
				require.NoError(t, err)
				_, err = newService(roomy()).Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
				require.Equal(t, middleware.CodeAccountInactive, codeOf(err))
				require.False(t, testhelper.GetLoginChallenges(t, testDB, userID)[0].EndedAt.Valid)
				require.False(t, testhelper.GetUser(t, testDB, userID).EmailVerifiedAt.Valid)
				require.Zero(t, testhelper.CountRows(t, testDB, "auth_sessions"))
			}},
		{name: "the right code sent twice at once: the challenge lock lets exactly one sign in, the other finds it ended",
			run: func(t *testing.T, userID int64) {
				seedChallenge(t, testhelper.SeedLoginChallengeParams{UserID: userID})
				svc := newService(roomy())
				verify := func() error {
					_, err := svc.Verify(context.Background(), Request{ChallengeToken: testToken, Code: testCode}, client)
					return err
				}
				a, b := testhelper.Async(verify), testhelper.Async(verify)
				errA, errB := testhelper.Await(t, a), testhelper.Await(t, b)
				if errA != nil {
					errA, errB = errB, errA
				}
				require.NoError(t, errA)
				require.Equal(t, authshared.CodeInvalidChallenge, codeOf(errB))
				require.Equal(t, 1, testhelper.CountRows(t, testDB, "auth_sessions"))
			}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com", Role: "admin"})
			tc.run(t, userID)
		})
	}
}
