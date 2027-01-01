package routes

import (
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/gin-gonic/gin"
)

// Registered only under the authenticated, audited administrator group.
func registerWelfareRoutes(admin *gin.RouterGroup, h *handler.Handlers) {
	if h.Welfare == nil {
		return
	}
	welfare := admin.Group("/welfare-batches")
	welfare.Use(func(c *gin.Context) { c.Header("Cache-Control", "no-store"); c.Next() })
	welfare.GET("/capabilities", h.Welfare.AdminCapabilities)
	welfare.GET("", h.Welfare.AdminList)
	welfare.POST("", h.Welfare.AdminCreate)
	welfare.GET("/:id", h.Welfare.AdminGet)
	welfare.POST("/:id/generate", h.Welfare.AdminGenerate)
	welfare.PUT("/:id/status", h.Welfare.AdminStatus)
	welfare.GET("/:id/codes", h.Welfare.AdminCodes)
	welfare.GET("/:id/claims", h.Welfare.AdminClaims)
	welfare.GET("/:id/export", h.Welfare.AdminExport)
}
