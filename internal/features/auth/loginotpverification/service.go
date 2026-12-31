// Package loginotpverification turns a login challenge and its emailed code
// into a session (decision 0023, the second step of every login).
package loginotpverification

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpverification/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	internalshareddto "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/dto"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/enum"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
)

const feature = "Login OTP Verification service"

// tooManyWrongCodesMessage is the 429 once a user used up their wrong codes
// across challenges.
const tooManyWrongCodesMessage = "Too many wrong codes. Please wait a few minutes and try again."

type S interface {
	// Verify checks the code of a live challenge (locked for the whole
	// transaction) and, when it is right, ends the challenge (verified), marks
	// the email verified (the code proved the inbox) and starts the session
	// exactly as a login used to: a refresh-token family with its
	// auth_sessions row, trusted as chosen at login (untrusted → capped at
	// untrustedSessionDuration), the access token's sid = the family id.
	//
	// An unknown, expired or ended challenge is a 422 invalid_challenge on
	// /data/attributes/challenge_token. Wrong codes are counted on the
	// challenge (the LoginCodeMaxAttempts-th ends it: 422 invalid_challenge,
	// else 422 wrong_code on /data/attributes/code) and per user across
	// challenges (failures, taken before the comparison: refused → 429, an
	// error → 500). The right code refills the user's bucket; a counted wrong
	// code keeps its token; anything else (no code judged, or a judgement
	// that didn't commit) gives it back. An account deactivated meanwhile is
	// a 401 account_inactive and nothing changes.
	//
	// A test account's sign-in (LOGIN_OTP_TEST_ACCOUNTS: its challenge was
	// keyed by its fixed code) is logged at info (login otp: fixed code used,
	// target_user_id) and raised as an ops alert when alerts is set (main sets
	// it outside development).
	Verify(ctx context.Context, req Request, client Client) (Result, error)
}

type service struct {
	store                    StoreI
	tokenMaker               jwttoken.M
	accessTokenDuration      time.Duration
	refreshTokenDuration     time.Duration
	untrustedSessionDuration time.Duration
	failures                 ratelimit.Limiter
	testAccounts             testaccount.Accounts
	alerts                   notifier.Notifier // nil = no alert
	newFamilyID              func() uuid.UUID
	now                      func() time.Time
}

func NewService(
	store StoreI,
	tokenMaker jwttoken.M,
	accessTokenDuration, refreshTokenDuration, untrustedSessionDuration time.Duration,
	failures ratelimit.Limiter,
	testAccounts testaccount.Accounts,
	alerts notifier.Notifier,
) S {
	return &service{
		store:                    store,
		tokenMaker:               tokenMaker,
		accessTokenDuration:      accessTokenDuration,
		refreshTokenDuration:     refreshTokenDuration,
		untrustedSessionDuration: untrustedSessionDuration,
		failures:                 failures,
		testAccounts:             testAccounts,
		alerts:                   alerts,
		newFamilyID:              uuid.New,
		now:                      time.Now,
	}
}

// FailureKey is the per-user key of the wrong-code limit, across challenges.
func FailureKey(userID int64) string {
	return "otp:" + strconv.FormatInt(userID, 10)
}

// verdict is what the transaction found out about the code.
type verdict int

const (
	notJudged verdict = iota // no comparison made (or none allowed)
	wrongCode                // compared, wrong, counted on the challenge
	rightCode                // compared, right
)

// Verify runs login step 2 and counts its result in auth_login_code_verifications_total (decision 0038 item 2).
func (s *service) Verify(ctx context.Context, req Request, client Client) (Result, error) {
	res, err := s.verify(ctx, req, client)
	metrics.AuthLoginCodes.WithLabelValues(authshared.Outcome(err)).Inc()
	return res, err
}

func (s *service) verify(ctx context.Context, req Request, client Client) (Result, error) {
	var (
		res     Result
		outcome error // a wrong code's 422: the count commits, then it's returned
		judged  verdict
		taken   bool // a failure token was taken for failKey
		failKey string
	)
	// The whole transaction runs on a ctx the caller can't cancel (decision
	// 0046): it is short, and a hang-up between the comparison and the commit
	// would otherwise roll the wrong-code count back and give the limiter token
	// back — a free, uncounted guess.
	txCtx := context.WithoutCancel(ctx)
	err := s.store.RunInTx(txCtx, func(q Querier) error {
		ch, err := q.LockLoginChallenge(txCtx, onetimetoken.Hash(req.ChallengeToken))
		if errors.Is(err, sql.ErrNoRows) {
			return invalidChallenge(authshared.InvalidChallengeMessage, fmt.Errorf("LockLoginChallenge() (%s): unknown token: %w", feature, err))
		}
		if err != nil {
			return internal("LockLoginChallenge()", err)
		}
		if ch.EndedAt.Valid || !ch.ExpiresAt.After(s.now()) {
			return invalidChallenge(authshared.InvalidChallengeMessage,
				fmt.Errorf("(%s): challenge %s ended=%v expired=%v", feature, ch.ID, ch.EndedAt.Valid, !ch.ExpiresAt.After(s.now())))
		}

		// Take before the comparison, so parallel guesses can't outrun the
		// count.
		failKey = FailureKey(ch.UserID)
		d, err := s.failures.Take(txCtx, failKey)
		if err != nil {
			return internal("failures.Take()", err)
		}
		if !d.Allowed {
			return apperror.New(apperror.CodeTooManyRequests, tooManyWrongCodesMessage,
				fmt.Errorf("(%s): wrong codes exceeded for user %d", feature, ch.UserID)).WithRetryAfter(d.RetryAfter)
		}
		taken = true

		if !authshared.LoginCodeMatches(ch.CodeHash, req.ChallengeToken, req.Code) {
			ended, err := q.CountWrongLoginCode(txCtx, sqlc.CountWrongLoginCodeParams{ID: ch.ID, MaxAttempts: authshared.LoginCodeMaxAttempts})
			if err != nil {
				return internal("CountWrongLoginCode()", err)
			}
			judged = wrongCode
			if ended {
				outcome = invalidChallenge(authshared.TooManyCodesMessage,
					fmt.Errorf("(%s): challenge %s ended by its last wrong code", feature, ch.ID))
			} else {
				outcome = apperror.New(authshared.CodeWrongCode, authshared.WrongCodeMessage,
					fmt.Errorf("(%s): wrong code for challenge %s", feature, ch.ID)).WithPointer("/data/attributes/code")
			}
			return nil // commit the count
		}
		judged = rightCode

		user, err := q.GetUserForSession(txCtx, ch.UserID)
		if err != nil {
			return internal("GetUserForSession()", err)
		}
		if !user.IsActive {
			return apperror.New(middleware.CodeAccountInactive, middleware.AccountInactiveMessage,
				fmt.Errorf("(%s): user %d is not active", feature, user.ID))
		}

		if err = q.EndLoginChallenge(txCtx, sqlc.EndLoginChallengeParams{ID: ch.ID, Reason: authshared.ChallengeEndVerified}); err != nil {
			return internal("EndLoginChallenge()", err)
		}
		if err = q.MarkEmailVerifiedIfUnverified(txCtx, user.ID); err != nil {
			return internal("MarkEmailVerifiedIfUnverified()", err)
		}
		res, err = s.startSession(txCtx, q, user, ch.TrustDevice, client)
		return err
	})

	switch {
	case judged == rightCode:
		// Not a guess, whether or not the rest went through.
		s.giveBack(ctx, s.failures.Reset(context.WithoutCancel(ctx), failKey))
	case taken && (err != nil || judged == notJudged):
		// No wrong code was counted (no comparison, or its count rolled
		// back): the token goes back.
		s.giveBack(ctx, s.failures.Return(context.WithoutCancel(ctx), failKey))
	}
	if err != nil {
		var appErr *apperror.AppError
		if errors.As(err, &appErr) {
			return Result{}, err
		}
		return Result{}, internal("store.RunInTx()", err)
	}
	if outcome != nil {
		return Result{}, outcome
	}
	s.noteTestAccount(ctx, res.User)
	return res, nil
}

// noteTestAccount logs, and alerts, a sign-in of a test account: a fixed code
// is a bypass of the mailbox, so every use is visible. Test accounts are ASCII
// .test addresses, so a lowercase match is the database's too.
func (s *service) noteTestAccount(ctx context.Context, user authshared.UserResource) {
	if _, fixed := s.testAccounts.Code(user.Email); !fixed {
		return
	}
	slog.InfoContext(ctx, "login otp: fixed code used", "feature", feature, "target_user_id", user.ID)
	if s.alerts != nil {
		s.alerts.Notify(ctx, notifier.Alert{Level: notifier.LevelWarn, Title: "login otp: test account signed in",
			Text: "Test account user " + user.ID + " signed in with its fixed code.", RequestID: requestid.FromContext(ctx)})
	}
}

// startSession issues the token pair and records the session with its first
// refresh token, in one statement (authshared StartSession).
func (s *service) startSession(ctx context.Context, q Querier, user sqlc.GetUserForSessionRow, trusted bool, client Client) (Result, error) {
	refreshTokenDuration := s.refreshTokenDuration
	var sessionExpiresAt sql.NullTime
	if !trusted {
		sessionExpiresAt = sql.NullTime{Time: s.now().Add(s.untrustedSessionDuration), Valid: true}
		refreshTokenDuration = min(refreshTokenDuration, s.untrustedSessionDuration)
	}

	familyID := s.newFamilyID() // the session's id, carried by the access token as sid
	tokens, err := s.tokenMaker.CreateToken(internalshareddto.User{
		ID:    user.ID,
		Name:  user.Name,
		Email: user.Email,
		Role:  enum.Role(user.Role),
	}, familyID, s.accessTokenDuration, refreshTokenDuration)
	if err != nil {
		return Result{}, internal("tokenMaker.CreateToken()", err)
	}

	device := authshared.NewSessionClient(client.UserAgent, client.IP)
	if err = q.StartSession(ctx, authsharedsqlc.StartSessionParams{
		Jti:       tokens.RefreshTokenID,
		UserID:    user.ID,
		FamilyID:  familyID,
		ExpiresAt: tokens.RefreshTokenExpiresAt,

		SessionExpiresAt: sessionExpiresAt,
		Trusted:          trusted,
		UserAgent:        device.UserAgent,
		ClientIp:         device.IP,
	}); err != nil {
		return Result{}, internal("StartSession()", err)
	}

	return Result{
		User:   authshared.NewUserResource(user.ID, user.Name, user.Email, user.Role),
		Tokens: tokens,
	}, nil
}

// giveBack logs a failed Reset / Return of the wrong-code budget; it never
// fails the verification. It runs on context.WithoutCancel (a client that hung
// up must not leave the count taken).
func (s *service) giveBack(ctx context.Context, err error) {
	if err != nil {
		slog.WarnContext(ctx, "login otp: give back failure count failed", "feature", feature, "err", err)
	}
}

func invalidChallenge(message string, err error) error {
	return apperror.New(authshared.CodeInvalidChallenge, message, err).WithPointer("/data/attributes/challenge_token")
}

func internal(op string, err error) error {
	return apperror.New(apperror.CodeInternal, apperror.CodeInternal.SafeToThrow(), fmt.Errorf("%s (%s): %w", op, feature, err))
}
