package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type gatewayModeHandlerRepo struct {
	service.SettingRepository
	values map[string]string
}

func (r *gatewayModeHandlerRepo) GetValue(_ context.Context, key string) (string, error) {
	if value, ok := r.values[key]; ok {
		return value, nil
	}
	return "", service.ErrSettingNotFound
}

func (r *gatewayModeHandlerRepo) Set(_ context.Context, key, value string) error {
	r.values[key] = value
	return nil
}

func TestGatewayRoutingModeHandlerPreservesSettingsAndRejectsInvalidMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	settings := service.DefaultGatewayRoutingSettings()
	settings.MonitorURL = "https://127.0.0.1:1" // Refused loopback; no external monitor.
	settings.PacketLossProtectionEnabled = false
	settings.Nodes = append(settings.Nodes, service.GatewayRoutingNodeSettings{ID: "ovh-us-01", Origin: "https://ovh.example"})
	raw, err := json.Marshal(settings)
	require.NoError(t, err)
	repo := &gatewayModeHandlerRepo{values: map[string]string{service.SettingKeyGatewayRoutingSettings: string(raw)}}
	h := NewSettingHandler(service.NewSettingService(repo, nil), nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.PUT("/settings/gateway-routing/mode", h.UpdateGatewayRoutingMode)
	for _, mode := range []string{"ovh_only", "regional"} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/settings/gateway-routing/mode", strings.NewReader(`{"routing_mode":"`+mode+`","nodes":[]}`))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, req)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		require.Contains(t, recorder.Body.String(), `"routing_mode":"`+mode+`"`)
		var stored service.GatewayRoutingSettings
		require.NoError(t, json.Unmarshal([]byte(repo.values[service.SettingKeyGatewayRoutingSettings]), &stored))
		require.Equal(t, settings.Nodes, stored.Nodes, "mode endpoint ignores unrelated payload fields")
		require.Equal(t, mode, stored.RoutingMode)
	}
	before := repo.values[service.SettingKeyGatewayRoutingSettings]
	for _, body := range []string{`{}`, `{`, `{"routing_mode":"invalid"}`, `{"routing_mode":1}`} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/settings/gateway-routing/mode", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, req)
		require.Equal(t, http.StatusBadRequest, recorder.Code)
		require.Equal(t, before, repo.values[service.SettingKeyGatewayRoutingSettings])
	}
}
