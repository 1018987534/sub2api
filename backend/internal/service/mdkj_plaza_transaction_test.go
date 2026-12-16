//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMDKJPlazaTransactionProbe(t *testing.T) {
	plaza := NewCustomModelPlazaService(customPlazaSettingsStub{values: map[string]string{}}, newTestBillingService())
	for _, raw := range []string{
		`{"id":"deepseek-flash","family":"deepseek","tiers":[],"group_offers":[{"group_id":128,"group_name":"DeepSeek 官key（峰谷）","unit":"tokens","tiers":[{"min_tokens":0,"max_tokens":0,"input":1,"output":4,"cache_read":0.02,"cache_write":0}],"time_pricing":{"timezone":"Asia/Shanghai","weekdays_only":true,"excluded_dates":["10-01"],"periods":[{"start_time":"09:00","end_time":"12:00","multiplier":2}]}}]}`,
		`{"id":"deepseek-search","family":"deepseek","tiers":[],"group_offers":[{"group_id":128,"group_name":"DeepSeek 官key（峰谷）","unit":"requests","unit_price":0.005}]}`,
	} {
		var config CustomPlazaConfig
		require.NoError(t, json.Unmarshal([]byte(raw), &config))
		_, _, seeded := plazaSeed(config.ID)
		_, err := plaza.Configure(context.Background(), config, !seeded)
		require.NoError(t, err)
	}
	models, err := plaza.List(context.Background())
	require.NoError(t, err)
	encoded, err := json.Marshal(models)
	require.NoError(t, err)
	var public []map[string]any
	require.NoError(t, json.Unmarshal(encoded, &public))
	for _, id := range []string{"deepseek-flash", "deepseek-search"} {
		for _, model := range public {
			if model["id"] != id {
				continue
			}
			offers, _ := model["group_offers"].([]any)
			fmt.Printf("MODEL=%s GROUP_OFFERS=%d", id, len(offers))
			if len(offers) > 0 {
				offer := offers[0].(map[string]any)
				fmt.Printf(" UNIT=%s", offer["unit"])
				if price, ok := offer["unit_price"]; ok {
					fmt.Printf(" PRICE=%v", price)
				}
				if pricing, ok := offer["time_pricing"].(map[string]any); ok {
					fmt.Printf(" WEEKDAYS=%v EXCLUDED=%d", pricing["weekdays_only"], len(pricing["excluded_dates"].([]any)))
				}
			}
			fmt.Println()
		}
	}
}
