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

type rewardRecordAuthUsers struct {
	service.UserRepository
	user *service.User
}

func (r *rewardRecordAuthUsers) GetByID(context.Context, int64) (*service.User, error) {
	return r.user, nil
}

func (*rewardRecordAuthUsers) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

func TestLotteryRewardRecordsInheritAdminAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	adminAuth := middleware.NewAdminAuthMiddleware(nil, nil, nil, nil)
	registerLotteryRoutes(router.Group("/api/v1/admin", gin.HandlerFunc(adminAuth)), &handler.Handlers{Lottery: handler.NewLotteryHandler(nil, nil)})
	for _, path := range []string{"/api/v1/admin/lottery/rewards", "/api/v1/admin/lottery/rewards?status=claimed"} {
		record := httptest.NewRecorder()
		router.ServeHTTP(record, httptest.NewRequest("GET", path, nil))
		require.Equal(t, 401, record.Code, record.Body.String())
	}
	for _, path := range []string{"/api/v1/lottery/rewards", "/api/v1/lottery/reward-records"} {
		record := httptest.NewRecorder()
		router.ServeHTTP(record, httptest.NewRequest("GET", path, nil))
		require.Equal(t, 404, record.Code)
	}
}

func TestLotteryRewardRecordsRejectOrdinaryUserAndAllowAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		role string
		code int
	}{{service.RoleUser, 403}, {service.RoleAdmin, 400}} {
		t.Run(tc.role, func(t *testing.T) {
			user := &service.User{ID: 1, Email: "fixture@example.test", Role: tc.role, Status: service.StatusActive, Concurrency: 1}
			auth := service.NewAuthService(nil, nil, nil, nil, &config.Config{JWT: config.JWTConfig{Secret: "reward-history-test-secret", ExpireHour: 1}}, nil, nil, nil, nil, nil, nil, nil, nil)
			token, err := auth.GenerateToken(context.Background(), user)
			require.NoError(t, err)
			users := service.NewUserService(&rewardRecordAuthUsers{user: user}, nil, nil, nil)
			adminAuth := middleware.NewAdminAuthMiddleware(auth, users, nil, nil)
			router := gin.New()
			registerLotteryRoutes(router.Group("/api/v1/admin", gin.HandlerFunc(adminAuth)), &handler.Handlers{Lottery: handler.NewLotteryHandler(&service.LotteryService{}, nil)})
			// An invalid filter reaches the controller only after successful admin auth.
			req := httptest.NewRequest("GET", "/api/v1/admin/lottery/rewards?status=invalid", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			record := httptest.NewRecorder()
			router.ServeHTTP(record, req)
			require.Equal(t, tc.code, record.Code, record.Body.String())
			if tc.role == service.RoleAdmin {
				require.Contains(t, record.Body.String(), "REWARD_HISTORY_FILTER_INVALID")
			}
		})
	}
}
