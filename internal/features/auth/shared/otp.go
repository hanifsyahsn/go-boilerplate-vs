package shared

import (
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
)

// Login OTP rules (decision 0023): every login is a password, then a 6-digit
// code sent by email.
const (
	// LoginCodeTTL is how long a code works after it was sent.
	LoginCodeTTL = 5 * time.Minute
	// LoginCodeMaxAttempts wrong codes end a challenge; a resend never resets
	// the count.
	LoginCodeMaxAttempts = 5
	// LoginCodeResendCooldown is the wait between two sends of one challenge.
	LoginCodeResendCooldown = 60 * time.Second
	// LoginCodeMaxResends is how many times one challenge's code can be sent
	// again.
	LoginCodeMaxResends = 3
)

// LoginChallengesRT is the JSON:API type of a pending login (login answers
// 202 with one).
const LoginChallengesRT = "login-challenges"

// EmailLoginCode labels the login-code email in the logs and alerts.
const EmailLoginCode = "LOGIN_CODE"

// Why a challenge ended (login_otps.end_reason; the column's CHECK allows
// exactly these).
const (
	ChallengeEndVerified        = "verified"
	ChallengeEndSuperseded      = "superseded"
	ChallengeEndTooManyAttempts = "too_many_attempts"
	ChallengeEndPasswordChanged = "password_changed"
	ChallengeEndPasswordReset   = "password_reset"
)

// LoginCodeSendKey is the per-user key of the login-code send limit, shared by
// login and resend so together they can't flood the owner's inbox.
func LoginCodeSendKey(userID int64) string {
	return "otpsend:" + strconv.FormatInt(userID, 10)
}

// loginCodeSpace is the number of 6-digit codes.
var loginCodeSpace = big.NewInt(1_000_000)

// NewLoginCode returns a random 6-digit code ("000000" to "999999").
func NewLoginCode() string {
	n, _ := rand.Int(rand.Reader, loginCodeSpace) // crypto/rand never returns an error (Go 1.24+): it crashes instead
	return fmt.Sprintf("%06d", n.Int64())
}

// LoginCodeHash is the stored form of a code: the SHA-256 of the plain
// challenge token and the code together. The plain token is never stored, so
// a leaked login_otps table can't be walked through the 10^6 codes.
func LoginCodeHash(challengeToken, code string) string {
	return onetimetoken.Hash(challengeToken + ":" + code)
}

// LoginCodeMatches reports whether code is the one stored as storedHash for
// the challenge token, in constant time.
func LoginCodeMatches(storedHash, challengeToken, code string) bool {
	return subtle.ConstantTimeCompare([]byte(storedHash), []byte(LoginCodeHash(challengeToken, code))) == 1
}

// MaskEmail shows where a code went without spelling the address out: the
// first character of the local part, then "***@" and the domain
// ("jane@example.com" → "j***@example.com"). Something that isn't an address
// is "***".
func MaskEmail(email string) string {
	local, domain, ok := strings.Cut(strings.TrimSpace(email), "@")
	if !ok || local == "" || domain == "" {
		return "***"
	}
	first := []rune(local)[0]
	return string(first) + "***@" + domain
}

// LoginChallengeResource is a pending login: what the client needs to show
// the code screen and to send the code back.
type LoginChallengeResource struct {
	ID string `json:"id" jsonapi:"id"`
	// ChallengeToken goes back with the code; it is the only handle on the
	// challenge (256 random bits, only its hash is stored).
	ChallengeToken    string    `json:"challenge_token"`
	EmailMasked       string    `json:"email_masked"`
	ExpiresAt         time.Time `json:"expires_at"`
	ResendAvailableAt time.Time `json:"resend_available_at"`
	ResendsLeft       int       `json:"resends_left"`
}

// LoginChallengeQuery is the query support of the endpoints answering with a
// challenge: sparse fieldsets on it.
var LoginChallengeQuery = jsonapi.QuerySpec{Fields: map[string]any{LoginChallengesRT: LoginChallengeResource{}}}

// The login-code email, kept as the contract writes it.
const (
	loginCodeSubject = "Your sign-in code"
	loginCodeText    = "Your sign-in code is %s. It works for 5 minutes.\n\nIf you didn't just try to sign in, someone knows your password: change it now."
)

// LoginCodeEmail is the email carrying a login code.
func LoginCodeEmail(to, code string) mailer.Message {
	return mailer.Message{To: to, Subject: loginCodeSubject, Text: fmt.Sprintf(loginCodeText, code)}
}

// CodeInvalidChallenge is the 422 of a challenge that can't take a code any
// more — unknown, expired, verified, ended by a newer login, a password
// reset / change or too many wrong codes: the client goes back to the
// password step. It points at
// /data/attributes/challenge_token.
var CodeInvalidChallenge = apperror.NewCode("invalid_challenge", http.StatusUnprocessableEntity)

// CodeWrongCode is the 422 of a wrong code on a live challenge; it points at
// /data/attributes/code.
var CodeWrongCode = apperror.NewCode("wrong_code", http.StatusUnprocessableEntity)

// TooManyCodesSentMessage is the 429 once a user was sent too many login
// codes (login and resend share the budget, LoginCodeSendKey).
const TooManyCodesSentMessage = "We've sent too many sign-in codes. Please wait a few minutes and try again."

// The details of the two codes above.
const (
	InvalidChallengeMessage = "This sign-in has expired. Please sign in again."
	TooManyCodesMessage     = "Too many wrong codes. Please sign in again."
	WrongCodeMessage        = "That code is incorrect."
)
