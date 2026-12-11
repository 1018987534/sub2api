package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2StabilityWeightedHomeSamples(t *testing.T) {
	for _, admin := range []bool{false, true} {
		t.Run(map[bool]string{false: "public", true: "admin"}[admin], func(t *testing.T) {
			groupID, otherID, emptyID := int64(98), int64(99), int64(100)
			matrix := &ChannelMonitorV2Matrix{GroupBy: ChannelMonitorV2GroupByPlatformGroup, Items: []ChannelMonitorV2MatrixRow{
				{Platform: PlatformOpenAI, GroupID: &groupID, Metrics: ChannelMonitorV2Metric{ErrorRate: 0}},
				{Platform: PlatformOpenAI, GroupID: &otherID},
				{Platform: PlatformOpenAI, GroupID: &emptyID},
				{Platform: PlatformAnthropic, GroupID: &groupID},
			}}
			svc := NewChannelMonitorV2Service(&channelMonitorV2RepoStub{config: ChannelMonitorV2Config{Enabled: true}, matrix: matrix})
			calls := 0
			svc.SetAccountMetricsReader(func(context.Context) ([]AccountFirstTokenLatencyMetric, error) {
				calls++
				groups := []AccountFirstTokenLatencyGroup{{GroupID: groupID}, {GroupID: groupID}}
				first := AccountFirstTokenLatencyMetric{AccountID: 1, AccountName: "private-name", Groups: groups, StabilitySuccessCount: 90, StabilityFailureCount: 10, StabilityExcludedCount: 900, StabilityWindowHours: 6}
				return []AccountFirstTokenLatencyMetric{
					first, first, // Duplicate rows/bindings must not double weight an account.
					{AccountID: 2, Groups: groups, StabilitySuccessCount: 10, StabilityWindowHours: 24},
					{AccountID: 3, Groups: []AccountFirstTokenLatencyGroup{{GroupID: otherID}}, StabilityFailureCount: 1, StabilityWindowHours: 24},
					{AccountID: 4, Groups: []AccountFirstTokenLatencyGroup{{GroupID: emptyID}}, StabilityExcludedCount: 100},
					{AccountID: 5, Groups: []AccountFirstTokenLatencyGroup{{GroupID: 999}}, StabilityFailureCount: 9999},
				}, nil
			})
			for _, period := range []string{"90m", "24h", "7d", "30d"} {
				filter, err := svc.ParseFilter(period, nil, nil, nil)
				require.NoError(t, err)
				out, err := svc.Matrix(context.Background(), filter, ChannelMonitorV2GroupByPlatformGroup, admin)
				require.NoError(t, err)
				actual := out.Items[0].Stability
				require.NotNil(t, actual)
				require.InDelta(t, 100.0/110, *actual.Rate, 1e-12, "sum attempts, do not average account percentages")
				require.True(t, actual.HasSamples)
				require.True(t, actual.Reliable)
				require.Equal(t, 24, actual.WindowHours)
				require.True(t, actual.MixedWindows)
				require.Zero(t, out.Items[0].Metrics.ErrorRate, "passive availability must remain independent")
				require.Zero(t, *out.Items[1].Stability.Rate)
				require.False(t, out.Items[1].Stability.Reliable)
				require.Nil(t, out.Items[2].Stability.Rate)
				require.False(t, out.Items[2].Stability.HasSamples)
				require.Nil(t, out.Items[3].Stability)
				payload, err := json.Marshal(out)
				require.NoError(t, err)
				for _, secret := range []string{"private-name", "account_id", "success_count", "failure_count", "excluded_count"} {
					require.NotContains(t, string(payload), secret)
				}
			}
			require.Equal(t, 4, calls, "one batched home-stat read per refresh")
		})
	}
}

func TestChannelMonitorV2StabilityFailureAndScope(t *testing.T) {
	groupID := int64(98)
	matrix := &ChannelMonitorV2Matrix{GroupBy: ChannelMonitorV2GroupByPlatformGroup, Items: []ChannelMonitorV2MatrixRow{{Platform: PlatformOpenAI, GroupID: &groupID}}}
	svc := NewChannelMonitorV2Service(&channelMonitorV2RepoStub{config: ChannelMonitorV2Config{Enabled: true}, matrix: matrix})
	svc.SetAccountMetricsReader(func(context.Context) ([]AccountFirstTokenLatencyMetric, error) {
		return nil, errors.New("shared statistics unavailable")
	})
	out, err := svc.Matrix(context.Background(), ChannelMonitorV2Filter{}, matrix.GroupBy, false)
	require.NoError(t, err)
	require.Nil(t, out.Items[0].Stability)
	for _, grouping := range []ChannelMonitorV2GroupBy{ChannelMonitorV2GroupByPlatform, ChannelMonitorV2GroupByPlatformModel, ChannelMonitorV2GroupByPlatformGroupModel} {
		matrix.GroupBy = grouping
		svc.SetAccountMetricsReader(func(context.Context) ([]AccountFirstTokenLatencyMetric, error) {
			t.Fatal("group stability must not be presented as platform/model stability")
			return nil, nil
		})
		_, err := svc.Matrix(context.Background(), ChannelMonitorV2Filter{}, grouping, false)
		require.NoError(t, err)
	}
}

type monitorStabilityAccounts struct {
	AccountRepository
	accounts []Account
	t        *testing.T
}

func (r monitorStabilityAccounts) ListAllWithFilters(_ context.Context, platform, accountType, status, search string, groupID int64, privacy string) ([]Account, error) {
	require.Equal(r.t, []string{PlatformOpenAI, AccountTypeAPIKey, StatusActive, "", ""}, []string{platform, accountType, status, search, privacy})
	require.Zero(r.t, groupID)
	return r.accounts, nil
}

func TestChannelMonitorV2StabilityProviderUsesRealHomeMetricPath(t *testing.T) {
	group := &Group{ID: 98, Name: "test-group", Platform: PlatformOpenAI, Status: StatusActive}
	account := Account{ID: 1, Name: "relay", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		GroupIDs: []int64{group.ID}, Groups: []*Group{group}, AccountGroups: []AccountGroup{{AccountID: 1, GroupID: group.ID, Group: group}}}
	cache := &stabilityMemoryCache{stability: map[int64]AccountStabilityStats{1: {SuccessCount: 18, FailureCount: 2, ExcludedCount: 100, WindowHours: 6}}}
	cache.stats = map[int64]FirstTokenLatencyStats{1: {PredictedMS: 5000, SampleCount: 20, UpdatedAt: time.Now()}}
	rateLimit := &RateLimitService{firstTokenLatencyStatsCache: cache}
	home, err := rateLimit.AccountFirstTokenLatencyMetrics(context.Background(), []Account{account})
	require.NoError(t, err)
	require.Len(t, home, 1)
	matrix := &ChannelMonitorV2Matrix{GroupBy: ChannelMonitorV2GroupByPlatformGroup, Items: []ChannelMonitorV2MatrixRow{{Platform: PlatformOpenAI, GroupID: &group.ID}}}
	svc := ProvideChannelMonitorV2Service(&channelMonitorV2RepoStub{config: ChannelMonitorV2Config{Enabled: true}, matrix: matrix}, nil, monitorStabilityAccounts{accounts: []Account{account}, t: t}, rateLimit)
	out, err := svc.Matrix(context.Background(), ChannelMonitorV2Filter{}, matrix.GroupBy, true)
	require.NoError(t, err)
	require.Equal(t, *home[0].StabilityRate, *out.Items[0].Stability.Rate)
	require.Equal(t, home[0].StabilityWindowHours, out.Items[0].Stability.WindowHours)
	t.Log("HOME=90.0%; MONITOR=90.0%; EXCLUDED=100 not in denominator")
}
