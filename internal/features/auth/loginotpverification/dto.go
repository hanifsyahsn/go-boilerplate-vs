package loginotpverification

import (
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
)

// ResourceType is the JSON:API type of the request document. It has no id.
const ResourceType = "login-otp-verifications"

// Request is the attributes of the POST /api/auth/login-otp-verifications
// document: the challenge token login answered with, the code from the
// email, and how the tokens come back (decision 0045): "cookie" (absent: the
// default, a browser) or "body" (a native app, a script, another service).
// The service doesn't read TokenDelivery; the handler does.
type Request struct {
	ChallengeToken string                   `json:"challenge_token" binding:"required,max=64" label:"Challenge token"`
	Code           string                   `json:"code" binding:"required,len=6,number" label:"Code"`
	TokenDelivery  authshared.TokenDelivery `json:"token_delivery" binding:"omitempty,oneof=cookie body" label:"Token delivery"`
}

// Client is who is signing in, from the request (not the document): kept on
// the session row for the signed-in devices list.
type Client struct {
	// IP is c.ClientIP().
	IP string
	// UserAgent is the request's User-Agent.
	UserAgent string
}

// Result is a verified code: the account and its fresh token pair.
type Result struct {
	User   authshared.UserResource
	Tokens jwttoken.Pair
}
