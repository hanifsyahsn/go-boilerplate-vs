// Command testaccount creates a login-OTP test account (decision 0023): a user
// under the reserved .test domain, which registration refuses, and prints the
// LOGIN_OTP_TEST_ACCOUNTS entry (email:code, a fresh random code) to add to the
// deployment's env. Only someone with database access can run it.
//
//	go run ./cmd/testaccount -email qa@app.test -name "QA" < password.txt
//
// The password is the first line of standard input (never a flag: flags land
// in the shell history), with the same rules as registration. At a terminal
// it is asked for twice and never echoed, so it stays out of the scrollback.
package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/config"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/db/pgdriver"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/password"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/term"
)

const (
	// minPasswordRunes / maxNameRunes are registration's rules.
	minPasswordRunes = 8
	maxNameRunes     = 255
)

func main() {
	email := flag.String("email", "", "the account's email, under .test (e.g. qa@app.test)")
	name := flag.String("name", "Test account", "the account's display name")
	flag.Parse()

	fd := int(os.Stdin.Fd()) // #nosec G115 -- a file descriptor, small on every platform term supports
	in, err := passwordInput(os.Stdin, fd, term.IsTerminal, term.ReadPassword, os.Stderr)
	if err == nil {
		err = start(*email, *name, in, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "testaccount:", err)
		os.Exit(1)
	}
}

// passwordInput is where run reads the password: piped standard input as it
// is, or, at a terminal, a hidden prompt (term.ReadPassword: nothing echoed)
// asked twice, since a typo nobody saw would make an account nobody can sign
// in to. The prompts go to prompt (stderr), never to the entry's output.
func passwordInput(stdin io.Reader, fd int, isTerminal func(int) bool, readPassword func(int) ([]byte, error), prompt io.Writer) (io.Reader, error) {
	if !isTerminal(fd) {
		return stdin, nil
	}
	ask := func(label string) ([]byte, error) {
		_, _ = fmt.Fprint(prompt, label)
		pw, err := readPassword(fd)
		_, _ = fmt.Fprintln(prompt) // the Enter typed wasn't echoed either
		if err != nil {
			return nil, fmt.Errorf("read the password: %w", err)
		}
		return pw, nil
	}
	first, err := ask("Password: ")
	if err != nil {
		return nil, err
	}
	again, err := ask("Password again: ")
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(first, again) {
		return nil, errors.New("the two passwords don't match")
	}
	return bytes.NewReader(append(first, '\n')), nil
}

// start loads the config (.env, then the environment), opens the database and
// runs.
func start(email, name string, in io.Reader, out io.Writer) error {
	conf, err := config.LoadConfig(".")
	if err != nil {
		return err
	}
	db, err := pgdriver.Open(conf.DBSource)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = db.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	entry, err := run(ctx, db, email, name, in, authshared.NewLoginCode)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Test account created. Add this entry to LOGIN_OTP_TEST_ACCOUNTS (comma separated) and redeploy:\n%s\n", entry)
	return err
}

// run checks the input, creates the user (role user, active, email counted
// as verified) and returns its LOGIN_OTP_TEST_ACCOUNTS entry.
func run(ctx context.Context, db *sql.DB, email, name string, in io.Reader, newCode func() string) (string, error) {
	email, name = strings.TrimSpace(email), strings.TrimSpace(name)
	if err := testaccount.CheckEmail(email); err != nil {
		return "", fmt.Errorf("the email is %w", err)
	}
	if name == "" || utf8.RuneCountInString(name) > maxNameRunes {
		return "", fmt.Errorf("the name must be 1 to %d characters", maxNameRunes)
	}

	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the password: %w", err)
	}
	plain := strings.TrimRight(line, "\r\n")
	switch {
	case !utf8.ValidString(plain):
		// JSON can't carry this, but a file in another encoding can: the
		// account would be one nobody can sign in to.
		return "", errors.New("the password is not valid UTF-8 (save the file as UTF-8)")
	case strings.HasPrefix(plain, "\uFEFF"):
		return "", errors.New("the password starts with a byte-order mark (save the file as UTF-8 without a BOM)")
	case utf8.RuneCountInString(plain) < minPasswordRunes:
		return "", fmt.Errorf("the password must be at least %d characters (first line of standard input)", minPasswordRunes)
	case !password.AllAssigned(plain):
		return "", errors.New("the password contains a character that isn't in Unicode yet")
	}
	hash, err := password.Hash(plain) // refuses an NFC form over password.MaxBytes, its only failure
	if err != nil {
		return "", fmt.Errorf("the password must be at most %d bytes: %w", password.MaxBytes, err)
	}

	_, err = db.ExecContext(ctx, `
		INSERT INTO users (name, email, password_hash, role, email_verified_at)
		VALUES ($1, $2, $3, 'user', now())`, name, email, hash)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return "", errors.New("an account with this email already exists")
	}
	if err != nil {
		return "", fmt.Errorf("create the account: %w", err)
	}
	return email + ":" + newCode(), nil
}
