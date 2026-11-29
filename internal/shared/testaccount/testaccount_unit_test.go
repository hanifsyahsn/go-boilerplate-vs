package testaccount

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsReserved_U(t *testing.T) {
	testCases := []struct {
		name  string
		email string
		want  bool
	}{
		{name: "a subdomain of .test", email: "qa@app.test", want: true},
		{name: "the .test domain itself", email: "qa@test", want: true},
		{name: "any case", email: "QA@App.TEST", want: true},
		{name: "a fully qualified name's final dot", email: "qa@app.test.", want: true},
		{name: "a real domain", email: "jane@example.com"},
		{name: "a domain merely ending in test", email: "jane@contest.com"},
		{name: "a domain ending in -test", email: "jane@my-test"},
		{name: ".test in the local part only", email: "qa.test@example.com"},
		{name: "no @", email: "qa.test"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, IsReserved(tc.email))
		})
	}
}

func TestCheckEmail_U(t *testing.T) {
	testCases := []struct {
		name    string
		email   string
		wantErr string
	}{
		{name: "a plain .test address", email: "qa@app.test"},
		{name: "a real domain is refused: a real user can never be a test account", email: "director@example.com", wantErr: "not under the .test domain"},
		{name: "a display name is not a plain address", email: "QA <qa@app.test>", wantErr: "not a plain email address"},
		{name: "not an address", email: "qa", wantErr: "not a plain email address"},
		{name: "non-ASCII is refused (Go's and the database's lowercase must agree)", email: "qá@app.test", wantErr: "not ASCII"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckEmail(tc.email)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.wantErr)
		})
	}
}

func TestParse_U(t *testing.T) {
	testCases := []struct {
		name      string
		entries   []string
		wantLen   int
		wantCodes map[string]string // email as asked → code
		wantErrs  []string
	}{
		{name: "none: no test accounts", wantLen: 0},
		{name: "two accounts, spaces trimmed, looked up in any case",
			entries: []string{" qa@app.test : 482913", "Reviewer@App.Test:105577"}, wantLen: 2,
			wantCodes: map[string]string{"qa@app.test": "482913", "REVIEWER@app.test": "105577", " qa@APP.test ": "482913"}},
		{name: "a real user's email is refused, so nobody can put a real account on the list",
			entries: []string{"director@example.com:123456"}, wantErrs: []string{"entry 1: the email is not under the .test domain"}},
		{name: "no separator", entries: []string{"qa@app.test"}, wantErrs: []string{"entry 1 is not email:code"}},
		{name: "a code of 5 digits", entries: []string{"qa@app.test:12345"}, wantErrs: []string{"entry 1: the code is not 6 digits"}},
		{name: "a code with a letter", entries: []string{"qa@app.test:12345a"}, wantErrs: []string{"entry 1: the code is not 6 digits"}},
		{name: "an entry written the wrong way round", entries: []string{"123456:qa@app.test"}, wantErrs: []string{"entry 1: the email is not a plain email address"}},
		{name: "one email twice (any case)", entries: []string{"qa@app.test:111111", "QA@app.test:222222"},
			wantErrs: []string{"entry 2 repeats the email of entry 1"}},
		{name: "every bad entry is reported", entries: []string{"x", "qa@app.test:1"},
			wantErrs: []string{"entry 1 is not email:code", "entry 2: the code is not 6 digits"}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.entries)
			if len(tc.wantErrs) > 0 {
				require.Error(t, err)
				for _, want := range tc.wantErrs {
					require.Contains(t, err.Error(), want)
				}
				for _, entry := range tc.entries {
					if i := len(entry) - 6; i > 0 && isCode(entry[i:]) {
						require.NotContains(t, err.Error(), entry[i:], "an error never echoes a code")
					}
					if sep := strings.LastIndex(entry, ":"); sep > 0 {
						require.NotContains(t, err.Error(), strings.TrimSpace(entry[:sep]), "an error never echoes the email field")
					}
				}
				require.Zero(t, got.Len())
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantLen, got.Len())
			for email, code := range tc.wantCodes {
				gotCode, ok := got.Code(email)
				require.True(t, ok, email)
				require.Equal(t, code, gotCode)
			}
			_, ok := got.Code("someone@app.test")
			require.False(t, ok, "an email not on the list is no test account")
		})
	}
}
