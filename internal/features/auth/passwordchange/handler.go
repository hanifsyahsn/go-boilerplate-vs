package passwordchange

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	internalsharedconstant "github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/constant"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/handlerutil"
	"github.com/hanifsyahsn/go_boilerplate_vs/internal/shared/jsonapi"
)

type H interface {
	Change(c *gin.Context)
}

type handler struct {
	service S
}

func NewHandler(service S) H {
	return &handler{service: service}
}

// Change answers 204 with no document; the caller stays signed in.
func (h *handler) Change(c *gin.Context) {
	if _, ok := handlerutil.ParseQuery(c, ResourceType, jsonapi.QuerySpec{}); !ok {
		return
	}

	var req Request
	if !handlerutil.BindResource(c, handlerutil.ResourceSpec{Type: ResourceType}, &req) {
		return
	}

	current, _ := c.Get(internalsharedconstant.SessionIDKey)
	sessionID, _ := current.(uuid.UUID) // set by AccessTokenMiddleware
	err := h.service.Change(c, c.GetInt64(internalsharedconstant.UserIDKey), sessionID, req)
	if handlerutil.WriteError(c, err, "Password Change Handler") {
		return
	}

	c.Status(http.StatusNoContent)
}
