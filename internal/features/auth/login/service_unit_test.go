package login

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/authsharedtest"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/login/sqlc"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/logging"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/notifier"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/password"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// testClient is the caller of every login that isn't about the IP limit.
var testClient = Client{IP: "203.0.113.7"}

// wideSend never refuses a code send in these tests.
func wideSend() ratelimit.Limiter {
	return ratelimit.NewMemory(ratelimit.Rate{Burst: 1000, Per: time.Minute})
}

// wideLimits never refuse in these tests (5 per email, 1000 per IP, 1000
// sends).
func wideLimits() Limiters {
	return Limiters{
		Email: ratelimit.NewMemory(ratelimit.Rate{Burst: 5, Per: time.Minute}),
		IP:    ratelimit.NewMemory(ratelimit.Rate{Burst: 1000, Per: time.Minute}),
		Send:  wideSend(),
	}
}

// testEmailer sends inline into a fake that nobody reads.
func testEmailer() authshared.Emailer {
	return emailerOver(&mailer.Fake{})
}

// emailerOver sends inline into mail.
func emailerOver(mail *mailer.Fake) authshared.Emailer {
	return authshared.Emailer{Mailer: mail, Jobs: workpool.Inline(), Codes: workpool.Inline()}
}

func TestService_Login_U(t *testing.T) {
	hash, err := password.Hash("Passw0rd!")
	require.NoError(t, err)

	active := sqlc.GetUserForLoginRow{ID: 1, Name: "Jane", Email: "jane@example.com", PasswordHash: hash, Role: "admin", IsActive: true}
	inactive := active
	inactive.IsActive = false
	challengeID := uuid.New()
	now := time.Now()
	const token, tokenHash, code = "plain-token", "token-hash", "042917"
	start := sqlc.StartLoginChallengeParams{ID: challengeID, UserID: 1, CheckedHash: hash, ChallengeTokenHash: tokenHash,
		CodeHash: authshared.LoginCodeHash(token, code), TrustDevice: true, SentAt: now, ExpiresAt: now.Add(authshared.LoginCodeTTL)}
	untrusted := start
	untrusted.TrustDevice = false
	challenge := authshared.LoginChallengeResource{ID: challengeID.String(), ChallengeToken: token, EmailMasked: "j***@example.com",
		ExpiresAt: now.Add(5 * time.Minute), ResendAvailableAt: now.Add(time.Minute), ResendsLeft: 3}
	codeEmail := mailer.Message{To: "jane@example.com", Subject: "Your sign-in code",
		Text: "Your sign-in code is 042917. It works for 5 minutes.\n\nIf you didn't just try to sign in, someone knows your password: change it now."}

	testCases := []struct {
		name      string
		req       Request
		stub      func(q *sqlc.MockQuerier)
		want      authshared.LoginChallengeResource
		wantMails []mailer.Message
		wantCode  apperror.Code
		wantMsg   string
	}{
		{
			name: "right password: a challenge is recorded (code stored only as its hash keyed by the token, trust_device kept for the session), the code is emailed, and the answer carries the token, the masked email, the expiry, the resend wait and 3 resends — no session, no token",
			req:  Request{Email: " jane@example.com ", Password: "Passw0rd!", TrustDevice: true},
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().GetUserForLogin(gomock.Any(), "jane@example.com").Return(active, nil)
				q.EXPECT().StartLoginChallenge(gomock.Any(), start).Return(int64(1), nil)
			},
			want:      challenge,
			wantMails: []mailer.Message{codeEmail},
		},
		{
			name: "an untrusted device: the challenge remembers it",
			req:  Request{Email: "jane@example.com", Password: "Passw0rd!"},
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().GetUserForLogin(gomock.Any(), "jane@example.com").Return(active, nil)
				q.EXPECT().StartLoginChallenge(gomock.Any(), untrusted).Return(int64(1), nil)
			},
			want:      challenge,
			wantMails: []mailer.Message{codeEmail},
		},
		{
			name: "unknown email: 401, no challenge, no email",
			req:  Request{Email: "nobody@example.com", Password: "x"},
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(sqlc.GetUserForLoginRow{}, sql.ErrNoRows)
			},
			wantCode: apperror.CodeUnauthorized, wantMsg: invalidCredentialsMessage,
		},
		{
			name: "wrong password: the same message, no challenge, no email",
			req:  Request{Email: "jane@example.com", Password: "wrong"},
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(active, nil)
			},
			wantCode: apperror.CodeUnauthorized, wantMsg: invalidCredentialsMessage,
		},
		{
			name: "a deactivated account with the right password: account_inactive, no challenge, no email",
			req:  Request{Email: "jane@example.com", Password: "Passw0rd!"},
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(inactive, nil)
			},
			wantCode: middleware.CodeAccountInactive, wantMsg: middleware.AccountInactiveMessage,
		},
		{
			name: "a deactivated account with a wrong password: the same unauthorized as any wrong password, never account_inactive",
			req:  Request{Email: "jane@example.com", Password: "wrong"},
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(inactive, nil)
			},
			wantCode: apperror.CodeUnauthorized, wantMsg: invalidCredentialsMessage,
		},
		{
			name: "a read error is a 500",
			req:  Request{Email: "jane@example.com", Password: "x"},
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(sqlc.GetUserForLoginRow{}, sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
		{
			name: "a challenge insert error is a 500 and no email goes out",
			req:  Request{Email: "jane@example.com", Password: "Passw0rd!"},
			stub: func(q *sqlc.MockQuerier) {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(active, nil)
				q.EXPECT().StartLoginChallenge(gomock.Any(), gomock.Any()).Return(int64(0), sql.ErrConnDone)
			},
			wantCode: apperror.CodeInternal,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			tc.stub(q)
			mail := &mailer.Fake{}

			svc := NewService(q, authsharedtest.FoldingQuerier(ctrl), emailerOver(mail), wideLimits(), testaccount.Accounts{})
			svc.(*service).newChallengeID = func() uuid.UUID { return challengeID }
			svc.(*service).newToken = func() (string, string) { return token, tokenHash }
			svc.(*service).newCode = func() string { return code }
			svc.(*service).now = func() time.Time { return now }

			before := authsharedtest.ResultCounts(metrics.AuthLogins)
			got, err := svc.Login(context.Background(), tc.req, testClient)
			authsharedtest.RequireOneResult(t, metrics.AuthLogins, before, tc.wantCode)
			require.Equal(t, tc.wantMails, mail.Sent())
			if !tc.wantCode.IsZero() {
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, tc.wantCode, appErr.Code)
				if tc.wantMsg != "" {
					require.Equal(t, tc.wantMsg, appErr.Message)
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

// TestService_Login_SendLimit_U pins the per-user cap on login codes sent:
// taken after the right password, before the challenge is written; a refusal
// is a 429 with the wait and nothing is written or sent; a limiter error is a
// 500; a failed insert gives the send back (nothing went out); so does a
// password changed after the check (no challenge opened, the same 401 as a
// wrong password, logged).
func TestService_Login_SendLimit_U(t *testing.T) {
	hash, err := password.Hash("Passw0rd!")
	require.NoError(t, err)
	active := sqlc.GetUserForLoginRow{ID: 9, Email: "jane@example.com", PasswordHash: hash, IsActive: true}

	testCases := []struct {
		name      string
		send      *stubLimiter
		insertErr error
		inserts   bool
		notOpened bool // the insert matched 0 rows: the stored hash changed after the check
		busy      bool // the login-code pool's queue is full
		placeFree bool // a 1-place pool: its place is free again afterwards
		wantCode  apperror.Code
		wantMails int
		wantGives int // sends given back
	}{
		{name: "allowed: one send taken, the code goes out", send: &stubLimiter{}, inserts: true, wantMails: 1},
		{name: "refused: 429 with the wait, no challenge, no email", send: &stubLimiter{refuse: true},
			wantCode: apperror.CodeTooManyRequests},
		{name: "a limiter error: 500, no challenge, no email", send: &stubLimiter{takeErr: errors.New("redis down")},
			wantCode: apperror.CodeInternal},
		{name: "a failed insert: 500, no email, the send is given back", send: &stubLimiter{}, inserts: true,
			insertErr: sql.ErrConnDone, wantCode: apperror.CodeInternal, wantGives: 1, placeFree: true},
		{name: "the password was reset / changed after it was checked: no challenge, the same 401 as a wrong password, no email, the send is given back, logged",
			send: &stubLimiter{}, inserts: true, notOpened: true, wantCode: apperror.CodeUnauthorized, wantGives: 1, placeFree: true},
		{name: "the login-code queue is full: 503 with Retry-After, no challenge opened (none superseded), no email, the send is given back",
			send: &stubLimiter{}, busy: true, wantCode: workpool.CodeBusy, wantGives: 1},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(active, nil)
			if tc.inserts {
				opened := int64(1)
				if tc.notOpened {
					opened = 0
				}
				q.EXPECT().StartLoginChallenge(gomock.Any(), gomock.Any()).Return(opened, tc.insertErr)
			}
			var logs bytes.Buffer
			l, err := logging.New(&logs, logging.FormatJSON, "debug")
			require.NoError(t, err)
			prev := slog.Default()
			slog.SetDefault(l)
			defer slog.SetDefault(prev)
			mail := &mailer.Fake{}
			emailLimit, ipLimit := &stubLimiter{}, &stubLimiter{}
			limits := Limiters{Email: emailLimit, IP: ipLimit, Send: tc.send}
			emailer := emailerOver(mail)
			if tc.busy {
				emailer.Codes = workpool.Busy()
			}
			if tc.placeFree {
				emailer.Codes = workpool.New("", 1, 1)
			}
			svc := NewService(q, authsharedtest.FoldingQuerier(ctrl), emailer, limits, testaccount.Accounts{})

			before := authsharedtest.ResultCounts(metrics.AuthLogins)
			_, err = svc.Login(context.Background(), Request{Email: "jane@example.com", Password: "Passw0rd!"}, testClient)
			authsharedtest.RequireOneResult(t, metrics.AuthLogins, before, tc.wantCode)
			require.Equal(t, "Take otpsend:9", tc.send.calls[0], "the send is counted per user")
			// The right password settled the failure limits before any send: the
			// email's count reset, the IP's token back — whatever happens next.
			require.Equal(t, []string{"Take login:jane@example.com", "Reset login:jane@example.com"}, emailLimit.calls)
			require.Len(t, ipLimit.calls, 2)
			require.Regexp(t, `^Return loginip:`, ipLimit.calls[1], "the IP's token is given back, never reset")
			if tc.wantGives > 0 {
				require.Equal(t, "Return otpsend:9", tc.send.calls[len(tc.send.calls)-1], "the send goes back")
			}
			require.Len(t, mail.Sent(), tc.wantMails)
			require.Len(t, tc.send.giveBackCtxErrs, tc.wantGives)
			if tc.wantCode.IsZero() {
				require.NoError(t, err)
				return
			}
			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, tc.wantCode, appErr.Code)
			if tc.wantCode == apperror.CodeTooManyRequests {
				require.Equal(t, authshared.TooManyCodesSentMessage, appErr.Message)
				require.Positive(t, appErr.RetryAfter, "the 429 says how long to wait")
			}
			if tc.busy {
				require.Equal(t, workpool.RetryAfter, appErr.RetryAfter, "the 503 says how long to wait")
			}
			if tc.placeFree {
				_, err := emailer.Codes.Reserve("test")
				require.NoError(t, err, "the code's place was given back")
			}
			if tc.notOpened {
				require.Equal(t, invalidCredentialsMessage, appErr.Message, "indistinguishable from a wrong password")
				require.Contains(t, logs.String(), "login: password changed during login")
				require.Contains(t, logs.String(), `"target_user_id":9`)
			}
		})
	}
}

// TestService_Login_FailureLimit_U pins the per-email cap on failed logins,
// against a limiter of 2 failures per window.
func TestService_Login_FailureLimit_U(t *testing.T) {
	hash, err := password.Hash("Passw0rd!")
	require.NoError(t, err)
	active := sqlc.GetUserForLoginRow{ID: 1, Name: "Jane", Email: "jane@example.com", PasswordHash: hash, Role: "user", IsActive: true}
	inactive := active
	inactive.IsActive = false

	// attempt is one login; user / readErr is what GetUserForLogin returns.
	// A 429 attempt sets neither: it must not reach the DB.
	type attempt struct {
		email, password string
		user            *sqlc.GetUserForLoginRow
		readErr         error
		wantCode        apperror.Code // zero = success
	}
	unknown := func(email string) attempt {
		return attempt{email: email, password: "x", readErr: sql.ErrNoRows, wantCode: apperror.CodeUnauthorized}
	}
	wrong := func(email string) attempt {
		return attempt{email: email, password: "wrong", user: &active, wantCode: apperror.CodeUnauthorized}
	}
	right := attempt{email: "jane@example.com", password: "Passw0rd!", user: &active}
	blocked := func(email string) attempt {
		return attempt{email: email, password: "Passw0rd!", wantCode: apperror.CodeTooManyRequests}
	}

	testCases := []struct {
		name     string
		attempts []attempt
	}{
		{name: "unknown emails count as failures; past the limit the email is a 429 without a DB read",
			attempts: []attempt{unknown("ghost@example.com"), unknown("ghost@example.com"), blocked("ghost@example.com")}},
		{name: "wrong passwords count; once the bucket is empty even the right password is a 429",
			attempts: []attempt{wrong("jane@example.com"), wrong("jane@example.com"), blocked("jane@example.com")}},
		{name: "a successful login clears the email's failures",
			attempts: []attempt{wrong("jane@example.com"), right, wrong("jane@example.com"), wrong("jane@example.com"),
				blocked("jane@example.com")}},
		{name: "a deactivated account with the right password is not a failure",
			attempts: []attempt{
				{email: "jane@example.com", password: "Passw0rd!", user: &inactive, wantCode: middleware.CodeAccountInactive},
				{email: "jane@example.com", password: "Passw0rd!", user: &inactive, wantCode: middleware.CodeAccountInactive},
				{email: "jane@example.com", password: "Passw0rd!", user: &inactive, wantCode: middleware.CodeAccountInactive},
			}},
		{name: "case and surrounding spaces don't give an email a fresh count",
			attempts: []attempt{wrong("Jane@Example.com"), wrong(" jane@example.com "), blocked("JANE@EXAMPLE.COM")}},
		{name: "another email keeps its own count",
			attempts: []attempt{wrong("jane@example.com"), wrong("jane@example.com"), unknown("ghost@example.com")}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			sq := authsharedtest.FoldingQuerier(ctrl)
			svc := NewService(q, sq, testEmailer(), Limiters{Send: wideSend(), Email: ratelimit.NewMemory(ratelimit.Rate{Burst: 2, Per: time.Minute}), IP: wideLimits().IP}, testaccount.Accounts{})

			for i, a := range tc.attempts {
				if a.wantCode != apperror.CodeTooManyRequests {
					row := sqlc.GetUserForLoginRow{}
					if a.user != nil {
						row = *a.user
					}
					q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(row, a.readErr)
				}
				if a.wantCode.IsZero() {
					q.EXPECT().StartLoginChallenge(gomock.Any(), gomock.Any()).Return(int64(1), nil)
				}

				_, err := svc.Login(context.Background(), Request{Email: a.email, Password: a.password}, testClient)
				if a.wantCode.IsZero() {
					require.NoError(t, err, "attempt %d", i)
					continue
				}
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr, "attempt %d", i)
				require.Equal(t, a.wantCode, appErr.Code, "attempt %d", i)
				if a.wantCode == apperror.CodeTooManyRequests {
					require.Equal(t, tooManyFailuresMessage, appErr.Message)
					require.Positive(t, appErr.RetryAfter, "attempt %d: the 429 says how long to wait", i)
				}
			}
		})
	}
}

// TestService_Login_TimingEqualized_U pins that every login with a known-format
// request spends one bcrypt comparison, an unknown email included (against a
// dummy hash via password.VerifyOrWaste), so response time doesn't reveal which
// emails have an account.
func TestService_Login_TimingEqualized_U(t *testing.T) {
	user := sqlc.GetUserForLoginRow{ID: 1, Email: "jane@example.com", PasswordHash: "$2a$10$stored", IsActive: true}

	testCases := []struct {
		name      string
		row       sqlc.GetUserForLoginRow
		readErr   error
		wantCheck []string // the (hash, plain) the one comparison got
	}{
		{name: "an unknown email still runs one comparison, with no hash (VerifyOrWaste spends it on the dummy)",
			readErr: sql.ErrNoRows, wantCheck: []string{"", "guess"}},
		{name: "a known email compares against its stored hash",
			row: user, wantCheck: []string{"$2a$10$stored", "guess"}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(tc.row, tc.readErr)
			svc := NewService(q, authsharedtest.FoldingQuerier(ctrl), testEmailer(), wideLimits(), testaccount.Accounts{})

			var calls [][]string
			svc.(*service).verifyPassword = func(hash, plain string) password.Match {
				calls = append(calls, []string{hash, plain})
				return password.Match{}
			}

			_, err := svc.Login(context.Background(), Request{Email: "jane@example.com", Password: "guess"}, testClient)
			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, apperror.CodeUnauthorized, appErr.Code)
			require.Equal(t, invalidCredentialsMessage, appErr.Message, "same answer either way")
			require.Equal(t, [][]string{tc.wantCheck}, calls)
		})
	}
}

// stubLimiter answers Take with takeErr, or with a refusal when refuse is set,
// fails Reset / Return with giveBackErr, and records the calls.
type stubLimiter struct {
	takeErr, giveBackErr error
	refuse               bool
	calls                []string
	giveBackCtxErrs      []error // ctx.Err() as each Reset / Return saw it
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

// TestService_Login_GiveBackOutlivesRequest_U: a client that hangs up cancels
// the request ctx, and a shared store (Redis) refuses a call on a cancelled
// ctx; a give-back on it would leave the count taken although no password
// was tried (or the right one was). Every give-back runs on a ctx that
// outlives the request.
func TestService_Login_GiveBackOutlivesRequest_U(t *testing.T) {
	hash, err := password.Hash("Passw0rd!")
	require.NoError(t, err)
	active := sqlc.GetUserForLoginRow{ID: 1, Name: "Jane", Email: "jane@example.com", PasswordHash: hash, Role: "user", IsActive: true}
	testCases := []struct {
		name        string
		email       *stubLimiter
		foldErr     error
		readsUser   bool
		lookupErr   error
		wantIPGives int
		wantEmGives int
	}{
		{name: "a fold that fails because the client went away still gives the IP its token back",
			email: &stubLimiter{}, foldErr: context.Canceled, wantIPGives: 1},
		{name: "an email that refuses after the client went away still gives the IP its token back",
			email: &stubLimiter{refuse: true}, wantIPGives: 1},
		{name: "an account lookup cut off by the client hanging up still gives both tokens back",
			email: &stubLimiter{}, lookupErr: context.Canceled, wantIPGives: 1, wantEmGives: 1},
		{name: "the right password still resets the email and returns the IP's token after the client went away",
			email: &stubLimiter{}, readsUser: true, wantIPGives: 1, wantEmGives: 1},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			sq := authsharedsqlc.NewMockQuerier(ctrl)
			sq.EXPECT().FoldEmail(gomock.Any(), gomock.Any()).Return("jane@example.com", tc.foldErr)
			if tc.readsUser {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(active, nil)
			}
			if tc.lookupErr != nil {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(sqlc.GetUserForLoginRow{}, tc.lookupErr)
			}
			q.EXPECT().StartLoginChallenge(gomock.Any(), gomock.Any()).Return(int64(1), nil).AnyTimes()
			ip := &stubLimiter{}
			svc := NewService(q, sq, testEmailer(), Limiters{Send: wideSend(), Email: tc.email, IP: ip}, testaccount.Accounts{})

			ctx, cancel := context.WithCancel(context.Background())
			cancel() // the client hung up
			_, _ = svc.Login(ctx, Request{Email: "jane@example.com", Password: "Passw0rd!"}, testClient)

			require.Len(t, ip.giveBackCtxErrs, tc.wantIPGives)
			require.Len(t, tc.email.giveBackCtxErrs, tc.wantEmGives)
			for _, e := range append(ip.giveBackCtxErrs, tc.email.giveBackCtxErrs...) {
				require.NoError(t, e, "a give-back ran on the cancelled request ctx")
			}
		})
	}
}

// TestService_Login_LimiterOutcomes_U pins what the two limiters' answers do:
// the IP's token is taken first, then the email's, both before the DB read;
// an error is a 500 and a refusal (an empty bucket, or a full bucket map
// refusing a new key) a 429, both before the DB read — never an uncounted
// guess; a refusal by the IP leaves the email's budget alone, and one by the
// email gives the IP's token back (no password was tried); the right password
// refills the email's bucket and returns one IP token; a failed give-back
// still logs in, logged.
func TestService_Login_LimiterOutcomes_U(t *testing.T) {
	hash, err := password.Hash("Passw0rd!")
	require.NoError(t, err)
	active := sqlc.GetUserForLoginRow{ID: 1, Name: "Jane", Email: "jane@example.com", PasswordHash: hash, Role: "user", IsActive: true}
	storeDown := errors.New("store down")
	const emailKey = "login:jane@example.com"
	const ipKey = "loginip:203.0.113.7"

	testCases := []struct {
		name          string
		email, ip     *stubLimiter
		password      string
		readsUser     bool
		lookupErr     error         // GetUserForLogin fails with it (readsUser implied)
		wantCode      apperror.Code // zero = success
		wantErr       error
		wantEmail     []string
		wantIP        []string
		wantLog       string
		wantLimiterAt string // the "limiter" attribute of the logged give-back failure
	}{
		{name: "an IP limiter that fails is a 500 before the email is counted or the DB read",
			email: &stubLimiter{}, ip: &stubLimiter{takeErr: storeDown}, password: "wrong",
			wantCode: apperror.CodeInternal, wantErr: storeDown, wantIP: []string{"Take " + ipKey}},
		{name: "an IP limiter that refuses is a 429 with the limiter's wait that leaves the email's budget alone, the right password too",
			email: &stubLimiter{}, ip: &stubLimiter{refuse: true}, password: "Passw0rd!",
			wantCode: apperror.CodeTooManyRequests, wantIP: []string{"Take " + ipKey}},
		{name: "an email limiter that fails is a 500 before the DB read, and the IP gets its token back",
			email: &stubLimiter{takeErr: storeDown}, ip: &stubLimiter{}, password: "wrong",
			wantCode: apperror.CodeInternal, wantErr: storeDown,
			wantEmail: []string{"Take " + emailKey}, wantIP: []string{"Take " + ipKey, "Return " + ipKey}},
		{name: "an email limiter that refuses is a 429 with the limiter's wait before the DB read, the right password too, and the IP gets its token back",
			email: &stubLimiter{refuse: true}, ip: &stubLimiter{}, password: "Passw0rd!",
			wantCode:  apperror.CodeTooManyRequests,
			wantEmail: []string{"Take " + emailKey}, wantIP: []string{"Take " + ipKey, "Return " + ipKey}},
		{name: "an account lookup that fails is a 500 and gives both tokens back (no password was tried)",
			email: &stubLimiter{}, ip: &stubLimiter{}, password: "Passw0rd!", lookupErr: storeDown,
			wantCode: apperror.CodeInternal, wantErr: storeDown,
			wantEmail: []string{"Take " + emailKey, "Return " + emailKey}, wantIP: []string{"Take " + ipKey, "Return " + ipKey}},
		{name: "a wrong password keeps both tokens",
			email: &stubLimiter{}, ip: &stubLimiter{}, password: "wrong", readsUser: true,
			wantCode:  apperror.CodeUnauthorized,
			wantEmail: []string{"Take " + emailKey}, wantIP: []string{"Take " + ipKey}},
		{name: "the right password refills the email's bucket and returns only this attempt's IP token",
			email: &stubLimiter{}, ip: &stubLimiter{}, password: "Passw0rd!", readsUser: true,
			wantEmail: []string{"Take " + emailKey, "Reset " + emailKey}, wantIP: []string{"Take " + ipKey, "Return " + ipKey}},
		{name: "the right password still logs in when the email's bucket can't be refilled, and it's logged",
			email: &stubLimiter{giveBackErr: storeDown}, ip: &stubLimiter{}, password: "Passw0rd!", readsUser: true,
			wantEmail: []string{"Take " + emailKey, "Reset " + emailKey}, wantIP: []string{"Take " + ipKey, "Return " + ipKey},
			wantLog: `"msg":"login: give back failure count failed"`, wantLimiterAt: `"limiter":"email"`},
		{name: "the right password still logs in when the IP token can't be returned, and it's logged",
			email: &stubLimiter{}, ip: &stubLimiter{giveBackErr: storeDown}, password: "Passw0rd!", readsUser: true,
			wantEmail: []string{"Take " + emailKey, "Reset " + emailKey}, wantIP: []string{"Take " + ipKey, "Return " + ipKey},
			wantLog: `"msg":"login: give back failure count failed"`, wantLimiterAt: `"limiter":"ip"`},
		{name: "an email refusal whose IP give-back fails is still a 429, logged",
			email: &stubLimiter{refuse: true}, ip: &stubLimiter{giveBackErr: storeDown}, password: "wrong",
			wantCode:  apperror.CodeTooManyRequests,
			wantEmail: []string{"Take " + emailKey}, wantIP: []string{"Take " + ipKey, "Return " + ipKey},
			wantLog: `"msg":"login: give back failure count failed"`, wantLimiterAt: `"limiter":"ip"`},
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
			q := sqlc.NewMockQuerier(ctrl)
			sq := authsharedtest.FoldingQuerier(ctrl)
			if tc.readsUser {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(active, nil)
			}
			if tc.lookupErr != nil {
				q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(sqlc.GetUserForLoginRow{}, tc.lookupErr)
			}
			if tc.wantCode.IsZero() {
				q.EXPECT().StartLoginChallenge(gomock.Any(), gomock.Any()).Return(int64(1), nil)
			}
			svc := NewService(q, sq, testEmailer(), Limiters{Send: wideSend(), Email: tc.email, IP: tc.ip}, testaccount.Accounts{})

			_, err = svc.Login(context.Background(), Request{Email: "jane@example.com", Password: tc.password}, testClient)
			require.Equal(t, tc.wantEmail, tc.email.calls, "email limiter calls")
			require.Equal(t, tc.wantIP, tc.ip.calls, "IP limiter calls")
			if tc.wantLog != "" {
				require.Contains(t, buf.String(), tc.wantLog)
				require.Contains(t, buf.String(), tc.wantLimiterAt)
			} else {
				require.NotContains(t, buf.String(), "give back failure count failed")
			}
			if tc.wantCode.IsZero() {
				require.NoError(t, err)
				return
			}
			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, tc.wantCode, appErr.Code)
			if tc.wantCode == apperror.CodeTooManyRequests {
				require.Equal(t, tooManyFailuresMessage, appErr.Message)
				require.Equal(t, time.Minute, appErr.RetryAfter, "the 429 carries the limiter's wait (Retry-After)")
			} else {
				require.Zero(t, appErr.RetryAfter, "only a 429 carries a wait")
			}
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			}
		})
	}
}

// TestService_Login_IPFailureLimit_U pins the per-IP cap on failed logins
// across emails (credential stuffing tries each email once), against an IP
// limiter of 3 failures per window.
func TestService_Login_IPFailureLimit_U(t *testing.T) {
	hash, err := password.Hash("Passw0rd!")
	require.NoError(t, err)
	jane := sqlc.GetUserForLoginRow{ID: 1, Name: "Jane", Email: "jane@example.com", PasswordHash: hash, Role: "user", IsActive: true}

	const attacker, office = "198.51.100.9", "192.0.2.50"
	// attempt is one login; a 429 attempt must not reach the DB.
	type attempt struct {
		ip, email, password string
		user                *sqlc.GetUserForLoginRow
		wantCode            apperror.Code // zero = success
	}
	wrong := func(ip, email string) attempt {
		return attempt{ip: ip, email: email, password: "wrong", user: &jane, wantCode: apperror.CodeUnauthorized}
	}
	unknown := func(ip, email string) attempt {
		return attempt{ip: ip, email: email, password: "x", wantCode: apperror.CodeUnauthorized}
	}
	right := func(ip string) attempt {
		return attempt{ip: ip, email: "jane@example.com", password: "Passw0rd!", user: &jane}
	}
	inactive := jane
	inactive.IsActive = false
	inactiveRight := func(ip string) attempt {
		return attempt{ip: ip, email: "jane@example.com", password: "Passw0rd!", user: &inactive, wantCode: middleware.CodeAccountInactive}
	}
	blocked := func(ip, email string) attempt {
		return attempt{ip: ip, email: email, password: "Passw0rd!", wantCode: apperror.CodeTooManyRequests}
	}

	testCases := []struct {
		name       string
		emailBurst int
		attempts   []attempt
	}{
		{name: "failures for different emails from one IP add up; past the cap every login from it is a 429, the right password too",
			emailBurst: 5,
			attempts: []attempt{unknown(attacker, "a@example.com"), unknown(attacker, "b@example.com"),
				wrong(attacker, "jane@example.com"), blocked(attacker, "jane@example.com"), blocked(attacker, "c@example.com")}},
		{name: "a right password gives its own IP token back, so successes never fill the IP's budget",
			emailBurst: 5,
			attempts: []attempt{right(office), right(office), right(office), right(office), right(office),
				wrong(office, "jane@example.com"), wrong(office, "jane@example.com"), unknown(office, "a@example.com"),
				blocked(office, "jane@example.com")}},
		{name: "a right password doesn't wipe the IP's failures (one real account can't reset an attacker's count)",
			emailBurst: 5,
			attempts: []attempt{unknown(attacker, "a@example.com"), unknown(attacker, "b@example.com"), right(attacker),
				unknown(attacker, "c@example.com"), blocked(attacker, "d@example.com")}},
		{name: "a deactivated account with the right password gives its IP token back too (it isn't a guess)",
			emailBurst: 5,
			attempts: []attempt{inactiveRight(office), inactiveRight(office), inactiveRight(office), inactiveRight(office),
				unknown(office, "a@example.com"), unknown(office, "b@example.com"), unknown(office, "c@example.com"),
				blocked(office, "d@example.com")}},
		{name: "another IP keeps its own count",
			emailBurst: 5,
			attempts: []attempt{unknown(attacker, "a@example.com"), unknown(attacker, "b@example.com"),
				unknown(attacker, "c@example.com"), blocked(attacker, "d@example.com"), right(office)}},
		{name: "hammering an email that is already locked doesn't spend the IP's budget",
			emailBurst: 1,
			attempts: []attempt{wrong(office, "jane@example.com"), blocked(office, "jane@example.com"),
				blocked(office, "jane@example.com"), blocked(office, "jane@example.com"), blocked(office, "jane@example.com"),
				unknown(office, "a@example.com"), unknown(office, "b@example.com"), blocked(office, "c@example.com")}},
		{name: "an IP past its cap doesn't spend the email's budget: the owner logs in from elsewhere",
			emailBurst: 1,
			attempts: []attempt{unknown(attacker, "a@example.com"), unknown(attacker, "b@example.com"),
				unknown(attacker, "c@example.com"), blocked(attacker, "jane@example.com"), blocked(attacker, "jane@example.com"),
				right(office)}},
		{name: "an IPv6 client is counted per /64, not per address",
			emailBurst: 5,
			attempts: []attempt{unknown("2001:db8:1:1::1", "a@example.com"), unknown("2001:db8:1:1::2", "b@example.com"),
				unknown("2001:db8:1:1:ffff::3", "c@example.com"), blocked("2001:db8:1:1::4", "d@example.com")}},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			sq := authsharedtest.FoldingQuerier(ctrl)
			svc := NewService(q, sq, testEmailer(), Limiters{Send: wideSend(),
				Email: ratelimit.NewMemory(ratelimit.Rate{Burst: tc.emailBurst, Per: time.Hour}),
				IP:    ratelimit.NewMemory(ratelimit.Rate{Burst: 3, Per: time.Hour}),
			}, testaccount.Accounts{})

			for i, a := range tc.attempts {
				if a.wantCode != apperror.CodeTooManyRequests {
					if a.user != nil {
						q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(*a.user, nil)
					} else {
						q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(sqlc.GetUserForLoginRow{}, sql.ErrNoRows)
					}
				}
				if a.wantCode.IsZero() {
					q.EXPECT().StartLoginChallenge(gomock.Any(), gomock.Any()).Return(int64(1), nil)
				}

				_, err := svc.Login(context.Background(), Request{Email: a.email, Password: a.password}, Client{IP: a.ip})
				if a.wantCode.IsZero() {
					require.NoError(t, err, "attempt %d", i)
					continue
				}
				var appErr *apperror.AppError
				require.ErrorAs(t, err, &appErr, "attempt %d", i)
				require.Equal(t, a.wantCode, appErr.Code, "attempt %d", i)
				if a.wantCode == apperror.CodeTooManyRequests {
					require.Equal(t, tooManyFailuresMessage, appErr.Message, "attempt %d", i)
					require.Positive(t, appErr.RetryAfter, "attempt %d: the 429 says how long to wait", i)
				}
			}
		})
	}
}

// TestService_Login_ParallelGuesses_U pins that parallel wrong guesses can't
// outrun either count — for one email, or for many emails from one IP: while
// every guess that got through is still in its (slow) bcrypt comparison, the
// rest are already 429s, so exactly the burst reach the comparison.
func TestService_Login_ParallelGuesses_U(t *testing.T) {
	active := sqlc.GetUserForLoginRow{ID: 1, Email: "jane@example.com", PasswordHash: "$2a$10$stored", IsActive: true}

	testCases := []struct {
		name         string
		emailBurst   int
		ipBurst      int
		manyEmails   bool // each guess for its own email, all from one IP
		parallel     int
		wantCompared int32
	}{
		{name: "20 parallel guesses for one email against 2 tries: 2 reach bcrypt, 18 are 429s",
			emailBurst: 2, ipBurst: 1000, parallel: 20, wantCompared: 2},
		{name: "3 parallel guesses for one email against 5 tries: all 3 reach bcrypt",
			emailBurst: 5, ipBurst: 1000, parallel: 3, wantCompared: 3},
		{name: "20 parallel guesses for 20 emails from one IP against 2 tries: 2 reach bcrypt, 18 are 429s",
			emailBurst: 5, ipBurst: 2, manyEmails: true, parallel: 20, wantCompared: 2},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(active, nil).AnyTimes()
			svc := NewService(q, authsharedtest.FoldingQuerier(ctrl), testEmailer(), Limiters{Send: wideSend(),
				Email: ratelimit.NewMemory(ratelimit.Rate{Burst: tc.emailBurst, Per: time.Hour}),
				IP:    ratelimit.NewMemory(ratelimit.Rate{Burst: tc.ipBurst, Per: time.Hour}),
			}, testaccount.Accounts{})

			// Every comparison blocks until release: the guesses that got
			// through are all "in bcrypt" while the others decide.
			var compared, tooMany, unauthorized atomic.Int32
			release := make(chan struct{})
			svc.(*service).verifyPassword = func(string, string) password.Match {
				compared.Add(1)
				<-release
				return password.Match{}
			}

			var wg sync.WaitGroup
			for i := range tc.parallel {
				email := "jane@example.com"
				if tc.manyEmails {
					email = fmt.Sprintf("user%d@example.com", i)
				}
				wg.Go(func() {
					_, err := svc.Login(context.Background(), Request{Email: email, Password: "guess"}, testClient)
					var appErr *apperror.AppError
					if errors.As(err, &appErr) {
						switch appErr.Code {
						case apperror.CodeTooManyRequests:
							tooMany.Add(1)
						case apperror.CodeUnauthorized:
							unauthorized.Add(1)
						}
					}
				})
			}
			require.Eventually(t, func() bool { return compared.Load()+tooMany.Load() == int32(tc.parallel) },
				5*time.Second, time.Millisecond, "every guess is either in bcrypt or refused")
			close(release)
			wg.Wait()

			require.Equal(t, tc.wantCompared, compared.Load())
			require.Equal(t, tc.wantCompared, unauthorized.Load())
			require.Equal(t, int32(tc.parallel)-tc.wantCompared, tooMany.Load())
		})
	}
}

func TestService_Login_FoldEmail_U(t *testing.T) {
	ipKey := ipFailureKey(testClient.IP)
	testCases := []struct {
		name           string
		ipRefuses      bool
		folded         string
		foldErr        error
		wantFold       bool
		wantCode       apperror.Code
		wantEmailCalls []string
		wantIPCalls    []string
	}{
		{name: "the per-email key is the email as Postgres folds it (the lookup's fold), not Go's ToLower",
			folded: "ƛjane@example.com", wantFold: true, wantCode: apperror.CodeUnauthorized,
			wantEmailCalls: []string{"Take login:ƛjane@example.com"}, wantIPCalls: []string{"Take " + ipKey}},
		{name: "a login the IP cap refuses never reaches the database, not even the fold",
			ipRefuses: true, wantCode: apperror.CodeTooManyRequests, wantIPCalls: []string{"Take " + ipKey}},
		{name: "a fold error is a 500 and gives the IP its token back (no password was tried)",
			foldErr: sql.ErrConnDone, wantFold: true, wantCode: apperror.CodeInternal,
			wantIPCalls: []string{"Take " + ipKey, "Return " + ipKey}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			sq := authsharedsqlc.NewMockQuerier(ctrl) // no FoldEmail expected unless wantFold
			if tc.wantFold {
				sq.EXPECT().FoldEmail(gomock.Any(), "ꟜJane@example.com").Return(tc.folded, tc.foldErr) // trimmed first
			}
			if tc.wantFold && tc.foldErr == nil {
				// the lookup gets the same trimmed email the fold got
				q.EXPECT().GetUserForLogin(gomock.Any(), "ꟜJane@example.com").Return(sqlc.GetUserForLoginRow{}, sql.ErrNoRows)
			}
			email, ip := &stubLimiter{}, &stubLimiter{refuse: tc.ipRefuses}
			svc := NewService(q, sq, testEmailer(), Limiters{Send: wideSend(), Email: email, IP: ip}, testaccount.Accounts{})

			_, err := svc.Login(context.Background(), Request{Email: "  ꟜJane@example.com ", Password: "Passw0rd!"}, testClient)
			var appErr *apperror.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, tc.wantCode, appErr.Code)
			require.Equal(t, tc.wantEmailCalls, email.calls)
			require.Equal(t, tc.wantIPCalls, ip.calls)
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

// TestService_Login_FailedCodeSendAlerts_U pins that login sends its code
// through the alerting path: with SMTP down nobody signs in, so a failed
// login-code email is an ops alert, not only a log line. The login itself
// still answers 202 (the send runs after the answer is decided).
func TestService_Login_FailedCodeSendAlerts_U(t *testing.T) {
	hash, err := password.Hash("Passw0rd!")
	require.NoError(t, err)
	active := sqlc.GetUserForLoginRow{ID: 9, Email: "jane@example.com", PasswordHash: hash, IsActive: true}

	testCases := []struct {
		name       string
		mailErr    error
		wantAlerts []string // titles
	}{
		{name: "a failed login-code email raises the LOGIN_CODE alert", mailErr: errors.New("smtp down"),
			wantAlerts: []string{"send email failed: LOGIN_CODE"}},
		{name: "a sent login-code email raises nothing"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
			defer slog.SetDefault(prev)

			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(active, nil)
			q.EXPECT().StartLoginChallenge(gomock.Any(), gomock.Any()).Return(int64(1), nil)
			alerts := &alertRecorder{}
			emailer := emailerOver(&mailer.Fake{Err: tc.mailErr})
			emailer.Alerts = alerts

			_, err := NewService(q, authsharedtest.FoldingQuerier(ctrl), emailer, wideLimits(), testaccount.Accounts{}).
				Login(context.Background(), Request{Email: "jane@example.com", Password: "Passw0rd!"}, testClient)
			require.NoError(t, err)
			var titles []string
			for _, a := range alerts.got {
				titles = append(titles, a.Title)
			}
			require.Equal(t, tc.wantAlerts, titles)
		})
	}
}

// TestService_Login_TestAccount_U pins decision 0023's test accounts at login:
// an account on LOGIN_OTP_TEST_ACCOUNTS gets the same challenge, keyed by its
// fixed code, and no email; the send is still counted; every other account
// still gets a random code by email.
func TestService_Login_TestAccount_U(t *testing.T) {
	hash, err := password.Hash("Passw0rd!")
	require.NoError(t, err)
	accounts, err := testaccount.Parse([]string{"qa@app.test:482913"})
	require.NoError(t, err)
	const token = "plain-token"

	testCases := []struct {
		name      string
		email     string // as typed at login
		wantCode  string // the code the challenge is keyed by
		wantMails int
		busy      bool // the login-code queue is full
	}{
		{name: "a test account (typed in another case): its fixed code, no email", email: "QA@App.test", wantCode: "482913"},
		{name: "a test account signs in even with the login-code queue full: it sends nothing, so needs no place",
			email: "qa@app.test", wantCode: "482913", busy: true},
		{name: "any other account: the random code, by email", email: "jane@app.test", wantCode: "111111", wantMails: 1},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			q.EXPECT().GetUserForLogin(gomock.Any(), tc.email).Return(sqlc.GetUserForLoginRow{ID: 4, Email: tc.email, PasswordHash: hash, IsActive: true}, nil)
			q.EXPECT().StartLoginChallenge(gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, arg sqlc.StartLoginChallengeParams) (int64, error) {
					require.True(t, authshared.LoginCodeMatches(arg.CodeHash, token, tc.wantCode), "keyed by the expected code")
					return 1, nil
				})
			mail := &mailer.Fake{}
			send := &stubLimiter{}
			limits := wideLimits()
			limits.Send = send
			emailer := emailerOver(mail)
			if tc.busy {
				emailer.Codes = workpool.Busy()
			}
			svc := NewService(q, authsharedtest.FoldingQuerier(ctrl), emailer, limits, accounts)
			svc.(*service).newToken = func() (string, string) { return token, "hash" }
			svc.(*service).newCode = func() string { return "111111" }

			got, err := svc.Login(context.Background(), Request{Email: tc.email, Password: "Passw0rd!"}, testClient)
			require.NoError(t, err)
			require.Equal(t, token, got.ChallengeToken)
			require.Len(t, mail.Sent(), tc.wantMails)
			require.Equal(t, []string{"Take otpsend:4"}, send.calls, "the send is counted for a test account too")
		})
	}
}

// TestService_Login_NotesLoginKey_U: every attempt that read the email notes
// the account's login key on its activity row (decision 0029), a failure the
// email's limit refuses included, so a burst on one account can alert; one
// refused before the email was read notes nothing.
func TestService_Login_NotesLoginKey_U(t *testing.T) {
	hash, err := password.Hash("Passw0rd!")
	require.NoError(t, err)
	active := sqlc.GetUserForLoginRow{ID: 1, Name: "Jane", Email: "jane@example.com", PasswordHash: hash, Role: "user", IsActive: true}
	testCases := []struct {
		name         string
		ipRefuses    bool
		emailRefuses bool
		foldErr      error
		user         *sqlc.GetUserForLoginRow // nil = unknown email
		password     string
		wantKey      string
	}{
		{name: "a wrong password notes the folded email's login key", user: &active, password: "wrong",
			wantKey: middleware.LoginKey("jane@example.com")},
		{name: "an unknown email notes its login key too", password: "Passw0rd!",
			wantKey: middleware.LoginKey("jane@example.com")},
		{name: "an attempt the email's limit refuses notes its login key", emailRefuses: true, password: "Passw0rd!",
			wantKey: middleware.LoginKey("jane@example.com")},
		{name: "an attempt the IP cap refuses notes nothing (the email was never read)", ipRefuses: true, password: "Passw0rd!"},
		{name: "a failed fold notes nothing", foldErr: sql.ErrConnDone, password: "Passw0rd!"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			q := sqlc.NewMockQuerier(ctrl)
			sq := authsharedsqlc.NewMockQuerier(ctrl)
			if !tc.ipRefuses {
				sq.EXPECT().FoldEmail(gomock.Any(), "Jane@Example.com").Return("jane@example.com", tc.foldErr)
			}
			if !tc.ipRefuses && !tc.emailRefuses && tc.foldErr == nil {
				if tc.user != nil {
					q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(*tc.user, nil)
				} else {
					q.EXPECT().GetUserForLogin(gomock.Any(), gomock.Any()).Return(sqlc.GetUserForLoginRow{}, sql.ErrNoRows)
				}
			}
			svc := NewService(q, sq, testEmailer(), Limiters{Send: wideSend(), Email: &stubLimiter{refuse: tc.emailRefuses},
				IP: &stubLimiter{refuse: tc.ipRefuses}}, testaccount.Accounts{})

			gin.SetMode(gin.TestMode)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			note := &middleware.ActivityNote{}
			c.Set(middleware.ActivityNoteKey, note) // as middleware.ActivityLog leaves it
			_, err := svc.Login(c, Request{Email: "Jane@Example.com", Password: tc.password}, testClient)
			require.Error(t, err)
			require.Equal(t, tc.wantKey, note.LoginKey())
		})
	}
}
