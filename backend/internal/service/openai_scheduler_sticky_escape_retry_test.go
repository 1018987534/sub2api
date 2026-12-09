//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAITotalDurationStickyEscapeUsesAvailableAlternative(t *testing.T) {
	for _, tc := range []struct {
		name                string
		failed, alternative bool
		want                int64
	}{
		{"failed_sticky", true, true, 12483},
		{"healthy_sticky", false, true, 12452},
		{"only_candidate", true, false, 12452},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
			groupID := int64(103)
			sticky := Account{ID: 12452, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1000, Priority: 0, GroupIDs: []int64{groupID}}
			alternative := Account{ID: 12483, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 500, Priority: 20, GroupIDs: []int64{groupID}}
			accounts := []Account{sticky}
			if tc.alternative {
				accounts = append(accounts, alternative)
			}
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:session_failure_retry": sticky.ID}}
			stats := &staticFirstTokenLatencyStatsCache{stats: map[int64]FirstTokenLatencyStats{
				sticky.ID:      {PredictedMS: 2000, SampleCount: 30, UpdatedAt: time.Now()},
				alternative.ID: {PredictedMS: 4000, SampleCount: 30, UpdatedAt: time.Now()},
			}}
			repo := &openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{SettingKeyTotalDurationPriorityEnabled: "true"}}
			svc := &OpenAIGatewayService{
				accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, cache: cache, cfg: &config.Config{},
				rateLimitService:   &RateLimitService{settingService: NewSettingService(repo, &config.Config{}), firstTokenLatencyStatsCache: stats},
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}), openaiAccountStats: newOpenAIAccountRuntimeStats(),
			}
			if tc.failed {
				for i := 0; i < 5; i++ {
					svc.openaiAccountStats.report(sticky.ID, false, nil)
				}
			}
			selection, _, err := svc.SelectAccountWithScheduler(context.Background(), &groupID, "", "session_failure_retry", "gpt-5.1", nil, OpenAIUpstreamTransportHTTPSSE, false)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, tc.want, selection.Account.ID, "a logged health escape must not immediately reselect the failed sticky account")
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		})
	}
}
