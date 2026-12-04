package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/qqactivity"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQQBotGroupRatesAuthenticationAndResponse(t *testing.T) {
	dir := t.TempDir()
	token := strings.Repeat("a", 64)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "qq-bot-rates.token"), []byte(token), 0600))
	reads := 0
	h := &QQActivityHandler{tokenFile: filepath.Join(dir, "qq-activity-bridge.token"), groupRates: func(context.Context) ([]qqactivity.PublicGroupRate, error) {
		reads++
		return []qqactivity.PublicGroupRate{{ID: 98, Name: "特价", RateMultiplier: 0.08}}, nil
	}}
	r := gin.New()
	r.GET("/api/v1/qq-bot/group-rates", h.QQBotGroupRates)
	for _, auth := range []string{"", "Bearer wrong", "Basic " + token} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/qq-bot/group-rates", nil)
		req.Header.Set("Authorization", auth)
		r.ServeHTTP(w, req)
		require.Equal(t, 404, w.Code)
	}
	require.Zero(t, reads)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/qq-bot/group-rates", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
	require.Len(t, payload.Data, 1)
	require.Equal(t, map[string]any{"id": float64(98), "name": "特价", "rate_multiplier": 0.08}, payload.Data[0])
	h.groupRates = func(context.Context) ([]qqactivity.PublicGroupRate, error) {
		return nil, errors.New("private database detail")
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 503, w.Code)
	require.NotContains(t, w.Body.String(), "private database detail")
	require.NoError(t, os.Remove(filepath.Join(dir, "qq-bot-rates.token")))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, 404, w.Code)
}
