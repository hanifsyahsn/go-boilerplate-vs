package loginotpverification

import (
	"net/http"

	"github.com/gin-gonic/gin"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/handlerutil"
)

type H interface {
	Verify(c *gin.Context)
}

type handler struct {
	service S
	cookies authshared.CookieConfig
}

func NewHandler(service S, cookies authshared.CookieConfig) H {
	return &handler{service: service, cookies: cookies}
}

// Verify takes a "login-otp-verifications" document. The right code ends the
// login with the account as the primary data and the token pair delivered
// as the document's token_delivery asks (decision 0045): both HttpOnly
// cookies and only the expiry times under meta (the default), or no cookie
// and both tokens under meta ("body").
func (h *handler) Verify(c *gin.Context) {
	q, ok := handlerutil.ParseQuery(c, authshared.UsersRT, authshared.UserQuery)
	if !ok {
		return
	}

	var req Request
	if !handlerutil.BindResource(c, handlerutil.ResourceSpec{Type: ResourceType}, &req) {
		return
	}

	res, err := h.service.Verify(c, req, Client{IP: c.ClientIP(), UserAgent: c.Request.UserAgent()})
	if handlerutil.WriteError(c, err, "Login OTP Verification Handler") {
		return
	}

	meta := authshared.DeliverTokens(c, h.cookies, req.TokenDelivery, res.Tokens)
	handlerutil.WriteData(c, http.StatusOK, authshared.UsersRT, res.User, q, meta)
}
