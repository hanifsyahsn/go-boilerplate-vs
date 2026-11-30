package loginotpresend

import "github.com/gin-gonic/gin"

// Route registers POST /auth/login-otp-resends on the limited public group
// (it sends email and takes a credential, the challenge token).
func Route(rg *gin.RouterGroup, h H) {
	rg.POST("/auth/login-otp-resends", h.Resend)
}
