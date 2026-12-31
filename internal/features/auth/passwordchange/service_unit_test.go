package passwordchange

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordchange/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// brokenLimiter is a failure limiter whose store is down (Take) or whose
// give-back fails (Reset).
type brokenLimiter struct{ takeErr, resetErr error }

func (l brokenLimiter) Take(context.Context, string) (ratelimit.Decision, error) {
	return ratelimit.Decision{Allowed: true}, l.takeErr
}
func (l brokenLimiter) Reset(context.Context, string) error { return l.resetErr }
func (brokenLimiter) Return(context.Context, string) error  { return nil }

func TestService_Change_U(t *testing.T) {
	current := uuid.New()
	right := Request{CurrentPassword: "Passw0rd!", Password: "N3w-Passw0rd"}
	wrong := Request{CurrentPassword: "nope", Password: "N3w-Passw0rd"}

	testCases := []struct {
		name        string
		limiter     ratelimit.Limiter
		req         Request
		stub        func(q *sqlc.MockQuerier, tq *MockQuerier)
		hashErr     error
		wantCode    apperror.Code
		wantMsg     string
		wantPointer string
		wantNotice  bool
		// commitErr fails the commit after fn returned nil; wantRevoked is the sessions counted as ended.
		commitErr   error
		wantRevoked int64
	}{
		{
			name: "the right current password: the pending login challenges ended before the new password is set, the other session rows locked, then every other session ended, the caller's kept, a notice sent",
			req:  right,
			stub: func(q *sqlc.MockQuerier, tq *MockQuerier) {
				q.EXPECT().GetUserPassword(gomock.Any(), int64(7)).Return("hash-of:Passw0rd!", nil)
				gomock.InOrder(
					tq.EXPECT().EndUserLoginChallenges(gomock.Any(), authsharedsqlc.EndUserLoginChallengesParams{
						UserID: 7, Reason: authshared.ChallengeEndPasswordChanged,
					}).Return(nil),
					tq.EXPECT().SetPassword(gomock.Any(), sqlc.SetPasswordParams{ID: 7, PasswordHash: "hash-of:N3w-Passw0rd"}).
						Return("jane@example.com", nil),
					tq.EXPECT().LockUserSessions(gomock.Any(), authsharedsqlc.LockUserSessionsParams{
						UserID: 7, KeepFamilyID: uuid.NullUUID{UUID: current, Valid: true},
					}).Return(nil),
					tq.EXPECT().RevokeUserSessions(gomock.Any(), authsharedsqlc.RevokeUserSessionsParams{
						UserID: 7, Reason: authshared.RevokeReasonPasswordChanged, KeepFamilyID: uuid.NullUUID{UUID: current, Valid: true},
					}).Return(int64(2), nil),
				)
			},
			wantNotice: true, wantRevoked: 2,
		},
		{
			name: "a change whose commit fails counts no session as ended (metrics) and sends no notice", req: right,
			stub: func(q *sqlc.MockQuerier, tq *MockQuerier) {
				q.EXPECT().GetUserPassword(gomock.Any(), int64(7)).Return("hash-of:Passw0rd!", nil)
				tq.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(nil)
				tq.EXPECT().SetPassword(gomock.Any(), gomock.Any()).Return("jane@example.com", nil)
				tq.EXPECT().LockUserSessions(gomock.Any(), gomock.Any()).Return(nil)
				tq.EXPECT().RevokeUserSessions(gomock.Any(), gomock.Any()).Return(int64(2), nil)
			},
			commitErr: errors.New("commit failed"),
		},
		{
			name: "a wrong current password: 422 wrong_password on current_password, nothing changed",
			req:  wrong,
			stub: func(q *sqlc.MockQuerier, _ *MockQuerier) {
				q.EXPECT().GetUserPassword(gomock.Any(), int64(7)).Return("hash-of:Passw0rd!", nil)
			},
			wantCode: CodeWrongPassword, wantMsg: "The current password is incorrect.", wantPointer: "/data/attributes/current_password",
		},
		{
			name: "a failed refill of the failure count is only logged", req: right, limiter: brokenLimiter{resetErr: errors.New("down")},
			stub: func(q *sqlc.MockQuerier, tq *MockQuerier) {
				q.EXPECT().GetUserPassword(gomock.Any(), gomock.Any()).Return("hash-of:Passw0rd!", nil)
				tq.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(nil)
				tq.EXPECT().SetPassword(gomock.Any(), gomock.Any()).Return("jane@example.com", nil)
				tq.EXPECT().LockUserSessions(gomock.Any(), gomock.Any()).Return(nil)
				tq.EXPECT().RevokeUserSessions(gomock.Any(), gomock.Any()).Return(int64(0), nil)
			},
			wantNotice: true,
		},
		{
			name: "a limiter error is a 500 before the password is read", req: right, limiter: brokenLimiter{takeErr: errors.New("down")},
			stub: func(*sqlc.MockQuerier, *MockQuerier) {}, wantCode: apperror.CodeInternal,
		},
		{
			name: "a read error is a 500", req: right,
			stub: func(q *sqlc.MockQuerier, _ *MockQuerier) {
				q.EXPECT().GetUserPassword(gomock.Any(), gomock.Any()).Return("", sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "a hashing error is a 500 and nothing is written", req: right, hashErr: errors.New("bcrypt"),
			stub: func(q *sqlc.MockQuerier, _ *MockQuerier) {
				q.EXPECT().GetUserPassword(gomock.Any(), gomock.Any()).Return("hash-of:Passw0rd!", nil)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "an error ending the login challenges is a 500 and the new password is not written", req: right,
			stub: func(q *sqlc.MockQuerier, tq *MockQuerier) {
				q.EXPECT().GetUserPassword(gomock.Any(), gomock.Any()).Return("hash-of:Passw0rd!", nil)
				tq.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "a write error is a 500", req: right,
			stub: func(q *sqlc.MockQuerier, tq *MockQuerier) {
				q.EXPECT().GetUserPassword(gomock.Any(), gomock.Any()).Return("hash-of:Passw0rd!", nil)
				tq.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(nil)
				tq.EXPECT().SetPassword(gomock.Any(), gomock.Any()).Return("", sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "a session revoke error is a 500 (the new password rolls back with it)", req: right,
			stub: func(q *sqlc.MockQuerier, tq *MockQuerier) {
				q.EXPECT().GetUserPassword(gomock.Any(), gomock.Any()).Return("hash-of:Passw0rd!", nil)
				tq.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(nil)
				tq.EXPECT().SetPassword(gomock.Any(), gomock.Any()).Return("jane@example.com", nil)
				tq.EXPECT().LockUserSessions(gomock.Any(), gomock.Any()).Return(nil)
				tq.EXPECT().RevokeUserSessions(gomock.Any(), gomock.Any()).Return(int64(0), sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			tq := NewMockQuerier(ctrl)
			tc.stub(q, tq)
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error {
					if err := fn(tq); err != nil {
						return err
					}
					return tc.commitErr
				}).AnyTimes()
			limiter := tc.limiter
			if limiter == nil {
				limiter = ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: 15 * time.Minute})
			}
			fake := &mailer.Fake{}
			svc := NewService(q, store, limiter, authshared.Emailer{Mailer: fake, Jobs: workpool.Inline(), Codes: workpool.Inline()})
			svc.(*service).check = func(hash, plain string) bool { return hash == "hash-of:"+plain }
			svc.(*service).hash = func(plain string) (string, error) { return "hash-of:" + plain, tc.hashErr }

			revoked := metrics.AuthSessionsRevoked.WithLabelValues(authshared.RevokeReasonPasswordChanged)
			before := testutil.ToFloat64(revoked)
			err := svc.Change(context.Background(), 7, current, tc.req)
			require.InDelta(t, before+float64(tc.wantRevoked), testutil.ToFloat64(revoked), 0, "auth_sessions_revoked_total{password_changed}")
			if tc.commitErr != nil {
				require.ErrorIs(t, err, tc.commitErr)
				require.Empty(t, fake.Sent())
				return
			}
			if !tc.wantCode.IsZero() {
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, tc.wantCode, appErr.Code)
				if tc.wantMsg != "" {
					require.Equal(t, tc.wantMsg, appErr.Message)
					require.Equal(t, tc.wantPointer, appErr.Source.Pointer)
				}
				require.Empty(t, fake.Sent())
				return
			}
			require.NoError(t, err)
			require.Equal(t, []mailer.Message{authshared.PasswordChangedEmail("jane@example.com")}, fake.Sent())
		})
	}
}

// TestService_Change_FailureLimit_U: wrong current passwords are capped per
// user; past the cap even the right one is a 429 until a token comes back;
// the right one refills the count.
func TestService_Change_FailureLimit_U(t *testing.T) {
	right := Request{CurrentPassword: "Passw0rd!", Password: "N3w-Passw0rd"}
	wrong := Request{CurrentPassword: "nope", Password: "N3w-Passw0rd"}

	testCases := []struct {
		name string
		// attempts run in order; want is each one's code (zero = success).
		attempts []Request
		want     []apperror.Code
	}{
		{name: "the 6th attempt in 15 min after 5 wrong ones is a 429 with the wait until the next try, even with the right password",
			attempts: []Request{wrong, wrong, wrong, wrong, wrong, right},
			want: []apperror.Code{CodeWrongPassword, CodeWrongPassword, CodeWrongPassword, CodeWrongPassword, CodeWrongPassword,
				apperror.CodeTooManyRequests}},
		{name: "the right password refills the count",
			attempts: []Request{wrong, wrong, wrong, wrong, right, wrong, wrong, wrong, wrong, wrong},
			want: []apperror.Code{CodeWrongPassword, CodeWrongPassword, CodeWrongPassword, CodeWrongPassword, {},
				CodeWrongPassword, CodeWrongPassword, CodeWrongPassword, CodeWrongPassword, CodeWrongPassword}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			q.EXPECT().GetUserPassword(gomock.Any(), gomock.Any()).Return("hash-of:Passw0rd!", nil).AnyTimes()
			tq := NewMockQuerier(ctrl)
			tq.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			tq.EXPECT().SetPassword(gomock.Any(), gomock.Any()).Return("jane@example.com", nil).AnyTimes()
			tq.EXPECT().LockUserSessions(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
			tq.EXPECT().RevokeUserSessions(gomock.Any(), gomock.Any()).Return(int64(0), nil).AnyTimes()
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error { return fn(tq) }).AnyTimes()
			svc := NewService(q, store, ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: 15 * time.Minute}),
				authshared.Emailer{Mailer: &mailer.Fake{}, Jobs: workpool.Inline(), Codes: workpool.Inline()})
			svc.(*service).check = func(hash, plain string) bool { return hash == "hash-of:"+plain }
			svc.(*service).hash = func(plain string) (string, error) { return "hash-of:" + plain, nil }

			for i, req := range tc.attempts {
				err := svc.Change(context.Background(), 7, uuid.New(), req)
				if tc.want[i].IsZero() {
					require.NoError(t, err, "attempt %d", i+1)
					continue
				}
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr, "attempt %d", i+1)
				require.Equal(t, tc.want[i], appErr.Code, "attempt %d", i+1)
				if tc.want[i] == apperror.CodeTooManyRequests {
					// 5 per 15 min = one token back every 3 min: the 429 says when.
					require.Positive(t, appErr.RetryAfter, "attempt %d: the 429 carries the wait (Retry-After)", i+1)
					require.LessOrEqual(t, appErr.RetryAfter, 3*time.Minute, "attempt %d", i+1)
				} else {
					require.Zero(t, appErr.RetryAfter, "attempt %d: only a 429 carries a wait", i+1)
				}
			}
		})
	}
}

// TestService_Change_ParallelGuesses_U: wrong guesses sent at once can't get
// past the burst — each takes its token before the password is compared.
func TestService_Change_ParallelGuesses_U(t *testing.T) {
	testCases := []struct {
		name         string
		guesses      int
		wantCompared int
	}{
		{name: "20 parallel guesses with a burst of 5: 5 compared, 15 refused", guesses: 20, wantCompared: 5},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			q.EXPECT().GetUserPassword(gomock.Any(), gomock.Any()).Return("hash-of:Passw0rd!", nil).AnyTimes()
			svc := NewService(q, NewMockStoreI(ctrl), ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: 15 * time.Minute}),
				authshared.Emailer{Mailer: &mailer.Fake{}, Jobs: workpool.Inline(), Codes: workpool.Inline()})
			var mu sync.Mutex
			compared := 0
			svc.(*service).check = func(string, string) bool {
				mu.Lock()
				compared++
				mu.Unlock()
				time.Sleep(10 * time.Millisecond) // a slow compare, like bcrypt
				return false
			}

			var wg sync.WaitGroup
			refused := make(chan struct{}, tc.guesses)
			for range tc.guesses {
				wg.Add(1)
				go func() {
					defer wg.Done()
					err := svc.Change(context.Background(), 7, uuid.New(), Request{CurrentPassword: "guess", Password: "N3w-Passw0rd"})
					var appErr *apperror.AppError
					if errors.As(err, &appErr) && appErr.Code == apperror.CodeTooManyRequests {
						refused <- struct{}{}
					}
				}()
			}
			wg.Wait()
			close(refused)

			require.Equal(t, tc.wantCompared, compared)
			require.Len(t, refused, tc.guesses-tc.wantCompared)
		})
	}
}

// ctxLimiter records ctx.Err() as each Reset saw it.
type ctxLimiter struct{ resetCtxErrs []error }

func (l *ctxLimiter) Take(context.Context, string) (ratelimit.Decision, error) {
	return ratelimit.Decision{Allowed: true}, nil
}
func (l *ctxLimiter) Reset(ctx context.Context, _ string) error {
	l.resetCtxErrs = append(l.resetCtxErrs, ctx.Err())
	return nil
}
func (*ctxLimiter) Return(context.Context, string) error { return nil }

func TestService_Change_ResetOutlivesRequest_U(t *testing.T) {
	testCases := []struct {
		name string
	}{
		{name: "the right current password resets the failure count even after the client went away"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			q.EXPECT().GetUserPassword(gomock.Any(), gomock.Any()).Return("hash-of:Passw0rd!", nil)
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).Return(context.Canceled).AnyTimes()
			limiter := &ctxLimiter{}
			svc := NewService(q, store, limiter,
				authshared.Emailer{Mailer: &mailer.Fake{}, Jobs: workpool.Inline(), Codes: workpool.Inline()})
			svc.(*service).check = func(hash, plain string) bool { return hash == "hash-of:"+plain }
			svc.(*service).hash = func(plain string) (string, error) { return "hash-of:" + plain, nil }

			ctx, cancel := context.WithCancel(context.Background())
			cancel() // the client hung up
			_ = svc.Change(ctx, 7, uuid.New(), Request{CurrentPassword: "Passw0rd!", Password: "N3w-Passw0rd"})

			require.Len(t, limiter.resetCtxErrs, 1)
			require.NoError(t, limiter.resetCtxErrs[0], "the reset ran on the cancelled request ctx")
		})
	}
}

// countingLimiter counts the Takes asked of it and refuses when told to.
type countingLimiter struct {
	refuse bool
	takes  int
}

func (l *countingLimiter) Take(context.Context, string) (ratelimit.Decision, error) {
	l.takes++
	return ratelimit.Decision{Allowed: !l.refuse, RetryAfter: time.Minute}, nil
}
func (*countingLimiter) Reset(context.Context, string) error  { return nil }
func (*countingLimiter) Return(context.Context, string) error { return nil }

// TestService_Change_QueueFull_U pins decision 0047 for the change: the
// notice's place is reserved first, so a full queue is a 503 with no attempt
// counted and nothing changed, and an error later gives the place back.
func TestService_Change_QueueFull_U(t *testing.T) {
	testCases := []struct {
		name      string
		jobs      func() *workpool.Pool
		limiter   *countingLimiter
		wantCode  apperror.Code
		wantTakes int
		placeFree bool
	}{
		{name: "the queue is full: 503 with Retry-After, no attempt counted, nothing read or written", jobs: workpool.Busy,
			limiter: &countingLimiter{}, wantCode: workpool.CodeBusy},
		{name: "refused by the failure limit after the place was taken: 429, and the place is free again",
			jobs: func() *workpool.Pool { return workpool.New("", 1, 1) }, limiter: &countingLimiter{refuse: true},
			wantCode: apperror.CodeTooManyRequests, wantTakes: 1, placeFree: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t) // no expectations: any query fails the test
			fake := &mailer.Fake{}
			jobs := tc.jobs()
			svc := NewService(sqlc.NewMockQuerier(ctrl), NewMockStoreI(ctrl), tc.limiter, authshared.Emailer{Mailer: fake, Jobs: jobs})

			err := svc.Change(context.Background(), 7, uuid.New(), Request{CurrentPassword: "Passw0rd!", Password: "N3wPassw0rd!"})
			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, tc.wantCode, appErr.Code)
			require.Equal(t, tc.wantTakes, tc.limiter.takes)
			require.Empty(t, fake.Sent())
			if tc.wantCode == workpool.CodeBusy {
				require.Equal(t, workpool.RetryAfter, appErr.RetryAfter)
			}
			if tc.placeFree {
				_, err := jobs.Reserve("test")
				require.NoError(t, err, "the notice's place was given back")
			}
		})
	}
}
