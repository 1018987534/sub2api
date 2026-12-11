//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/stretchr/testify/require"
	"testing"
)

// Kept identical across baseline, candidate and rollback runs.
func TestPlazaTransactionBehavior(t *testing.T) {
	settings := customPlazaSettingsStub{values: map[string]string{}}
	billing := newTestBillingService()
	plaza := NewCustomModelPlazaService(settings, billing)
	var config CustomPlazaConfig
	require.NoError(t, json.Unmarshal([]byte(`{"id":"deepseek-v4-flash","family":"deepseek","billing_enabled":true,"context_limits":[],"fast_multiplier":1,"flex_multiplier":1,"ultrafast_multiplier":1,"tiers":[{"min_tokens":0,"max_tokens":0,"input":2,"output":8,"cache_read":0.04,"cache_write":0,"cache_write_1h":0,"cache_write_12h":0}]}`), &config))
	_, err := plaza.Configure(context.Background(), config, false)
	require.NoError(t, err)
	cost, err := billing.CalculateCost("deepseek-v4-flash", UsageTokens{InputTokens: 100, OutputTokens: 10}, 1)
	require.NoError(t, err)
	fmt.Printf("PLAZA_TRANSACTION input=100 output=10 multiplier=1 cost=%.9f\n", cost.TotalCost)
}
