package register

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/register/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/password"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/jackc/pgx/v5/pgconn"
)

const feature = "Register service"

// pgUniqueViolation is Postgres' unique_violation SQLSTATE.
const pgUniqueViolation = "23505"

// AcceptedMessage is the one answer to a register that passed its checks,
// whatever happened next: it never tells whether the email has an account
// (decision 0033).
const AcceptedMessage = "Check your email: we've sent the next step to that address."

// ReservedEmailMessage is the 422 of a register with a .test email.
const ReservedEmailMessage = "This email can't be used to register."

type S interface {
	// Register checks what can be refused without telling anything about an
	// account, hands the rest to main's job pool and returns, so a new and a
	// taken email take the same time to answer (decision 0033; the password
	// reset request's way, Q16). A full job queue is the 503 server_busy before
	// any work (decision 0047), the same for both. The only other error is the
	// request's own: an email under the reserved .test domain is a 422 on
	// /data/attributes/email — those are the login-OTP test accounts'
	// (decision 0023), made only by cmd/testaccount, so no public account can
	// ever be listed in LOGIN_OTP_TEST_ACCOUNTS.
	//
	// In the background: the password hashed, then in one transaction the
	// account (role user) and a VERIFY_EMAIL token (24 h), then the
	// verification link emailed. A taken email (any case) instead sends its
	// owner an "account already exists" email when the account is active,
	// at most 3 an hour per account (nothing sent past it); an inactive one
	// gets nothing. Every outcome, a failure included, is only logged — never
	// with the address — and nothing reaches the caller. Login isn't blocked
	// for an unverified email (GET /api/me tells the client).
	Register(ctx context.Context, req Request) error
}

type service struct {
	store     StoreI
	shared    authsharedsqlc.Querier
	recipient ratelimit.Limiter
	emailer   authshared.Emailer
	hash      func(string) (string, error)
	now       func() time.Time
}

// NewService takes the shared auth querier (the taken email's owner is looked
// up with it) and the per-account limit of "account already exists" emails.
func NewService(store StoreI, shared authsharedsqlc.Querier, recipient ratelimit.Limiter, emailer authshared.Emailer) S {
	return &service{store: store, shared: shared, recipient: recipient, emailer: emailer, hash: password.Hash, now: time.Now}
}

// recipientKey is the limit's key for an account's "already exists" emails:
// its id, so every spelling of the email shares one count.
func recipientKey(userID int64) string {
	return "register:" + strconv.FormatInt(userID, 10)
}

// errEmailTaken marks the unique violation inside the transaction.
var errEmailTaken = errors.New("email taken")

func (s *service) Register(ctx context.Context, req Request) error {
	if testaccount.IsReserved(req.Email) {
		return apperror.New(apperror.CodeUnprocessableEntity, ReservedEmailMessage,
			fmt.Errorf("(%s): a .test email can't register", feature)).WithPointer("/data/attributes/email")
	}
	// A place in main's job pool first (decision 0047): a full queue is a 503
	// before anything is done, the same for a new and a taken email.
	slot, err := s.emailer.Jobs.Reserve(feature)
	if err != nil {
		return err
	}
	params := sqlc.CreateUserParams{Name: strings.TrimSpace(req.Name), Email: strings.TrimSpace(req.Email)}
	slot.Go(ctx, func(ctx context.Context) { s.register(ctx, params, req.Password) })
	return nil
}

// register is the work behind a request, off the request path. Logs never
// carry the address (or the link).
func (s *service) register(ctx context.Context, params sqlc.CreateUserParams, plainPassword string) {
	hash, err := s.hash(plainPassword)
	if err != nil {
		slog.ErrorContext(ctx, "register: hash password failed", "err", fmt.Errorf("password.Hash() (%s): %w", feature, err))
		return
	}
	params.PasswordHash = hash

	var (
		user  sqlc.CreateUserRow
		plain string
	)
	err = s.store.RunInTx(ctx, func(q Querier) error {
		var err error
		user, err = q.CreateUser(ctx, params)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
				return errEmailTaken
			}
			return fmt.Errorf("querier.CreateUser() (%s): %w", feature, err)
		}
		plain, err = authshared.IssueAuthToken(ctx, q, authshared.PurposeVerifyEmail, user.ID, authshared.VerifyTokenTTL, s.now())
		if err != nil {
			return fmt.Errorf("IssueAuthToken(%d) (%s): %w", user.ID, feature, err)
		}
		return nil
	})
	if errors.Is(err, errEmailTaken) {
		s.notifyOwner(ctx, params.Email)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "register: create account failed", "err", err)
		return
	}

	s.emailer.Deliver(ctx, authshared.PurposeVerifyEmail, user.ID, authshared.VerifyEmail(s.emailer.AppBaseURL, user.Email, plain))
}

// notifyOwner tells the owner of a taken email that someone tried to register
// with it: an active account only, within its limit.
func (s *service) notifyOwner(ctx context.Context, email string) {
	owner, err := s.shared.GetUserByEmail(ctx, email)
	if errors.Is(err, sql.ErrNoRows) { // gone since the insert failed
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "register: owner lookup failed", "err", fmt.Errorf("GetUserByEmail() (%s): %w", feature, err))
		return
	}
	if !owner.IsActive {
		return
	}
	d, err := s.recipient.Take(ctx, recipientKey(owner.ID))
	if err != nil {
		slog.ErrorContext(ctx, "register: recipient limit failed", "recipient_id", owner.ID, "err", err)
		return
	}
	if !d.Allowed {
		slog.WarnContext(ctx, "register: recipient limit reached", "recipient_id", owner.ID)
		return
	}
	s.emailer.Deliver(ctx, authshared.EmailAccountExists, owner.ID, authshared.AccountExistsEmail(s.emailer.AppBaseURL, owner.Email))
}
