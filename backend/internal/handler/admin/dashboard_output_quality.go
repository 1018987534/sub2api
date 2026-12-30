package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/outputquality"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

func (h *DashboardHandler) GetOutputQuality(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Error(c, 401, "Authentication required")
		return
	}
	// A bounded cached private snapshot; no request-path DB scans or account writes.
	response.Success(c, outputquality.ReadSnapshot(outputquality.Root(), timezone.Now()))
}
