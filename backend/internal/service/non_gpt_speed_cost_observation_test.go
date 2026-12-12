package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// The same fixture is run before, after and after reverting this change.
func TestNonGPTSpeedCostObservedBehavior(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformDeepseek, PlatformAnthropic, PlatformGemini} {
		accounts := []*Account{
			{ID: 1, Platform: platform, Type: AccountTypeAPIKey, RateMultiplier: floatPtr(1)},
			{ID: 2, Platform: platform, Type: AccountTypeAPIKey, RateMultiplier: floatPtr(0.1)},
		}
		cfg := &config.Config{}
		cfg.Gateway.OpenAIWS.LBTopK = 1
		scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{cfg: cfg}, stats: newOpenAIAccountRuntimeStats()}
		plan := scheduler.buildOpenAIAccountLoadPlan(context.Background(), OpenAIAccountScheduleRequest{Platform: platform, UseUpstreamTokenCost: true}, accounts, nil)
		require.NotEmpty(t, plan.selectionOrder)
		t.Logf("platform=%s equal_ttft expensive=1 cheap=2 selected=%d", platform, plan.selectionOrder[0].account.ID)
	}
}
