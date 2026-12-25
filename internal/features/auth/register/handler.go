package register

import (
	"net/http"

	"github.com/gin-gonic/gin"
	authshared "github.com/hanifsyahsn/go_boilerplate_vs/internal/features/auth/shared"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/handlerutil"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
)

type H interface {
	Register(c *gin.Context)
}

type handler struct {
	service S
}

func NewHandler(service S) H {
	return &handler{service: service}
}

// Register answers 202 with a meta-only document, the same for a new and a
// taken email (decision 0033): no account resource, so no query parameter
// applies.
func (h *handler) Register(c *gin.Context) {
	if _, ok := handlerutil.ParseQuery(c, authshared.UsersRT, jsonapi.QuerySpec{}); !ok {
		return
	}

	var req Request
	if !handlerutil.BindResource(c, handlerutil.ResourceSpec{Type: authshared.UsersRT}, &req) {
		return
	}

	if handlerutil.WriteError(c, h.service.Register(c, req), "Register Handler") {
		return
	}
	handlerutil.WriteMeta(c, http.StatusAccepted, map[string]string{"message": AcceptedMessage})
}
