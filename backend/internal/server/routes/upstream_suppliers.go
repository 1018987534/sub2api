package routes

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func registerUpstreamSupplierRoutes(admin *gin.RouterGroup, h *handler.Handlers) {
	suppliers := h.Admin.UpstreamSupplier
	if suppliers == nil {
		return
	}
	routes := admin.Group("/upstream-suppliers", middleware.AdminOnly(), func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if c.GetString("auth_method") != service.AuditAuthMethodJWT {
			middleware.AbortWithError(c, http.StatusForbidden, "SUPPLIER_ADMIN_SESSION_REQUIRED", "需要管理员登录会话")
			return
		}
		c.Next()
	})
	routes.GET("", suppliers.List)
	routes.POST("", suppliers.Save)
	routes.PUT("/:supplierID", suppliers.Save)
	routes.POST("/:supplierID/merge", suppliers.Merge)
	routes.DELETE("/:supplierID", suppliers.Delete)
	routes.GET("/:supplierID/accounts", suppliers.Accounts)
	routes.POST("/:supplierID/accounts", suppliers.CreateAccount)
	routes.POST("/:supplierID/associations", suppliers.Associate)
	routes.DELETE("/:supplierID/associations/:accountID", suppliers.Unlink)
}
