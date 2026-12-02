package admin

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) SetAccountModelSyncService(s *service.AccountModelSyncService) {
	h.accountModelSync = s
}

func (h *AccountHandler) modelSyncAccountID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return 0, false
	}
	if h.accountModelSync == nil {
		response.Error(c, 503, "模型同步服务不可用")
		return 0, false
	}
	return id, true
}

func (h *AccountHandler) SetAutomaticModelSync(c *gin.Context) {
	id, ok := h.modelSyncAccountID(c)
	if !ok {
		return
	}
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if !supplierRequest(c, &input) {
		return
	}
	if input.Enabled == nil {
		response.BadRequest(c, "enabled is required")
		return
	}
	if err := h.accountModelSync.SetEnabled(c.Request.Context(), id, *input.Enabled); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.GetByID(c)
}

func (h *AccountHandler) ApplyUpstreamModels(c *gin.Context) {
	id, ok := h.modelSyncAccountID(c)
	if !ok {
		return
	}
	if _, err := h.accountModelSync.Sync(c.Request.Context(), id, false); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.GetByID(c)
}
