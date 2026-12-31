package loginotpverification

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
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpverification/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/authsharedtest"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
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
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// stubLimiter records what the service asks of the wrong-code budget.
type stubLimiter struct {
	takeErr, giveBackErr error
	refuse               bool
	calls                []string
	giveBackCtxErrs      []error // ctx.Err() as each Reset / Return saw it
	takeCtxErrs          []error // ctx.Err() as each Take saw it
}

func (l *stubLimiter) Take(ctx context.Context, key string) (ratelimit.Decision, error) {
	l.calls = append(l.calls, "Take "+key)
	l.takeCtxErrs = append(l.takeCtxErrs, ctx.Err())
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

func TestService_Verify_U(t *testing.T) {
	const token, code = "the-challenge-token", "123456"
	now := time.Now()
	challengeID := uuid.New()
	familyID := uuid.New()
	live := authsharedsqlc.LockLoginChallengeRow{ID: challengeID, UserID: 7, CodeHash: authshared.LoginCodeHash(token, code),
		TrustDevice: true, ExpiresAt: now.Add(time.Minute)}
	untrusted := live
	untrusted.TrustDevice = false
	ended := live
	ended.EndedAt = sql.NullTime{Time: now.Add(-time.Second), Valid: true}
	expired := live
	expired.ExpiresAt = now.Add(-time.Second)
	user := sqlc.GetUserForSessionRow{ID: 7, Name: "Jane", Email: "jane@example.com", Role: "admin", IsActive: true}
	inactive := user
	inactive.IsActive = false
	refreshExp := now.Add(24 * time.Hour)
	pair := jwttoken.Pair{AccessToken: "acc", RefreshToken: "ref", RefreshTokenID: uuid.New(), RefreshTokenExpiresAt: refreshExp}
	session := authsharedsqlc.StartSessionParams{Jti: pair.RefreshTokenID, UserID: 7, FamilyID: familyID, ExpiresAt: refreshExp,
		Trusted: true, UserAgent: "Mozilla/5.0 (test)", ClientIp: "203.0.113.7"}
	capped := session
	capped.Trusted = false
	capped.SessionExpiresAt = sql.NullTime{Time: now.Add(12 * time.Hour), Valid: true}
	right := Request{ChallengeToken: token, Code: code}
	wrong := Request{ChallengeToken: token, Code: "654321"}
	signedIn := Result{User: authshared.UserResource{ID: "7", Name: "Jane", Email: "jane@example.com", Role: "admin"}, Tokens: pair}

	testCases := []struct {
		name       string
		req        Request
		limiter    *stubLimiter
		commitErr  error // RunInTx fails after fn returned nil (the commit)
		stub       func(q *MockQuerier, m *jwttoken.MockM)
		want       Result
		wantCode   apperror.Code
		wantMsg    string
		wantPtr    string
		wantRetry  bool
		wantLimits []string
	}{
		{
			name: "the right code, trusted at login: the challenge ends as verified, the email counts as verified, a trusted session with no cap starts with the client's user agent and IP, the wrong-code count starts over",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				gomock.InOrder(
					q.EXPECT().LockLoginChallenge(gomock.Any(), onetimetoken.Hash(token)).Return(live, nil),
					q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Return(user, nil),
					q.EXPECT().EndLoginChallenge(gomock.Any(), sqlc.EndLoginChallengeParams{ID: challengeID, Reason: authshared.ChallengeEndVerified}).Return(nil),
					q.EXPECT().MarkEmailVerifiedIfUnverified(gomock.Any(), int64(7)).Return(nil),
					m.EXPECT().CreateToken(internalshareddto.User{ID: 7, Name: "Jane", Email: "jane@example.com", Role: enum.RoleAdmin},
						familyID, 15*time.Minute, 24*time.Hour).Return(pair, nil),
					q.EXPECT().StartSession(gomock.Any(), session).Return(nil),
				)
			},
			want:       signedIn,
			wantLimits: []string{"Take otp:7", "Reset otp:7"},
		},
		{
			name: "untrusted at login: the session is capped at the untrusted session duration, the refresh token no longer than it",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(untrusted, nil)
				q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Return(user, nil)
				q.EXPECT().EndLoginChallenge(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().MarkEmailVerifiedIfUnverified(gomock.Any(), int64(7)).Return(nil)
				m.EXPECT().CreateToken(gomock.Any(), familyID, 15*time.Minute, 12*time.Hour).Return(pair, nil)
				q.EXPECT().StartSession(gomock.Any(), capped).Return(nil)
			},
			want:       signedIn,
			wantLimits: []string{"Take otp:7", "Reset otp:7"},
		},
		{
			name: "an unknown token: 422 invalid_challenge on the token, nothing counted",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(authsharedsqlc.LockLoginChallengeRow{}, sql.ErrNoRows)
			},
			wantCode: authshared.CodeInvalidChallenge, wantMsg: authshared.InvalidChallengeMessage, wantPtr: "/data/attributes/challenge_token",
		},
		{
			name: "an ended challenge (verified, superseded or worn out): 422 invalid_challenge, the right code included, nothing counted",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(ended, nil)
			},
			wantCode: authshared.CodeInvalidChallenge, wantMsg: authshared.InvalidChallengeMessage, wantPtr: "/data/attributes/challenge_token",
		},
		{
			name: "an expired challenge: 422 invalid_challenge, nothing counted",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(expired, nil)
			},
			wantCode: authshared.CodeInvalidChallenge, wantPtr: "/data/attributes/challenge_token",
		},
		{
			name: "a wrong code: counted on the challenge (5 max) and per user, 422 wrong_code on the code",
			req:  wrong, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().CountWrongLoginCode(gomock.Any(), sqlc.CountWrongLoginCodeParams{ID: challengeID, MaxAttempts: 5}).Return(false, nil)
			},
			wantCode: authshared.CodeWrongCode, wantMsg: authshared.WrongCodeMessage, wantPtr: "/data/attributes/code",
			wantLimits: []string{"Take otp:7"},
		},
		{
			name: "the wrong code that ends the challenge: 422 invalid_challenge (sign in again), still counted per user",
			req:  wrong, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().CountWrongLoginCode(gomock.Any(), gomock.Any()).Return(true, nil)
			},
			wantCode: authshared.CodeInvalidChallenge, wantMsg: authshared.TooManyCodesMessage, wantPtr: "/data/attributes/challenge_token",
			wantLimits: []string{"Take otp:7"},
		},
		{
			name: "the user's wrong-code budget is used up: 429 with the wait, the right code included, no comparison",
			req:  right, limiter: &stubLimiter{refuse: true},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
			},
			wantCode: apperror.CodeTooManyRequests, wantMsg: tooManyWrongCodesMessage, wantRetry: true,
			wantLimits: []string{"Take otp:7"},
		},
		{
			name: "a limiter error: 500, fail closed",
			req:  right, limiter: &stubLimiter{takeErr: errors.New("redis down")},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
			},
			wantCode:   apperror.CodeInternal,
			wantLimits: []string{"Take otp:7"},
		},
		{
			name: "a deactivated account with the right code: 401 account_inactive, nothing ends or starts, not counted as a guess",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Return(inactive, nil)
			},
			wantCode: middleware.CodeAccountInactive, wantMsg: middleware.AccountInactiveMessage,
			wantLimits: []string{"Take otp:7", "Reset otp:7"},
		},
		{
			name: "a lock error: 500, nothing counted",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(authsharedsqlc.LockLoginChallengeRow{}, sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "a failed wrong-code count: 500 and the token goes back (nothing was counted)",
			req:  wrong, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().CountWrongLoginCode(gomock.Any(), gomock.Any()).Return(false, sql.ErrConnDone)
			},
			wantCode:   apperror.CodeInternal,
			wantLimits: []string{"Take otp:7", "Return otp:7"},
		},
		{
			name: "a wrong code whose count didn't commit: 500 and the token goes back",
			req:  wrong, limiter: &stubLimiter{}, commitErr: errors.New("commit failed"),
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().CountWrongLoginCode(gomock.Any(), gomock.Any()).Return(false, nil)
			},
			wantCode:   apperror.CodeInternal,
			wantLimits: []string{"Take otp:7", "Return otp:7"},
		},
		{
			name: "a user read error after the right code: 500, the count starts over (it wasn't a guess)",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Return(sqlc.GetUserForSessionRow{}, sql.ErrConnDone)
			},
			wantCode:   apperror.CodeInternal,
			wantLimits: []string{"Take otp:7", "Reset otp:7"},
		},
		{
			name: "an end error: 500",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Return(user, nil)
				q.EXPECT().EndLoginChallenge(gomock.Any(), gomock.Any()).Return(sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal, wantLimits: []string{"Take otp:7", "Reset otp:7"},
		},
		{
			name: "a mark-verified error: 500",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Return(user, nil)
				q.EXPECT().EndLoginChallenge(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().MarkEmailVerifiedIfUnverified(gomock.Any(), int64(7)).Return(sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal, wantLimits: []string{"Take otp:7", "Reset otp:7"},
		},
		{
			name: "a signing error: 500",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Return(user, nil)
				q.EXPECT().EndLoginChallenge(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().MarkEmailVerifiedIfUnverified(gomock.Any(), int64(7)).Return(nil)
				m.EXPECT().CreateToken(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(jwttoken.Pair{}, errors.New("sign"))
			},
			wantCode: apperror.CodeInternal, wantLimits: []string{"Take otp:7", "Reset otp:7"},
		},
		{
			name: "a session insert error: 500",
			req:  right, limiter: &stubLimiter{},
			stub: func(q *MockQuerier, m *jwttoken.MockM) {
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
				q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Return(user, nil)
				q.EXPECT().EndLoginChallenge(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().MarkEmailVerifiedIfUnverified(gomock.Any(), int64(7)).Return(nil)
				m.EXPECT().CreateToken(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(pair, nil)
				q.EXPECT().StartSession(gomock.Any(), gomock.Any()).Return(sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal, wantLimits: []string{"Take otp:7", "Reset otp:7"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			m := jwttoken.NewMockM(ctrl)
			tc.stub(q, m)
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error {
					if err := fn(q); err != nil {
						return err
					}
					return tc.commitErr
				})

			svc := NewService(store, m, 15*time.Minute, 24*time.Hour, 12*time.Hour, tc.limiter, testaccount.Accounts{}, nil)
			svc.(*service).newFamilyID = func() uuid.UUID { return familyID }
			svc.(*service).now = func() time.Time { return now }

			before := authsharedtest.ResultCounts(metrics.AuthLoginCodes)
			got, err := svc.Verify(context.Background(), tc.req, Client{IP: "203.0.113.7", UserAgent: "Mozilla/5.0 (test)"})
			authsharedtest.RequireOneResult(t, metrics.AuthLoginCodes, before, tc.wantCode)
			require.Equal(t, tc.wantLimits, tc.limiter.calls)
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
			if tc.wantRetry {
				require.Positive(t, appErr.RetryAfter, "the 429 says how long to wait")
			}
		})
	}
}

// TestService_Verify_GiveBack_U: every give-back runs on a ctx the client
// can't cancel (a shared store refuses a call on a cancelled one), and a
// failed give-back is only logged — the answer stays what it was.
func TestService_Verify_GiveBack_U(t *testing.T) {
	const token, code = "tok", "123456"
	live := authsharedsqlc.LockLoginChallengeRow{ID: uuid.New(), UserID: 7, CodeHash: authshared.LoginCodeHash(token, code), ExpiresAt: time.Now().Add(time.Minute)}

	testCases := []struct {
		name     string
		limiter  *stubLimiter
		wantCode apperror.Code
		wantLog  bool
	}{
		{name: "a client that hung up still gets its count given back", limiter: &stubLimiter{}, wantCode: middleware.CodeAccountInactive},
		{name: "a failed give-back is logged and the answer is unchanged", limiter: &stubLimiter{giveBackErr: errors.New("redis down")},
			wantCode: middleware.CodeAccountInactive, wantLog: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			l, err := logging.New(&logs, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(live, nil)
			q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Return(sqlc.GetUserForSessionRow{ID: 7}, nil)
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error { return fn(q) })
			svc := NewService(store, jwttoken.NewMockM(ctrl), time.Minute, time.Hour, time.Hour, tc.limiter, testaccount.Accounts{}, nil)

			ctx, cancel := context.WithCancel(context.Background())
			svc.(*service).now = func() time.Time { cancel(); return time.Now() } // the client hangs up mid-request
			_, err = svc.Verify(ctx, Request{ChallengeToken: token, Code: code}, Client{})

			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, tc.wantCode, appErr.Code)
			require.Equal(t, []error{nil}, tc.limiter.giveBackCtxErrs, "the give-back ran on a ctx that outlives the request")
			if tc.wantLog {
				require.Contains(t, logs.String(), "login otp: give back failure count failed")
			} else {
				require.NotContains(t, logs.String(), "give back")
			}
		})
	}
}

// TestService_Verify_CallerGone_U: the whole verification transaction runs on
// a ctx the caller can't cancel (decision 0046), so a client that hung up
// still has its wrong code counted (no free guess) and its right code ends
// the challenge and starts the session in one commit.
func TestService_Verify_CallerGone_U(t *testing.T) {
	const token, code = "tok", "123456"
	live := authsharedsqlc.LockLoginChallengeRow{ID: uuid.New(), UserID: 7, CodeHash: authshared.LoginCodeHash(token, code), ExpiresAt: time.Now().Add(time.Minute)}
	user := sqlc.GetUserForSessionRow{ID: 7, Name: "Jane", Email: "jane@example.com", Role: "user", IsActive: true}

	testCases := []struct {
		name       string
		req        Request
		stub       func(q *MockQuerier, m *jwttoken.MockM, ctxErrs *[]error)
		wantCode   apperror.Code
		wantLimits []string
	}{
		{
			name: "a wrong code: counted on the challenge and the limiter token kept, although the caller is gone",
			req:  Request{ChallengeToken: token, Code: "654321"},
			stub: func(q *MockQuerier, _ *jwttoken.MockM, ctxErrs *[]error) {
				rec := func(ctx context.Context, _ any) { *ctxErrs = append(*ctxErrs, ctx.Err()) }
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Do(rec).Return(live, nil)
				q.EXPECT().CountWrongLoginCode(gomock.Any(), gomock.Any()).Do(rec).Return(false, nil)
			},
			wantCode:   authshared.CodeWrongCode,
			wantLimits: []string{"Take otp:7"},
		},
		{
			name: "the right code: the challenge ends and the session starts, although the caller is gone",
			req:  Request{ChallengeToken: token, Code: code},
			stub: func(q *MockQuerier, m *jwttoken.MockM, ctxErrs *[]error) {
				rec := func(ctx context.Context, _ any) { *ctxErrs = append(*ctxErrs, ctx.Err()) }
				q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Do(rec).Return(live, nil)
				q.EXPECT().GetUserForSession(gomock.Any(), int64(7)).Do(rec).Return(user, nil)
				q.EXPECT().EndLoginChallenge(gomock.Any(), gomock.Any()).Do(rec).Return(nil)
				q.EXPECT().MarkEmailVerifiedIfUnverified(gomock.Any(), int64(7)).Do(rec).Return(nil)
				m.EXPECT().CreateToken(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(jwttoken.Pair{RefreshTokenID: uuid.New()}, nil)
				q.EXPECT().StartSession(gomock.Any(), gomock.Any()).Do(rec).Return(nil)
			},
			wantLimits: []string{"Take otp:7", "Reset otp:7"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			m := jwttoken.NewMockM(ctrl)
			var ctxErrs []error
			tc.stub(q, m, &ctxErrs)
			store := NewMockStoreI(ctrl)
			var txCtxErr error
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error { txCtxErr = ctx.Err(); return fn(q) })
			limiter := &stubLimiter{}
			svc := NewService(store, m, time.Minute, time.Hour, time.Hour, limiter, testaccount.Accounts{}, nil)

			ctx, cancel := context.WithCancel(context.Background())
			cancel() // the client hung up before the transaction began
			_, err := svc.Verify(ctx, tc.req, Client{})

			if tc.wantCode.IsZero() {
				require.NoError(t, err)
			} else {
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, tc.wantCode, appErr.Code)
			}
			require.NoError(t, txCtxErr, "the transaction runs on a ctx the caller can't cancel")
			require.NotEmpty(t, ctxErrs)
			for i, e := range ctxErrs {
				require.NoError(t, e, "query %d ran on a ctx the caller can't cancel", i)
			}
			require.Equal(t, []error{nil}, limiter.takeCtxErrs, "the limiter's Take too")
			require.Equal(t, tc.wantLimits, limiter.calls)
		})
	}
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

// TestService_Verify_TestAccount_U pins that every sign-in of a test account
// (decision 0023) is visible: an info log naming the account, and an ops alert
// when main gave the service a notifier (outside development); a normal
// account's sign-in raises neither.
func TestService_Verify_TestAccount_U(t *testing.T) {
	const token, code = "tok", "482913"
	accounts, err := testaccount.Parse([]string{"qa@app.test:482913"})
	require.NoError(t, err)

	testCases := []struct {
		name       string
		email      string // the signed-in account's
		withAlerts bool
		wantLog    bool
		wantAlerts []notifier.Alert
	}{
		{name: "a test account outside development: logged and alerted (no address or code in the alert)",
			email: "QA@app.test", withAlerts: true, wantLog: true,
			wantAlerts: []notifier.Alert{{Level: notifier.LevelWarn, Title: "login otp: test account signed in",
				Text: "Test account user 9 signed in with its fixed code.", RequestID: "req-9"}}},
		{name: "a test account in development (no notifier): logged only", email: "qa@app.test", wantLog: true},
		{name: "a normal account: neither", email: "jane@example.com", withAlerts: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			l, err := logging.New(&logs, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)

			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			m := jwttoken.NewMockM(ctrl)
			q.EXPECT().LockLoginChallenge(gomock.Any(), gomock.Any()).Return(authsharedsqlc.LockLoginChallengeRow{ID: uuid.New(), UserID: 9,
				CodeHash: authshared.LoginCodeHash(token, code), ExpiresAt: time.Now().Add(time.Minute)}, nil)
			q.EXPECT().GetUserForSession(gomock.Any(), int64(9)).Return(sqlc.GetUserForSessionRow{ID: 9, Email: tc.email, Role: "user", IsActive: true}, nil)
			q.EXPECT().EndLoginChallenge(gomock.Any(), gomock.Any()).Return(nil)
			q.EXPECT().MarkEmailVerifiedIfUnverified(gomock.Any(), int64(9)).Return(nil)
			m.EXPECT().CreateToken(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).Return(jwttoken.Pair{}, nil)
			q.EXPECT().StartSession(gomock.Any(), gomock.Any()).Return(nil)
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error { return fn(q) })
			rec := &alertRecorder{}
			var alerts notifier.Notifier
			if tc.withAlerts {
				alerts = rec
			}
			svc := NewService(store, m, time.Minute, time.Hour, time.Hour, &stubLimiter{}, accounts, alerts)

			_, err = svc.Verify(requestid.With(context.Background(), "req-9"), Request{ChallengeToken: token, Code: code}, Client{})
			require.NoError(t, err)
			require.Equal(t, tc.wantAlerts, rec.got)
			if tc.wantLog {
				require.Contains(t, logs.String(), `"msg":"login otp: fixed code used"`)
				require.Contains(t, logs.String(), `"target_user_id":"9"`)
			} else {
				require.NotContains(t, logs.String(), "fixed code used")
			}
			require.NotContains(t, logs.String(), code, "the code never reaches a log")
		})
	}
}
