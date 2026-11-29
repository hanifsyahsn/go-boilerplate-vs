package loginotpverification

import (
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/jwttoken"
)

// ResourceType is the JSON:API type of the request document. It has no id.
const ResourceType = "login-otp-verifications"

// Request is the attributes of the POST /api/auth/login-otp-verifications
// document: the challenge token login answered with, and the code from the
// email.
type Request struct {
	ChallengeToken string `json:"challenge_token" binding:"required,max=64" label:"Challenge token"`
	Code           string `json:"code" binding:"required,len=6,number" label:"Code"`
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
