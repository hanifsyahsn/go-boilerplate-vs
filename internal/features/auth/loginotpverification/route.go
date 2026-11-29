package loginotpverification

import "github.com/gin-gonic/gin"

// Route registers POST /auth/login-otp-verifications on the limited public
// group (it takes a credential, the code).
func Route(rg *gin.RouterGroup, h H) {
	rg.POST("/auth/login-otp-verifications", h.Verify)
}
