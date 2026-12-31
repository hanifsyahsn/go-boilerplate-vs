package shared

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/stretchr/testify/require"
)

func TestNewLoginCode_U(t *testing.T) {
	testCases := []struct {
		name  string
		check func(t *testing.T)
	}{
		{name: "a code is exactly six digits, leading zeros kept", check: func(t *testing.T) {
			for range 200 {
				require.Regexp(t, `^\d{6}$`, NewLoginCode())
			}
		}},
		{name: "codes vary (200 draws are not all the same)", check: func(t *testing.T) {
			seen := map[string]bool{}
			for range 200 {
				seen[NewLoginCode()] = true
			}
			require.Greater(t, len(seen), 150)
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.check)
	}
}

func TestLoginCodeHash_U(t *testing.T) {
	testCases := []struct {
		name  string
		check func(t *testing.T)
	}{
		{name: "the stored form is the SHA-256 of token and code together, never the code alone", check: func(t *testing.T) {
			require.Equal(t, onetimetoken.Hash("tok:123456"), LoginCodeHash("tok", "123456"))
			require.NotEqual(t, onetimetoken.Hash("123456"), LoginCodeHash("tok", "123456"))
		}},
		{name: "the same code under another challenge token hashes differently (a table leak can't be walked without the token)", check: func(t *testing.T) {
			require.NotEqual(t, LoginCodeHash("tok-a", "123456"), LoginCodeHash("tok-b", "123456"))
		}},
		{name: "the right code matches, a wrong code or another token doesn't", check: func(t *testing.T) {
			stored := LoginCodeHash("tok", "123456")
			require.True(t, LoginCodeMatches(stored, "tok", "123456"))
			require.False(t, LoginCodeMatches(stored, "tok", "123457"))
			require.False(t, LoginCodeMatches(stored, "other", "123456"))
			require.False(t, LoginCodeMatches("", "tok", "123456"))
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, tc.check)
	}
}

func TestMaskEmail_U(t *testing.T) {
	testCases := []struct {
		name, in, want string
	}{
		{name: "the first character, then *** and the domain", in: "jane@example.com", want: "j***@example.com"},
		{name: "a one-letter local part", in: "j@example.com", want: "j***@example.com"},
		{name: "a non-ASCII first character stays whole", in: "élodie@example.fr", want: "é***@example.fr"},
		{name: "surrounding spaces are ignored", in: "  jane@example.com ", want: "j***@example.com"},
		{name: "no @ is not an address", in: "jane", want: "***"},
		{name: "an empty local part", in: "@example.com", want: "***"},
		{name: "an empty domain", in: "jane@", want: "***"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, MaskEmail(tc.in))
		})
	}
}

func TestLoginCodeEmail_U(t *testing.T) {
	testCases := []struct {
		name string
		got  mailer.Message
		want mailer.Message
	}{
		{name: "the login-code email carries the code and the 5-minute life, and says what to do if it wasn't you",
			got: LoginCodeEmail("jane@example.com", "042917"),
			want: mailer.Message{To: "jane@example.com", Subject: "Your sign-in code",
				Text: "Your sign-in code is 042917. It works for 5 minutes.\n\nIf you didn't just try to sign in, someone knows your password: change it now."}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, tc.got)
		})
	}
}

// alertRecorder records the alerts it is given.
type alertRecorder struct {
	mu     sync.Mutex
	alerts []notifier.Alert
}

func (r *alertRecorder) Notify(_ context.Context, a notifier.Alert) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.alerts = append(r.alerts, a)
}

func TestEmailer_SendAlerting_U(t *testing.T) {
	msg := LoginCodeEmail("jane@example.com", "042917")

	testCases := []struct {
		name       string
		mailErr    error
		noAlerts   bool // Emailer.Alerts left nil
		wantAlerts []notifier.Alert
		wantLog    bool
	}{
		{name: "sent: no log, no alert", mailErr: nil},
		{name: "a failed send is logged like Send's and raised as an ops alert with a fixed text: never the address or the code, even when the SMTP error quotes them",
			mailErr: errors.New("550 <jane@example.com>: no such user (042917)"),
			wantAlerts: []notifier.Alert{{Level: notifier.LevelError, Title: "send email failed: LOGIN_CODE",
				Text: "An email could not be sent; see the send email failed log record.", RequestID: "req-1"}},
			wantLog: true},
		{name: "no notifier configured: the failure is still logged, nothing panics",
			mailErr: errors.New("smtp down"), noAlerts: true, wantLog: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			fake := &mailer.Fake{Err: tc.mailErr}
			rec := &alertRecorder{}
			mail := &ctxMailer{Fake: fake}
			e := Emailer{Mailer: mail, Codes: workpool.Inline()}
			if !tc.noAlerts {
				e.Alerts = rec
			}

			ctx, cancel := context.WithCancel(requestid.With(context.Background(), "req-1"))
			cancel() // the request is over; the send must not inherit its cancellation
			slot, err := e.Codes.Reserve("test")
			require.NoError(t, err)
			e.SendAlerting(ctx, slot, EmailLoginCode, 7, msg)

			require.Equal(t, []mailer.Message{msg}, fake.Sent())
			require.NoError(t, mail.ctx.Err(), "the background send has its own context")
			require.Equal(t, "req-1", requestid.FromContext(mail.ctx))
			require.Equal(t, tc.wantAlerts, rec.alerts)
			for _, a := range rec.alerts {
				require.NotContains(t, a.Text, "jane@example.com")
				require.NotContains(t, a.Text, "042917")
			}
			if !tc.wantLog {
				require.Empty(t, buf.String())
				return
			}
			require.Contains(t, buf.String(), `"msg":"send email failed"`)
			require.Contains(t, buf.String(), `"purpose":"LOGIN_CODE"`)
			require.Contains(t, buf.String(), `"recipient_id":7`)
		})
	}
}
