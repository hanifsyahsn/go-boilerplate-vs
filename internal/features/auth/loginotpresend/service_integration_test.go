package loginotpresend

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

const (
	testToken = "challenge-token-of-the-test"
	oldCode   = "246810"
)

var codeIn = regexp.MustCompile(`code is (\d{6})\.`)

func codeOf(err error) apperror.Code {
	var appErr *apperror.AppError
	if errors.As(err, &appErr) {
		return appErr.Code
	}
	return apperror.Code{}
}

func TestService_Resend_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	newService := func(mail *mailer.Fake) S {
		return NewService(NewStore(testDB), authshared.Emailer{Mailer: mail, Jobs: workpool.Inline(), Codes: workpool.Inline()},
			ratelimit.NewMemory(ratelimit.Rate{Burst: 100, Per: time.Minute}), testaccount.Accounts{})
	}
	// seed stores a challenge for testToken whose code is oldCode, last sent sentAgo ago.
	seed := func(t *testing.T, userID int64, sentAgo time.Duration, resends, attempts int32) {
		t.Helper()
		testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: userID,
			TokenHash: onetimetoken.Hash(testToken), CodeHash: authshared.LoginCodeHash(testToken, oldCode), Attempts: attempts})
		_, err := testDB.Exec(`UPDATE login_otps SET last_sent_at = now() - $1::interval, resend_count = $2`,
			sentAgo.String(), resends)
		require.NoError(t, err)
	}

	testCases := []struct {
		name string
		run  func(t *testing.T, userID int64)
	}{
		{name: "a resend stores the emailed new code (the old one no longer matches), keeps the wrong-code count, restarts the expiry and the wait",
			run: func(t *testing.T, userID int64) {
				seed(t, userID, 2*time.Minute, 1, 3)
				before := testhelper.GetLoginChallenges(t, testDB, userID)[0]
				mail := &mailer.Fake{}
				got, err := newService(mail).Resend(context.Background(), Request{ChallengeToken: testToken})
				require.NoError(t, err)

				after := testhelper.GetLoginChallenges(t, testDB, userID)[0]
				sent := mail.Sent()
				require.Len(t, sent, 1)
				require.Equal(t, "jane@example.com", sent[0].To)
				code := codeIn.FindStringSubmatch(sent[0].Text)[1]
				require.True(t, authshared.LoginCodeMatches(after.CodeHash, testToken, code), "the emailed code is the stored one")
				require.False(t, authshared.LoginCodeMatches(after.CodeHash, testToken, oldCode) && code != oldCode, "the old code died")
				require.Equal(t, int32(2), after.ResendCount)
				require.Equal(t, int32(3), after.Attempts, "a resend never resets the wrong-code count")
				require.True(t, after.ExpiresAt.After(before.ExpiresAt))
				require.WithinDuration(t, time.Now().Add(authshared.LoginCodeTTL), after.ExpiresAt, 5*time.Second)
				require.WithinDuration(t, time.Now(), after.LastSentAt, 5*time.Second)
				require.Equal(t, 1, got.ResendsLeft)
				require.Equal(t, testToken, got.ChallengeToken)
			}},
		{name: "inside the wait: 429 and nothing changes",
			run: func(t *testing.T, userID int64) {
				seed(t, userID, 10*time.Second, 0, 0)
				before := testhelper.GetLoginChallenges(t, testDB, userID)[0]
				mail := &mailer.Fake{}
				_, err := newService(mail).Resend(context.Background(), Request{ChallengeToken: testToken})
				require.Equal(t, apperror.CodeTooManyRequests, codeOf(err))
				require.Equal(t, before, testhelper.GetLoginChallenges(t, testDB, userID)[0])
				require.Empty(t, mail.Sent())
			}},
		{name: "after 3 resends: resend_limit_reached, the code already sent still the stored one",
			run: func(t *testing.T, userID int64) {
				seed(t, userID, 2*time.Minute, 3, 0)
				mail := &mailer.Fake{}
				_, err := newService(mail).Resend(context.Background(), Request{ChallengeToken: testToken})
				require.Equal(t, CodeResendLimit, codeOf(err))
				require.True(t, authshared.LoginCodeMatches(testhelper.GetLoginChallenges(t, testDB, userID)[0].CodeHash, testToken, oldCode))
				require.Empty(t, mail.Sent())
			}},
		{name: "a test account: the fixed code again, no email",
			run: func(t *testing.T, _ int64) {
				qa := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "qa@app.test"})
				seed(t, qa, 2*time.Minute, 0, 0)
				accounts, err := testaccount.Parse([]string{"qa@app.test:482913"})
				require.NoError(t, err)
				mail := &mailer.Fake{}
				_, err = NewService(NewStore(testDB), authshared.Emailer{Mailer: mail, Jobs: workpool.Inline(), Codes: workpool.Inline()},
					ratelimit.NewMemory(ratelimit.Rate{Burst: 100, Per: time.Minute}), accounts).Resend(context.Background(), Request{ChallengeToken: testToken})
				require.NoError(t, err)
				require.Empty(t, mail.Sent())
				require.True(t, authshared.LoginCodeMatches(testhelper.GetLoginChallenges(t, testDB, qa)[0].CodeHash, testToken, "482913"))
			}},
		{name: "two resends at once: the challenge lock lets one through, the other sees the new send and waits (429), one email",
			run: func(t *testing.T, userID int64) {
				seed(t, userID, 2*time.Minute, 0, 0)
				mail := &mailer.Fake{}
				svc := newService(mail)
				resend := func() error {
					_, err := svc.Resend(context.Background(), Request{ChallengeToken: testToken})
					return err
				}
				a, b := testhelper.Async(resend), testhelper.Async(resend)
				errA, errB := testhelper.Await(t, a), testhelper.Await(t, b)
				if errA != nil {
					errA, errB = errB, errA
				}
				require.NoError(t, errA)
				require.Equal(t, apperror.CodeTooManyRequests, codeOf(errB))
				require.Len(t, mail.Sent(), 1)
				ch := testhelper.GetLoginChallenges(t, testDB, userID)[0]
				require.Equal(t, int32(1), ch.ResendCount)
				code := codeIn.FindStringSubmatch(mail.Sent()[0].Text)[1]
				require.True(t, authshared.LoginCodeMatches(ch.CodeHash, testToken, code), "the one email carries the stored code")
			}},
		{name: "an unknown token: invalid_challenge",
			run: func(t *testing.T, _ int64) {
				_, err := newService(&mailer.Fake{}).Resend(context.Background(), Request{ChallengeToken: "nope"})
				require.Equal(t, authshared.CodeInvalidChallenge, codeOf(err))
			}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
			tc.run(t, userID)
		})
	}
}
