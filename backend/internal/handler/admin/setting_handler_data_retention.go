package admin

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SettingHandler) GetDataRetentionSettings(c *gin.Context) {
	v, err := h.settingService.GetDataRetentionSettings(c.Request.Context())
	if err != nil {
		response.Error(c, http.StatusServiceUnavailable, "Data retention settings unavailable")
		return
	}
	response.Success(c, v)
}
func (h *SettingHandler) UpdateDataRetentionSettings(c *gin.Context) {
	var req service.DataRetentionSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "retention_days must be an integer between 1 and 3650")
		return
	}
	if req.RetentionDays < 1 || req.RetentionDays > service.MaxDataRetentionDays {
		response.BadRequest(c, "retention_days must be an integer between 1 and 3650")
		return
	}
	v, err := h.settingService.UpdateDataRetentionSettings(c.Request.Context(), req)
	if err != nil {
		response.Error(c, http.StatusServiceUnavailable, "Data retention settings could not be saved")
		return
	}
	response.Success(c, v)
}
