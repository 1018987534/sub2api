//go:build unit

package middleware

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAPIKeyAuthUserAccountBlacklist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	repo := &stubApiKeyRepo{getByKey: func(context.Context, string) (*service.APIKey, error) {
		return &service.APIKey{ID: 7, UserID: 42, Status: service.StatusActive, User: &service.User{ID: 42, Status: service.StatusActive, BlockedAccountIDs: []int64{11, 22}}}, nil
	}}
	svc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)
	for _, mw := range []gin.HandlerFunc{gin.HandlerFunc(NewAPIKeyAuthMiddleware(svc, nil, cfg)), APIKeyAuthWithSubscriptionGoogle(svc, nil, cfg)} {
		r := gin.New()
		r.Use(mw)
		r.GET("/t", func(c *gin.Context) {
			require.Equal(t, []int64{11, 22}, c.Request.Context().Value(ctxkey.UserBlockedAccountIDs))
			c.Status(200)
		})
		req := httptest.NewRequest(http.MethodGet, "/t", nil)
		req.Header.Set("Authorization", "Bearer fixture")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		require.Equal(t, 200, rec.Code)
	}
}
