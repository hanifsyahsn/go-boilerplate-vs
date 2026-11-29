package login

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

func TestHandler_Login_U(t *testing.T) {
	require.NoError(t, validation.RegisterGinValidators())

	exp := time.Now().Add(5 * time.Minute)
	ok := authshared.LoginChallengeResource{ID: "8b0c2f4e-1111-4222-8333-944455556666", ChallengeToken: "tok",
		EmailMasked: "j***@example.com", ExpiresAt: exp, ResendAvailableAt: exp, ResendsLeft: 3}

	doc := func(attrs string) string { return `{"data":{"type":"sessions","attributes":` + attrs + `}}` }

	testCases := []struct {
		name          string
		query         string
		body          string
		stub          func(s *MockS)
		wantCode      int
		wantInBody    []string
		wantNotInBody []string
	}{
		{
			name: "right password: 202 with the challenge as data (token, masked email, resends left), no token in meta and no cookie; the service gets the client's IP",
			body: doc(`{"email":"jane@example.com","password":"Passw0rd!"}`),
			stub: func(s *MockS) {
				s.EXPECT().Login(gomock.Any(), Request{Email: "jane@example.com", Password: "Passw0rd!"},
					Client{IP: "192.0.2.1"}).Return(ok, nil)
			},
			wantCode: http.StatusAccepted,
			wantInBody: []string{`"data":{"type":"login-challenges","id":"8b0c2f4e-1111-4222-8333-944455556666"`,
				`"challenge_token":"tok"`, `"email_masked":"j***@example.com"`, `"resends_left":3`},
			wantNotInBody: []string{"access_token", "refresh_token", `"meta"`},
		},
		{
			name:       "missing password",
			body:       doc(`{"email":"jane@example.com"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{"Password is required.", `"pointer":"/data/attributes/password"`},
		},
		{
			name:     "a password over 72 bytes is a 422 (none that long can be registered)",
			body:     doc(`{"email":"jane@example.com","password":"` + strings.Repeat("é", 37) + `"}`),
			stub:     func(s *MockS) {},
			wantCode: http.StatusUnprocessableEntity,
			wantInBody: []string{`"code":"unprocessable_entity"`, "Password must be at most 72 bytes (accented letters, non-Latin scripts and emoji take more than one byte each).",
				`"pointer":"/data/attributes/password"`},
		},
		{
			name: "a password with an unassigned code point reaches the service: a checked password is never refused for it",
			body: doc(`{"email":"jane@example.com","password":"Passw0rd` + "\u0378" + `"}`),
			stub: func(s *MockS) {
				s.EXPECT().Login(gomock.Any(), Request{Email: "jane@example.com", Password: "Passw0rd\u0378"}, gomock.Any()).Return(ok, nil)
			},
			wantCode: http.StatusAccepted,
		},
		{
			name: "a 72-byte password reaches the service",
			body: doc(`{"email":"jane@example.com","password":"` + strings.Repeat("é", 36) + `"}`),
			stub: func(s *MockS) {
				s.EXPECT().Login(gomock.Any(), Request{Email: "jane@example.com", Password: strings.Repeat("é", 36)}, gomock.Any()).Return(ok, nil)
			},
			wantCode: http.StatusAccepted,
		},
		{
			name: "36 decomposed é (108 bytes as a Mac sends them, 72 in NFC) reach the service as sent: the limit counts the NFC form",
			body: doc(`{"email":"jane@example.com","password":"` + strings.Repeat("e\u0301", 36) + `"}`),
			stub: func(s *MockS) {
				s.EXPECT().Login(gomock.Any(), Request{Email: "jane@example.com", Password: strings.Repeat("e\u0301", 36)}, gomock.Any()).Return(ok, nil)
			},
			wantCode: http.StatusAccepted,
		},
		{
			name: "20 क़ (60 bytes sent, 120 in NFC) reach the service: a hash made before NFC from them can still sign in",
			body: doc(`{"email":"jane@example.com","password":"` + strings.Repeat("\u0958", 20) + `"}`),
			stub: func(s *MockS) {
				s.EXPECT().Login(gomock.Any(), Request{Email: "jane@example.com", Password: strings.Repeat("\u0958", 20)}, gomock.Any()).Return(ok, nil)
			},
			wantCode: http.StatusAccepted,
		},
		{
			name:     "plain JSON is not a document: 400",
			body:     `{"email":"jane@example.com","password":"Passw0rd!"}`,
			stub:     func(s *MockS) {},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "a users document is the wrong type: 409",
			body:     `{"data":{"type":"users","attributes":{"email":"jane@example.com","password":"x"}}}`,
			stub:     func(s *MockS) {},
			wantCode: http.StatusConflict,
		},
		{
			name: "wrong credentials: 401, no cookies",
			body: doc(`{"email":"jane@example.com","password":"wrong"}`),
			stub: func(s *MockS) {
				s.EXPECT().Login(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(authshared.LoginChallengeResource{}, apperror.New(apperror.CodeUnauthorized, invalidCredentialsMessage, nil))
			},
			wantCode:   http.StatusUnauthorized,
			wantInBody: []string{invalidCredentialsMessage},
		},
		{
			name: "service generic error",
			body: doc(`{"email":"jane@example.com","password":"x"}`),
			stub: func(s *MockS) {
				s.EXPECT().Login(gomock.Any(), gomock.Any(), gomock.Any()).Return(authshared.LoginChallengeResource{}, errors.New("boom"))
			},
			wantCode: http.StatusInternalServerError,
		},
		{
			name:       "an unsupported query parameter is a 400 before the body is read or the service runs",
			query:      "?include=anything",
			body:       `{"data":{"type":"sessions","attributes":{}}}`,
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
			Route(r.Group("/api"), NewHandler(svc))

			req := httptest.NewRequest(http.MethodPost, "/api/auth/login"+tc.query, strings.NewReader(tc.body)) // RemoteAddr 192.0.2.1
			req.Header.Set("User-Agent", "test-agent/1.0")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			for _, s := range tc.wantInBody {
				require.Contains(t, w.Body.String(), s)
			}

			for _, s := range tc.wantNotInBody {
				require.NotContains(t, w.Body.String(), s)
			}
			require.Empty(t, w.Result().Cookies(), "login never sets a cookie: the session starts at the code")
		})
	}
}
