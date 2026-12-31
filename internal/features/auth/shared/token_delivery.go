package shared

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
)

// TokenDelivery is how a freshly issued token pair reaches the client
// (decision 0045): in the two HttpOnly cookies, or in the response body.
// Never both: a token a page's script can read from the body defeats the
// HttpOnly cookie.
type TokenDelivery string

const (
	// TokenDeliveryCookie sets both cookies; the response meta carries only
	// the two expiry times. The default: a browser asks for nothing.
	TokenDeliveryCookie TokenDelivery = "cookie"
	// TokenDeliveryBody sets no cookie; the response meta carries both
	// tokens and their expiry times. Only on a client's explicit choice (the
	// login-code verification's token_delivery, a refresh token sent in a
	// body).
	TokenDeliveryBody TokenDelivery = "body"
)

// ExpiryMeta is the meta of a pair delivered in the cookies: when each token
// runs out, so a client can schedule its refresh without decoding a token.
type ExpiryMeta struct {
	AccessTokenExpiresAt  time.Time `json:"access_token_expires_at"`
	RefreshTokenExpiresAt time.Time `json:"refresh_token_expires_at"`
}

// DeliverTokens hands a fresh pair to the client as d says and returns the
// meta to answer with: TokenDeliveryBody → no Set-Cookie, the tokens in the
// meta (TokenMeta); anything else → both cookies set, the expiry times only
// (ExpiryMeta). Unknown values fall to the cookies, the side that never puts
// a token where a script can read it.
func DeliverTokens(c *gin.Context, cfg CookieConfig, d TokenDelivery, p jwttoken.Pair) any {
	if d == TokenDeliveryBody {
		return NewTokenMeta(p)
	}
	SetTokenCookies(c, cfg, p)
	return ExpiryMeta{AccessTokenExpiresAt: p.AccessTokenExpiresAt, RefreshTokenExpiresAt: p.RefreshTokenExpiresAt}
}
