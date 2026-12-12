package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2StabilityVisibility(t *testing.T) {
	for _, setting := range []string{"legacy", "shown", "hidden"} {
		for _, admin := range []bool{false, true} {
			name := setting + map[bool]string{false: "/public", true: "/admin"}[admin]
			t.Run(name, func(t *testing.T) {
				input := map[string]any{"enabled": true}
				if setting != "legacy" {
					input["show_stability"] = setting == "shown"
				}
				raw, err := json.Marshal(input)
				require.NoError(t, err)
				var cfg ChannelMonitorV2Config
				require.NoError(t, json.Unmarshal(raw, &cfg))
				groupID := int64(98)
				rate := 0.5
				matrix := &ChannelMonitorV2Matrix{GroupBy: ChannelMonitorV2GroupByPlatformGroup, Items: []ChannelMonitorV2MatrixRow{
					{Platform: PlatformOpenAI, GroupID: &groupID, Stability: &ChannelMonitorV2Stability{Rate: &rate}, Metrics: ChannelMonitorV2Metric{ErrorRate: 0.05}},
				}}
				svc := NewChannelMonitorV2Service(&channelMonitorV2RepoStub{config: cfg, matrix: matrix})
				reads := 0
				svc.SetAccountMetricsReader(func(context.Context) ([]AccountFirstTokenLatencyMetric, error) {
					reads++
					return []AccountFirstTokenLatencyMetric{{AccountID: 1, Groups: []AccountFirstTokenLatencyGroup{{GroupID: groupID}}, StabilitySuccessCount: 90, StabilityFailureCount: 10, StabilityWindowHours: 6}}, nil
				})
				result, err := svc.Matrix(context.Background(), ChannelMonitorV2Filter{}, ChannelMonitorV2GroupByPlatformGroup, admin)
				require.NoError(t, err)
				raw, err = json.Marshal(result)
				require.NoError(t, err)
				var body map[string]any
				require.NoError(t, json.Unmarshal(raw, &body))
				require.Equal(t, setting != "hidden", body["show_stability"])
				require.Equal(t, 0.05, result.Items[0].Metrics.ErrorRate)
				if setting == "hidden" {
					require.Nil(t, result.Items[0].Stability, "hidden data must also be absent from the API")
					require.Zero(t, reads, "hiding must skip optional account-stat reads")
				} else {
					require.Equal(t, 1, reads)
					require.InDelta(t, 0.9, *result.Items[0].Stability.Rate, 0.0001)
				}
			})
		}
	}
}
