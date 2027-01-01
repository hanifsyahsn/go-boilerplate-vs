package register

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/register/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/requestid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// stubLimiter answers Take with a fixed decision / error and records keys.
type stubLimiter struct {
	allowed bool
	err     error
	keys    []string
}

func (l *stubLimiter) Take(_ context.Context, key string) (ratelimit.Decision, error) {
	l.keys = append(l.keys, key)
	return ratelimit.Decision{Allowed: l.allowed}, l.err
}
func (*stubLimiter) Reset(context.Context, string) error  { return nil }
func (*stubLimiter) Return(context.Context, string) error { return nil }

func TestService_Register_U(t *testing.T) {
	now := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	taken := &pgconn.PgError{Code: "23505"}
	owner := authsharedsqlc.GetUserByEmailRow{ID: 7, Email: "Jane@example.com", IsActive: true}

	testCases := []struct {
		name      string
		hashErr   error
		limiter   *stubLimiter
		stub      func(q *MockQuerier, sq *authsharedsqlc.MockQuerier)
		wantSent  string   // subject of the one email sent; "" = none
		wantTo    string   // its recipient
		wantKeys  []string // limiter keys taken
		wantLog   string   // a log record with this message
		wantLevel string
		// wantRecipient is the record's recipient_id (the account told), 0 = none.
		wantRecipient float64
	}{
		{
			name:    "a new email: trimmed name / email, hashed password, a 24 h verification token in the same transaction, then the link emailed",
			limiter: &stubLimiter{allowed: true},
			stub: func(q *MockQuerier, _ *authsharedsqlc.MockQuerier) {
				gomock.InOrder(
					q.EXPECT().CreateUser(gomock.Any(), sqlc.CreateUserParams{Name: "Jane", Email: "jane@example.com", PasswordHash: "hashed"}).
						Return(sqlc.CreateUserRow{ID: 1, Name: "Jane", Email: "jane@example.com", Role: "user", IsActive: true}, nil),
					q.EXPECT().SpendUnusedAuthTokens(gomock.Any(), authsharedsqlc.SpendUnusedAuthTokensParams{UserID: 1, Purpose: authshared.PurposeVerifyEmail}).Return(nil),
					q.EXPECT().InsertAuthToken(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, p authsharedsqlc.InsertAuthTokenParams) error {
						require.Equal(t, authshared.PurposeVerifyEmail, p.Purpose)
						require.Equal(t, now.Add(24*time.Hour), p.ExpiresAt)
						return nil
					}),
				)
			},
			wantSent: "Verify your email",
			wantTo:   "jane@example.com",
		},
		{
			name:    "a taken email of an active account: no account made, its owner gets one \"account already exists\" email at the stored address, counted per account",
			limiter: &stubLimiter{allowed: true},
			stub: func(q *MockQuerier, sq *authsharedsqlc.MockQuerier) {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{}, taken)
				sq.EXPECT().GetUserByEmail(gomock.Any(), "jane@example.com").Return(owner, nil)
			},
			wantSent: "You already have an account",
			wantTo:   "Jane@example.com",
			wantKeys: []string{"register:7"},
		},
		{
			name:    "a taken email of an inactive account: nothing sent, nothing counted",
			limiter: &stubLimiter{allowed: true},
			stub: func(q *MockQuerier, sq *authsharedsqlc.MockQuerier) {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{}, taken)
				sq.EXPECT().GetUserByEmail(gomock.Any(), gomock.Any()).Return(authsharedsqlc.GetUserByEmailRow{ID: 7, Email: "jane@example.com"}, nil)
			},
		},
		{
			name:    "a taken email whose account is gone by the lookup: nothing sent",
			limiter: &stubLimiter{allowed: true},
			stub: func(q *MockQuerier, sq *authsharedsqlc.MockQuerier) {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{}, taken)
				sq.EXPECT().GetUserByEmail(gomock.Any(), gomock.Any()).Return(authsharedsqlc.GetUserByEmailRow{}, sql.ErrNoRows)
			},
		},
		{
			name:    "the account's limit reached: nothing sent, a warning with its id, never the address",
			limiter: &stubLimiter{allowed: false},
			stub: func(q *MockQuerier, sq *authsharedsqlc.MockQuerier) {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{}, taken)
				sq.EXPECT().GetUserByEmail(gomock.Any(), gomock.Any()).Return(owner, nil)
			},
			wantKeys:      []string{"register:7"},
			wantLog:       "register: recipient limit reached",
			wantLevel:     "WARN",
			wantRecipient: 7,
		},
		{
			name:    "a limiter error: nothing sent (never an uncounted email), logged",
			limiter: &stubLimiter{err: errors.New("store down")},
			stub: func(q *MockQuerier, sq *authsharedsqlc.MockQuerier) {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{}, taken)
				sq.EXPECT().GetUserByEmail(gomock.Any(), gomock.Any()).Return(owner, nil)
			},
			wantKeys:      []string{"register:7"},
			wantLog:       "register: recipient limit failed",
			wantLevel:     "ERROR",
			wantRecipient: 7,
		},
		{
			name:    "an owner lookup error: nothing sent, logged without the address",
			limiter: &stubLimiter{allowed: true},
			stub: func(q *MockQuerier, sq *authsharedsqlc.MockQuerier) {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{}, taken)
				sq.EXPECT().GetUserByEmail(gomock.Any(), gomock.Any()).Return(authsharedsqlc.GetUserByEmailRow{}, sql.ErrConnDone)
			},
			wantLog:   "register: owner lookup failed",
			wantLevel: "ERROR",
		},
		{
			name:    "an insert error: no account, no email, logged (the caller already had its 202)",
			limiter: &stubLimiter{allowed: true},
			stub: func(q *MockQuerier, _ *authsharedsqlc.MockQuerier) {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{}, sql.ErrConnDone)
			},
			wantLog:   "register: create account failed",
			wantLevel: "ERROR",
		},
		{
			name:    "a token error: no email (the account rolls back with it), logged",
			limiter: &stubLimiter{allowed: true},
			stub: func(q *MockQuerier, _ *authsharedsqlc.MockQuerier) {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{ID: 1, Email: "jane@example.com"}, nil)
				q.EXPECT().SpendUnusedAuthTokens(gomock.Any(), gomock.Any()).Return(sql.ErrConnDone)
			},
			wantLog:   "register: create account failed",
			wantLevel: "ERROR",
		},
		{
			name:      "a hash error: nothing written or sent, logged",
			hashErr:   errors.New("bcrypt"),
			limiter:   &stubLimiter{allowed: true},
			stub:      func(*MockQuerier, *authsharedsqlc.MockQuerier) {},
			wantLog:   "register: hash password failed",
			wantLevel: "ERROR",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			l, err := logging.New(&buf, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			sq := authsharedsqlc.NewMockQuerier(ctrl)
			tc.stub(q, sq)
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error { return fn(q) }).AnyTimes()
			fake := &mailer.Fake{}

			svc := NewService(store, sq, tc.limiter, authshared.Emailer{Mailer: fake, AppBaseURL: "https://app.example.com", Jobs: workpool.Inline(), Codes: workpool.Inline()}).(*service)
			svc.hash = func(p string) (string, error) {
				require.Equal(t, "Passw0rd!", p, "the password as sent")
				return "hashed", tc.hashErr
			}
			svc.now = func() time.Time { return now }

			err = svc.Register(context.Background(), Request{Name: " Jane ", Email: " jane@example.com ", Password: "Passw0rd!"})
			require.NoError(t, err, "every outcome past the checks is the same answer")

			sent := fake.Sent()
			if tc.wantSent == "" {
				require.Empty(t, sent, "nothing sent")
			} else {
				require.Len(t, sent, 1)
				require.Equal(t, tc.wantSent, sent[0].Subject)
				require.Equal(t, tc.wantTo, sent[0].To)
				require.Contains(t, sent[0].Text, "https://app.example.com")
			}
			require.Equal(t, tc.wantKeys, tc.limiter.keys)
			if tc.wantLog != "" {
				var rec map[string]any
				require.NoError(t, json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec), buf.String())
				require.Equal(t, tc.wantLog, rec["msg"])
				require.Equal(t, tc.wantLevel, rec["level"])
				if tc.wantRecipient != 0 {
					require.Equal(t, tc.wantRecipient, rec["recipient_id"])
				} else {
					require.NotContains(t, rec, "recipient_id")
				}
				require.NotContains(t, buf.String(), "example.com", "the address is never logged")
			}
		})
	}
}

func TestService_Register_Emails_U(t *testing.T) {
	testCases := []struct {
		name     string
		taken    bool
		wantText []string
		notText  []string
	}{
		{name: "the verification email carries a one-time link to the front end",
			wantText: []string{"https://app.example.com/verify-email?token="}},
		{name: "the \"account already exists\" email points to the front end to sign in or reset, and carries no token",
			taken:    true,
			wantText: []string{"https://app.example.com", "Forgot password", "If it wasn't you"},
			notText:  []string{"token="}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			sq := authsharedsqlc.NewMockQuerier(ctrl)
			if tc.taken {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{}, &pgconn.PgError{Code: "23505"})
				sq.EXPECT().GetUserByEmail(gomock.Any(), gomock.Any()).Return(authsharedsqlc.GetUserByEmailRow{ID: 7, Email: "jane@example.com", IsActive: true}, nil)
			} else {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{ID: 1, Email: "jane@example.com"}, nil)
				q.EXPECT().SpendUnusedAuthTokens(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().InsertAuthToken(gomock.Any(), gomock.Any()).Return(nil)
			}
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error { return fn(q) })
			fake := &mailer.Fake{}
			svc := NewService(store, sq, &stubLimiter{allowed: true}, authshared.Emailer{Mailer: fake, AppBaseURL: "https://app.example.com", Jobs: workpool.Inline(), Codes: workpool.Inline()}).(*service)
			svc.hash = func(string) (string, error) { return "hashed", nil }

			require.NoError(t, svc.Register(context.Background(), Request{Name: "Jane", Email: "jane@example.com", Password: "Passw0rd!"}))
			sent := fake.Sent()
			require.Len(t, sent, 1)
			for _, s := range tc.wantText {
				require.Contains(t, sent[0].Text, s)
			}
			for _, s := range tc.notText {
				require.NotContains(t, sent[0].Text, s)
			}
		})
	}
}

// TestService_Register_AnswersBeforeWork_U: Register returns before the hash,
// the insert or the lookup run, so a new and a taken email take the same time
// to answer (decision 0033). The work runs later, on a context detached from
// the request (it keeps the request id, outlives its cancellation).
func TestService_Register_AnswersBeforeWork_U(t *testing.T) {
	testCases := []struct {
		name     string
		taken    bool
		wantSent string
	}{
		{name: "a new email: nothing is touched before the answer; the account and the link come afterwards", wantSent: "Verify your email"},
		{name: "a taken email: the same: nothing touched before the answer; the owner's email afterwards", taken: true, wantSent: "You already have an account"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			sq := authsharedsqlc.NewMockQuerier(ctrl)
			store := NewMockStoreI(ctrl)
			limiter := &stubLimiter{allowed: true}
			fake := &mailer.Fake{}
			hashed := 0

			// A pool whose workers haven't started holds the work, like a busy one.
			pool := workpool.New("", 1, 10)
			mail := &ctxMailer{Fake: fake}
			emailer := authshared.Emailer{Mailer: mail, AppBaseURL: "https://app.example.com", Jobs: pool}
			svc := NewService(store, sq, limiter, emailer).(*service)
			svc.hash = func(string) (string, error) { hashed++; return "hashed", nil }

			reqCtx, cancel := context.WithCancel(requestid.With(context.Background(), "req-1"))
			require.NoError(t, svc.Register(reqCtx, Request{Name: "Jane", Email: "jane@example.com", Password: "Passw0rd!"}))
			cancel() // the request is over

			// Answered: nothing hashed, written, looked up, counted or sent (the
			// mocks have no expectations yet, so any call would fail the test).
			require.Zero(t, hashed)
			require.Empty(t, limiter.keys)
			require.Empty(t, fake.Sent())
			require.Equal(t, 1, pool.Len(), "the work was handed to the job pool")

			if tc.taken {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{}, &pgconn.PgError{Code: "23505"})
				sq.EXPECT().GetUserByEmail(gomock.Any(), gomock.Any()).Return(authsharedsqlc.GetUserByEmailRow{ID: 7, Email: "jane@example.com", IsActive: true}, nil)
			} else {
				q.EXPECT().CreateUser(gomock.Any(), gomock.Any()).Return(sqlc.CreateUserRow{ID: 1, Email: "jane@example.com"}, nil)
				q.EXPECT().SpendUnusedAuthTokens(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().InsertAuthToken(gomock.Any(), gomock.Any()).Return(nil)
			}
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error { return fn(q) })
			stopped, stop := context.WithCancel(context.Background())
			stop()
			pool.Run(stopped) // a stopped pool runs what it queued, then returns
			require.Equal(t, 1, hashed, "the password is hashed on both paths")
			require.Equal(t, "req-1", requestid.FromContext(mail.ctx), "the work's logs keep the request id")
			require.NoError(t, mail.ctx.Err(), "it outlives the request's cancellation")
			sent := fake.Sent()
			require.Len(t, sent, 1)
			require.Equal(t, tc.wantSent, sent[0].Subject)
		})
	}
}

func TestService_Register_ReservedEmail_U(t *testing.T) {
	testCases := []struct {
		name  string
		email string
	}{
		{name: "a .test email is a 422 on the email: nothing handed to the background", email: "qa@app.test"},
		{name: "any case and surrounding spaces of .test are the same 422", email: " qa@App.TEST "},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			pool := workpool.New("", 1, 10)
			svc := NewService(NewMockStoreI(ctrl), authsharedsqlc.NewMockQuerier(ctrl), &stubLimiter{allowed: true},
				authshared.Emailer{Mailer: &mailer.Fake{}, Jobs: pool})

			err := svc.Register(context.Background(), Request{Name: "QA", Email: tc.email, Password: "Passw0rd!"})
			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, apperror.CodeUnprocessableEntity, appErr.Code)
			require.Equal(t, ReservedEmailMessage, appErr.Message)
			require.Equal(t, "/data/attributes/email", appErr.Source.Pointer)
			require.Zero(t, pool.Len(), "no background work")
		})
	}
}

// ctxMailer records the ctx the send ran on, then sends through the Fake.
type ctxMailer struct {
	*mailer.Fake
	ctx context.Context
}

func (m *ctxMailer) Send(ctx context.Context, msg mailer.Message) error {
	m.ctx = ctx
	return m.Fake.Send(ctx, msg)
}

// TestService_Register_QueueFull_U: with the job pool's queue full, register
// is a 503 with Retry-After before any work (decision 0047): nothing hashed,
// written, looked up or counted — the same answer for a new and a taken
// email, since neither is looked at.
func TestService_Register_QueueFull_U(t *testing.T) {
	testCases := []struct {
		name  string
		email string
	}{
		{name: "a new email: 503, nothing done", email: "new@example.com"},
		{name: "a taken email: the same 503, nothing done", email: "jane@example.com"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t) // no expectations: any query fails the test
			limiter := &stubLimiter{allowed: true}
			fake := &mailer.Fake{}
			svc := NewService(NewMockStoreI(ctrl), authsharedsqlc.NewMockQuerier(ctrl), limiter,
				authshared.Emailer{Mailer: fake, Jobs: workpool.Busy()}).(*service)
			hashed := 0
			svc.hash = func(string) (string, error) { hashed++; return "hashed", nil }

			err := svc.Register(context.Background(), Request{Name: "Jane", Email: tc.email, Password: "Passw0rd!"})
			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, workpool.CodeBusy, appErr.Code)
			require.Equal(t, workpool.RetryAfter, appErr.RetryAfter)
			require.Zero(t, hashed)
			require.Empty(t, limiter.keys)
			require.Empty(t, fake.Sent())
		})
	}
}
