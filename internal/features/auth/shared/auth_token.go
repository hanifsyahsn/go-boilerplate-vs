package shared

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
)

// The purposes of auth_tokens (the column's CHECK allows exactly these).
const (
	PurposeVerifyEmail   = "VERIFY_EMAIL"
	PurposeResetPassword = "RESET_PASSWORD"
)

// EmailPasswordChanged labels the "password changed" notice in the logs (it
// carries no token, so it's no auth_tokens purpose).
const EmailPasswordChanged = "PASSWORD_CHANGED"

// EmailAccountExists labels the register notice to an email that already has
// an account (decision 0033) in the logs; it carries no token either.
const EmailAccountExists = "ACCOUNT_EXISTS"

// How long a link works.
const (
	ResetTokenTTL  = time.Hour
	VerifyTokenTTL = 24 * time.Hour
)

// IssueAuthToken spends the user's unused tokens of purpose and records a new
// one valid for ttl from now; it returns the plain token for the link (only
// its hash is stored). Run it in the caller's transaction, so the old link
// dies exactly when the new one is born.
func IssueAuthToken(ctx context.Context, q sqlc.Querier, purpose string, userID int64, ttl time.Duration, now time.Time) (string, error) {
	plain, hash, _ := onetimetoken.New() // never fails
	if err := q.SpendUnusedAuthTokens(ctx, sqlc.SpendUnusedAuthTokensParams{UserID: userID, Purpose: purpose}); err != nil {
		return "", fmt.Errorf("SpendUnusedAuthTokens(%d, %s): %w", userID, purpose, err)
	}
	if err := q.InsertAuthToken(ctx, sqlc.InsertAuthTokenParams{
		Purpose: purpose, UserID: userID, TokenHash: hash, ExpiresAt: now.Add(ttl),
	}); err != nil {
		return "", fmt.Errorf("InsertAuthToken(%d, %s): %w", userID, purpose, err)
	}
	return plain, nil
}

// The emails, kept as the contract writes them.
const (
	resetSubject = "Reset your password"
	resetText    = "Someone asked to reset the password of your account. Open this link within 1 hour to choose a new one:\n\n%s\n\nIf it wasn't you, ignore this email; your password stays as it is."

	passwordChangedSubject = "Your password was changed"
	passwordChangedText    = "The password of your account was just changed and every other device was signed out. If it wasn't you, reset your password now and contact support."

	verifySubject = "Verify your email"
	verifyText    = "Open this link within 24 hours to verify your email:\n\n%s"

	accountExistsSubject = "You already have an account"
	accountExistsText    = "Someone tried to create an account with this email, but it already has one. Sign in here:\n\n%s\n\nIf you've forgotten your password, choose \"Forgot password\" there to set a new one. If it wasn't you, ignore this email; your account stays as it is."
)

// ResetEmail is the forgot-password email with its link.
func ResetEmail(appBaseURL, to, plainToken string) mailer.Message {
	return mailer.Message{To: to, Subject: resetSubject,
		Text: fmt.Sprintf(resetText, appBaseURL+"/reset-password?token="+plainToken)}
}

// PasswordChangedEmail tells the owner their password changed (reset or
// change), so a takeover doesn't go unnoticed.
func PasswordChangedEmail(to string) mailer.Message {
	return mailer.Message{To: to, Subject: passwordChangedSubject, Text: passwordChangedText}
}

// VerifyEmail is the email-verification email with its link.
func VerifyEmail(appBaseURL, to, plainToken string) mailer.Message {
	return mailer.Message{To: to, Subject: verifySubject,
		Text: fmt.Sprintf(verifyText, appBaseURL+"/verify-email?token="+plainToken)}
}

// AccountExistsEmail answers a register with an email that already has an
// account (decision 0033): it points the owner at the front end to sign in or
// reset the password, and carries no token.
func AccountExistsEmail(appBaseURL, to string) mailer.Message {
	return mailer.Message{To: to, Subject: accountExistsSubject, Text: fmt.Sprintf(accountExistsText, appBaseURL)}
}

// Emailer sends the auth emails off the request path: the response never
// waits for SMTP, and forgot-password and register answer in the same time
// whether the email has an account or not (their whole work runs in Jobs).
//
// Every send goes through a place reserved before the request did any work
// (decision 0047): a full queue is a 503 with Retry-After and nothing done,
// never work whose email is then dropped.
type Emailer struct {
	Mailer mailer.Mailer
	// Jobs is main's pool for register, the password reset request and every
	// auth email but the login codes (workpool.Inline in tests).
	Jobs *workpool.Pool
	// Codes is the login codes' own pool: a flood of registrations fills
	// Jobs, never the queue a sign-in waits on.
	Codes *workpool.Pool
	// AppBaseURL is APP_BASE_URL, the front end the links point at.
	AppBaseURL string
	// Alerts takes an ops alert when an email nobody can do without fails
	// (SendAlerting); nil alerts nothing.
	Alerts notifier.Notifier
}

// Send sends m in the background through slot (reserved from Jobs before
// the request's work). A failure is logged with the purpose and the
// recipient's user id (recipient_id: user_id is the caller, from ctx) —
// never the address or the link (it carries a token).
func (e Emailer) Send(ctx context.Context, slot *workpool.Slot, purpose string, userID int64, m mailer.Message) {
	slot.Go(ctx, func(ctx context.Context) { e.Deliver(ctx, purpose, userID, m) })
}

// Deliver sends m now, in the caller's goroutine: for a job already running
// in a pool (register's, the reset request's), which would only wait for
// a second place. A failure is logged like Send's.
func (e Emailer) Deliver(ctx context.Context, purpose string, userID int64, m mailer.Message) {
	if err := e.Mailer.Send(ctx, m); err != nil {
		slog.ErrorContext(ctx, "send email failed", "purpose", purpose, "recipient_id", userID, "err", err)
	}
}

// SendAlerting is Send for an email the service can't work without — a login
// code (slot from Codes): with SMTP down nobody signs in. A failure is logged
// like Send's and also raised as an ops alert (title "send email failed:
// <purpose>") whose text is fixed: an alert never carries a mail server's
// reply — the log record (same request_id) has the error, the address
// redacted by mailer.SMTP.
func (e Emailer) SendAlerting(ctx context.Context, slot *workpool.Slot, purpose string, userID int64, m mailer.Message) {
	slot.Go(ctx, func(ctx context.Context) {
		err := e.Mailer.Send(ctx, m)
		if err == nil {
			return
		}
		slog.ErrorContext(ctx, "send email failed", "purpose", purpose, "recipient_id", userID, "err", err)
		if e.Alerts != nil {
			e.Alerts.Notify(ctx, notifier.Alert{Level: notifier.LevelError, Title: "send email failed: " + purpose,
				Text: "An email could not be sent; see the send email failed log record.", RequestID: requestid.FromContext(ctx)})
		}
	})
}

// CodeInvalidToken is the 422 of an email link's token that is unknown, used
// or expired (password reset, email verification).
var CodeInvalidToken = apperror.NewCode("invalid_token", http.StatusUnprocessableEntity)

// InvalidTokenMessage is CodeInvalidToken's detail; it points at
// /data/attributes/token.
const InvalidTokenMessage = "This link is invalid or has expired. Ask for a new one." // #nosec G101 -- a user-facing message, not a credential
