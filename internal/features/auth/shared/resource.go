package shared

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
	internalsharedconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
)

// UsersRT is the JSON:API resource type of a user.
const UsersRT = "users"

// SessionsRT is the resource type of the login / refresh / logout request
// documents: a session is what logging in opens and logging out closes.
const SessionsRT = "sessions"

// UserQuery is the query support of the endpoints answering with the
// account (the login code verification): sparse fieldsets on it.
var UserQuery = jsonapi.QuerySpec{Fields: map[string]any{UsersRT: UserResource{}}}

// UserResource is the account the login code verification answers with.
type UserResource struct {
	ID    string `json:"id" jsonapi:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

// NewUserResource builds the response resource of one account.
func NewUserResource(id int64, name, email, role string) UserResource {
	return UserResource{ID: strconv.FormatInt(id, 10), Name: name, Email: email, Role: role}
}

// TokenMeta is the response "meta" of a pair delivered in the body (decision
// 0045: token_delivery "body" at the login-code verification, a refresh token
// sent in a body), for clients that don't use the cookies (mobile,
// server-to-server). A refresh rotates the refresh token, so both carry a new
// one: the client must store it, the old one is spent.
type TokenMeta struct {
	AccessToken           string    `json:"access_token"`
	AccessTokenExpiresAt  time.Time `json:"access_token_expires_at"`
	RefreshToken          string    `json:"refresh_token"`
	RefreshTokenExpiresAt time.Time `json:"refresh_token_expires_at"`
}

// NewTokenMeta builds the meta of a freshly issued pair.
func NewTokenMeta(p jwttoken.Pair) TokenMeta {
	return TokenMeta{
		AccessToken:           p.AccessToken,
		AccessTokenExpiresAt:  p.AccessTokenExpiresAt,
		RefreshToken:          p.RefreshToken,
		RefreshTokenExpiresAt: p.RefreshTokenExpiresAt,
	}
}

// SetTokenCookies stores a freshly issued pair in the two auth cookies. Both
// cookies live until the refresh token expires (decision 0020): the access
// token inside still expires on its own and every request checks its exp, but
// the cookie stays, so an SSR server — which never gets the refresh cookie,
// scoped to /api/auth — can tell a signed-in user whose access token ran out
// (cookie present, 401 unauthorized → let the client refresh) from a guest (no
// cookie).
func SetTokenCookies(c *gin.Context, cfg CookieConfig, p jwttoken.Pair) {
	// Compute MaxAge once so both cookies always agree even when the clock
	// ticks across a whole-second boundary between the two Set-Cookie headers.
	maxAge := cookieMaxAge(p.RefreshTokenExpiresAt)
	setCookieWithMaxAge(c, cfg, internalsharedconstant.AccessTokenCookieKey, p.AccessToken, "/", p.RefreshTokenExpiresAt, maxAge)
	setCookieWithMaxAge(c, cfg, internalsharedconstant.RefreshTokenCookieKey, p.RefreshToken, refreshCookiePath, p.RefreshTokenExpiresAt, maxAge)
}
