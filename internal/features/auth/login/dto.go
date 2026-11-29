package login

// Request is the attributes of the POST /api/auth/login document
// ({"data": {"type": "sessions", "attributes": {...}}}).
type Request struct {
	Email string `json:"email" binding:"required,email,max=255" label:"Email"`
	// Password is at most 72 bytes, like register's: no registered password is
	// longer.
	Password string `json:"password" binding:"required,checkmaxbytes=72" label:"Password"`
	// TrustDevice keeps the session sliding with no cap (a "remember this
	// device" box). Without it the session ends UNTRUSTED_SESSION_DURATION
	// after the login. Kept on the challenge until the code is verified; it
	// never skips the code.
	TrustDevice bool `json:"trust_device" label:"Trust device"`
}
