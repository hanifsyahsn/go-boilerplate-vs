package register

import (
	"context"
	"testing"
	"time"

	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/password"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/utility"
	"github.com/stretchr/testify/require"
)

func TestService_Register_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	type seeded struct {
		id   int64
		hash string
	}
	testCases := []struct {
		name string
		seed *testhelper.SeedUserParams // an account there before
		// emails are registered one after the other (one register each).
		emails []string
		check  func(t *testing.T, fake *mailer.Fake, before seeded)
	}{
		{
			name:   "a new email: an active, unverified account with the password hashed, one 24 h verification token and its email",
			emails: []string{"jane@example.com"},
			check: func(t *testing.T, fake *mailer.Fake, _ seeded) {
				id := userIDByEmail(t, "jane@example.com")
				stored := testhelper.GetUser(t, testDB, id)
				require.Equal(t, "Jane", stored.Name)
				require.Equal(t, "user", stored.Role)
				require.True(t, stored.IsActive)
				require.True(t, password.Check(stored.PasswordHash, "Passw0rd!"))
				require.False(t, stored.EmailVerifiedAt.Valid, "not verified until the link is opened")
				tokens := testhelper.GetAuthTokens(t, testDB, id)
				require.Len(t, tokens, 1)
				require.Equal(t, authshared.PurposeVerifyEmail, tokens[0].Purpose)
				require.WithinDuration(t, time.Now().Add(24*time.Hour), tokens[0].ExpiresAt, 5*time.Second)
				sent := fake.Sent()
				require.Len(t, sent, 1)
				require.Equal(t, "Verify your email", sent[0].Subject)
				require.Equal(t, "jane@example.com", sent[0].To)
			},
		},
		{
			name:   "a taken email in another case: the account untouched (name, password, no token), its owner told at the stored address",
			seed:   &testhelper.SeedUserParams{Name: "Owner", Email: "jane@example.com"},
			emails: []string{"JANE@example.com"},
			check: func(t *testing.T, fake *mailer.Fake, before seeded) {
				require.Equal(t, int64(1), countUsers(t), "no second account")
				stored := testhelper.GetUser(t, testDB, before.id)
				require.Equal(t, "Owner", stored.Name)
				require.Equal(t, before.hash, stored.PasswordHash, "the password is not replaced")
				require.Empty(t, testhelper.GetAuthTokens(t, testDB, before.id), "no verification token")
				sent := fake.Sent()
				require.Len(t, sent, 1)
				require.Equal(t, "You already have an account", sent[0].Subject)
				require.Equal(t, "jane@example.com", sent[0].To)
			},
		},
		{
			name:   "the 4th attempt in an hour on a taken email sends nothing more: every spelling shares the account's count",
			seed:   &testhelper.SeedUserParams{Email: "jane@example.com"},
			emails: []string{"jane@example.com", "JANE@example.com", "Jane@Example.com", "jAnE@EXAMPLE.com"},
			check: func(t *testing.T, fake *mailer.Fake, _ seeded) {
				require.Len(t, fake.Sent(), 3)
			},
		},
		{
			name:   "a taken email of an inactive account: nothing sent, nothing changed",
			seed:   &testhelper.SeedUserParams{Email: "jane@example.com", IsActive: new(bool)},
			emails: []string{"jane@example.com"},
			check: func(t *testing.T, fake *mailer.Fake, before seeded) {
				require.Empty(t, fake.Sent())
				require.Equal(t, int64(1), countUsers(t))
				require.False(t, testhelper.GetUser(t, testDB, before.id).IsActive)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			var before seeded
			if tc.seed != nil {
				before.id = testhelper.SeedUser(t, testDB, *tc.seed)
				before.hash = testhelper.GetUser(t, testDB, before.id).PasswordHash
			}

			fake := &mailer.Fake{}
			svc := NewService(NewStore(testDB), authsharedsqlc.New(testDB), ratelimit.NewMemory(ratelimit.Rate{Burst: 3, Per: time.Hour}),
				authshared.Emailer{Mailer: fake, AppBaseURL: "https://app.example.com", Jobs: workpool.Inline(), Codes: workpool.Inline()})
			for _, email := range tc.emails {
				require.NoError(t, svc.Register(context.Background(), Request{Name: "Jane", Email: email, Password: "Passw0rd!"}))
			}
			tc.check(t, fake, before)
		})
	}
}

// TestService_Register_BackgroundGroup_I: with main's real background group,
// Register returns before the work, and waiting for the group (what main does
// at shutdown, after the server drained) finishes it — the account and its
// nested email send included. Two registers of one new email racing in it make
// one account: the loser's insert waits for the winner, fails on the unique
// email and tells the owner instead.
func TestService_Register_BackgroundGroup_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	testCases := []struct {
		name         string
		registers    int
		wantSubjects []string
	}{
		{name: "one register: the account and its verification email are done once the group is waited for (shutdown)",
			registers: 1, wantSubjects: []string{"Verify your email"}},
		{name: "two registers of one new email at once: one account, one verification email, one \"already exists\" email",
			registers: 2, wantSubjects: []string{"Verify your email", "You already have an account"}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			fake := &mailer.Fake{}
			// main's way: the pool in a background group, stopped (cancel) and
			// waited for at shutdown — the queued work is still done.
			pool := workpool.New("", 2, 10)
			bgCtx, stopBg := context.WithCancel(context.Background())
			var bg utility.Group
			bg.Go(bgCtx, pool.Run)
			svc := NewService(NewStore(testDB), authsharedsqlc.New(testDB), ratelimit.NewMemory(ratelimit.Rate{Burst: 3, Per: time.Hour}),
				authshared.Emailer{Mailer: fake, AppBaseURL: "https://app.example.com", Jobs: pool})

			for range tc.registers {
				require.NoError(t, svc.Register(context.Background(), Request{Name: "Jane", Email: "jane@example.com", Password: "Passw0rd!"}))
			}
			stopBg()
			bg.Wait()

			require.Equal(t, int64(1), countUsers(t))
			id := userIDByEmail(t, "jane@example.com")
			require.Len(t, testhelper.GetAuthTokens(t, testDB, id), 1, "one verification token")
			var subjects []string
			for _, m := range fake.Sent() {
				subjects = append(subjects, m.Subject)
			}
			require.ElementsMatch(t, tc.wantSubjects, subjects)
		})
	}
}

func userIDByEmail(t *testing.T, email string) int64 {
	t.Helper()
	var id int64
	require.NoError(t, testDB.QueryRow(`SELECT id FROM users WHERE email = $1`, email).Scan(&id))
	return id
}

func countUsers(t *testing.T) int64 {
	t.Helper()
	var n int64
	require.NoError(t, testDB.QueryRow(`SELECT count(*) FROM users`).Scan(&n))
	return n
}
