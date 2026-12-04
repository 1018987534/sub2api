package handler

import (
	"context"
	"crypto/subtle"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

// QQBotGroupRates uses a dedicated read-only credential, independent of user
// sessions and the activity bridge's write credential. No account data is returned.
func (h *QQActivityHandler) QQBotGroupRates(c *gin.Context) {
	value, err := os.ReadFile(filepath.Join(filepath.Dir(h.tokenFile), "qq-bot-rates.token"))
	expected := strings.TrimSpace(string(value))
	scheme, supplied, ok := strings.Cut(c.GetHeader("Authorization"), " ")
	if err != nil || len(expected) < 48 || !ok || !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare([]byte(expected), []byte(strings.TrimSpace(supplied))) != 1 {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	items, err := h.groupRates(ctx)
	if err != nil {
		response.Error(c, http.StatusServiceUnavailable, "Group rates temporarily unavailable")
		return
	}
	response.Success(c, items)
}
