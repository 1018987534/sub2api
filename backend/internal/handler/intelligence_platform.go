package handler

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *OpenAIGatewayHandler) bindIntelligencePlatformRequest(c *gin.Context, key *service.APIKey, body []byte) bool {
	ctx, err := h.gatewayService.BindIntelligencePlatformRequest(c.Request.Context(), c.Request, key, body)
	if err != nil {
		h.errorResponse(c, http.StatusForbidden, "permission_error", "Invalid request routing context")
		return false
	}
	c.Request = c.Request.WithContext(ctx)
	return true
}
