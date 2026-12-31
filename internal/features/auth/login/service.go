package login

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/login/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/password"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
)

const feature = "Login service"

// invalidCredentialsMessage is the one 401 for an unknown email and a wrong
// password alike, so a login never tells which emails exist.
const invalidCredentialsMessage = "The email or password is incorrect." // #nosec G101 -- a user-facing message, not a credential

// tooManyFailuresMessage is the 429 once an email used up its failed logins.
const tooManyFailuresMessage = "Too many wrong attempts. Please wait a few minutes and try again."

type S interface {
	// Login checks the credentials of an active account and opens the second
	// step (decision 0023): a challenge in login_otps (the user's earlier live
	// ones end as superseded) and a 6-digit code sent to the account's email.
	// No session and no token yet: the code verification issues them, with
	// the trust_device chosen here. A code send is counted per user
	// (Limiters.Send, shared with the resends): refused → 429, an error → 500.
	//
	// Failed logins are capped twice (token buckets, Limiters): per email,
	// and per client IP across every email (credential stuffing tries each
	// email once, so the per-email cap alone never fires). Every attempt
	// takes a token from both *first*, atomically, so parallel guesses can't
	// all pass a check before any is counted — the IP first, so a caller the
	// IP cap already stopped can't drain a victim's email budget, and the IP
	// token is given back when the email refuses (no password was tried).
	// The right password refills the email bucket and gives the IP token
	// back (never refills the IP bucket: one real account would wipe an
	// attacker's count), so in effect only failures count. An empty bucket
	// is a 429 without touching the DB — the right password included, until
	// a token comes back. A limiter that errors or refuses the key is a
	// 500 / 429 (fail closed); only a failed give-back is just logged.
	Login(ctx context.Context, req Request, client Client) (authshared.LoginChallengeResource, error)
}

// Limiters are the login's failure budgets.
type Limiters struct {
	// Email counts wrong credentials per email (failureKey).
	Email ratelimit.Limiter
	// IP counts wrong credentials per client IP, across emails (ipFailureKey).
	IP ratelimit.Limiter
	// Send counts login codes sent per user (authshared.LoginCodeSendKey), login and resend
	// together, so a known password can't flood the owner's inbox.
	Send ratelimit.Limiter
}

// Client is who is logging in, from the request (not the document).
type Client struct {
	// IP is c.ClientIP() (TRUSTED_PROXIES decides whether a proxy's
	// X-Forwarded-For counts).
	IP string
}

type service struct {
	querier           sqlc.Querier
	authSharedQuerier authsharedsqlc.Querier
	emailer           authshared.Emailer
	limits            Limiters
	// testAccounts sign in with a fixed code and get no email (decision 0023).
	testAccounts testaccount.Accounts
	// verifyPassword is password.VerifyOrWaste; a seam for the test that pins
	// the unknown-email path still spends the bcrypt comparisons.
	verifyPassword func(hash, plain string) password.Match
	// hashPassword is password.Hash (a seam for the failed-rehash test).
	hashPassword func(plain string) (string, error)
	// Seams for the challenge's random parts and the clock.
	newChallengeID func() uuid.UUID
	newToken       func() (plain, hash string)
	newCode        func() string
	now            func() time.Time
}

func NewService(querier sqlc.Querier, authSharedQuerier authsharedsqlc.Querier, emailer authshared.Emailer, limits Limiters,
	testAccounts testaccount.Accounts) S {
	return &service{
		querier:           querier,
		authSharedQuerier: authSharedQuerier,
		emailer:           emailer,
		limits:            limits,
		testAccounts:      testAccounts,
		verifyPassword:    password.VerifyOrWaste,
		hashPassword:      password.Hash,
		newChallengeID:    uuid.New,
		newToken: func() (string, string) {
			plain, hash, _ := onetimetoken.New() // never fails
			return plain, hash
		},
		newCode: authshared.NewLoginCode,
		now:     time.Now,
	}
}

// failureKey is the failures limiter's key for an email already folded by
// Postgres (FoldEmail), the way GetUserForLogin matches it, so "Jane@x.com "
// and "jane@x.com" share one count, and so does every spelling the database
// treats as the same account.
func failureKey(folded string) string {
	return "login:" + folded
}

// ipFailureKey is the IP limiter's key: an IPv6 client is counted per /64.
func ipFailureKey(ip string) string {
	return "loginip:" + ratelimit.IPKey(ip)
}

// Login runs login step 1 and counts its result in auth_login_attempts_total (decision 0038 item 2).
func (s *service) Login(ctx context.Context, req Request, client Client) (authshared.LoginChallengeResource, error) {
	res, err := s.login(ctx, req, client)
	metrics.AuthLogins.WithLabelValues(authshared.Outcome(err)).Inc()
	return res, err
}

func (s *service) login(ctx context.Context, req Request, client Client) (authshared.LoginChallengeResource, error) {
	email := strings.TrimSpace(req.Email) // the fold and the lookup get the same value
	ipKey := ipFailureKey(client.IP)
	// Take before anything else (not peek now, count later): the bcrypt
	// comparison takes ~100ms, and a check-then-count would let N parallel
	// requests all pass the check before the first one is counted. The IP's
	// token needs no email, so a login the IP cap refuses costs no DB query.
	d, err := s.limits.IP.Take(ctx, ipKey)
	if err != nil {
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeInternal, apperror.CodeInternal.SafeToThrow(),
			fmt.Errorf("limits.IP.Take() (%s): %w", feature, err))
	}
	if !d.Allowed {
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeTooManyRequests, tooManyFailuresMessage,
			fmt.Errorf("(%s): login failures exceeded for an IP", feature)).WithRetryAfter(d.RetryAfter)
	}

	// Fold the email where the lookup folds it (Postgres), not with Go's
	// strings.ToLower: their Unicode tables differ for a few letters, and a
	// key that differs from the lookup would give one account two counts.
	folded, err := s.authSharedQuerier.FoldEmail(ctx, email)
	if err != nil {
		// No password is tried, so this attempt doesn't count against the IP.
		s.giveBack(ctx, "ip", s.limits.IP.Return(context.WithoutCancel(ctx), ipKey))
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeInternal, apperror.CodeInternal.SafeToThrow(),
			fmt.Errorf("FoldEmail() (%s): %w", feature, err))
	}
	emailKey := failureKey(folded)
	// The activity row names the account by a hash of the folded email, so a
	// burst of failures on one account raises a security alert (decision 0029).
	middleware.NoteLoginIdentifier(ctx, folded)

	d, err = s.limits.Email.Take(ctx, emailKey)
	if err != nil || !d.Allowed {
		// No password is tried, so this attempt doesn't count against the IP.
		s.giveBack(ctx, "ip", s.limits.IP.Return(context.WithoutCancel(ctx), ipKey))
	}
	if err != nil {
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeInternal, apperror.CodeInternal.SafeToThrow(),
			fmt.Errorf("limits.Email.Take() (%s): %w", feature, err))
	}
	if !d.Allowed {
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeTooManyRequests, tooManyFailuresMessage,
			fmt.Errorf("(%s): login failures exceeded for an email", feature)).WithRetryAfter(d.RetryAfter)
	}

	user, err := s.querier.GetUserForLogin(ctx, email)
	if errors.Is(err, sql.ErrNoRows) {
		// Spend a bcrypt comparison anyway, so an unknown email answers in
		// about the time a wrong password does and timing doesn't reveal
		// which emails have an account.
		s.verifyPassword("", req.Password)
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeUnauthorized, invalidCredentialsMessage,
			fmt.Errorf("GetUserForLogin() (%s): unknown email: %w", feature, err))
	}
	if err != nil {
		// No password was tried: both tokens go back (one each, never a
		// Reset), so retries during a DB failure don't lock the email out.
		s.giveBack(ctx, "email", s.limits.Email.Return(context.WithoutCancel(ctx), emailKey))
		s.giveBack(ctx, "ip", s.limits.IP.Return(context.WithoutCancel(ctx), ipKey))
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeInternal, apperror.CodeInternal.SafeToThrow(),
			fmt.Errorf("GetUserForLogin() (%s): %w", feature, err))
	}

	match := s.verifyPassword(user.PasswordHash, req.Password)
	if !match.OK {
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeUnauthorized, invalidCredentialsMessage,
			fmt.Errorf("(%s): wrong password for user %d", feature, user.ID))
	}

	// The credentials are right: the email's failures start over (this
	// attempt's token included), and the IP gets this attempt's token back —
	// only that one, the IP's other failures stay counted. A failed give-back
	// only leaves a count as it was, so it doesn't fail the login.
	s.giveBack(ctx, "email", s.limits.Email.Reset(context.WithoutCancel(ctx), emailKey))
	s.giveBack(ctx, "ip", s.limits.IP.Return(context.WithoutCancel(ctx), ipKey))

	// Checked after the password, so only the account holder learns it's
	// deactivated.
	if !user.IsActive {
		return authshared.LoginChallengeResource{}, apperror.New(middleware.CodeAccountInactive, middleware.AccountInactiveMessage,
			fmt.Errorf("(%s): user %d is not active", feature, user.ID))
	}

	checkedHash := user.PasswordHash
	if match.Legacy {
		checkedHash = s.rehash(ctx, user.ID, user.PasswordHash, req.Password)
	}

	return s.startChallenge(ctx, user.ID, checkedHash, user.Email, folded, req.TrustDevice)
}

// startChallenge counts the send, records the challenge and emails its code.
// The challenge opens only while checkedHash is still the stored password hash:
// a password reset / changed after this login checked the old one leaves no
// challenge behind (the same 401 as a wrong password, which it now is; the
// send goes back). Only hashes are stored; the plain token goes to the client, the code to the
// mailbox. A test account (folded = the email as Postgres folds it; test
// accounts are ASCII, where Go's lowercase agrees) gets its fixed code and no
// email: the challenge is otherwise the same, so the verification needs no
// special case.
func (s *service) startChallenge(ctx context.Context, userID int64, checkedHash, email, folded string, trustDevice bool) (authshared.LoginChallengeResource, error) {
	sendKey := authshared.LoginCodeSendKey(userID)
	d, err := s.limits.Send.Take(ctx, sendKey)
	if err != nil {
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeInternal, apperror.CodeInternal.SafeToThrow(),
			fmt.Errorf("limits.Send.Take() (%s): %w", feature, err))
	}
	if !d.Allowed {
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeTooManyRequests, authshared.TooManyCodesSentMessage,
			fmt.Errorf("(%s): login codes sent exceeded for user %d", feature, userID)).WithRetryAfter(d.RetryAfter)
	}

	id := s.newChallengeID()
	token, tokenHash := s.newToken()
	code, fixed := s.testAccounts.Code(folded)
	// The code's place in the login-code pool before the challenge opens
	// (decision 0047): a full queue is a 503 and the send goes back, so no
	// challenge waits on a code that is never sent (and none is superseded).
	// A test account sends nothing and needs none.
	var slot *workpool.Slot
	if !fixed {
		if slot, err = s.emailer.Codes.Reserve(feature); err != nil {
			s.giveBack(ctx, "send", s.limits.Send.Return(context.WithoutCancel(ctx), sendKey))
			return authshared.LoginChallengeResource{}, err
		}
		defer slot.Release()
	}
	if !fixed {
		code = s.newCode()
	}
	now := s.now()
	expiresAt := now.Add(authshared.LoginCodeTTL)
	opened, err := s.querier.StartLoginChallenge(ctx, sqlc.StartLoginChallengeParams{
		ID:                 id,
		UserID:             userID,
		CheckedHash:        checkedHash,
		ChallengeTokenHash: tokenHash,
		CodeHash:           authshared.LoginCodeHash(token, code),
		TrustDevice:        trustDevice,
		SentAt:             now,
		ExpiresAt:          expiresAt,
	})
	if err != nil {
		// Nothing was sent: the send goes back.
		s.giveBack(ctx, "send", s.limits.Send.Return(context.WithoutCancel(ctx), sendKey))
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeInternal, apperror.CodeInternal.SafeToThrow(),
			fmt.Errorf("StartLoginChallenge() (%s): %w", feature, err))
	}
	if opened == 0 {
		s.giveBack(ctx, "send", s.limits.Send.Return(context.WithoutCancel(ctx), sendKey))
		slog.InfoContext(ctx, "login: password changed during login", "feature", feature, "target_user_id", userID)
		return authshared.LoginChallengeResource{}, apperror.New(apperror.CodeUnauthorized, invalidCredentialsMessage,
			fmt.Errorf("(%s): password of user %d changed after it was checked", feature, userID))
	}

	if !fixed {
		s.emailer.SendAlerting(ctx, slot, authshared.EmailLoginCode, userID, authshared.LoginCodeEmail(email, code))
	}
	return authshared.LoginChallengeResource{
		ID:                id.String(),
		ChallengeToken:    token,
		EmailMasked:       authshared.MaskEmail(email),
		ExpiresAt:         expiresAt,
		ResendAvailableAt: now.Add(authshared.LoginCodeResendCooldown),
		ResendsLeft:       authshared.LoginCodeMaxResends,
	}, nil
}

// rehash stores the NFC hash of a password that matched only as sent — a hash
// made before decision 0019 — so the next login from a device that sends the
// other Unicode form works. Only for an active account, and only if the stored
// hash is still oldHash (a password changed in between, or a parallel login
// that rehashed first, is never overwritten: 0 rows, logged at info). It runs on context.WithoutCancel: a client that hung
// up after a right password still gets its hash upgraded. A failure is only
// logged: the login itself is right, and the next one tries again. It returns
// the hash now stored as far as this login knows: the new one when it was
// written, else oldHash (the challenge then opens only if oldHash is still
// stored — after a parallel login's rehash it isn't, and that login answers
// 401: rare, a retry works).
func (s *service) rehash(ctx context.Context, userID int64, oldHash, plain string) string {
	newHash, err := s.hashPassword(plain)
	var n int64
	if err == nil {
		n, err = s.querier.RehashPassword(context.WithoutCancel(ctx),
			sqlc.RehashPasswordParams{ID: userID, NewHash: newHash, OldHash: oldHash})
	}
	switch {
	case err != nil:
		slog.WarnContext(ctx, "login: rehash password failed", "feature", feature, "target_user_id", userID, "err", err)
	case n == 0:
		slog.InfoContext(ctx, "login: rehash skipped, stored hash no longer the one checked", "feature", feature, "target_user_id", userID)
	default:
		return newHash
	}
	return oldHash
}

// giveBack logs a failed Reset / Return of a failure budget; it never fails
// the login. Every give-back runs on
// context.WithoutCancel(ctx): a client that hung up cancels the request ctx,
// a shared store refuses a call on it, and the count would stay taken
// although no password was tried (or the right one was). The store bounds
// each call itself (ratelimit.RedisTimeout).
func (s *service) giveBack(ctx context.Context, limiter string, err error) {
	if err != nil {
		slog.WarnContext(ctx, "login: give back failure count failed", "feature", feature, "limiter", limiter, "err", err)
	}
}
