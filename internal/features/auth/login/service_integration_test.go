package login

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/login/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/password"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// codeIn is the 6-digit code of a login-code email.
var codeIn = regexp.MustCompile(`code is (\d{6})\.`)

// integrationService is a login over the test database with roomy limits and
// an inline fake mailer.
func integrationService(mail *mailer.Fake) S {
	return NewService(sqlc.New(testDB), authsharedsqlc.New(testDB), emailerOver(mail), Limiters{
		Email: ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: time.Minute}),
		IP:    ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: time.Minute}),
		Send:  ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: time.Minute}),
	}, testaccount.Accounts{})
}

func TestService_Login_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	testCases := []struct {
		name        string
		seed        testhelper.SeedUserParams
		req         Request
		earlierLive bool // the user already has a live challenge
		wantCode    apperror.Code
	}{
		{
			name: "matching credentials, email case ignored: a live challenge for the user, its code emailed and matching the stored hash, no session yet",
			seed: testhelper.SeedUserParams{Email: "jane@example.com", Role: "admin"},
			req:  Request{Email: "JANE@example.com", Password: testhelper.DefaultPassword},
		},
		{
			name: "trusted device: the challenge keeps trust_device for the session",
			seed: testhelper.SeedUserParams{Email: "jane@example.com"},
			req:  Request{Email: "jane@example.com", Password: testhelper.DefaultPassword, TrustDevice: true},
		},
		{
			name:        "a new login ends the user's earlier live challenge (superseded): only the latest code works",
			seed:        testhelper.SeedUserParams{Email: "jane@example.com"},
			req:         Request{Email: "jane@example.com", Password: testhelper.DefaultPassword},
			earlierLive: true,
		},
		{
			name:     "wrong password: no challenge, no email",
			seed:     testhelper.SeedUserParams{Email: "jane@example.com"},
			req:      Request{Email: "jane@example.com", Password: "wrong"},
			wantCode: apperror.CodeUnauthorized,
		},
		{
			name:     "deactivated: the right password gets account_inactive, no challenge, no email",
			seed:     testhelper.SeedUserParams{Email: "jane@example.com", IsActive: testhelper.BoolPtr(false)},
			req:      Request{Email: "jane@example.com", Password: testhelper.DefaultPassword},
			wantCode: middleware.CodeAccountInactive,
		},
		{
			name:     "deactivated with a wrong password: unauthorized like any wrong password, never account_inactive",
			seed:     testhelper.SeedUserParams{Email: "jane@example.com", IsActive: testhelper.BoolPtr(false)},
			req:      Request{Email: "jane@example.com", Password: "wrong"},
			wantCode: apperror.CodeUnauthorized,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, tc.seed)
			var earlier string
			if tc.earlierLive {
				earlier = testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{
					UserID: userID, TokenHash: "earlier", CodeHash: "earlier"}).String()
			}
			mail := &mailer.Fake{}

			got, err := integrationService(mail).Login(context.Background(), tc.req, Client{IP: "203.0.113.7"})
			if !tc.wantCode.IsZero() {
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, tc.wantCode, appErr.Code)
				require.Empty(t, testhelper.GetLoginChallenges(t, testDB, userID))
				require.Empty(t, mail.Sent())
				return
			}
			require.NoError(t, err)

			challenges := testhelper.GetLoginChallenges(t, testDB, userID)
			live := challenges[len(challenges)-1]
			require.Equal(t, got.ID, live.ID.String())
			require.Equal(t, onetimetoken.Hash(got.ChallengeToken), live.TokenHash, "only the token's hash is stored")
			require.Equal(t, tc.req.TrustDevice, live.TrustDevice)
			require.False(t, live.EndedAt.Valid)
			require.Zero(t, live.Attempts)
			require.WithinDuration(t, time.Now().Add(authshared.LoginCodeTTL), live.ExpiresAt, 5*time.Second)
			require.WithinDuration(t, live.ExpiresAt, got.ExpiresAt, time.Second)
			require.Equal(t, "j***@example.com", got.EmailMasked)
			require.Equal(t, authshared.LoginCodeMaxResends, got.ResendsLeft)

			sent := mail.Sent()
			require.Len(t, sent, 1)
			require.Equal(t, "jane@example.com", sent[0].To)
			m := codeIn.FindStringSubmatch(sent[0].Text)
			require.Len(t, m, 2, "the email carries the code")
			require.True(t, authshared.LoginCodeMatches(live.CodeHash, got.ChallengeToken, m[1]), "the emailed code is the stored one")
			require.NotContains(t, live.CodeHash, m[1], "the code isn't stored in clear")

			if tc.earlierLive {
				require.Len(t, challenges, 2)
				require.Equal(t, earlier, challenges[0].ID.String())
				require.True(t, challenges[0].EndedAt.Valid)
				require.Equal(t, authshared.ChallengeEndSuperseded, challenges[0].EndReason.String)
			} else {
				require.Len(t, challenges, 1)
			}
			require.Zero(t, testhelper.CountRows(t, testDB, "auth_sessions"), "no session before the code")
			require.Zero(t, testhelper.CountRows(t, testDB, "refresh_tokens"))
		})
	}
}

// resetAfterLookup is the login's querier with a password reset committed right
// after the account lookup — between the login's password check and its
// challenge insert — the way a reset ends the challenges, then writes users.
type resetAfterLookup struct {
	sqlc.Querier
	t *testing.T
}

func (r resetAfterLookup) GetUserForLogin(ctx context.Context, email string) (sqlc.GetUserForLoginRow, error) {
	row, err := r.Querier.GetUserForLogin(ctx, email)
	if err == nil {
		newHash, hashErr := password.Hash("N3w-Passw0rd")
		require.NoError(r.t, hashErr)
		_, execErr := testDB.Exec(`UPDATE login_otps SET ended_at = now(), end_reason = 'password_reset'
			WHERE user_id = $1 AND ended_at IS NULL`, row.ID)
		require.NoError(r.t, execErr)
		_, execErr = testDB.Exec(`UPDATE users SET password_hash = $1 WHERE id = $2`, newHash, row.ID)
		require.NoError(r.t, execErr)
		// A login with the new password right after the reset: its challenge is
		// live, and the stale login must not supersede it.
		testhelper.SeedLoginChallenge(r.t, testDB, testhelper.SeedLoginChallengeParams{UserID: row.ID, TokenHash: "after-reset", CodeHash: "after-reset"})
	}
	return row, err
}

// TestService_Login_PasswordChangedAfterCheck_I: a login whose password was
// checked just before a reset / change committed opens no challenge (decision
// 0023, the login vs reset window narrowed).
func TestService_Login_PasswordChangedAfterCheck_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	testCases := []struct {
		name string
	}{
		{name: "a password reset between the check and the insert: the same 401 as a wrong password, no new challenge, the reset's ended challenge keeps its reason, a newer login's live challenge isn't superseded, no email"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
			testhelper.SeedLoginChallenge(t, testDB, testhelper.SeedLoginChallengeParams{UserID: userID, TokenHash: "earlier", CodeHash: "earlier"})
			mail := &mailer.Fake{}
			svc := NewService(resetAfterLookup{Querier: sqlc.New(testDB), t: t}, authsharedsqlc.New(testDB), emailerOver(mail),
				Limiters{Send: wideSend(),
					Email: ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: time.Minute}),
					IP:    ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: time.Minute}),
				}, testaccount.Accounts{})

			_, err := svc.Login(context.Background(), Request{Email: "jane@example.com", Password: testhelper.DefaultPassword}, Client{IP: "203.0.113.7"})

			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, apperror.CodeUnauthorized, appErr.Code)
			require.Equal(t, invalidCredentialsMessage, appErr.Message)
			challenges := testhelper.GetLoginChallenges(t, testDB, userID)
			require.Len(t, challenges, 2, "no challenge opened")
			require.Equal(t, authshared.ChallengeEndPasswordReset, challenges[0].EndReason.String, "the reset's end reason stays")
			require.Equal(t, "after-reset", challenges[1].TokenHash)
			require.False(t, challenges[1].EndedAt.Valid, "the newer login's challenge stays live")
			require.Empty(t, mail.Sent())
		})
	}
}

// TestService_Login_FoldedLikeTheLookup_I: Postgres (glibc, Unicode 16) lowers
// U+A7DC to U+019B ("ƛ"); Go's strings.ToLower leaves it. Both spellings reach
// the same account, so they must share one failure count, or an attacker gets
// twice the guesses by alternating them.
func TestService_Login_FoldedLikeTheLookup_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	testCases := []struct {
		name      string
		spellings []string // used in turn for the wrong guesses
	}{
		{name: "two spellings the database folds to one account share one count: the 6th wrong guess is a 429",
			spellings: []string{"ƛjane@example.com", "Ƛjane@example.com"}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "ƛjane@example.com"})

			var folded string
			require.NoError(t, testDB.QueryRow(`SELECT lower($1::varchar)`, "Ƛjane@example.com").Scan(&folded))
			require.Equal(t, "ƛjane@example.com", folded, "precondition: this database folds U+A7DC to U+019B")

			svc := NewService(sqlc.New(testDB), authsharedsqlc.New(testDB), testEmailer(),
				Limiters{Send: wideSend(),
					Email: ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: 15 * time.Minute}),
					IP:    ratelimit.NewMemory(ratelimit.Rate{Burst: 100, Per: time.Hour}),
				}, testaccount.Accounts{})
			for i := range 6 {
				email := tc.spellings[i%len(tc.spellings)]
				_, err := svc.Login(context.Background(), Request{Email: email, Password: "wrong-password"}, Client{IP: "203.0.113.7"})
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr, "attempt %d", i+1)
				want := apperror.CodeUnauthorized
				if i == 5 {
					want = apperror.CodeTooManyRequests
				}
				require.Equal(t, want, appErr.Code, "attempt %d (%q)", i+1, email)
			}
		})
	}
}

// TestService_Login_NFC_I pins decision 0019 against Postgres: a password
// signs in whichever Unicode form the device sends, and a hash made before
// passwords were normalized (bcrypt of the bytes as sent) is upgraded on its
// first login, after which the other form works too. The upgrade never
// overwrites a hash that changed since it was read.
func TestService_Login_NFC_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	login := func(plain string) error {
		_, err := NewService(sqlc.New(testDB), authsharedsqlc.New(testDB), testEmailer(),
			Limiters{Send: wideSend(),
				Email: ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: time.Minute}),
				IP:    ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: time.Minute}),
			}, testaccount.Accounts{}).Login(context.Background(), Request{Email: "jane@example.com", Password: plain}, Client{IP: "203.0.113.7"})
		return err
	}
	const (
		composed   = "caf\u00e9-Passw0rd"
		decomposed = "cafe\u0301-Passw0rd"
	)

	// setLegacy stores bcrypt of plain's bytes as sent: a hash made before 0019.
	setLegacy := func(t *testing.T, userID int64, plain string) {
		t.Helper()
		b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.MinCost)
		require.NoError(t, err)
		_, err = testDB.Exec(`UPDATE users SET password_hash = $1 WHERE id = $2`, string(b), userID)
		require.NoError(t, err)
	}

	testCases := []struct {
		name string
		run  func(t *testing.T, userID int64)
	}{
		{name: "a legacy hash of the decomposed form: signs in, is rehashed, then the composed form signs in too",
			run: func(t *testing.T, userID int64) {
				setLegacy(t, userID, decomposed)
				before := testhelper.GetUser(t, testDB, userID).PasswordHash
				var appErr *apperror.AppError
				require.ErrorAs(t, login(composed), &appErr, "before the upgrade the other form can't match")
				require.Equal(t, apperror.CodeUnauthorized, appErr.Code)
				require.NoError(t, login(decomposed))
				after := testhelper.GetUser(t, testDB, userID).PasswordHash
				require.NotEqual(t, before, after, "the hash was replaced")
				require.Equal(t, password.Match{OK: true}, password.Verify(after, composed))
				require.NoError(t, login(composed), "another device's form now signs in")
				require.Equal(t, after, testhelper.GetUser(t, testDB, userID).PasswordHash, "an NFC hash isn't rewritten")
			}},
		{name: "an NFC hash (made by password.Hash from the decomposed form) signs in from both forms and is never rewritten",
			run: func(t *testing.T, userID int64) {
				hash, err := password.Hash(decomposed)
				require.NoError(t, err)
				_, err = testDB.Exec(`UPDATE users SET password_hash = $1 WHERE id = $2`, hash, userID)
				require.NoError(t, err)
				require.NoError(t, login(composed))
				require.NoError(t, login(decomposed))
				require.Equal(t, hash, testhelper.GetUser(t, testDB, userID).PasswordHash)
			}},
		{name: "a legacy password NFC makes longer than 72 bytes (20 क़: 60 sent, 120 in NFC) still signs in, and is left as it is",
			run: func(t *testing.T, userID int64) {
				qa := strings.Repeat("\u0958", 20)
				setLegacy(t, userID, qa)
				before := testhelper.GetUser(t, testDB, userID).PasswordHash
				require.NoError(t, login(qa))
				require.Equal(t, before, testhelper.GetUser(t, testDB, userID).PasswordHash, "it can't be rehashed: bcrypt would refuse it")
			}},
		{name: "a legacy 72-byte password plus one more character is wrong (bcrypt would read only the first 72 bytes)",
			run: func(t *testing.T, userID int64) {
				p72 := strings.Repeat("e\u0301", 24) // 72 bytes sent, 48 in NFC
				setLegacy(t, userID, p72)
				var appErr *apperror.AppError
				require.ErrorAs(t, login(p72+"x"), &appErr)
				require.Equal(t, apperror.CodeUnauthorized, appErr.Code)
				require.NoError(t, login(p72), "the real password still works")
			}},
		{name: "RehashPassword doesn't overwrite a hash that changed since the login read it",
			run: func(t *testing.T, userID int64) {
				current := testhelper.GetUser(t, testDB, userID).PasswordHash
				n, err := sqlc.New(testDB).RehashPassword(context.Background(),
					sqlc.RehashPasswordParams{ID: userID, NewHash: "$2a$10$new", OldHash: "$2a$10$stale"})
				require.NoError(t, err)
				require.Zero(t, n)
				require.Equal(t, current, testhelper.GetUser(t, testDB, userID).PasswordHash)
			}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com", Password: decomposed})
			tc.run(t, userID)
		})
	}
}
