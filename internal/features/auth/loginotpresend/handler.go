package loginotpresend

import (
	"net/http"

	"github.com/gin-gonic/gin"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/handlerutil"
)

type H interface {
	Resend(c *gin.Context)
}

type handler struct {
	service S
}

func NewHandler(service S) H {
	return &handler{service: service}
}

// Resend takes a "login-otp-resends" document and answers 200 with the
// updated "login-challenges" resource (same token, a new code by email).
func (h *handler) Resend(c *gin.Context) {
	q, ok := handlerutil.ParseQuery(c, authshared.LoginChallengesRT, authshared.LoginChallengeQuery)
	if !ok {
		return
	}

	var req Request
	if !handlerutil.BindResource(c, handlerutil.ResourceSpec{Type: ResourceType}, &req) {
		return
	}

	challenge, err := h.service.Resend(c, req)
	if handlerutil.WriteError(c, err, "Login OTP Resend Handler") {
		return
	}

	handlerutil.WriteData(c, http.StatusOK, authshared.LoginChallengesRT, challenge, q, nil)
}
