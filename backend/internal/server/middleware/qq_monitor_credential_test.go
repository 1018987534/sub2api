//go:build unit

package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

func TestQQMonitorCredentialScopeRotationAndUserState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.JWT.Secret = "unit-test-secret-not-for-deployment"
	cfg.Pricing.DataDir = t.TempDir()
	user := &service.User{ID: 2, Email: "monitor@example.test", Role: "user", Status: service.StatusActive, TokenVersion: 7}
	repo := &stubJWTUserRepo{users: map[int64]*service.User{2: user}}
	auth := service.NewAuthService(nil, repo, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	users := service.NewUserService(repo, nil, nil, nil)
	router := gin.New()
	router.Use(gin.HandlerFunc(NewJWTAuthMiddleware(auth, users, nil, nil)))
	reads := []string{"/api/v1/auth/me", "/api/v1/groups/available", "/api/v1/groups/rates", "/api/v1/groups/pool-status", "/api/v1/channel-monitor-v2/matrix", "/api/v1/channel-monitor-v2/snapshot", "/api/v1/intelligence-checks/status", "/api/v1/announcements"}
	denied := []string{"/api/v1/admin/users", "/api/v1/keys", "/api/v1/user/profile", "/api/v1/client-downloads/tickets", "/api/v1/intelligence-checks/1/records/2", "/api/v1/groups/pool-status/", "/api/v1/auth/revoke-all-sessions"}
	for _, path := range append(reads, denied...) {
		router.Any(path, func(c *gin.Context) {
			subject, ok := GetAuthSubjectFromContext(c)
			require.True(t, ok)
			c.JSON(200, gin.H{"user_id": subject.UserID})
		})
	}
	request := func(method, path, token string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		router.ServeHTTP(w, r)
		if w.Code == 401 {
			t.Logf("auth refusal: %s", w.Body.String())
		}
		return w.Code
	}
	file := filepath.Join(cfg.Pricing.DataDir, "qq-bot-monitor.json")
	token := service.QQMonitorTokenPrefix + strings.Repeat("a", 64)
	write := func(value any) {
		data, err := json.Marshal(value)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(file, data, 0600))
	}
	require.Equal(t, 401, request("GET", reads[0], token), "missing credential must fail closed")
	write(map[string]any{"user_id": 2, "token": token})
	validated, err := auth.ValidateQQMonitorCredential(t.Context(), token)
	require.NoError(t, err)
	require.Equal(t, int64(2), validated.UserID)
	for _, path := range reads {
		require.Equal(t, 200, request("GET", path, token), path)
		for _, method := range []string{"POST", "PUT", "DELETE", "PATCH", "HEAD"} {
			require.Equal(t, 403, request(method, path, token), method+" "+path)
		}
	}
	for _, path := range denied {
		require.Equal(t, 403, request("GET", path, token), path)
	}
	require.Equal(t, 200, request("GET", reads[3]+"?range=90m", token))
	require.Equal(t, 401, request("GET", reads[0], token+"wrong"))
	rotated := service.QQMonitorTokenPrefix + strings.Repeat("b", 64)
	write(map[string]any{"user_id": 2, "token": rotated})
	require.Equal(t, 401, request("GET", reads[0], token))
	require.Equal(t, 200, request("GET", reads[0], rotated))
	user.Role = "admin"
	require.Equal(t, 401, request("GET", reads[0], rotated), "admin subject must be rejected")
	user.Role = "user"
	user.Status = "inactive"
	require.Equal(t, 401, request("GET", reads[0], rotated))
	user.Status = service.StatusActive
	write(map[string]any{"user_id": 0, "token": rotated})
	require.Equal(t, 401, request("GET", reads[0], rotated))
	require.NoError(t, os.WriteFile(file, []byte("invalid-json"), 0600))
	require.Equal(t, 401, request("GET", reads[0], rotated))
	require.NoError(t, os.Remove(file))
	require.Equal(t, 401, request("GET", reads[0], rotated))
	// Existing JWT expiration remains enforced independently of service access.
	claims := service.JWTClaims{UserID: 2, TokenVersion: 7, RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute))}}
	expired, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(cfg.JWT.Secret))
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, request("GET", reads[3], expired))
}
