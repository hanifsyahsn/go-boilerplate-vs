package register

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/golang/mock/gomock"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/apperror"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/validation"
	"github.com/stretchr/testify/require"
)

func TestHandler_Register_U(t *testing.T) {
	require.NoError(t, validation.RegisterGinValidators())

	doc := func(attrs string) string { return `{"data":{"type":"users","attributes":` + attrs + `}}` }
	valid := doc(`{"name":"Jane","email":"jane@example.com","password":"Passw0rd!"}`)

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
			name: "accepted: a meta-only document with the one message, no account resource, never the password",
			body: valid,
			stub: func(s *MockS) {
				s.EXPECT().Register(gomock.Any(), Request{Name: "Jane", Email: "jane@example.com", Password: "Passw0rd!"}).
					Return(nil)
			},
			wantCode:      http.StatusAccepted,
			wantInBody:    []string{`{"jsonapi":{"version":"1.1"},"meta":{"message":"` + AcceptedMessage + `"},"links":{"self":"/api/auth/register"}}`},
			wantNotInBody: []string{"Passw0rd!", `"data"`, `"type":"users"`},
		},
		{
			name:       "an invalid email points at it",
			body:       doc(`{"name":"Jane","email":"nope","password":"Passw0rd!"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{"Email must be a valid email address.", `"pointer":"/data/attributes/email"`},
		},
		{
			name:       "a short password",
			body:       doc(`{"name":"Jane","email":"jane@example.com","password":"short"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{"Password must be at least 8 characters long."},
		},
		{
			name:     "5 accented letters (10 bytes, only 5 characters) are still too short: min=8 counts characters, not bytes",
			body:     doc(`{"name":"Jane","email":"jane@example.com","password":"` + strings.Repeat("é", 5) + `"}`),
			stub:     func(s *MockS) {},
			wantCode: http.StatusUnprocessableEntity,
			wantInBody: []string{"Password must be at least 8 characters long.",
				`"pointer":"/data/attributes/password"`},
		},
		{
			name: "8 accented letters (8 characters, 16 bytes) are long enough",
			body: doc(`{"name":"Jane","email":"jane@example.com","password":"` + strings.Repeat("é", 8) + `"}`),
			stub: func(s *MockS) {
				s.EXPECT().Register(gomock.Any(), Request{Name: "Jane", Email: "jane@example.com", Password: strings.Repeat("é", 8)}).
					Return(nil)
			},
			wantCode: http.StatusAccepted,
		},
		{
			name: "a 72-byte password (72 plain letters) is accepted",
			body: doc(`{"name":"Jane","email":"jane@example.com","password":"` + strings.Repeat("a", 72) + `"}`),
			stub: func(s *MockS) {
				s.EXPECT().Register(gomock.Any(), Request{Name: "Jane", Email: "jane@example.com", Password: strings.Repeat("a", 72)}).
					Return(nil)
			},
			wantCode: http.StatusAccepted,
		},
		{
			name:     "a 73-byte password is a 422 before the service",
			body:     doc(`{"name":"Jane","email":"jane@example.com","password":"` + strings.Repeat("a", 73) + `"}`),
			stub:     func(s *MockS) {},
			wantCode: http.StatusUnprocessableEntity,
			wantInBody: []string{`"code":"unprocessable_entity"`, "Password must be at most 72 bytes (accented letters, non-Latin scripts and emoji take more than one byte each).",
				`"pointer":"/data/attributes/password"`},
		},
		{
			name: "36 decomposed é (108 bytes as a Mac sends them, 72 in NFC) reach the service: the limit counts the NFC form",
			body: doc(`{"name":"Jane","email":"jane@example.com","password":"` + strings.Repeat("e\u0301", 36) + `"}`),
			stub: func(s *MockS) {
				s.EXPECT().Register(gomock.Any(), Request{Name: "Jane", Email: "jane@example.com", Password: strings.Repeat("e\u0301", 36)}).
					Return(nil)
			},
			wantCode: http.StatusAccepted,
		},
		{
			name:     "13 क़ (39 bytes as sent, 78 in NFC) are a 422, never reaching bcrypt's 500",
			body:     doc(`{"name":"Jane","email":"jane@example.com","password":"` + strings.Repeat("\u0958", 13) + `"}`),
			stub:     func(s *MockS) {},
			wantCode: http.StatusUnprocessableEntity,
			wantInBody: []string{`"code":"unprocessable_entity"`, "Password must be at most 72 bytes",
				`"pointer":"/data/attributes/password"`},
		},
		{
			name:     "40 accented letters (40 characters, 80 bytes) are a 422, never reaching bcrypt's 500",
			body:     doc(`{"name":"Jane","email":"jane@example.com","password":"` + strings.Repeat("é", 40) + `"}`),
			stub:     func(s *MockS) {},
			wantCode: http.StatusUnprocessableEntity,
			wantInBody: []string{`"code":"unprocessable_entity"`, "Password must be at most 72 bytes (accented letters, non-Latin scripts and emoji take more than one byte each).",
				`"pointer":"/data/attributes/password"`},
		},
		{
			name:     "a password over 72 bytes that also holds an unassigned code point gets only the 72-byte 422: the length is checked before the scan",
			body:     doc(`{"name":"Jane","email":"jane@example.com","password":"` + strings.Repeat("a", 73) + "\u0378" + `"}`),
			stub:     func(s *MockS) {},
			wantCode: http.StatusUnprocessableEntity,
			wantInBody: []string{`"code":"unprocessable_entity"`, "Password must be at most 72 bytes",
				`"pointer":"/data/attributes/password"`},
			wantNotInBody: []string{"isn't in Unicode yet"},
		},
		{
			name:     "a password with a code point Unicode hasn't assigned yet (U+0378) is a 422 before the service",
			body:     doc(`{"name":"Jane","email":"jane@example.com","password":"Passw0rd` + "\u0378" + `"}`),
			stub:     func(s *MockS) {},
			wantCode: http.StatusUnprocessableEntity,
			wantInBody: []string{`"code":"unprocessable_entity"`, "Password contains a character that isn't in Unicode yet; remove it.",
				`"pointer":"/data/attributes/password"`},
		},
		{
			name: "an emoji password with joiners and a variation selector reaches the service: only unassigned code points are refused",
			body: doc(`{"name":"Jane","email":"jane@example.com","password":"Passw0rd` + "\u2764\ufe0f\U0001f468\u200d\U0001f469\u200d\U0001f467" + `"}`),
			stub: func(s *MockS) {
				s.EXPECT().Register(gomock.Any(), Request{Name: "Jane", Email: "jane@example.com",
					Password: "Passw0rd\u2764\ufe0f\U0001f468\u200d\U0001f469\u200d\U0001f467"}).
					Return(nil)
			},
			wantCode: http.StatusAccepted,
		},
		{
			name:       "the role can't be chosen: 403",
			body:       doc(`{"name":"Jane","email":"jane@example.com","password":"Passw0rd!","role":"admin"}`),
			stub:       func(s *MockS) {},
			wantCode:   http.StatusForbidden,
			wantInBody: []string{`"pointer":"/data/attributes/role"`},
		},
		{
			name:     "another resource type: 409",
			body:     `{"data":{"type":"sessions","attributes":{}}}`,
			stub:     func(s *MockS) {},
			wantCode: http.StatusConflict,
		},
		{
			name: "the service's 422 (a reserved .test email) passes through with its pointer",
			body: valid,
			stub: func(s *MockS) {
				s.EXPECT().Register(gomock.Any(), gomock.Any()).
					Return(apperror.New(apperror.CodeUnprocessableEntity, ReservedEmailMessage, nil).WithPointer("/data/attributes/email"))
			},
			wantCode:   http.StatusUnprocessableEntity,
			wantInBody: []string{ReservedEmailMessage, `"pointer":"/data/attributes/email"`},
		},
		{
			name:       "a sparse fieldset is a 400 before the service: the answer has no resource to trim",
			query:      "?fields[users]=name",
			body:       valid,
			stub:       func(s *MockS) {},
			wantCode:   http.StatusBadRequest,
			wantInBody: []string{`"parameter":"fields[users]"`},
		},
		{
			name: "service generic error",
			body: valid,
			stub: func(s *MockS) {
				s.EXPECT().Register(gomock.Any(), gomock.Any()).Return(errors.New("boom"))
			},
			wantCode: http.StatusInternalServerError,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			svc := NewMockS(ctrl)
			tc.stub(svc)

			r := gin.New()
			Route(r.Group("/api"), NewHandler(svc))

			req := httptest.NewRequest(http.MethodPost, "/api/auth/register"+tc.query, strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			for _, s := range tc.wantInBody {
				require.Contains(t, w.Body.String(), s)
			}
			for _, s := range tc.wantNotInBody {
				require.NotContains(t, w.Body.String(), s)
			}
		})
	}
}
