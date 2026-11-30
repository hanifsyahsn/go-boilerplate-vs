package loginotpresend

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang/mock/gomock"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/validation"
	"github.com/stretchr/testify/require"
)

func TestHandler_Resend_U(t *testing.T) {
	require.NoError(t, validation.RegisterGinValidators())
	exp := time.Now().Add(5 * time.Minute)
	ok := authshared.LoginChallengeResource{ID: "8b0c2f4e-1111-4222-8333-944455556666", ChallengeToken: "tok",
		EmailMasked: "j***@example.com", ExpiresAt: exp, ResendAvailableAt: exp, ResendsLeft: 2}
	doc := func(attrs string) string { return `{"data":{"type":"login-otp-resends","attributes":` + attrs + `}}` }

	testCases := []struct {
		name       string
		query      string
		body       string
		stub       func(s *MockS)
		wantCode   int
		wantInBody []string
	}{
		{name: "a resend: 200 with the updated challenge (same token, resends left)",
			body: doc(`{"challenge_token":"tok"}`),
			stub: func(s *MockS) {
				s.EXPECT().Resend(gomock.Any(), Request{ChallengeToken: "tok"}).Return(ok, nil)
			},
			wantCode:   http.StatusOK,
			wantInBody: []string{`"type":"login-challenges"`, `"challenge_token":"tok"`, `"resends_left":2`}},
		{name: "a missing token: 422 on it", body: doc(`{}`), stub: func(s *MockS) {},
			wantCode: http.StatusUnprocessableEntity, wantInBody: []string{"Challenge token is required.", `"pointer":"/data/attributes/challenge_token"`}},
		{name: "a token longer than any we issue: 422", body: doc(`{"challenge_token":"` + strings.Repeat("a", 65) + `"}`), stub: func(s *MockS) {},
			wantCode: http.StatusUnprocessableEntity},
		{name: "the wrong type: 409", body: `{"data":{"type":"sessions","attributes":{"challenge_token":"tok"}}}`, stub: func(s *MockS) {},
			wantCode: http.StatusConflict},
		{name: "an unsupported query parameter: 400 before the service", query: "?include=x", body: doc(`{"challenge_token":"tok"}`),
			stub: func(s *MockS) {}, wantCode: http.StatusBadRequest, wantInBody: []string{`"parameter":"include"`}},
		{name: "the service's 422 passes through",
			body: doc(`{"challenge_token":"tok"}`),
			stub: func(s *MockS) {
				s.EXPECT().Resend(gomock.Any(), gomock.Any()).Return(authshared.LoginChallengeResource{},
					apperror.New(CodeResendLimit, ResendLimitMessage, nil).WithPointer("/data/attributes/challenge_token"))
			},
			wantCode: http.StatusUnprocessableEntity, wantInBody: []string{`"code":"resend_limit_reached"`, ResendLimitMessage}},
		{name: "a plain error: 500", body: doc(`{"challenge_token":"tok"}`),
			stub: func(s *MockS) {
				s.EXPECT().Resend(gomock.Any(), gomock.Any()).Return(authshared.LoginChallengeResource{}, errors.New("boom"))
			},
			wantCode: http.StatusInternalServerError},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			svc := NewMockS(ctrl)
			tc.stub(svc)
			r := gin.New()
			Route(r.Group("/api"), NewHandler(svc))

			req := httptest.NewRequest(http.MethodPost, "/api/auth/login-otp-resends"+tc.query, strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			for _, s := range tc.wantInBody {
				require.Contains(t, w.Body.String(), s)
			}
			require.Empty(t, w.Result().Cookies())
		})
	}
}
