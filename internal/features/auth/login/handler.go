package login

import (
	"net/http"

	"github.com/gin-gonic/gin"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/handlerutil"
)

type H interface {
	Login(c *gin.Context)
}

type handler struct {
	service S
}

func NewHandler(service S) H {
	return &handler{service: service}
}

// Login takes a "sessions" document with the credentials and answers 202 with
// a "login-challenges" resource (decision 0023): the code went to the
// account's email, and POST /api/auth/login-otp-verifications turns it into a
// session. No cookie and no token yet.
func (h *handler) Login(c *gin.Context) {
	q, ok := handlerutil.ParseQuery(c, authshared.LoginChallengesRT, authshared.LoginChallengeQuery)
	if !ok {
		return
	}

	var req Request
	if !handlerutil.BindResource(c, handlerutil.ResourceSpec{Type: authshared.SessionsRT}, &req) {
		return
	}

	challenge, err := h.service.Login(c, req, Client{IP: c.ClientIP()})
	if handlerutil.WriteError(c, err, "Login Handler") {
		return
	}

	handlerutil.WriteData(c, http.StatusAccepted, authshared.LoginChallengesRT, challenge, q, nil)
}
