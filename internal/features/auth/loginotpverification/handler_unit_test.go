package loginotpverification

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
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	internalsharedconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/validation"
	"github.com/stretchr/testify/require"
)

func TestHandler_Verify_U(t *testing.T) {
	require.NoError(t, validation.RegisterGinValidators())

	exp := time.Now().Add(time.Hour)
	ok := Result{
		User:   authshared.UserResource{ID: "1", Name: "Jane", Email: "jane@example.com", Role: "user"},
		Tokens: jwttoken.Pair{AccessToken: "acc", AccessTokenExpiresAt: exp, RefreshToken: "ref", RefreshTokenExpiresAt: exp},
	}
	doc := func(attrs string) string {
		return `{"data":{"type":"login-otp-verifications","attributes":` + attrs + `}}`
	}

	testCases := []struct {
		name        string
		query       string
		body        string
		stub        func(s *MockS)
		wantCode    int
		wantInBody  []string
		wantCookies bool
	}{
		{
			name: "the right code: both cookies set, the account as data, the tokens in meta; the service gets the client's IP and user agent",
			body: doc(`{"challenge_token":"tok","code":"012345"}`),
			stub: func(s *MockS) {
				s.EXPECT().Verify(gomock.Any(), Request{ChallengeToken: "tok", Code: "012345"},
					Client{IP: "192.0.2.1", UserAgent: "test-agent/1.0"}).Return(ok, nil)
			},
			wantCode:    http.StatusOK,
			wantInBody:  []string{`"data":{"type":"users","id":"1"`, `"access_token":"acc"`, `"refresh_token":"ref"`},
			wantCookies: true,
		},
		{
			name:       "a missing code: 422 on the code",
			body:       doc(`{"challenge_token":"tok"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{"Code is required.", `"pointer":"/data/attributes/code"`},
		},
		{
			name:       "a five-digit code: 422, the service never runs",
			body:       doc(`{"challenge_token":"tok","code":"12345"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{"Code must be exactly 6 characters long.", `"pointer":"/data/attributes/code"`},
		},
		{
			name:       "a code with a non-digit: 422",
			body:       doc(`{"challenge_token":"tok","code":"12345a"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{"Code must contain only digits.", `"pointer":"/data/attributes/code"`},
		},
		{
			name:       "a signed code (+12345) is not a code: 422",
			body:       doc(`{"challenge_token":"tok","code":"+12345"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{"Code must contain only digits."},
		},
		{
			name:       "a missing challenge token: 422 on it",
			body:       doc(`{"code":"123456"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{"Challenge token is required.", `"pointer":"/data/attributes/challenge_token"`},
		},
		{
			name:       "a challenge token longer than any we issue: 422",
			body:       doc(`{"challenge_token":"` + strings.Repeat("a", 65) + `","code":"123456"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{`"pointer":"/data/attributes/challenge_token"`},
		},
		{
			name:     "a sessions document is the wrong type: 409",
			body:     `{"data":{"type":"sessions","attributes":{"challenge_token":"tok","code":"123456"}}}`,
			stub:     func(s *MockS) {},
			wantCode: http.StatusConflict,
		},
		{
			name: "a wrong code: the service's 422 passes through, no cookies",
			body: doc(`{"challenge_token":"tok","code":"123456"}`),
			stub: func(s *MockS) {
				s.EXPECT().Verify(gomock.Any(), gomock.Any(), gomock.Any()).Return(Result{},
					apperror.New(authshared.CodeWrongCode, authshared.WrongCodeMessage, nil).WithPointer("/data/attributes/code"))
			},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{`"code":"wrong_code"`, authshared.WrongCodeMessage},
		},
		{
			name: "a plain error: 500",
			body: doc(`{"challenge_token":"tok","code":"123456"}`),
			stub: func(s *MockS) {
				s.EXPECT().Verify(gomock.Any(), gomock.Any(), gomock.Any()).Return(Result{}, errors.New("boom"))
			},
			wantCode: http.StatusInternalServerError,
		},
		{
			name:       "an unsupported query parameter is a 400 before the body is read or the service runs",
			query:      "?include=anything",
			body:       `{"data":{"type":"login-otp-verifications","attributes":{}}}`,
			stub:       func(s *MockS) {},
			wantCode:   http.StatusBadRequest,
			wantInBody: []string{`"parameter":"include"`},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			svc := NewMockS(ctrl)
			tc.stub(svc)

			r := gin.New()
			Route(r.Group("/api"), NewHandler(svc, authshared.CookieConfig{}))

			req := httptest.NewRequest(http.MethodPost, "/api/auth/login-otp-verifications"+tc.query, strings.NewReader(tc.body)) // RemoteAddr 192.0.2.1
			req.Header.Set("User-Agent", "test-agent/1.0")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			for _, s := range tc.wantInBody {
				require.Contains(t, w.Body.String(), s)
			}
			cookies := map[string]string{}
			for _, ck := range w.Result().Cookies() {
				cookies[ck.Name] = ck.Value
			}
			if tc.wantCookies {
				require.Equal(t, "acc", cookies[internalsharedconstant.AccessTokenCookieKey])
				require.Equal(t, "ref", cookies[internalsharedconstant.RefreshTokenCookieKey])
			} else {
				require.Empty(t, cookies)
			}
		})
	}
}
