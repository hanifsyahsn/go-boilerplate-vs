package main

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/password"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/stretchr/testify/require"
)

var testDB *sql.DB

func TestMain(m *testing.M) {
	testhelper.RunWithDB(m, func(db *sql.DB) { testDB = db })
}

func TestRun_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	fixedCode := func() string { return "482913" }

	testCases := []struct {
		name      string
		email     string
		accName   string
		stdin     string
		existing  string // an account already there
		cancelled bool   // the context is done before the insert
		wantEntry string
		wantErr   string
	}{
		{name: "a .test account is created (role user, active, email verified, password hashed) and its env entry carries a fresh code",
			email: " qa@app.test ", accName: " QA ", stdin: "Passw0rd!\r\n", wantEntry: "qa@app.test:482913"},
		{name: "a password with no newline (piped from a file) works", email: "qa@app.test", accName: "QA", stdin: "Passw0rd!",
			wantEntry: "qa@app.test:482913"},
		{name: "a real domain is refused: a test account can never be a real user's", email: "director@example.com", accName: "X",
			stdin: "Passw0rd!\n", wantErr: "the email is not under the .test domain"},
		{name: "a short password is refused", email: "qa@app.test", accName: "QA", stdin: "short\n",
			wantErr: "the password must be at least 8 characters"},
		{name: "a password over 72 bytes is refused", email: "qa@app.test", accName: "QA", stdin: strings.Repeat("é", 37) + "\n",
			wantErr: "the password must be at most 72 bytes"},
		{name: "a password with an unassigned code point is refused", email: "qa@app.test", accName: "QA", stdin: "Passw0rd͸\n",
			wantErr: "isn't in Unicode yet"},
		{name: "a password that isn't UTF-8 (a Latin-1 file) is refused: nobody could sign in with it", email: "qa@app.test", accName: "QA",
			stdin: "Passw\xf6rd!\n", wantErr: "the password is not valid UTF-8"},
		{name: "a password file with a byte-order mark is refused", email: "qa@app.test", accName: "QA",
			stdin: "\uFEFFPassw0rd!\n", wantErr: "byte-order mark"},
		{name: "a blank name is refused", email: "qa@app.test", accName: "  ", stdin: "Passw0rd!\n",
			wantErr: "the name must be 1 to 255 characters"},
		{name: "a name over 255 characters is refused", email: "qa@app.test", accName: strings.Repeat("n", 256), stdin: "Passw0rd!\n",
			wantErr: "the name must be 1 to 255 characters"},
		{name: "an unreadable standard input is an error", email: "qa@app.test", accName: "QA", stdin: "<broken>",
			wantErr: "read the password"},
		{name: "a database error is reported", email: "qa@app.test", accName: "QA", stdin: "Passw0rd!\n", cancelled: true,
			wantErr: "create the account"},
		{name: "an email taken in another case is refused", email: "QA@app.test", accName: "QA", stdin: "Passw0rd!\n",
			existing: "qa@app.test", wantErr: "an account with this email already exists"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			if tc.existing != "" {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: tc.existing})
			}

			var in io.Reader = strings.NewReader(tc.stdin)
			if tc.stdin == "<broken>" {
				in = iotest.ErrReader(errors.New("stdin closed"))
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			entry, err := run(ctx, testDB, tc.email, tc.accName, in, fixedCode)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Equal(t, map[bool]int{true: 1, false: 0}[tc.existing != ""], testhelper.CountRows(t, testDB, "users"), "nothing created")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantEntry, entry)
			accounts, err := testaccount.Parse([]string{entry})
			require.NoError(t, err, "the printed entry is a valid LOGIN_OTP_TEST_ACCOUNTS entry")
			require.Equal(t, 1, accounts.Len())

			var (
				id                      int64
				name, email, hash, role string
				active                  bool
				verified                sql.NullTime
			)
			require.NoError(t, testDB.QueryRow(`SELECT id, name, email, password_hash, role, is_active, email_verified_at FROM users`).
				Scan(&id, &name, &email, &hash, &role, &active, &verified))
			require.Equal(t, "QA", name)
			require.Equal(t, "qa@app.test", email)
			require.Equal(t, "user", role)
			require.True(t, active)
			require.True(t, verified.Valid)
			require.True(t, password.Verify(hash, "Passw0rd!").OK, "the stored hash is the password's")
		})
	}
}
