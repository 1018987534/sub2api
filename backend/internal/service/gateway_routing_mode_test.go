package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestGatewayRoutingModePreservesRegionalSettings(t *testing.T) {
	ctx := context.Background()
	repo := newGatewayRoutingRepoStub()
	svc := NewSettingService(repo, &config.Config{})
	settings := DefaultGatewayRoutingSettings()
	settings.OVHGeoPercent = 37
	settings.Nodes = append(settings.Nodes, GatewayRoutingNodeSettings{ID: gatewayRoutingOVHNodeID, Origin: "https://ovh.example", MaxConcurrency: 17})
	require.NoError(t, svc.SetGatewayRoutingSettings(ctx, settings))
	for _, mode := range []string{gatewayRoutingModeOVHOnly, gatewayRoutingModeRegional} {
		got, err := svc.SetGatewayRoutingMode(ctx, mode)
		require.NoError(t, err)
		expected := cloneGatewayRoutingSettings(settings)
		expected.RoutingMode = mode
		require.Equal(t, expected, got, "switch only changes routing_mode")
		readback, err := NewSettingService(repo, &config.Config{}).GetGatewayRoutingSettings(ctx)
		require.NoError(t, err)
		require.Equal(t, expected, readback, "mode survives service recreation")
	}
	before, err := repo.GetValue(ctx, SettingKeyGatewayRoutingSettings)
	require.NoError(t, err)
	for _, mode := range []string{"", "invalid", "OVH_ONLY"} {
		_, err := svc.SetGatewayRoutingMode(ctx, mode)
		require.ErrorContains(t, err, "routing_mode")
	}
	after, err := repo.GetValue(ctx, SettingKeyGatewayRoutingSettings)
	require.NoError(t, err)
	require.Equal(t, before, after, "invalid mode cannot write settings")
}

func TestGatewayRoutingModeLegacyAndValidation(t *testing.T) {
	var legacy GatewayRoutingSettings
	require.NoError(t, json.Unmarshal([]byte(`{"ovh_geo_percent":0}`), &legacy))
	require.Equal(t, gatewayRoutingModeRegional, legacy.RoutingMode)
	settings := DefaultGatewayRoutingSettings()
	settings.RoutingMode = gatewayRoutingModeOVHOnly
	require.ErrorContains(t, normalizeAndValidateGatewayRoutingSettings(settings), "requires a configured OVH node")
	settings.Nodes = append(settings.Nodes, GatewayRoutingNodeSettings{ID: gatewayRoutingOVHNodeID, Origin: "https://ovh.example"})
	require.NoError(t, normalizeAndValidateGatewayRoutingSettings(settings))
	settings.RoutingMode = "unknown"
	require.ErrorContains(t, normalizeAndValidateGatewayRoutingSettings(settings), "routing_mode")
}

func TestGatewayRoutingModeRuntimeKeepsTargetsAndRestoresWeights(t *testing.T) {
	settings := packetLossSettings()
	settings.PacketLossProtectionEnabled = false
	settings.OVHGeoPercent = 37
	settings.OverflowNodeID = settings.Nodes[1].ID
	settings.Nodes = append(settings.Nodes, GatewayRoutingNodeSettings{ID: gatewayRoutingOVHNodeID, Origin: "https://ovh.example"})
	svc := NewSettingService(newGatewayRoutingRepoStub(), &config.Config{})
	for _, mode := range []string{gatewayRoutingModeRegional, gatewayRoutingModeOVHOnly, gatewayRoutingModeRegional} {
		settings.RoutingMode = mode
		runtime := packetLossRuntime(settings)
		runtime.Nodes[1].OverflowFallback = true
		got := svc.finalizeGatewayRoutingRuntime(context.Background(), settings, runtime, time.Now().UTC())
		require.Equal(t, mode, got.RoutingMode)
		for i, node := range got.Nodes {
			require.Equal(t, settings.Nodes[i].TargetWeight, node.TargetWeight)
			if mode == gatewayRoutingModeOVHOnly && node.ID != gatewayRoutingOVHNodeID {
				require.Zero(t, node.EffectiveWeight)
				require.False(t, node.OverflowFallback)
				require.Equal(t, "mode_standby", node.Status)
			} else {
				require.Equal(t, settings.Nodes[i].TargetWeight, node.EffectiveWeight)
			}
		}
	}
}
