package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPasswordInput_U(t *testing.T) {
	const fd = 7

	testCases := []struct {
		name       string
		terminal   bool
		typed      [][]byte // what each hidden prompt returns, in order
		readErr    error    // returned by the read after the typed ones
		wantRead   string   // what run then reads; "" with wantErr
		wantPrompt string
		wantErr    string
	}{
		{name: "piped standard input is read as it is, with no prompt",
			terminal: false, wantRead: "Passw0rd!\nrest", wantPrompt: ""},
		{name: "at a terminal the password is asked twice, hidden, and run reads it as one line",
			terminal: true, typed: [][]byte{[]byte("Passw0rd!"), []byte("Passw0rd!")},
			wantRead: "Passw0rd!\n", wantPrompt: "Password: \nPassword again: \n"},
		{name: "two different passwords at a terminal are refused: a typo nobody saw would lock the account",
			terminal: true, typed: [][]byte{[]byte("Passw0rd!"), []byte("Passw0rd?")},
			wantPrompt: "Password: \nPassword again: \n", wantErr: "the two passwords don't match"},
		{name: "a failed first read at a terminal is an error and asks no more",
			terminal: true, readErr: errors.New("interrupted"),
			wantPrompt: "Password: \n", wantErr: "read the password: interrupted"},
		{name: "a failed second read at a terminal is an error",
			terminal: true, typed: [][]byte{[]byte("Passw0rd!")}, readErr: errors.New("interrupted"),
			wantPrompt: "Password: \nPassword again: \n", wantErr: "read the password: interrupted"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var prompt bytes.Buffer
			reads := 0
			isTerminal := func(got int) bool {
				require.Equal(t, fd, got)
				return tc.terminal
			}
			readPassword := func(got int) ([]byte, error) {
				require.Equal(t, fd, got)
				defer func() { reads++ }()
				if reads < len(tc.typed) {
					return tc.typed[reads], nil
				}
				return nil, tc.readErr
			}

			in, err := passwordInput(strings.NewReader("Passw0rd!\nrest"), fd, isTerminal, readPassword, &prompt)

			require.Equal(t, tc.wantPrompt, prompt.String())
			if tc.wantErr != "" {
				require.EqualError(t, err, tc.wantErr)
				require.Nil(t, in)
				return
			}
			require.NoError(t, err)
			got, err := io.ReadAll(in)
			require.NoError(t, err)
			require.Equal(t, tc.wantRead, string(got))
			if !tc.terminal {
				require.Zero(t, reads, "piped input never reads the terminal")
			}
		})
	}
}
