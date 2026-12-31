// Package loginotpresend sends a live login challenge's code again (decision
// 0023): a new code, the old one dead.
package loginotpresend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpresend/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
)

const feature = "Login OTP Resend service"

// CodeResendLimit is the 422 once a challenge used up its resends: the code
// already sent still works until it expires; after that, sign in again. It
// points at /data/attributes/challenge_token.
var CodeResendLimit = apperror.NewCode("resend_limit_reached", http.StatusUnprocessableEntity)

// Messages of the refusals.
const (
	ResendLimitMessage = "No more codes can be sent for this sign-in. Please sign in again."
	CooldownMessage    = "Please wait a moment before asking for a new code."
)

type S interface {
	// Resend locks a live challenge (unknown, ended or expired → 422
	// invalid_challenge on /data/attributes/challenge_token), refuses past
	// LoginCodeMaxResends (422 resend_limit_reached) or before
	// LoginCodeResendCooldown since the last send (429 with the wait), reads
	// the account (inactive → 401 account_inactive), takes a send from the
	// per-user budget shared with login (refused → 429, error → 500), then
	// stores a new code's hash: the old code dies, the expiry and the wait
	// start over, the wrong-code count is kept. After the commit the code is
	// emailed (SendAlerting); a test account gets its fixed code and no email.
	// A send token taken for a resend that didn't commit is given back.
	Resend(ctx context.Context, req Request) (authshared.LoginChallengeResource, error)
}

type service struct {
	store        StoreI
	emailer      authshared.Emailer
	send         ratelimit.Limiter
	testAccounts testaccount.Accounts
	newCode      func() string
	now          func() time.Time
}

func NewService(store StoreI, emailer authshared.Emailer, send ratelimit.Limiter, testAccounts testaccount.Accounts) S {
	return &service{store: store, emailer: emailer, send: send, testAccounts: testAccounts,
		newCode: authshared.NewLoginCode, now: time.Now}
}

func (s *service) Resend(ctx context.Context, req Request) (authshared.LoginChallengeResource, error) {
	var (
		res     authshared.LoginChallengeResource
		userID  int64
		email   string
		code    string
		fixed   bool
		taken   bool
		sendKey string
		slot    *workpool.Slot
	)
	// Given back when the code isn't sent (an error, a test account's fixed
	// code); a no-op once the send used it.
	defer func() {
		if slot != nil {
			slot.Release()
		}
	}()
	err := s.store.RunInTx(ctx, func(q Querier) error {
		ch, err := q.LockLoginChallenge(ctx, onetimetoken.Hash(req.ChallengeToken))
		if errors.Is(err, sql.ErrNoRows) {
			return invalidChallenge(fmt.Errorf("LockLoginChallenge() (%s): unknown token: %w", feature, err))
		}
		if err != nil {
			return internal("LockLoginChallenge()", err)
		}
		now := s.now()
		if ch.EndedAt.Valid || !ch.ExpiresAt.After(now) {
			return invalidChallenge(fmt.Errorf("(%s): challenge %s ended=%v expired=%v", feature, ch.ID, ch.EndedAt.Valid, !ch.ExpiresAt.After(now)))
		}
		if ch.ResendCount >= authshared.LoginCodeMaxResends {
			return apperror.New(CodeResendLimit, ResendLimitMessage,
				fmt.Errorf("(%s): challenge %s used its %d resends", feature, ch.ID, ch.ResendCount)).WithPointer("/data/attributes/challenge_token")
		}
		if next := ch.LastSentAt.Add(authshared.LoginCodeResendCooldown); now.Before(next) {
			return apperror.New(apperror.CodeTooManyRequests, CooldownMessage,
				fmt.Errorf("(%s): challenge %s resent too soon", feature, ch.ID)).WithRetryAfter(next.Sub(now))
		}

		user, err := q.GetUserForResend(ctx, ch.UserID)
		if err != nil {
			return internal("GetUserForResend()", err)
		}
		if !user.IsActive {
			return apperror.New(middleware.CodeAccountInactive, middleware.AccountInactiveMessage,
				fmt.Errorf("(%s): user %d is not active", feature, user.ID))
		}

		sendKey = authshared.LoginCodeSendKey(user.ID)
		d, err := s.send.Take(ctx, sendKey)
		if err != nil {
			return internal("send.Take()", err)
		}
		if !d.Allowed {
			return apperror.New(apperror.CodeTooManyRequests, authshared.TooManyCodesSentMessage,
				fmt.Errorf("(%s): login codes sent exceeded for user %d", feature, user.ID)).WithRetryAfter(d.RetryAfter)
		}
		taken = true

		// A test account is ASCII under .test, so the lowercase match is the
		// database's too.
		code, fixed = s.testAccounts.Code(user.Email)
		if !fixed {
			// The code's place before the new code is stored (decision 0047):
			// a full queue is a 503, nothing changes and the send goes back.
			if slot, err = s.emailer.Codes.Reserve(feature); err != nil {
				return err
			}
			code = s.newCode()
		}
		expiresAt := now.Add(authshared.LoginCodeTTL)
		if err = q.ResendLoginChallenge(ctx, sqlc.ResendLoginChallengeParams{
			ID: ch.ID, CodeHash: authshared.LoginCodeHash(req.ChallengeToken, code), SentAt: now, ExpiresAt: expiresAt,
		}); err != nil {
			return internal("ResendLoginChallenge()", err)
		}

		userID, email = user.ID, user.Email
		res = authshared.LoginChallengeResource{
			ID:                ch.ID.String(),
			ChallengeToken:    req.ChallengeToken,
			EmailMasked:       authshared.MaskEmail(user.Email),
			ExpiresAt:         expiresAt,
			ResendAvailableAt: now.Add(authshared.LoginCodeResendCooldown),
			ResendsLeft:       authshared.LoginCodeMaxResends - int(ch.ResendCount) - 1,
		}
		return nil
	})
	if err != nil {
		if taken {
			// Nothing was sent: the send goes back.
			if rerr := s.send.Return(context.WithoutCancel(ctx), sendKey); rerr != nil {
				slog.WarnContext(ctx, "login otp: give back send count failed", "feature", feature, "err", rerr)
			}
		}
		var appErr *apperror.AppError
		if errors.As(err, &appErr) {
			return authshared.LoginChallengeResource{}, err
		}
		return authshared.LoginChallengeResource{}, internal("store.RunInTx()", err)
	}

	if !fixed {
		s.emailer.SendAlerting(ctx, slot, authshared.EmailLoginCode, userID, authshared.LoginCodeEmail(email, code))
	}
	return res, nil
}

func invalidChallenge(err error) error {
	return apperror.New(authshared.CodeInvalidChallenge, authshared.InvalidChallengeMessage, err).WithPointer("/data/attributes/challenge_token")
}

func internal(op string, err error) error {
	return apperror.New(apperror.CodeInternal, apperror.CodeInternal.SafeToThrow(), fmt.Errorf("%s (%s): %w", op, feature, err))
}
