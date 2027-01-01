package routes

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestWelfareAdminRoutesAuthorization(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, role := range []string{"anonymous", service.RoleUser, service.RoleAdmin} {
		t.Run(role, func(t *testing.T) {
			user := &service.User{ID: 1, Email: "fixture@example.test", Role: role, Status: service.StatusActive, Concurrency: 1}
			auth := service.NewAuthService(nil, nil, nil, nil, &config.Config{JWT: config.JWTConfig{Secret: "welfare-route-fixture-key", ExpireHour: 1}}, nil, nil, nil, nil, nil, nil, nil, nil)
			token, err := auth.GenerateToken(context.Background(), user)
			require.NoError(t, err)
			users := service.NewUserService(&rewardRecordAuthUsers{user: user}, nil, nil, nil)
			guard := middleware.NewAdminAuthMiddleware(auth, users, nil, nil)
			router := gin.New()
			audited := 0
			admin := router.Group("/api/v1/admin", gin.HandlerFunc(guard), func(c *gin.Context) { audited++; c.Next() })
			registerWelfareRoutes(admin, &handler.Handlers{Welfare: handler.NewWelfareHandler(&service.WelfareService{}, nil, nil)})
			for _, tt := range []struct{ method, path string }{{"GET", "/capabilities"}, {"GET", ""}, {"POST", ""}, {"GET", "/1"}, {"POST", "/1/generate"}, {"PUT", "/1/status"}, {"GET", "/1/codes"}, {"GET", "/1/claims"}, {"GET", "/1/export"}} {
				req := httptest.NewRequest(tt.method, "/api/v1/admin/welfare-batches"+tt.path, nil)
				if role != "anonymous" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if role == "anonymous" {
					require.Equal(t, 401, rec.Code)
				} else if role == service.RoleUser {
					require.Equal(t, 403, rec.Code)
				} else {
					require.NotEqual(t, 401, rec.Code)
					require.NotEqual(t, 403, rec.Code)
					require.NotEqual(t, 404, rec.Code)
				}
			}
			if role == service.RoleAdmin {
				require.Equal(t, 9, audited)
			} else {
				require.Zero(t, audited)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/welfare-batches/1/export", nil))
			require.Equal(t, 404, rec.Code)
		})
	}
}
