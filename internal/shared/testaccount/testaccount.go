// Package testaccount holds the login-OTP test accounts (decision 0023): the
// accounts that sign in without a mailbox (QA, an app-store reviewer,
// monitoring) with a fixed code from LOGIN_OTP_TEST_ACCOUNTS. A test account
// must use an email under the reserved .test top-level domain (RFC 6761: it
// never receives mail), so no real user's account can be put on the list:
// registration refuses .test, and the list refuses anything else. The rule is
// in code, not config, so loosening it takes a reviewed change.
package testaccount

import (
	"errors"
	"fmt"
	"net/mail"
	"strings"
)

// ReservedTLD is the top-level domain every test account's email ends in.
const ReservedTLD = "test"

// IsReserved reports whether email's domain is under the reserved .test
// top-level domain (the domain itself or a subdomain of it), ignoring case and
// a fully qualified name's final dot.
func IsReserved(email string) bool {
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return false
	}
	domain := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(email[at+1:])), ".")
	return domain == ReservedTLD || strings.HasSuffix(domain, "."+ReservedTLD)
}

// CheckEmail is the rule a test account's email follows: a plain address (no
// display name), ASCII only — so Go's lowercase and the database's agree on
// it — under .test. The error names the rule broken, never the address.
func CheckEmail(email string) error {
	addr, err := mail.ParseAddress(email)
	switch {
	case err != nil || addr.Address != email || addr.Name != "":
		return errors.New("not a plain email address")
	case !isASCII(email):
		return errors.New("not ASCII")
	case !IsReserved(email):
		return errors.New("not under the .test domain")
	}
	return nil
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] > 0x7f {
			return false
		}
	}
	return true
}

// codeLength is a login code's length (authshared.NewLoginCode's).
const codeLength = 6

func isCode(s string) bool {
	if len(s) != codeLength {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Accounts maps a test account's lowercase email to its fixed code. The zero
// value has none.
type Accounts struct {
	codes map[string]string
}

// Parse reads LOGIN_OTP_TEST_ACCOUNTS entries ("email:code"). An error names
// the entry by its position and the rule broken only, never the code (and not
// the email either: an entry written the wrong way round holds the code
// there).
func Parse(entries []string) (Accounts, error) {
	codes := make(map[string]string, len(entries))
	entryOf := make(map[string]int, len(entries))
	var errs []error
	for i, entry := range entries {
		sep := strings.LastIndex(entry, ":")
		if sep < 0 {
			errs = append(errs, fmt.Errorf("config: LOGIN_OTP_TEST_ACCOUNTS entry %d is not email:code", i+1))
			continue
		}
		email, code := strings.TrimSpace(entry[:sep]), strings.TrimSpace(entry[sep+1:])
		key := strings.ToLower(email)
		if err := CheckEmail(email); err != nil {
			errs = append(errs, fmt.Errorf("config: LOGIN_OTP_TEST_ACCOUNTS entry %d: the email is %w", i+1, err))
			continue
		}
		switch {
		case !isCode(code):
			errs = append(errs, fmt.Errorf("config: LOGIN_OTP_TEST_ACCOUNTS entry %d: the code is not %d digits", i+1, codeLength))
		case entryOf[key] != 0:
			errs = append(errs, fmt.Errorf("config: LOGIN_OTP_TEST_ACCOUNTS entry %d repeats the email of entry %d", i+1, entryOf[key]))
		default:
			codes[key] = code
			entryOf[key] = i + 1
		}
	}
	if err := errors.Join(errs...); err != nil {
		return Accounts{}, err
	}
	return Accounts{codes: codes}, nil
}

// Code is the fixed code of the test account with this email (any case), and
// whether it is one.
func (a Accounts) Code(email string) (string, bool) {
	code, ok := a.codes[strings.ToLower(strings.TrimSpace(email))]
	return code, ok
}

// Len is the number of test accounts.
func (a Accounts) Len() int { return len(a.codes) }
