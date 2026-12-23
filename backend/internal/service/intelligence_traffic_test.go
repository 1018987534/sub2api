package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/stretchr/testify/require"
)

type trafficTestCache struct {
	schedulerTestGatewayCache
	hits map[IntelligenceScope][]IntelligenceSuccess
	err  error
}

func (c *trafficTestCache) AddIntelligenceSuccess(_ context.Context, k IntelligenceScope, e IntelligenceSuccess) error {
	if c.hits == nil {
		c.hits = map[IntelligenceScope][]IntelligenceSuccess{}
	}
	c.hits[k] = append([]IntelligenceSuccess{e}, c.hits[k]...)
	return c.err
}
func (c *trafficTestCache) RecentIntelligenceSuccesses(_ context.Context, k IntelligenceScope) ([]IntelligenceSuccess, error) {
	return c.hits[k], c.err
}

func TestIntelligenceTrafficSuccessScope(t *testing.T) {
	cache := &trafficTestCache{}
	s := &OpenAIGatewayService{cache: cache}
	group := &Group{ID: 79, Name: "不降智", Platform: PlatformOpenAI, Status: StatusActive}
	c := intelligence.DefaultConfig(group.ID)
	key := &APIKey{ID: 33, UserID: 22, User: &User{Role: RoleUser}, Group: group, GroupID: &group.ID}
	ctx := context.Background()
	record := func(r *OpenAIForwardResult) {
		s.RecordIntelligenceSuccess(ctx, key, c.Model, c.Protocol, "do-not-store-session", 2, r)
	}
	for _, r := range []*OpenAIForwardResult{nil, {ClientDisconnect: true}, {ImageCount: 1}, {ImageEndpoint: true}, {OpenAIWSMode: true}, {OpenAIWSMode: true, UpstreamTerminalEvent: "response.failed"}} {
		record(r)
	}
	key.User.Role = RoleAdmin
	record(&OpenAIForwardResult{})
	key.User.Role = RoleUser
	group.Status = "disabled"
	record(&OpenAIForwardResult{})
	group.Status = StatusActive
	require.Empty(t, cache.hits)
	record(&OpenAIForwardResult{})
	require.Zero(t, s.intelligenceTarget(ctx, c).accountID)
	record(&OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.completed"})
	require.Equal(t, int64(2), s.intelligenceTarget(ctx, c).accountID)
	require.NotContains(t, cache.hits[IntelligenceScope{group.ID, c.Model, c.Protocol}][0].Session, "do-not-store-session")
	for _, field := range []string{"group", "protocol", "model"} {
		other := c
		switch field {
		case "group":
			other.GroupID++
		case "protocol":
			other.Protocol = "messages"
		case "model":
			other.Model += "-other"
		}
		require.Zero(t, s.intelligenceTarget(ctx, other).accountID)
	}
	key.ID++
	record(&OpenAIForwardResult{})
	require.Equal(t, 2, s.intelligenceTarget(ctx, c).sessions)
	require.Empty(t, cache.sessionBindings)
}

func TestIntelligenceTrafficMigration(t *testing.T) {
	now := time.Now()
	n := now.Unix()
	a := IntelligenceSuccess{1, n - 3, "conversation"}
	b := IntelligenceSuccess{2, n - 1, "conversation"}
	occasional := IntelligenceSuccess{1, n, "other"}
	require.Equal(t, int64(2), intelligenceTrafficTarget([]IntelligenceSuccess{occasional, b, b, a, a, a, a}, now).accountID)
	require.Zero(t, intelligenceTrafficTarget([]IntelligenceSuccess{b, a, a, a}, now).accountID)
	require.Zero(t, intelligenceTrafficTarget([]IntelligenceSuccess{b, b}, now.Add(IntelligenceTrafficWindow)).accountID)
	anon := IntelligenceSuccess{2, n, ""}
	target := intelligenceTrafficTarget([]IntelligenceSuccess{anon, anon}, now)
	require.Equal(t, int64(2), target.accountID)
	require.Zero(t, target.sessions)
	require.Equal(t, int64(1), intelligenceTrafficTarget([]IntelligenceSuccess{b, b, b, {1, n, "one"}, {1, n, "two"}}, now).accountID)
}

func TestIntelligenceTrafficFollowsServedAccount(t *testing.T) {
	for _, mode := range []string{"served", "unavailable", "busy", "isolated", "cooldown", "cache_error", "expired", "single"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				resetOpenAIAdvancedSchedulerSettingCacheForTest()
				t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
				group := Group{ID: 79, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
				c := intelligence.DefaultConfig(group.ID)
				c.ReasoningEffort = "low"
				key := &APIKey{ID: 33, UserID: 22, User: &User{Role: RoleUser}, Group: &group, GroupID: &group.ID}
				accounts := []Account{}
				for _, id := range []int64{1, 2} {
					accounts = append(accounts, Account{ID: id, Priority: int(id), Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{79}, Groups: []*Group{&group}, Credentials: map[string]any{"api_key": "sk-fixed-fixture", "base_url": "https://fixed.example.com"}, Extra: map[string]any{"use_responses_api": true}})
				}
				cache := &trafficTestCache{}
				upstream := &fixedFingerprintUpstream{}
				released := []int64{}
				slots := map[int64]bool{}
				repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}}
				s := &OpenAIGatewayService{cfg: &config.Config{}, cache: cache, accountRepo: repo, httpUpstream: upstream, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{releasedIDs: &released, acquireResults: slots})}
				ctx := context.Background()
				record := func(id int64, session string) {
					s.RecordIntelligenceSuccess(ctx, key, c.Model, c.Protocol, session, id, &OpenAIForwardResult{})
				}
				record(1, "moved")
				record(1, "moved")
				record(1, "moved")
				s.RecordIntelligenceSuccess(ctx, key, c.Model, c.Protocol, "moved", 1, &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.failed"})
				record(2, "moved")
				if mode != "single" {
					record(2, "moved")
				}
				record(1, "occasional")
				want := int64(1)
				switch mode {
				case "served":
					want = 2
				case "unavailable":
					repo.accounts = accounts[:1]
				case "busy":
					slots[2] = false
				case "isolated":
					accounts[1].Extra[intelligenceRecoveryRequiredKey] = true
				case "cooldown":
					until := time.Now().Add(time.Hour)
					accounts[1].TempUnschedulableUntil = &until
				case "cache_error":
					cache.err = errors.New("read failed")
				case "expired":
					time.Sleep(IntelligenceTrafficWindow)
				}
				r := s.runIntelligenceCheck(ctx, c, &group, func(context.Context) (intelligence.DubiasScorer, error) { return fixedFingerprintScorer{"normal"}, nil })
				require.Equal(t, "normal", r.Status, r.Error)
				require.Equal(t, want, r.AccountID)
				require.Equal(t, []int64{want, want, want}, upstream.ids)
				require.Equal(t, []int64{want}, released)
				require.Empty(t, cache.sessionBindings)
			})
		})
	}
}
