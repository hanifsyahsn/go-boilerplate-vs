package shared

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	internalsharedconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/validation"
	"github.com/stretchr/testify/require"
)

func TestDeliverTokens_U(t *testing.T) {
	now := time.Now()
	pair := jwttoken.Pair{
		AccessToken: "acc", AccessTokenExpiresAt: now.Add(15 * time.Minute),
		RefreshToken: "ref", RefreshTokenExpiresAt: now.Add(7 * 24 * time.Hour),
	}
	expiries := ExpiryMeta{AccessTokenExpiresAt: pair.AccessTokenExpiresAt, RefreshTokenExpiresAt: pair.RefreshTokenExpiresAt}

	testCases := []struct {
		name        string
		delivery    TokenDelivery
		wantMeta    any
		wantCookies bool
	}{
		{name: "cookie: both cookies set, the meta holds only the expiry times", delivery: TokenDeliveryCookie, wantMeta: expiries, wantCookies: true},
		{name: "none given is the cookie side (the default)", delivery: "", wantMeta: expiries, wantCookies: true},
		{name: "an unknown value falls to the cookie side, never the body", delivery: "both", wantMeta: expiries, wantCookies: true},
		{name: "body: no Set-Cookie, the meta holds both tokens and their expiry times", delivery: TokenDeliveryBody, wantMeta: NewTokenMeta(pair)},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)

			meta := DeliverTokens(c, CookieConfig{}, tc.delivery, pair)

			require.Equal(t, tc.wantMeta, meta)
			cookies := map[string]string{}
			for _, ck := range w.Result().Cookies() {
				cookies[ck.Name] = ck.Value
			}
			if tc.wantCookies {
				require.Equal(t, map[string]string{
					internalsharedconstant.AccessTokenCookieKey:  "acc",
					internalsharedconstant.RefreshTokenCookieKey: "ref",
				}, cookies)
			} else {
				require.Empty(t, cookies)
			}
		})
	}
}

func TestRefreshTokenFromRequest_U(t *testing.T) {
	require.NoError(t, validation.RegisterGinValidators())
	doc := func(token string) string {
		return `{"data":{"type":"sessions","attributes":{"refresh_token":"` + token + `"}}}`
	}

	testCases := []struct {
		name   string
		cookie string
		// emptyCookie sends the refresh cookie with an empty value.
		emptyCookie bool
		body        string
		wantToken   string
		wantFrom    TokenDelivery
		wantOK      bool
	}{
		{name: "the cookie: cookie side", cookie: "c", wantToken: "c", wantFrom: TokenDeliveryCookie, wantOK: true},
		{name: "the document: body side", body: doc("b"), wantToken: "b", wantFrom: TokenDeliveryBody, wantOK: true},
		{name: "both: the cookie wins, cookie side", cookie: "c", body: doc("b"), wantToken: "c", wantFrom: TokenDeliveryCookie, wantOK: true},
		{name: "neither: no token, cookie side", wantFrom: TokenDeliveryCookie, wantOK: true},
		{name: "a document with an empty token: no token, cookie side", body: doc(""), wantFrom: TokenDeliveryCookie, wantOK: true},
		{name: "an empty cookie and a document: body side", emptyCookie: true, body: doc("b"), wantToken: "b", wantFrom: TokenDeliveryBody, wantOK: true},
		{name: "a malformed body: not ok", body: `{`, wantOK: false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/auth/refresh", strings.NewReader(tc.body))
			if tc.cookie != "" || tc.emptyCookie {
				c.Request.AddCookie(&http.Cookie{Name: internalsharedconstant.RefreshTokenCookieKey, Value: tc.cookie})
			}

			token, from, ok := RefreshTokenFromRequest(c)

			require.Equal(t, tc.wantOK, ok)
			require.Equal(t, tc.wantToken, token)
			require.Equal(t, tc.wantFrom, from)
		})
	}
}
