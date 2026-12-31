package loginotpresend

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpresend/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// stubLimiter records what the service asks of the send budget.
type stubLimiter struct {
	takeErr, giveBackErr error
	refuse               bool
	calls                []string
	giveBackCtxErrs      []error
}

func (l *stubLimiter) Take(_ context.Context, key string) (ratelimit.Decision, error) {
	l.calls = append(l.calls, "Take "+key)
	if l.refuse {
		return ratelimit.Decision{RetryAfter: time.Minute}, nil
	}
	return ratelimit.Decision{Allowed: l.takeErr == nil}, l.takeErr
}

func (l *stubLimiter) Reset(ctx context.Context, key string) error {
	l.calls = append(l.calls, "Reset "+key)
	l.giveBackCtxErrs = append(l.giveBackCtxErrs, ctx.Err())
	return l.giveBackErr
}

func (l *stubLimiter) Return(ctx context.Context, key string) error {
	l.calls = append(l.calls, "Return "+key)
	l.giveBackCtxErrs = append(l.giveBackCtxErrs, ctx.Err())
	return l.giveBackErr
}

// alertRecorder keeps the ops alerts it is given.
type alertRecorder struct {
	mu  sync.Mutex
	got []notifier.Alert
}

func (r *alertRecorder) Notify(_ context.Context, a notifier.Alert) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, a)
}

// TestService_Resend_FailedSendAlerts_U pins that resend sends its code
// through the alerting path, like login: a failed login-code email is an ops
// alert. The resend itself still answers (the send runs after the commit).
func TestService_Resend_FailedSendAlerts_U(t *testing.T) {
	testCases := []struct {
		name       string
		mailErr    error
		wantAlerts []string
	}{
		{name: "a failed code email raises the LOGIN_CODE alert", mailErr: errors.New("smtp down"),
			wantAlerts: []string{"send email failed: LOGIN_CODE"}},
		{name: "a sent code email raises nothing"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
			defer slog.SetDefault(prev)
			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(authsharedsqlc.LockLoginChallengeRow{ID: uuid.New(), UserID: 7,
				LastSentAt: time.Now().Add(-2 * time.Minute), ExpiresAt: time.Now().Add(time.Minute)}, nil)
			q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(sqlc.GetUserForResendRow{ID: 7, Email: "jane@example.com", IsActive: true}, nil)
			q.EXPECT().ResendLoginChallenge(gomock.Any(), gomock.Any()).Return(nil)
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, fn func(Querier) error) error { return fn(q) })
			alerts := &alertRecorder{}
			emailer := authshared.Emailer{Mailer: &mailer.Fake{Err: tc.mailErr}, Alerts: alerts,
				Jobs: workpool.Inline(), Codes: workpool.Inline()}

			_, err := NewService(store, emailer, &stubLimiter{}, testaccount.Accounts{}).Resend(context.Background(), Request{ChallengeToken: "tok"})
			require.NoError(t, err)
			var titles []string
			for _, a := range alerts.got {
				titles = append(titles, a.Title)
			}
			require.Equal(t, tc.wantAlerts, titles)
		})
	}
}

func TestService_Resend_U(t *testing.T) {
	const token = "the-challenge-token"
	now := time.Now()
	id := uuid.New()
	live := authsharedsqlc.LockLoginChallengeRow{ID: id, UserID: 7, ResendCount: 1, LastSentAt: now.Add(-2 * time.Minute),
		ExpiresAt: now.Add(3 * time.Minute)}
	worn := live
	worn.ResendCount = 3
	soon := live
	soon.LastSentAt = now.Add(-20 * time.Second)
	ended := live
	ended.EndedAt = sql.NullTime{Time: now, Valid: true}
	expired := live
	expired.ExpiresAt = now.Add(-time.Second)
	user := sqlc.GetUserForResendRow{ID: 7, Email: "jane@example.com", IsActive: true}
	qa := sqlc.GetUserForResendRow{ID: 7, Email: "QA@app.test", IsActive: true}
	accounts, err := testaccount.Parse([]string{"qa@app.test:482913"})
	require.NoError(t, err)
	codeEmail := mailer.Message{To: "jane@example.com", Subject: "Your sign-in code",
		Text: "Your sign-in code is 111111. It works for 5 minutes.\n\nIf you didn't just try to sign in, someone knows your password: change it now."}
	resent := authshared.LoginChallengeResource{ID: id.String(), ChallengeToken: token, EmailMasked: "j***@example.com",
		ExpiresAt: now.Add(5 * time.Minute), ResendAvailableAt: now.Add(time.Minute), ResendsLeft: 1}

	testCases := []struct {
		name       string
		send       *stubLimiter
		commitErr  error
		stub       func(q *MockQuerier)
		want       authshared.LoginChallengeResource
		wantMails  []mailer.Message
		wantCode   apperror.Code
		wantMsg    string
		wantPtr    string
		wantRetry  time.Duration // > 0: exactly this wait
		wantLimits []string
		codes      func() *workpool.Pool // the login-code pool; nil = inline
		placeFree  bool                  // after it, the one place of a 1-place pool is free again
	}{
		{
			name: "a live challenge past the wait: a new code (the old one dies), the expiry and the wait start over, one resend fewer; the code is emailed and the send counted",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				gomock.InOrder(
					q.EXPECT().LockLoginChallenge(gomock.Any(), onetimetoken.Hash(token)).Return(live, nil),
					q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(user, nil),
					q.EXPECT().ResendLoginChallenge(gomock.Any(), sqlc.ResendLoginChallengeParams{ID: id,
						CodeHash: authshared.LoginCodeHash(token, "111111"), SentAt: now, ExpiresAt: now.Add(5 * time.Minute)}).Return(nil),
				)
			},
			want: resent, wantMails: []mailer.Message{codeEmail}, wantLimits: []string{"Take otpsend:7"},
		},
		{
			name: "a test account: its fixed code again, no email, the send still counted",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(qa, nil)
				q.EXPECT().ResendLoginChallenge(gomock.Any(), gomock.Any()).DoAndReturn(
					func(_ context.Context, arg sqlc.ResendLoginChallengeParams) error {
						require.True(t, authshared.LoginCodeMatches(arg.CodeHash, token, "482913"))
						return nil
					})
			},
			want: authshared.LoginChallengeResource{ID: id.String(), ChallengeToken: token, EmailMasked: "Q***@app.test",
				ExpiresAt: now.Add(5 * time.Minute), ResendAvailableAt: now.Add(time.Minute), ResendsLeft: 1},
			wantLimits: []string{"Take otpsend:7"},
		},
		{
			name: "an unknown token: 422 invalid_challenge, nothing sent or counted",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(authsharedsqlc.LockLoginChallengeRow{}, sql.ErrNoRows)
			},
			wantCode: authshared.CodeInvalidChallenge, wantMsg: authshared.InvalidChallengeMessage, wantPtr: "/data/attributes/challenge_token",
		},
		{
			name: "an ended challenge: 422 invalid_challenge",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(ended, nil)
			},
			wantCode: authshared.CodeInvalidChallenge, wantPtr: "/data/attributes/challenge_token",
		},
		{
			name: "an expired challenge: 422 invalid_challenge",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(expired, nil)
			},
			wantCode: authshared.CodeInvalidChallenge,
		},
		{
			name: "3 resends used: 422 resend_limit_reached on the token, nothing sent or counted",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(worn, nil)
			},
			wantCode: CodeResendLimit, wantMsg: ResendLimitMessage, wantPtr: "/data/attributes/challenge_token",
		},
		{
			name: "inside the 60 s wait: 429 with exactly the time left, nothing sent or counted",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(soon, nil)
			},
			wantCode: apperror.CodeTooManyRequests, wantMsg: CooldownMessage, wantRetry: 40 * time.Second,
		},
		{
			name: "a deactivated account: 401 account_inactive, nothing sent or counted",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(sqlc.GetUserForResendRow{ID: 7, IsActive: false}, nil)
			},
			wantCode: middleware.CodeAccountInactive, wantMsg: middleware.AccountInactiveMessage,
		},
		{
			name: "the user's send budget (shared with login) is used up: 429 with the wait, nothing written",
			send: &stubLimiter{refuse: true},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(user, nil)
			},
			wantCode: apperror.CodeTooManyRequests, wantMsg: authshared.TooManyCodesSentMessage, wantRetry: time.Minute,
			wantLimits: []string{"Take otpsend:7"},
		},
		{
			name: "a limiter error: 500",
			send: &stubLimiter{takeErr: errors.New("redis down")},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(user, nil)
			},
			wantCode: apperror.CodeInternal, wantLimits: []string{"Take otpsend:7"},
		},
		{
			name: "a lock error: 500",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(authsharedsqlc.LockLoginChallengeRow{}, sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "a user read error: 500",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(sqlc.GetUserForResendRow{}, sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "a failed update: 500, no email, the send is given back",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(user, nil)
				q.EXPECT().ResendLoginChallenge(gomock.Any(), gomock.Any()).Return(sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal, wantLimits: []string{"Take otpsend:7", "Return otpsend:7"},
		},
		{
			name: "a failed commit: 500, no email, the send is given back (a failed give-back is only logged)",
			send: &stubLimiter{giveBackErr: errors.New("redis down")}, commitErr: errors.New("commit failed"),
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(user, nil)
				q.EXPECT().ResendLoginChallenge(gomock.Any(), gomock.Any()).Return(nil)
			},
			wantCode: apperror.CodeInternal, wantLimits: []string{"Take otpsend:7", "Return otpsend:7"},
			codes: func() *workpool.Pool { return workpool.New("", 1, 1) }, placeFree: true,
		},
		{
			name: "the login-code queue is full: 503 with Retry-After, the code is not changed, the send is given back, no email",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(user, nil)
			},
			wantCode: workpool.CodeBusy, wantMsg: workpool.BusyMessage, wantRetry: workpool.RetryAfter,
			wantLimits: []string{"Take otpsend:7", "Return otpsend:7"}, codes: workpool.Busy,
		},
		{
			name: "a test account resends with the login-code queue full: it sends nothing, so needs no place",
			send: &stubLimiter{},
			stub: func(q *MockQuerier) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForResend(gomock.Any(), int64(7)).Return(qa, nil)
				q.EXPECT().ResendLoginChallenge(gomock.Any(), gomock.Any()).Return(nil)
			},
			want: authshared.LoginChallengeResource{ID: id.String(), ChallengeToken: token, EmailMasked: "Q***@app.test",
				ExpiresAt: now.Add(5 * time.Minute), ResendAvailableAt: now.Add(time.Minute), ResendsLeft: 1},
			wantLimits: []string{"Take otpsend:7"}, codes: workpool.Busy,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			l, err := logging.New(&logs, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			// The client hangs up once the transaction ran: every give-back
			// after it must not depend on the request ctx.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			tc.stub(q)
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, fn func(Querier) error) error {
					defer cancel()
					if err := fn(q); err != nil {
						return err
					}
					return tc.commitErr
				})
			mail := &mailer.Fake{}
			emailer := authshared.Emailer{Mailer: mail, Jobs: workpool.Inline(), Codes: workpool.Inline()}
			if tc.codes != nil {
				emailer.Codes = tc.codes()
			}

			svc := NewService(store, emailer, tc.send, accounts)
			svc.(*service).newCode = func() string { return "111111" }
			svc.(*service).now = func() time.Time { return now }

			got, err := svc.Resend(ctx, Request{ChallengeToken: token})
			require.Error(t, ctx.Err(), "precondition: the request ctx was cancelled before any give-back")
			require.Equal(t, tc.wantLimits, tc.send.calls)
			require.Equal(t, tc.wantMails, mail.Sent())
			for _, e := range tc.send.giveBackCtxErrs {
				require.NoError(t, e, "a give-back runs on a ctx the client can't cancel")
			}
			if tc.send.giveBackErr != nil {
				require.Contains(t, logs.String(), `"msg":"login otp: give back send count failed"`)
			} else {
				require.NotContains(t, logs.String(), "give back")
			}
			if tc.wantCode.IsZero() {
				require.NoError(t, err)
				require.Equal(t, tc.want, got)
				return
			}
			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, tc.wantCode, appErr.Code)
			if tc.wantMsg != "" {
				require.Equal(t, tc.wantMsg, appErr.Message)
			}
			if tc.wantPtr != "" {
				require.Equal(t, tc.wantPtr, appErr.Source.Pointer)
			}
			if tc.wantRetry > 0 {
				require.Equal(t, tc.wantRetry, appErr.RetryAfter)
			}
			if tc.placeFree {
				_, err := emailer.Codes.Reserve("test")
				require.NoError(t, err, "the code's place was given back")
			}
		})
	}
}
