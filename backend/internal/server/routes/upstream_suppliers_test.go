package routes

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestManualSupplierRoutesRequireAdminLogin(t *testing.T) {
	for _, tc := range []struct {
		name, role, method string
		status             int
	}{
		{"anonymous", "", "", 401},
		{"ordinary user", "user", service.AuditAuthMethodJWT, 403},
		{"admin API key", "admin", "admin_api_key", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := gin.New()
			group := engine.Group("/api/v1/admin", func(c *gin.Context) {
				if tc.role != "" {
					c.Set(string(middleware.ContextKeyUserRole), tc.role)
				}
				c.Set("auth_method", tc.method)
			})
			registerUpstreamSupplierRoutes(group, &handler.Handlers{Admin: &handler.AdminHandlers{UpstreamSupplier: adminhandler.NewUpstreamSupplierHandler(nil, nil)}})
			for _, endpoint := range []struct{ method, path string }{
				{"GET", ""}, {"POST", ""}, {"PUT", "/1"}, {"DELETE", "/1"},
				{"POST", "/1/merge"},
				{"GET", "/1/accounts"}, {"POST", "/1/accounts"}, {"POST", "/1/associations"}, {"DELETE", "/1/associations/2"},
			} {
				w := httptest.NewRecorder()
				engine.ServeHTTP(w, httptest.NewRequest(endpoint.method, "/api/v1/admin/upstream-suppliers"+endpoint.path, nil))
				require.Equal(t, tc.status, w.Code, endpoint.method+endpoint.path)
				if tc.role == "admin" {
					require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
				}
			}
		})
	}
}
