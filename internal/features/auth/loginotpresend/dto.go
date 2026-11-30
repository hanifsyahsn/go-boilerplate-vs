package loginotpresend

// ResourceType is the JSON:API type of the request document. It has no id.
const ResourceType = "login-otp-resends"

// Request is the attributes of the POST /api/auth/login-otp-resends document:
// the challenge token login answered with.
type Request struct {
	ChallengeToken string `json:"challenge_token" binding:"required,max=64" label:"Challenge token"`
}
