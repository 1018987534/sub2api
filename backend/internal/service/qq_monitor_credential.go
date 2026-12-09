package service

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// QQMonitorTokenPrefix separates the bot's revocable read-only credential from
// user login sessions. It never authorizes a model request or a panel write.
const QQMonitorTokenPrefix = "qqmon_"

func QQMonitorReadAllowed(method, path string) bool {
	if method != http.MethodGet {
		return false
	}
	switch path {
	case "/api/v1/auth/me", "/api/v1/groups/available", "/api/v1/groups/rates",
		"/api/v1/groups/pool-status", "/api/v1/channel-monitor-v2/matrix",
		"/api/v1/channel-monitor-v2/snapshot", "/api/v1/intelligence-checks/status",
		"/api/v1/announcements":
		return true
	default:
		return false
	}
}

// ValidateQQMonitorCredential reads the current credential on every request so
// replacing or removing the protected file immediately rotates or revokes it.
// The configured subject must remain an active ordinary user.
func (s *AuthService) ValidateQQMonitorCredential(ctx context.Context, supplied string) (*JWTClaims, error) {
	if s == nil || s.cfg == nil || s.userRepo == nil || s.cfg.Pricing.DataDir == "" ||
		!strings.HasPrefix(supplied, QQMonitorTokenPrefix) || len(supplied) > maxTokenLength {
		return nil, ErrInvalidToken
	}
	data, err := os.ReadFile(filepath.Join(s.cfg.Pricing.DataDir, "qq-bot-monitor.json"))
	if err != nil {
		return nil, ErrInvalidToken
	}
	var credential struct {
		UserID int64  `json:"user_id"`
		Token  string `json:"token"`
	}
	if json.Unmarshal(data, &credential) != nil || credential.UserID <= 0 ||
		len(credential.Token) < len(QQMonitorTokenPrefix)+48 ||
		!strings.HasPrefix(credential.Token, QQMonitorTokenPrefix) ||
		subtle.ConstantTimeCompare([]byte(credential.Token), []byte(supplied)) != 1 {
		return nil, ErrInvalidToken
	}
	user, err := s.userRepo.GetByID(ctx, credential.UserID)
	if err != nil || user == nil || !user.IsActive() || user.Role != "user" {
		return nil, ErrInvalidToken
	}
	return &JWTClaims{UserID: user.ID, Email: user.Email, Role: user.Role, TokenVersion: resolvedTokenVersion(user)}, nil
}
