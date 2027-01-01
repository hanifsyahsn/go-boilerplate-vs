package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/activitylog"
	activitylogsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/activitylog/sqlc"
	adminuser "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/admin/user"
	adminusersqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/admin/user/sqlc"
	authemailverification "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/emailverification"
	authemailverificationrequest "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/emailverificationrequest"
	authemailverificationrequestsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/emailverificationrequest/sqlc"
	authlogin "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/login"
	authloginsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/login/sqlc"
	authloginotpresend "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpresend"
	authloginotpverification "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/loginotpverification"
	authlogout "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/logout"
	authlogoutsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/logout/sqlc"
	authpasswordchange "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordchange"
	authpasswordchangesqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordchange/sqlc"
	authpasswordreset "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordreset"
	authpasswordresetrequest "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/passwordresetrequest"
	authrefresh "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/refresh"
	authregister "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/register"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	authsharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/features/me"
	mesqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/me/sqlc"
	createnote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/create"
	createnotesqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/create/sqlc"
	deletenote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/delete"
	detailnote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/detail"
	listnote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/list"
	listnotesqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/list/sqlc"
	notesharedsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/shared/sqlc"
	updatenote "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/note/update"
	sessionlist "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/session/list"
	sessionlistsqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/session/list/sqlc"
	sessionrevoke "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/session/revoke"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/db/pgdriver"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/mailer"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware"
	middlewaresqlc "github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/middleware/sqlc"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/ratelimit"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/workpool"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testaccount"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/testhelper"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/validation"
	"github.com/stretchr/testify/require"
)

// newIntegrationRouter wires every slice exactly like cmd/api/main.go, but on
// the test container's database, a throwaway ES256 key and a fake mailer that
// sends inline (the returned one, for the email flows).
func newIntegrationRouter(t *testing.T, db *sql.DB) (*gin.Engine, *mailer.Fake, *activitylog.Recorder) {
	t.Helper()

	require.NoError(t, validation.RegisterGinValidators())

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tokenMaker, err := jwttoken.NewTokenMakerES256(key, &key.PublicKey, nil, "test-client", "test-issuer")
	require.NoError(t, err)

	const accessTTL, refreshTTL, untrustedTTL = 15 * time.Minute, 24 * time.Hour, 24 * time.Hour
	// testLimit keeps the rate limits out of the way: these flows log in many
	// times from httptest's one address. The limits themselves are unit-tested.
	const testLimit = 1000
	cookies := authshared.CookieConfig{}
	authSharedQuerier := authsharedsqlc.New(db)
	noteSharedQuerier := notesharedsqlc.New(db)
	mail := &mailer.Fake{}
	activity := activitylog.NewRecorder(activitylogsqlc.New(db))
	testAccounts, err := testaccount.Parse([]string{"qa@app.test:482913"})
	require.NoError(t, err)
	emailer := authshared.Emailer{Mailer: mail, AppBaseURL: "https://app.example.com",
		Jobs: workpool.Inline(), Codes: workpool.Inline()}

	handlers := Handlers{
		Register: authregister.NewHandler(authregister.NewService(authregister.NewStore(db), authSharedQuerier,
			ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}), emailer)),
		Login: authlogin.NewHandler(authlogin.NewService(authloginsqlc.New(db), authSharedQuerier, emailer,
			authlogin.Limiters{
				Email: ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}),
				IP:    ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}),
				Send:  ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}),
			}, testAccounts)),
		LoginOTPResend: authloginotpresend.NewHandler(authloginotpresend.NewService(authloginotpresend.NewStore(db), emailer,
			ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}), testAccounts)),
		LoginOTPVerification: authloginotpverification.NewHandler(
			authloginotpverification.NewService(authloginotpverification.NewStore(db), tokenMaker, accessTTL, refreshTTL, untrustedTTL,
				ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}), testAccounts, nil),
			cookies,
		),
		Refresh: authrefresh.NewHandler(
			authrefresh.NewService(authrefresh.NewStore(db), tokenMaker, accessTTL, refreshTTL),
			cookies,
		),
		PasswordResetRequest: authpasswordresetrequest.NewHandler(authpasswordresetrequest.NewService(
			authSharedQuerier, authpasswordresetrequest.NewStore(db),
			ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}), emailer)),
		EmailVerification: authemailverification.NewHandler(authemailverification.NewService(authemailverification.NewStore(db))),
		EmailVerificationRequest: authemailverificationrequest.NewHandler(authemailverificationrequest.NewService(
			authemailverificationrequestsqlc.New(db), authemailverificationrequest.NewStore(db),
			ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}), emailer)),
		PasswordChange: authpasswordchange.NewHandler(authpasswordchange.NewService(authpasswordchangesqlc.New(db),
			authpasswordchange.NewStore(db), ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}), emailer)),
		PasswordReset: authpasswordreset.NewHandler(authpasswordreset.NewService(authpasswordreset.NewStore(db), emailer)),
		Logout:        authlogout.NewHandler(authlogout.NewService(authlogoutsqlc.New(db), authlogout.NewStore(db), tokenMaker), cookies),

		Me: me.NewHandler(me.NewService(mesqlc.New(db))),

		ListSessions:  sessionlist.NewHandler(sessionlist.NewService(sessionlistsqlc.New(db))),
		RevokeSession: sessionrevoke.NewHandler(sessionrevoke.NewService(sessionrevoke.NewStore(db)), cookies),

		CreateNote: createnote.NewHandler(createnote.NewService(noteSharedQuerier, createnotesqlc.New(db))),
		ListNote:   listnote.NewHandler(listnote.NewService(listnotesqlc.New(db))),
		DetailNote: detailnote.NewHandler(detailnote.NewService(noteSharedQuerier)),
		UpdateNote: updatenote.NewHandler(updatenote.NewService(updatenote.NewStore(db))),
		DeleteNote: deletenote.NewHandler(deletenote.NewService(deletenote.NewStore(db))),

		AdminUser: adminuser.NewHandler(adminuser.NewService(adminusersqlc.New(db), adminuser.NewStore(db))),
		Ready:     DBReady(db),
	}

	r, err := NewRouter("test-version", tokenMaker, middlewaresqlc.New(db), handlers,
		Security{
			AuthIPLimit:   ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}),
			PublicIPLimit: ratelimit.NewMemory(ratelimit.Rate{Burst: testLimit, Per: time.Minute}),

			ActivityRecorder: activity,
		})
	require.NoError(t, err)
	return r, mail, activity
}

// apiClient sends JSON:API requests to the router in-process.
type apiClient struct {
	t      *testing.T
	router *gin.Engine
	// mail is the router's fake mailer: the login codes are read from it.
	mail *mailer.Fake
}

type apiResponse struct {
	Code   int
	Header http.Header
	Body   map[string]any
}

// do sends one request; body (when set) goes as application/vnd.api+json and
// token (when set) as a bearer access token.
func (c apiClient) do(method, path, body, token string) apiResponse {
	c.t.Helper()

	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Accept", "application/vnd.api+json")
	if body != "" {
		req.Header.Set("Content-Type", "application/vnd.api+json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	rec := httptest.NewRecorder()
	c.router.ServeHTTP(rec, req)

	res := apiResponse{Code: rec.Code, Header: rec.Header()}
	if rec.Body.Len() > 0 {
		require.NoError(c.t, json.Unmarshal(rec.Body.Bytes(), &res.Body), "body: %s", rec.Body.String())
	}
	return res
}

// login signs in with the seeded default password and returns the access token.
func (c apiClient) login(email string) string {
	c.t.Helper()
	access, _ := c.loginPair(email)
	return access
}

// loginPair signs in with the seeded default password and returns the access
// and the refresh token.
func (c apiClient) loginPair(email string) (access, refresh string) {
	c.t.Helper()
	return c.loginWith(email, testhelper.DefaultPassword)
}

// codeIn is the 6-digit code of a login-code email.
var codeIn = regexp.MustCompile(`code is (\d{6})\.`)

// loginWith signs in the way every client does (decision 0023): the password
// opens a challenge (202), the code from the email closes it (200, tokens).
// This client is a non-browser one (bearer tokens, no cookie jar), so it asks
// for the tokens in the body (decision 0045).
func (c apiClient) loginWith(email, password string) (access, refresh string) {
	c.t.Helper()

	challengeToken, code := c.startLoginWith(email, password)
	res := c.do(http.MethodPost, "/api/auth/login-otp-verifications", verifyBodyDelivery(challengeToken, code, "body"), "")
	require.Equal(c.t, http.StatusOK, res.Code, "verify: %v", res.Body)
	meta := res.Body["meta"].(map[string]any)
	return meta["access_token"].(string), meta["refresh_token"].(string)
}

// startLogin is login step 1 with the seeded default password: the challenge
// token (202) and the code from the email.
func (c apiClient) startLogin(email string) (challengeToken, code string) {
	c.t.Helper()
	return c.startLoginWith(email, testhelper.DefaultPassword)
}

func (c apiClient) startLoginWith(email, password string) (challengeToken, code string) {
	c.t.Helper()

	res := c.do(http.MethodPost, "/api/auth/login",
		`{"data":{"type":"sessions","attributes":{"email":"`+email+`","password":"`+password+`"}}}`, "")
	require.Equal(c.t, http.StatusAccepted, res.Code, "login: %v", res.Body)
	return dataAttr(c.t, res, "challenge_token").(string), c.lastCode()
}

// lastCode is the code of the last email sent, which must be a sign-in code.
func (c apiClient) lastCode() string {
	c.t.Helper()
	sent := c.mail.Sent()
	last := sent[len(sent)-1]
	require.Equal(c.t, "Your sign-in code", last.Subject)
	code := codeIn.FindStringSubmatch(last.Text)
	require.Len(c.t, code, 2, "the email carries the code")
	return code[1]
}

func verifyBody(challengeToken, code string) string {
	return `{"data":{"type":"login-otp-verifications","attributes":{"challenge_token":"` + challengeToken + `","code":"` + code + `"}}}`
}

// verifyBodyDelivery is verifyBody with a token_delivery attribute (decision 0045).
func verifyBodyDelivery(challengeToken, code, delivery string) string {
	return `{"data":{"type":"login-otp-verifications","attributes":{"challenge_token":"` + challengeToken + `","code":"` + code +
		`","token_delivery":"` + delivery + `"}}}`
}

// browser sends one request the way a browser does: no bearer token, the
// cookies it holds, a body only when given. It returns the raw recorder, so a
// case can read the Set-Cookie headers.
func (c apiClient) browser(method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	c.t.Helper()

	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Accept", "application/vnd.api+json")
	if body != "" {
		req.Header.Set("Content-Type", "application/vnd.api+json")
	}
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	c.router.ServeHTTP(rec, req)
	return rec
}

// setCookies maps the response's Set-Cookie headers by name.
func setCookies(rec *httptest.ResponseRecorder) map[string]*http.Cookie {
	out := map[string]*http.Cookie{}
	for _, ck := range rec.Result().Cookies() {
		out[ck.Name] = ck
	}
	return out
}

// metaKeys is the sorted list of the response's meta members.
func metaKeys(t *testing.T, body []byte) []string {
	t.Helper()
	var doc struct {
		Meta map[string]any `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(body, &doc), "body: %s", body)
	keys := make([]string, 0, len(doc.Meta))
	for k := range doc.Meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func resendBody(challengeToken string) string {
	return `{"data":{"type":"login-otp-resends","attributes":{"challenge_token":"` + challengeToken + `"}}}`
}

// send is do without require: safe from a goroutine other than the test's.
func (c apiClient) send(path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Accept", "application/vnd.api+json")
	req.Header.Set("Content-Type", "application/vnd.api+json")
	rec := httptest.NewRecorder()
	c.router.ServeHTTP(rec, req)
	return rec
}

// errorCode reads errors[0].code.
func errorCode(t *testing.T, res apiResponse) string {
	t.Helper()
	return res.Body["errors"].([]any)[0].(map[string]any)["code"].(string)
}

// drainActivity writes what the shared recorder has queued and empties the
// activity table, so a case starts from no rows.
func drainActivity(t *testing.T, activity *activitylog.Recorder) {
	t.Helper()
	flushActivity(activity)
	_, err := testDB.Exec(`TRUNCATE TABLE api_activity_logs`)
	require.NoError(t, err)
}

// flushActivity writes what the recorder has queued, then returns.
func flushActivity(activity *activitylog.Recorder) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	activity.Run(ctx)
}

// errorDetail reads errors[0].detail.
func errorDetail(t *testing.T, res apiResponse) string {
	t.Helper()
	return res.Body["errors"].([]any)[0].(map[string]any)["detail"].(string)
}

// dataAttr reads data.attributes[name] of a single-resource document.
func dataAttr(t *testing.T, res apiResponse, name string) any {
	t.Helper()
	return res.Body["data"].(map[string]any)["attributes"].(map[string]any)[name]
}

// TestRouter_EndToEnd_I drives the real router, middleware, handlers,
// services and sqlc against a migrated Postgres container: every layer at
// once, over HTTP.
func TestRouter_EndToEnd_I(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	router, mail, activity := newIntegrationRouter(t, testDB)

	testCases := []struct {
		name string
		run  func(t *testing.T, c apiClient)
	}{
		{
			name: "register, login, then the note lifecycle: create → list → get → update → delete",
			run: func(t *testing.T, c apiClient) {
				res := c.do(http.MethodPost, "/api/auth/register",
					`{"data":{"type":"users","attributes":{"name":"Jane","email":"jane@example.com","password":"`+testhelper.DefaultPassword+`"}}}`, "")
				require.Equal(t, http.StatusAccepted, res.Code, "register: %v", res.Body)
				require.Nil(t, res.Body["data"], "no account resource (decision 0033)")

				token := c.login("jane@example.com")

				res = c.do(http.MethodGet, "/api/me", "", token)
				require.Equal(t, http.StatusOK, res.Code)
				require.Equal(t, "jane@example.com", dataAttr(t, res, "email"))

				res = c.do(http.MethodPost, "/api/notes", `{"data":{"type":"notes","attributes":{"title":"First","body":"hello"}}}`, token)
				require.Equal(t, http.StatusCreated, res.Code, "create: %v", res.Body)
				id := res.Body["data"].(map[string]any)["id"].(string)
				require.Equal(t, "/api/notes/"+id, res.Header.Get("Location"))

				res = c.do(http.MethodGet, "/api/notes", "", token)
				require.Equal(t, http.StatusOK, res.Code)
				require.Len(t, res.Body["data"], 1)

				res = c.do(http.MethodGet, "/api/notes/"+id, "", token)
				require.Equal(t, http.StatusOK, res.Code)
				require.Equal(t, "First", dataAttr(t, res, "title"))
				require.Len(t, res.Body["included"], 1, "the creator is included by default")

				res = c.do(http.MethodPatch, "/api/notes/"+id, `{"data":{"type":"notes","id":"`+id+`","attributes":{"title":"Renamed"}}}`, token)
				require.Equal(t, http.StatusOK, res.Code, "update: %v", res.Body)
				require.Equal(t, "Renamed", dataAttr(t, res, "title"))
				require.Equal(t, "hello", dataAttr(t, res, "body"), "a partial update keeps the body")

				res = c.do(http.MethodDelete, "/api/notes/"+id, "", token)
				require.Equal(t, http.StatusNoContent, res.Code)

				res = c.do(http.MethodGet, "/api/notes/"+id, "", token)
				require.Equal(t, http.StatusNotFound, res.Code)
			},
		},
		{
			name: "another user's note reads as 404 and can't be changed",
			run: func(t *testing.T, c apiClient) {
				owner := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{})
				noteID := testhelper.SeedNote(t, testDB, testhelper.SeedNoteParams{Title: "Private", CreatedBy: owner})
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "intruder@example.com"})
				token := c.login("intruder@example.com")

				path := "/api/notes/" + strconv.FormatInt(noteID, 10)
				require.Equal(t, http.StatusNotFound, c.do(http.MethodGet, path, "", token).Code)
				require.Equal(t, http.StatusNotFound, c.do(http.MethodDelete, path, "", token).Code)
				require.False(t, testhelper.GetNote(t, testDB, noteID).DeletedAt.Valid)
			},
		},
		{
			name: "a user deactivated after login is rejected on the next request",
			run: func(t *testing.T, c apiClient) {
				id := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "gone@example.com"})
				token := c.login("gone@example.com")
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", token).Code)

				_, err := testDB.Exec(`UPDATE users SET is_active = false WHERE id = $1`, id)
				require.NoError(t, err)

				require.Equal(t, http.StatusUnauthorized, c.do(http.MethodGet, "/api/me", "", token).Code)
			},
		},
		{
			name: "logout ends the session at once: its still-unexpired access token is a 401, another device's isn't",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				laptopAccess, laptopRefresh := c.loginPair("jane@example.com")
				phoneAccess := c.login("jane@example.com")
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", laptopAccess).Code)

				res := c.do(http.MethodPost, "/api/auth/logout",
					`{"data":{"type":"sessions","attributes":{"refresh_token":"`+laptopRefresh+`"}}}`, "")
				require.Equal(t, http.StatusNoContent, res.Code, "logout: %v", res.Body)

				res = c.do(http.MethodGet, "/api/me", "", laptopAccess)
				require.Equal(t, http.StatusUnauthorized, res.Code)
				require.Equal(t, "Your session has ended. Please sign in again.", errorDetail(t, res))
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", phoneAccess).Code)

				res = c.do(http.MethodPost, "/api/auth/refresh",
					`{"data":{"type":"sessions","attributes":{"refresh_token":"`+laptopRefresh+`"}}}`, "")
				require.Equal(t, http.StatusUnauthorized, res.Code, "the signed-out session can't be refreshed")
				require.Equal(t, "Your session has ended. Please sign in again.", errorDetail(t, res))
			},
		},
		{
			name: "devices: the list marks the current one, signing the other out ends it at once, signing the current out is a logout",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				laptop := c.login("jane@example.com")
				phoneAccess, phoneRefresh := c.loginPair("jane@example.com")

				res := c.do(http.MethodGet, "/api/me/sessions", "", laptop)
				require.Equal(t, http.StatusOK, res.Code, "list: %v", res.Body)
				sessions := res.Body["data"].([]any)
				require.Len(t, sessions, 2)
				var laptopID, phoneID string
				for _, s := range sessions {
					s := s.(map[string]any)
					if s["attributes"].(map[string]any)["current"].(bool) {
						laptopID = s["id"].(string)
					} else {
						phoneID = s["id"].(string)
					}
				}
				require.NotEmpty(t, laptopID, "the caller's own session is marked current")
				require.NotEmpty(t, phoneID)

				res = c.do(http.MethodDelete, "/api/me/sessions/"+phoneID, "", laptop)
				require.Equal(t, http.StatusNoContent, res.Code, "revoke: %v", res.Body)
				require.Equal(t, http.StatusUnauthorized, c.do(http.MethodGet, "/api/me", "", phoneAccess).Code)
				res = c.do(http.MethodPost, "/api/auth/refresh",
					`{"data":{"type":"sessions","attributes":{"refresh_token":"`+phoneRefresh+`"}}}`, "")
				require.Equal(t, http.StatusUnauthorized, res.Code, "the signed-out device can't refresh")
				require.Equal(t, http.StatusNotFound, c.do(http.MethodDelete, "/api/me/sessions/"+phoneID, "", laptop).Code,
					"a session already signed out reads as missing")

				res = c.do(http.MethodDelete, "/api/me/sessions/"+laptopID, "", laptop)
				require.Equal(t, http.StatusNoContent, res.Code)
				var cleared []string
				for _, line := range res.Header.Values("Set-Cookie") {
					if strings.Contains(line, "Max-Age=0") {
						cleared = append(cleared, strings.SplitN(line, "=", 2)[0])
					}
				}
				require.ElementsMatch(t, []string{"app-access-token", "app-refresh-token"}, cleared)
				require.Equal(t, http.StatusUnauthorized, c.do(http.MethodGet, "/api/me", "", laptop).Code)
			},
		},
		{
			name: "someone else's session reads as missing and stays live",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "bob@example.com"})
				jane := c.login("jane@example.com")
				bob := c.login("bob@example.com")
				bobSession := c.do(http.MethodGet, "/api/me/sessions", "", bob).Body["data"].([]any)[0].(map[string]any)["id"].(string)

				res := c.do(http.MethodDelete, "/api/me/sessions/"+bobSession, "", jane)
				require.Equal(t, http.StatusNotFound, res.Code)
				require.Equal(t, "That session doesn't exist.", errorDetail(t, res))
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", bob).Code)
				require.Equal(t, http.StatusNotFound, c.do(http.MethodDelete, "/api/me/sessions/not-a-uuid", "", jane).Code)
			},
		},
		{
			name: "an admin deactivating a user ends every session of theirs (refresh: no longer active); reactivating doesn't bring them back (refresh: session ended)",
			run: func(t *testing.T, c apiClient) {
				userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "admin@example.com", Role: "admin"})
				_, janeRefresh := c.loginPair("jane@example.com")
				admin := c.login("admin@example.com")
				path := "/api/admin/users/" + strconv.FormatInt(userID, 10)
				doc := func(active bool) string {
					return `{"data":{"type":"users","id":"` + strconv.FormatInt(userID, 10) + `","attributes":{"is_active":` + strconv.FormatBool(active) + `}}}`
				}

				refresh := func() apiResponse {
					return c.do(http.MethodPost, "/api/auth/refresh",
						`{"data":{"type":"sessions","attributes":{"refresh_token":"`+janeRefresh+`"}}}`, "")
				}

				require.Equal(t, http.StatusOK, c.do(http.MethodPatch, path, doc(false), admin).Code)
				res := refresh()
				require.Equal(t, http.StatusUnauthorized, res.Code, "a deactivated account can't refresh")
				require.Equal(t, "Your account is no longer active.", errorDetail(t, res), "the account is named, not the session")

				require.Equal(t, http.StatusOK, c.do(http.MethodPatch, path, doc(true), admin).Code)
				res = refresh()
				require.Equal(t, http.StatusUnauthorized, res.Code, "the old device stays signed out after reactivation")
				require.Equal(t, "Your session has ended. Please sign in again.", errorDetail(t, res))
			},
		},
		{
			name: "a refresh keeps the session: the new access token works and still names it",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				_, refresh := c.loginPair("jane@example.com")

				res := c.do(http.MethodPost, "/api/auth/refresh",
					`{"data":{"type":"sessions","attributes":{"refresh_token":"`+refresh+`"}}}`, "")
				require.Equal(t, http.StatusOK, res.Code, "refresh: %v", res.Body)
				access := res.Body["meta"].(map[string]any)["access_token"].(string)
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", access).Code)
			},
		},
		{
			name: "forgot password: the emailed link sets a new password, signs every device out, and works once",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				oldAccess := c.login("jane@example.com")
				before := len(mail.Sent()) // the mailer is shared by every case

				res := c.do(http.MethodPost, "/api/auth/password-reset-requests",
					`{"data":{"type":"password-reset-requests","attributes":{"email":"JANE@example.com"}}}`, "")
				require.Equal(t, http.StatusAccepted, res.Code, "request: %v", res.Body)
				sent := mail.Sent()[before:]
				require.Len(t, sent, 1)
				_, afterToken, _ := strings.Cut(sent[0].Text, "token=")
				token, _, _ := strings.Cut(afterToken, "\n")

				reset := `{"data":{"type":"password-resets","attributes":{"token":"` + token + `","password":"N3w-Passw0rd"}}}`
				res = c.do(http.MethodPost, "/api/auth/password-resets", reset, "")
				require.Equal(t, http.StatusNoContent, res.Code, "reset: %v", res.Body)
				require.Equal(t, "Your password was changed", mail.Sent()[before+1].Subject)

				res = c.do(http.MethodGet, "/api/me", "", oldAccess)
				require.Equal(t, http.StatusUnauthorized, res.Code, "every session ended")
				require.Equal(t, "Your session has ended. Please sign in again.", errorDetail(t, res))
				newAccess, _ := c.loginWith("jane@example.com", "N3w-Passw0rd") // the new password logs in
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", newAccess).Code)

				res = c.do(http.MethodPost, "/api/auth/password-resets", reset, "")
				require.Equal(t, http.StatusUnprocessableEntity, res.Code, "the link works once")
				require.Equal(t, "This link is invalid or has expired. Ask for a new one.", errorDetail(t, res))
			},
		},
		{
			name: "change password: this device stays signed in, the others are signed out at once",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				laptop := c.login("jane@example.com")
				phone := c.login("jane@example.com")

				res := c.do(http.MethodPost, "/api/auth/password-changes",
					`{"data":{"type":"password-changes","attributes":{"current_password":"`+testhelper.DefaultPassword+`","password":"N3w-Passw0rd"}}}`, laptop)
				require.Equal(t, http.StatusNoContent, res.Code, "change: %v", res.Body)

				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", laptop).Code)
				res = c.do(http.MethodGet, "/api/me", "", phone)
				require.Equal(t, http.StatusUnauthorized, res.Code)
				require.Equal(t, "Your session has ended. Please sign in again.", errorDetail(t, res))

				res = c.do(http.MethodPost, "/api/auth/password-changes",
					`{"data":{"type":"password-changes","attributes":{"current_password":"wrong-one","password":"An0ther-Passw0rd"}}}`, laptop)
				require.Equal(t, http.StatusUnprocessableEntity, res.Code)
				require.Equal(t, "The current password is incorrect.", errorDetail(t, res))
			},
		},
		{
			name: "register answers a taken email exactly as a new one (decision 0033): the same 202 and body; the owner gets the \"account already exists\" email instead of a link",
			run: func(t *testing.T, c apiClient) {
				before := len(mail.Sent()) // the mailer is shared by every case
				register := func(email string) apiResponse {
					return c.do(http.MethodPost, "/api/auth/register",
						`{"data":{"type":"users","attributes":{"name":"Jane","email":"`+email+`","password":"`+testhelper.DefaultPassword+`"}}}`, "")
				}
				first := register("twice@example.com")
				second := register("TWICE@example.com")
				require.Equal(t, http.StatusAccepted, first.Code, "register: %v", first.Body)
				require.Equal(t, first.Code, second.Code)
				require.Equal(t, first.Body, second.Body)
				require.Equal(t, map[string]any{"message": authregister.AcceptedMessage}, first.Body["meta"])

				sent := mail.Sent()[before:]
				require.Len(t, sent, 2)
				require.Equal(t, "Verify your email", sent[0].Subject)
				require.Equal(t, "You already have an account", sent[1].Subject)
				require.Equal(t, "twice@example.com", sent[1].To, "to the stored address")
			},
		},
		{
			name: "email verification: register emails a link, opening it verifies the email (once); signing in keeps it verified, and asking for another link is a 409",
			run: func(t *testing.T, c apiClient) {
				before := len(mail.Sent()) // the mailer is shared by every case
				res := c.do(http.MethodPost, "/api/auth/register",
					`{"data":{"type":"users","attributes":{"name":"Jane","email":"verify@example.com","password":"`+testhelper.DefaultPassword+`"}}}`, "")
				require.Equal(t, http.StatusAccepted, res.Code, "register: %v", res.Body)
				sent := mail.Sent()[before:]
				require.Len(t, sent, 1)
				require.Equal(t, "Verify your email", sent[0].Subject)
				_, token, _ := strings.Cut(sent[0].Text, "token=")

				verify := func(tok string) apiResponse {
					return c.do(http.MethodPost, "/api/auth/email-verifications",
						`{"data":{"type":"email-verifications","attributes":{"token":"`+tok+`"}}}`, "")
				}
				require.Equal(t, http.StatusNoContent, verify(token).Code, "the link verifies before any sign-in")
				require.Equal(t, http.StatusUnprocessableEntity, verify(token).Code, "a link works once")

				access := c.login("verify@example.com")
				require.Equal(t, true, dataAttr(t, c.do(http.MethodGet, "/api/me", "", access), "email_verified"))

				res = c.do(http.MethodPost, "/api/me/email-verification-requests",
					`{"data":{"type":"email-verification-requests"}}`, access)
				require.Equal(t, http.StatusConflict, res.Code)
				require.Equal(t, "Your email is already verified.", errorDetail(t, res))
			},
		},
		{
			name: "every /api request lands in the activity log once the recorder flushes, with the caller and the route",
			run: func(t *testing.T, c apiClient) {
				// The recorder is shared by every case: write what earlier cases
				// queued, then start from an empty table.
				drainActivity(t, activity)

				userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				token := c.login("jane@example.com")
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", token).Code)
				require.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/api/nope?secret=1", "", "").Code)

				flushActivity(activity) // drains and writes what was recorded, then returns

				rows, err := testDB.Query(`SELECT method, route, path, status, user_id, session_id IS NOT NULL FROM api_activity_logs ORDER BY id`)
				require.NoError(t, err)
				defer func() { _ = rows.Close() }()
				type row struct {
					method, route, path string
					status              int
					userID              sql.NullInt64
					hasSession          bool
				}
				var got []row
				for rows.Next() {
					var r row
					require.NoError(t, rows.Scan(&r.method, &r.route, &r.path, &r.status, &r.userID, &r.hasSession))
					got = append(got, r)
				}
				require.NoError(t, rows.Err())
				require.Equal(t, []row{
					{method: "POST", route: "/api/auth/login", path: "/api/auth/login", status: 202},
					{method: "POST", route: "/api/auth/login-otp-verifications", path: "/api/auth/login-otp-verifications", status: 200},
					{method: "GET", route: "/api/me", path: "/api/me", status: 200, userID: sql.NullInt64{Int64: userID, Valid: true}, hasSession: true},
					{method: "GET", route: "", path: "/api/nope", status: 404},
				}, got)
			},
		},
		{
			name: "the admin group: a plain user is a 403, an admin gets the directory",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "user@example.com"})
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "admin@example.com", Role: "admin"})

				res := c.do(http.MethodGet, "/api/admin/users", "", c.login("user@example.com"))
				require.Equal(t, http.StatusForbidden, res.Code)

				res = c.do(http.MethodGet, "/api/admin/users", "", c.login("admin@example.com"))
				require.Equal(t, http.StatusOK, res.Code)
				require.Len(t, res.Body["data"], 2)
			},
		},
		{
			name: "a role changed in the database counts at once: a demoted admin's live token is refused the admin routes, a promoted user's live token gets them",
			run: func(t *testing.T, c apiClient) {
				adminID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "admin@example.com", Role: "admin"})
				userID := testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "user@example.com"})
				adminToken := c.login("admin@example.com")
				userToken := c.login("user@example.com")
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/admin/users", "", adminToken).Code)
				require.Equal(t, http.StatusForbidden, c.do(http.MethodGet, "/api/admin/users", "", userToken).Code)

				_, err := testDB.Exec(`UPDATE users SET role = CASE id WHEN $1 THEN 'user' ELSE 'admin' END WHERE id IN ($1, $2)`,
					adminID, userID)
				require.NoError(t, err)

				res := c.do(http.MethodGet, "/api/admin/users", "", adminToken)
				require.Equal(t, http.StatusForbidden, res.Code, "the token still says admin")
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", adminToken).Code,
					"demoted, not signed out")
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/admin/users", "", userToken).Code,
					"the token still says user")
			},
		},
		{
			name: "login is two steps over HTTP: the password answers 202 with a challenge (no cookie, no session), a wrong code is a 422 wrong_code, the right one a 200 with the session, and the unverified email is now verified",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})

				req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(
					`{"data":{"type":"sessions","attributes":{"email":"jane@example.com","password":"`+testhelper.DefaultPassword+`"}}}`))
				req.Header.Set("Content-Type", "application/vnd.api+json")
				rec := httptest.NewRecorder()
				c.router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
				require.Empty(t, rec.Result().Cookies(), "no cookie before the code")
				require.Contains(t, rec.Body.String(), `"type":"login-challenges"`)
				require.NotContains(t, rec.Body.String(), "access_token")
				var doc map[string]any
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
				challengeToken := doc["data"].(map[string]any)["attributes"].(map[string]any)["challenge_token"].(string)
				require.Equal(t, 0, testhelper.CountRows(t, testDB, "auth_sessions"))

				sent := c.mail.Sent()
				code := codeIn.FindStringSubmatch(sent[len(sent)-1].Text)[1]
				wrongCode := "000000"
				if code == wrongCode {
					wrongCode = "111111"
				}
				verify := func(code string) apiResponse {
					return c.do(http.MethodPost, "/api/auth/login-otp-verifications", verifyBodyDelivery(challengeToken, code, "body"), "")
				}
				res := verify(wrongCode)
				require.Equal(t, http.StatusUnprocessableEntity, res.Code)
				require.Equal(t, "wrong_code", res.Body["errors"].([]any)[0].(map[string]any)["code"])

				res = verify(code)
				require.Equal(t, http.StatusOK, res.Code, "verify: %v", res.Body)
				access := res.Body["meta"].(map[string]any)["access_token"].(string)
				me := c.do(http.MethodGet, "/api/me", "", access)
				require.Equal(t, http.StatusOK, me.Code)
				require.Equal(t, true, dataAttr(t, me, "email_verified"), "the code proved the inbox")
				require.Equal(t, 1, testhelper.CountRows(t, testDB, "auth_sessions"))

				res = verify(code)
				require.Equal(t, http.StatusUnprocessableEntity, res.Code, "a code works once")
				require.Equal(t, "invalid_challenge", res.Body["errors"].([]any)[0].(map[string]any)["code"])
			},
		},
		{
			name: "a browser signs in by cookie (decision 0045): no token in any body, refresh by cookie rotates the cookies, logout clears them and ends the session",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				challengeToken, code := c.startLogin("jane@example.com")
				expiries := []string{"access_token_expires_at", "refresh_token_expires_at"}

				rec := c.browser(http.MethodPost, "/api/auth/login-otp-verifications", verifyBody(challengeToken, code))
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, expiries, metaKeys(t, rec.Body.Bytes()), "only the expiry times, never a token")
				cookies := setCookies(rec)
				access, refresh := cookies["app-access-token"], cookies["app-refresh-token"]
				require.NotNil(t, access)
				require.NotNil(t, refresh)
				require.NotContains(t, rec.Body.String(), refresh.Value)
				require.NotContains(t, rec.Body.String(), access.Value)

				require.Equal(t, http.StatusOK, c.browser(http.MethodGet, "/api/me", "", access).Code, "the access cookie signs in")

				rec = c.browser(http.MethodPost, "/api/auth/refresh", "", refresh)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, expiries, metaKeys(t, rec.Body.Bytes()), "refresh by cookie answers no token either")
				rotated := setCookies(rec)
				newAccess, newRefresh := rotated["app-access-token"], rotated["app-refresh-token"]
				require.NotNil(t, newAccess)
				require.NotNil(t, newRefresh)
				require.NotEqual(t, refresh.Value, newRefresh.Value, "the refresh cookie rotated")
				require.NotContains(t, rec.Body.String(), newRefresh.Value)
				require.Equal(t, http.StatusOK, c.browser(http.MethodGet, "/api/me", "", newAccess).Code)

				rec = c.browser(http.MethodPost, "/api/auth/logout", "", newRefresh)
				require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
				cleared := setCookies(rec)
				require.Empty(t, cleared["app-access-token"].Value)
				require.Empty(t, cleared["app-refresh-token"].Value)
				require.Equal(t, http.StatusUnauthorized, c.browser(http.MethodGet, "/api/me", "", newAccess).Code, "the session ended")
			},
		},
		{
			name: "a native app signs in with token_delivery body (decision 0045): tokens in the body and never a Set-Cookie, a bearer token, refresh by body, logout by body",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				challengeToken, code := c.startLogin("jane@example.com")
				tokens := []string{"access_token", "access_token_expires_at", "refresh_token", "refresh_token_expires_at"}

				rec := c.browser(http.MethodPost, "/api/auth/login-otp-verifications", verifyBodyDelivery(challengeToken, code, "body"))
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Empty(t, rec.Header().Values("Set-Cookie"), "body mode sets no cookie")
				require.Equal(t, tokens, metaKeys(t, rec.Body.Bytes()))
				var doc struct {
					Meta map[string]any `json:"meta"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
				access, refresh := doc.Meta["access_token"].(string), doc.Meta["refresh_token"].(string)
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", access).Code, "the bearer token signs in")

				rec = c.browser(http.MethodPost, "/api/auth/refresh", `{"data":{"type":"sessions","attributes":{"refresh_token":"`+refresh+`"}}}`)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Empty(t, rec.Header().Values("Set-Cookie"), "refresh by body sets no cookie")
				require.Equal(t, tokens, metaKeys(t, rec.Body.Bytes()))
				doc.Meta = nil
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
				newAccess, newRefresh := doc.Meta["access_token"].(string), doc.Meta["refresh_token"].(string)
				require.NotEqual(t, refresh, newRefresh, "the refresh token rotated")
				require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/api/me", "", newAccess).Code)

				res := c.do(http.MethodPost, "/api/auth/logout", `{"data":{"type":"sessions","attributes":{"refresh_token":"`+newRefresh+`"}}}`, "")
				require.Equal(t, http.StatusNoContent, res.Code, "logout: %v", res.Body)
				require.Equal(t, http.StatusUnauthorized, c.do(http.MethodGet, "/api/me", "", newAccess).Code, "the session ended")
			},
		},
		{
			name: "a test account signs in with its fixed code and gets no email; nobody can register a .test email",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "qa@app.test"}) // made by cmd/testaccount in real life
				before := len(c.mail.Sent())

				res := c.do(http.MethodPost, "/api/auth/login",
					`{"data":{"type":"sessions","attributes":{"email":"QA@app.test","password":"`+testhelper.DefaultPassword+`"}}}`, "")
				require.Equal(t, http.StatusAccepted, res.Code, "login: %v", res.Body)
				require.Len(t, c.mail.Sent(), before, "no email for a test account")
				challengeToken := dataAttr(t, res, "challenge_token").(string)

				res = c.do(http.MethodPost, "/api/auth/login-otp-verifications",
					`{"data":{"type":"login-otp-verifications","attributes":{"challenge_token":"`+challengeToken+`","code":"482913"}}}`, "")
				require.Equal(t, http.StatusOK, res.Code, "verify: %v", res.Body)

				res = c.do(http.MethodPost, "/api/auth/register",
					`{"data":{"type":"users","attributes":{"name":"Mallory","email":"ceo@company.test","password":"`+testhelper.DefaultPassword+`"}}}`, "")
				require.Equal(t, http.StatusUnprocessableEntity, res.Code)
				require.Equal(t, "This email can't be used to register.", errorDetail(t, res))
			},
		},
		{
			name: "a resend right after login is a 429 with Retry-After (the 60 s wait); the code already sent still signs in",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				res := c.do(http.MethodPost, "/api/auth/login",
					`{"data":{"type":"sessions","attributes":{"email":"jane@example.com","password":"`+testhelper.DefaultPassword+`"}}}`, "")
				require.Equal(t, http.StatusAccepted, res.Code)
				challengeToken := dataAttr(t, res, "challenge_token").(string)
				sent := c.mail.Sent()
				code := codeIn.FindStringSubmatch(sent[len(sent)-1].Text)[1]

				res = c.do(http.MethodPost, "/api/auth/login-otp-resends",
					`{"data":{"type":"login-otp-resends","attributes":{"challenge_token":"`+challengeToken+`"}}}`, "")
				require.Equal(t, http.StatusTooManyRequests, res.Code, "resend: %v", res.Body)
				require.NotEmpty(t, res.Header.Get("Retry-After"))
				require.Len(t, c.mail.Sent(), len(sent), "no second email")

				res = c.do(http.MethodPost, "/api/auth/login-otp-verifications",
					`{"data":{"type":"login-otp-verifications","attributes":{"challenge_token":"`+challengeToken+`","code":"`+code+`"}}}`, "")
				require.Equal(t, http.StatusOK, res.Code)
			},
		},
		{
			name: "a login challenge opened before a password reset is dead: its code and its resend are a 422 invalid_challenge",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				challengeToken, code := c.startLogin("jane@example.com")

				res := c.do(http.MethodPost, "/api/auth/password-reset-requests",
					`{"data":{"type":"password-reset-requests","attributes":{"email":"jane@example.com"}}}`, "")
				require.Equal(t, http.StatusAccepted, res.Code, "request: %v", res.Body)
				sent := mail.Sent()
				_, afterToken, _ := strings.Cut(sent[len(sent)-1].Text, "token=")
				token, _, _ := strings.Cut(afterToken, "\n")
				res = c.do(http.MethodPost, "/api/auth/password-resets",
					`{"data":{"type":"password-resets","attributes":{"token":"`+token+`","password":"N3w-Passw0rd"}}}`, "")
				require.Equal(t, http.StatusNoContent, res.Code, "reset: %v", res.Body)
				mailsAfterReset := len(mail.Sent())

				res = c.do(http.MethodPost, "/api/auth/login-otp-verifications", verifyBody(challengeToken, code), "")
				require.Equal(t, http.StatusUnprocessableEntity, res.Code, "verify: %v", res.Body)
				require.Equal(t, "invalid_challenge", errorCode(t, res), "the old password's code no longer signs in")
				res = c.do(http.MethodPost, "/api/auth/login-otp-resends", resendBody(challengeToken), "")
				require.Equal(t, http.StatusUnprocessableEntity, res.Code, "resend: %v", res.Body)
				require.Equal(t, "invalid_challenge", errorCode(t, res), "nor can it ask for a new one")
				require.Len(t, mail.Sent(), mailsAfterReset, "no code sent")
				require.Equal(t, 0, testhelper.CountRows(t, testDB, "auth_sessions"), "nobody signed in")
			},
		},
		{
			name: "a password change ends the login challenge open on another device: its code and its resend are a 422 invalid_challenge",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				laptop := c.login("jane@example.com")
				challengeToken, code := c.startLogin("jane@example.com") // a second device, mid-login

				res := c.do(http.MethodPost, "/api/auth/password-changes",
					`{"data":{"type":"password-changes","attributes":{"current_password":"`+testhelper.DefaultPassword+`","password":"N3w-Passw0rd"}}}`, laptop)
				require.Equal(t, http.StatusNoContent, res.Code, "change: %v", res.Body)

				res = c.do(http.MethodPost, "/api/auth/login-otp-verifications", verifyBody(challengeToken, code), "")
				require.Equal(t, http.StatusUnprocessableEntity, res.Code, "verify: %v", res.Body)
				require.Equal(t, "invalid_challenge", errorCode(t, res))
				res = c.do(http.MethodPost, "/api/auth/login-otp-resends", resendBody(challengeToken), "")
				require.Equal(t, http.StatusUnprocessableEntity, res.Code, "resend: %v", res.Body)
				require.Equal(t, "invalid_challenge", errorCode(t, res))
				require.Equal(t, 1, testhelper.CountRows(t, testDB, "auth_sessions"), "only the laptop is signed in")
			},
		},
		{
			name: "a verification and a resend of one challenge at once: exactly one wins, and only the code stored last signs in",
			run: func(t *testing.T, c apiClient) {
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				wins := map[string]int{}
				for range 10 {
					challengeToken, oldCode := c.startLogin("jane@example.com") // supersedes the last round's
					// Past the 60 s resend wait, so the resend can win.
					_, err := testDB.Exec(`UPDATE login_otps SET last_sent_at = now() - interval '2 minutes' WHERE ended_at IS NULL`)
					require.NoError(t, err)
					mailsBefore := len(mail.Sent())
					sessionsBefore := testhelper.CountRows(t, testDB, "auth_sessions")

					var verify, resend *httptest.ResponseRecorder
					start := make(chan struct{})
					var wg sync.WaitGroup
					wg.Go(func() {
						<-start
						verify = c.send("/api/auth/login-otp-verifications", verifyBody(challengeToken, oldCode))
					})
					wg.Go(func() {
						<-start
						resend = c.send("/api/auth/login-otp-resends", resendBody(challengeToken))
					})
					close(start)
					wg.Wait()

					switch {
					case resend.Code == http.StatusOK:
						wins["resend"]++
						newCode := c.lastCode()
						require.Len(t, mail.Sent(), mailsBefore+1, "the resend sent one code")
						if newCode != oldCode { // a one-in-a-million repeat of the same code would verify
							require.Equal(t, http.StatusUnprocessableEntity, verify.Code, "the replaced code lost: %s", verify.Body)
							require.Contains(t, verify.Body.String(), `"code":"wrong_code"`)
							require.Equal(t, sessionsBefore, testhelper.CountRows(t, testDB, "auth_sessions"))
							res := c.do(http.MethodPost, "/api/auth/login-otp-verifications", verifyBody(challengeToken, newCode), "")
							require.Equal(t, http.StatusOK, res.Code, "the stored code signs in: %v", res.Body)
						}
					case verify.Code == http.StatusOK:
						wins["verify"]++
						require.Equal(t, http.StatusUnprocessableEntity, resend.Code, "a verified challenge takes no resend: %s", resend.Body)
						require.Contains(t, resend.Body.String(), `"code":"invalid_challenge"`)
						require.Len(t, mail.Sent(), mailsBefore, "no code sent after the sign-in")
					default:
						t.Fatalf("neither won: verify %d %s, resend %d %s", verify.Code, verify.Body, resend.Code, resend.Body)
					}
					require.Equal(t, sessionsBefore+1, testhelper.CountRows(t, testDB, "auth_sessions"), "one sign-in per round")
				}
				t.Logf("wins: %v", wins)
			},
		},
		{
			name: "every login attempt's activity row carries the account's login key (never the email), through the real middleware and handler",
			run: func(t *testing.T, c apiClient) {
				drainActivity(t, activity)
				testhelper.SeedUser(t, testDB, testhelper.SeedUserParams{Email: "jane@example.com"})
				login := func(email, password string) int {
					return c.do(http.MethodPost, "/api/auth/login",
						`{"data":{"type":"sessions","attributes":{"email":"`+email+`","password":"`+password+`"}}}`, "").Code
				}
				require.Equal(t, http.StatusUnauthorized, login("JANE@example.com", "wrong-password"))
				require.Equal(t, http.StatusUnauthorized, login("nobody@example.com", "wrong-password"))
				challengeToken, code := c.startLogin("jane@example.com")
				require.Equal(t, http.StatusOK, c.do(http.MethodPost, "/api/auth/login-otp-verifications", verifyBody(challengeToken, code), "").Code)
				flushActivity(activity)

				rows, err := testDB.Query(`SELECT route, status, login_key FROM api_activity_logs ORDER BY id`)
				require.NoError(t, err)
				defer func() { _ = rows.Close() }()
				type row struct {
					route    string
					status   int
					loginKey string
				}
				var got []row
				for rows.Next() {
					var r row
					require.NoError(t, rows.Scan(&r.route, &r.status, &r.loginKey))
					got = append(got, r)
				}
				require.NoError(t, rows.Err())
				jane := middleware.LoginKey("jane@example.com")
				require.Equal(t, []row{
					{route: "/api/auth/login", status: 401, loginKey: jane}, // the case folded like the lookup
					{route: "/api/auth/login", status: 401, loginKey: middleware.LoginKey("nobody@example.com")},
					{route: "/api/auth/login", status: 202, loginKey: jane},
					{route: "/api/auth/login-otp-verifications", status: 200, loginKey: ""},
				}, got)
			},
		},
		{
			name: "no token is a 401",
			run: func(t *testing.T, c apiClient) {
				res := c.do(http.MethodGet, "/api/notes", "", "")
				require.Equal(t, http.StatusUnauthorized, res.Code)
				require.NotEmpty(t, res.Body["errors"])
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			defer testhelper.Truncate(t, testDB)
			tc.run(t, apiClient{t: t, router: router, mail: mail})
		})
	}
}

// TestRouter_Readyz_I: GET /readyz with main's check (DBReady) on a real Postgres, also after it ended the pool's
// connections, and on a pool whose server doesn't answer (decision 0042).
func TestRouter_Readyz_I(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	// Nothing listens on port 1: the dial is refused at once.
	unreachable, err := pgdriver.Open("postgres://nobody:x@127.0.0.1:1/nothing?sslmode=disable&connect_timeout=1")
	require.NoError(t, err)
	defer func() { _ = unreachable.Close() }()

	testCases := []struct {
		name      string
		db        *sql.DB
		staleIdle bool // Postgres ended the pool's idle connections first (a restart, pg_terminate_backend)
		wantCode  int
		wantJSON  string
	}{
		{name: "the database answers: 200 ready", db: testDB, wantCode: http.StatusOK,
			wantJSON: `{"jsonapi":{"version":"1.1"},"meta":{"status":"ready"},"links":{"self":"/readyz"}}`},
		{name: "after Postgres ended the pooled connections, the first probe is ready (a connection used within the last second is dead too: retried)",
			db: testDB, staleIdle: true, wantCode: http.StatusOK,
			wantJSON: `{"jsonapi":{"version":"1.1"},"meta":{"status":"ready"},"links":{"self":"/readyz"}}`},
		{name: "the database can't be reached: 503 not_ready, nothing about why", db: unreachable,
			wantCode: http.StatusServiceUnavailable},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.staleIdle {
				endPooledConnections(t, tc.db)
			}
			r, _, _ := newIntegrationRouter(t, tc.db)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))

			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			if tc.wantJSON != "" {
				require.JSONEq(t, tc.wantJSON, w.Body.String())
				return
			}
			require.Contains(t, w.Body.String(), `"code":"not_ready"`)
			require.Contains(t, w.Body.String(), NotReadyMessage)
			require.NotContains(t, w.Body.String(), "127.0.0.1")
			require.NotContains(t, w.Body.String(), "refused")
		})
	}
}

// endPooledConnections leaves db's pool holding idle connections that Postgres has ended, as after a restart: it fills
// the pool, then ends every other client backend of the database from one connection, which it then drops.
func endPooledConnections(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	conns := make([]*sql.Conn, 0, 4)
	for range 4 {
		c, err := db.Conn(ctx)
		require.NoError(t, err)
		require.NoError(t, c.PingContext(ctx))
		conns = append(conns, c)
	}
	for _, c := range conns {
		require.NoError(t, c.Close()) // back to the pool, idle
	}
	killer, err := db.Conn(ctx)
	require.NoError(t, err)
	var ended int
	require.NoError(t, killer.QueryRowContext(ctx, `SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid() AND backend_type = 'client backend'`).Scan(&ended))
	require.Positive(t, ended, "the pool had idle connections to end")
	// Drop the killer instead of returning it: the pool keeps only the ended ones.
	_ = killer.Raw(func(any) error { return driver.ErrBadConn })
	_ = killer.Close()
	time.Sleep(100 * time.Millisecond) // let the backends exit
}
