package passwordreset

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordreset/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/onetimetoken"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestService_Reset_U(t *testing.T) {
	consume := authsharedsqlc.ConsumeAuthTokenParams{TokenHash: onetimetoken.Hash("tok"), Purpose: authshared.PurposeResetPassword}

	testCases := []struct {
		name        string
		hashErr     error
		stub        func(q *MockQuerier)
		wantCode    apperror.Code
		wantPointer string
		wantNotice  bool
		// commitErr fails the commit after fn returned nil; wantRevoked is the sessions counted as ended.
		commitErr   error
		wantRevoked int64
	}{
		{
			name: "a valid token: consumed, the pending login challenges ended before the password is set (email verified), the session rows locked, then every session ended, then the notice sent",
			stub: func(q *MockQuerier) {
				gomock.InOrder(
					q.EXPECT().ConsumeAuthToken(gomock.Any(), consume).Return(int64(7), nil),
					q.EXPECT().EndUserLoginChallenges(gomock.Any(), authsharedsqlc.EndUserLoginChallengesParams{
						UserID: 7, Reason: authshared.ChallengeEndPasswordReset,
					}).Return(nil),
					q.EXPECT().SetPasswordAfterReset(gomock.Any(), sqlc.SetPasswordAfterResetParams{ID: 7, PasswordHash: "hashed"}).
						Return("jane@example.com", nil),
					q.EXPECT().LockUserSessions(gomock.Any(), authsharedsqlc.LockUserSessionsParams{UserID: 7}).Return(nil),
					q.EXPECT().RevokeUserSessions(gomock.Any(), authsharedsqlc.RevokeUserSessionsParams{
						UserID: 7, Reason: authshared.RevokeReasonPasswordReset,
					}).Return(int64(2), nil),
				)
			},
			wantNotice: true, wantRevoked: 2,
		},
		{
			name: "a reset whose commit fails counts no session as ended (metrics) and sends no notice",
			stub: func(q *MockQuerier) {
				q.EXPECT().ConsumeAuthToken(gomock.Any(), consume).Return(int64(7), nil)
				q.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().SetPasswordAfterReset(gomock.Any(), gomock.Any()).Return("jane@example.com", nil)
				q.EXPECT().LockUserSessions(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().RevokeUserSessions(gomock.Any(), gomock.Any()).Return(int64(2), nil)
			},
			commitErr: errors.New("commit failed"),
		},
		{
			name: "an unknown, used or expired token: 422 invalid_token on the token, nothing changed",
			stub: func(q *MockQuerier) {
				q.EXPECT().ConsumeAuthToken(gomock.Any(), consume).Return(int64(0), sql.ErrNoRows)
			},
			wantCode: authshared.CodeInvalidToken, wantPointer: "/data/attributes/token",
		},
		{name: "a hashing error is a 500 before the token is touched", hashErr: errors.New("bcrypt"),
			stub: func(*MockQuerier) {}, wantCode: apperror.CodeInternal},
		{
			name: "a consume error is a 500",
			stub: func(q *MockQuerier) {
				q.EXPECT().ConsumeAuthToken(gomock.Any(), gomock.Any()).Return(int64(0), sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "an error ending the login challenges is a 500 and the password is not written",
			stub: func(q *MockQuerier) {
				q.EXPECT().ConsumeAuthToken(gomock.Any(), gomock.Any()).Return(int64(7), nil)
				q.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "a password write error is a 500 (the token stays unused: the transaction rolls back)",
			stub: func(q *MockQuerier) {
				q.EXPECT().ConsumeAuthToken(gomock.Any(), gomock.Any()).Return(int64(7), nil)
				q.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().SetPasswordAfterReset(gomock.Any(), gomock.Any()).Return("", sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "a session revoke error is a 500",
			stub: func(q *MockQuerier) {
				q.EXPECT().ConsumeAuthToken(gomock.Any(), gomock.Any()).Return(int64(7), nil)
				q.EXPECT().EndUserLoginChallenges(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().SetPasswordAfterReset(gomock.Any(), gomock.Any()).Return("jane@example.com", nil)
				q.EXPECT().LockUserSessions(gomock.Any(), gomock.Any()).Return(nil)
				q.EXPECT().RevokeUserSessions(gomock.Any(), gomock.Any()).Return(int64(0), sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := NewMockQuerier(ctrl)
			tc.stub(q)
			store := NewMockStoreI(ctrl)
			store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).DoAndReturn(
				func(ctx context.Context, fn func(Querier) error) error {
					if err := fn(q); err != nil {
						return err
					}
					return tc.commitErr
				}).AnyTimes()
			fake := &mailer.Fake{}
			svc := NewService(store, authshared.Emailer{Mailer: fake, Jobs: workpool.Inline(), Codes: workpool.Inline()})
			svc.(*service).hash = func(string) (string, error) { return "hashed", tc.hashErr }

			revoked := metrics.AuthSessionsRevoked.WithLabelValues(authshared.RevokeReasonPasswordReset)
			before := testutil.ToFloat64(revoked)
			err := svc.Reset(context.Background(), Request{Token: "tok", Password: "N3w-Passw0rd"})
			require.InDelta(t, before+float64(tc.wantRevoked), testutil.ToFloat64(revoked), 0, "auth_sessions_revoked_total{password_reset}")
			if tc.commitErr != nil {
				require.ErrorIs(t, err, tc.commitErr)
				require.Empty(t, fake.Sent())
				return
			}
			if !tc.wantCode.IsZero() {
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, tc.wantCode, appErr.Code)
				if tc.wantPointer != "" {
					require.Equal(t, authshared.InvalidTokenMessage, appErr.Message)
					require.Equal(t, tc.wantPointer, appErr.Source.Pointer)
				}
				require.Empty(t, fake.Sent(), "no notice when nothing changed")
				return
			}
			require.NoError(t, err)
			require.Equal(t, []mailer.Message{authshared.PasswordChangedEmail("jane@example.com")}, fake.Sent())
		})
	}
}

// TestService_Reset_QueueFull_U pins decision 0047 for the reset: the
// notice's place is reserved first, so a full queue is a 503 with the link
// unspent (it still works on the retry), and an error later gives the place
// back.
func TestService_Reset_QueueFull_U(t *testing.T) {
	testCases := []struct {
		name      string
		jobs      func() *workpool.Pool
		runsTx    bool
		wantCode  apperror.Code
		placeFree bool
	}{
		{name: "the queue is full: 503 with Retry-After, nothing hashed, the token not consumed", jobs: workpool.Busy,
			wantCode: workpool.CodeBusy},
		{name: "an unknown link after the place was taken: 422, and the place is free again",
			jobs: func() *workpool.Pool { return workpool.New("", 1, 1) }, runsTx: true, wantCode: authshared.CodeInvalidToken, placeFree: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			store := NewMockStoreI(ctrl)
			if tc.runsTx {
				store.EXPECT().RunInTx(gomock.Any(), gomock.Any()).Return(
					apperror.New(authshared.CodeInvalidToken, authshared.InvalidTokenMessage, errors.New("unknown")))
			}
			fake := &mailer.Fake{}
			jobs := tc.jobs()
			svc := NewService(store, authshared.Emailer{Mailer: fake, Jobs: jobs}).(*service)
			hashed := 0
			svc.hash = func(string) (string, error) { hashed++; return "hashed", nil }

			err := svc.Reset(context.Background(), Request{Token: "tok", Password: "N3wPassw0rd!"})
			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, tc.wantCode, appErr.Code)
			require.Empty(t, fake.Sent())
			if tc.wantCode == workpool.CodeBusy {
				require.Equal(t, workpool.RetryAfter, appErr.RetryAfter)
				require.Zero(t, hashed)
			}
			if tc.placeFree {
				_, err := jobs.Reserve("test")
				require.NoError(t, err, "the notice's place was given back")
			}
		})
	}
}
