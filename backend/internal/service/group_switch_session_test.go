package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

type sessionRouteTestCache struct {
	GatewayCache
	routes   map[string]SessionLastRoute
	bindings map[string]int64
	readErr  error
}

func newSessionRouteTestCache() *sessionRouteTestCache {
	return &sessionRouteTestCache{GatewayCache: &schedulerTestGatewayCache{}, routes: map[string]SessionLastRoute{}, bindings: map[string]int64{}}
}

func (c *sessionRouteTestCache) GetSessionLastRoute(_ context.Context, userID int64, session string) (*SessionLastRoute, error) {
	if c.readErr != nil {
		return nil, c.readErr
	}
	route, ok := c.routes[fmt.Sprintf("%d:%s", userID, session)]
	if !ok {
		return nil, nil
	}
	return &route, nil
}

func (c *sessionRouteTestCache) SetSessionLastRoute(_ context.Context, userID int64, session string, route SessionLastRoute, _ time.Duration) error {
	key := fmt.Sprintf("%d:%s", userID, session)
	if c.routes[key].StartedAt <= route.StartedAt {
		c.routes[key] = route
	}
	return nil
}

func (c *sessionRouteTestCache) GetSessionAccountID(_ context.Context, groupID int64, session string) (int64, error) {
	if accountID := c.bindings[fmt.Sprintf("%d:%s", groupID, session)]; accountID > 0 {
		return accountID, nil
	}
	return 0, ErrStickySessionNotFound
}

func (c *sessionRouteTestCache) SetSessionAccountID(_ context.Context, groupID int64, session string, accountID int64, _ time.Duration) error {
	c.bindings[fmt.Sprintf("%d:%s", groupID, session)] = accountID
	return nil
}

func (c *sessionRouteTestCache) DeleteSessionAccountID(_ context.Context, groupID int64, session string) error {
	delete(c.bindings, fmt.Sprintf("%d:%s", groupID, session))
	return nil
}

func sessionRouteTestContext(userID int64) context.Context {
	return context.WithValue(context.Background(), ctxkey.UserID, userID)
}

func releaseGroupSwitchSelection(selection *AccountSelectionResult) {
	if selection != nil && selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestGroupSwitchPreferenceBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name     string
		user     int64
		group    int64
		canMove  bool
		excluded map[int64]struct{}
		readErr  error
		want     []bool
	}{
		{name: "switch excludes previous", user: 42, group: 2, canMove: true, want: []bool{true}},
		{name: "same group keeps ordinary routing", user: 42, group: 1, canMove: true, want: []bool{false}},
		{name: "other user is isolated", user: 43, group: 2, canMove: true, want: []bool{false}},
		{name: "no authenticated user is ignored", group: 2, canMove: true, want: []bool{false}},
		{name: "unmovable continuation is preserved", user: 42, group: 2, want: []bool{false}},
		{name: "failed account remains hard excluded", user: 42, group: 2, canMove: true, excluded: map[int64]struct{}{11: {}}, want: []bool{true}},
		{name: "cache failure retains ordinary routing", user: 42, group: 2, canMove: true, readErr: errors.New("cache unavailable"), want: []bool{false}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cache := newSessionRouteTestCache()
			cache.routes["42:openai:conversation"] = SessionLastRoute{GroupID: 1, AccountID: 11}
			cache.readErr = tt.readErr
			var calls []bool
			selection, err := selectWithGroupSwitchPreference(sessionRouteTestContext(tt.user), cache, &tt.group, "openai:conversation", tt.excluded, tt.canMove,
				func(_ context.Context, excluded map[int64]struct{}) (*AccountSelectionResult, error) {
					_, avoided := excluded[11]
					calls = append(calls, avoided)
					return &AccountSelectionResult{Account: &Account{ID: 22}}, nil
				})
			require.NoError(t, err)
			require.Equal(t, int64(22), selection.Account.ID)
			require.Equal(t, tt.want, calls)
		})
	}
}

func TestGroupSwitchPreferenceFallbackPreservesHardExclusions(t *testing.T) {
	cache := newSessionRouteTestCache()
	cache.routes["42:openai:conversation"] = SessionLastRoute{GroupID: 1, AccountID: 11}
	groupID := int64(2)
	excluded := map[int64]struct{}{33: {}}
	calls := 0
	selection, err := selectWithGroupSwitchPreference(sessionRouteTestContext(42), cache, &groupID, "openai:conversation", excluded, true,
		func(_ context.Context, exclusions map[int64]struct{}) (*AccountSelectionResult, error) {
			calls++
			require.Contains(t, exclusions, int64(33))
			if _, avoided := exclusions[11]; avoided {
				return nil, fmt.Errorf("no alternate: %w", ErrNoAvailableAccounts)
			}
			return &AccountSelectionResult{Account: &Account{ID: 11}}, nil
		})
	require.NoError(t, err)
	require.Equal(t, int64(11), selection.Account.ID)
	require.Equal(t, 2, calls)
	require.Equal(t, map[int64]struct{}{33: {}}, excluded, "caller's failover state must remain unchanged")
}

func TestGroupSwitchPreferenceDoesNotRetryOperationalErrors(t *testing.T) {
	cache := newSessionRouteTestCache()
	cache.routes["42:openai:conversation"] = SessionLastRoute{GroupID: 1, AccountID: 11}
	groupID := int64(2)
	calls := 0
	_, err := selectWithGroupSwitchPreference(sessionRouteTestContext(42), cache, &groupID, "openai:conversation", nil, true,
		func(_ context.Context, _ map[int64]struct{}) (*AccountSelectionResult, error) {
			calls++
			return nil, context.Canceled
		})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, calls)
}

func TestOpenAIGroupSwitchAcrossSchedulerModes(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		t.Run(fmt.Sprintf("advanced=%t", advanced), func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			cache := newSessionRouteTestCache()
			ctx := sessionRouteTestContext(42)
			groupA, groupB := int64(1), int64(2)
			accounts := []Account{
				{ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, Priority: 0, GroupIDs: []int64{1, 2}},
				{ID: 22, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, Priority: 10, GroupIDs: []int64{1, 2}},
			}
			svc := &OpenAIGatewayService{
				accountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}},
				cache:       cache, cfg: newSchedulerTestOpenAIWSV2Config(),
				rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService(fmt.Sprint(advanced), "false"),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			}
			require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, &groupA, "conversation", 11))
			// Even a target group's previous binding must not defeat the switch.
			require.NoError(t, svc.BindStickySession(ctx, &groupB, "conversation", 11))
			baseline, _, err := svc.selectAccountWithSchedulerBySize(ctx, &groupB, "", "conversation", "gpt-5.1", nil, OpenAIUpstreamTransportAny, "", "", false, PlatformOpenAI, true, false)
			require.NoError(t, err)
			require.Equal(t, int64(11), baseline.Account.ID, "same input reproduces previous behavior")
			releaseGroupSwitchSelection(baseline)
			selectAccount := func(group *int64, exclusions map[int64]struct{}) *AccountSelectionResult {
				selection, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, group, "", "conversation", "gpt-5.1", exclusions, OpenAIUpstreamTransportAny, "", false, true, false)
				require.NoError(t, err)
				require.NotNil(t, selection)
				t.Cleanup(func() { releaseGroupSwitchSelection(selection) })
				return selection
			}
			selection := selectAccount(&groupB, nil)
			require.Equal(t, int64(22), selection.Account.ID)
			require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, &groupB, "conversation", 22))
			require.Equal(t, int64(22), selectAccount(&groupB, nil).Account.ID, "same-group continuation keeps new account")
			require.Equal(t, int64(11), selectAccount(&groupA, nil).Account.ID, "switching back avoids the most recent account")
			require.NoError(t, svc.BindStickySessionAfterProfitAdmission(ctx, &groupA, "conversation", 11))
			require.Equal(t, int64(11), selectAccount(&groupB, map[int64]struct{}{22: {}}).Account.ID, "no eligible alternate falls back")
			accounts[1].Schedulable = false
			require.Equal(t, int64(11), selectAccount(&groupB, nil).Account.ID, "disabled alternate is not eligible")
			_, _, err = svc.SelectAccountWithScheduler(ctx, &groupB, "", "conversation", "gpt-5.1", map[int64]struct{}{11: {}, 22: {}}, OpenAIUpstreamTransportAny, false)
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
		})
	}
}

func TestOpenAIGroupSwitchContinuationSafety(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		for _, movable := range []bool{false, true} {
			t.Run(fmt.Sprintf("advanced=%t/movable=%t", advanced, movable), func(t *testing.T) {
				resetOpenAIAdvancedSchedulerSettingCacheForTest()
				groupID := int64(2)
				cache := newSessionRouteTestCache()
				cache.routes["42:openai:conversation"] = SessionLastRoute{GroupID: 1, AccountID: 11}
				accounts := []Account{
					{ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, GroupIDs: []int64{1, 2}, Extra: map[string]any{"openai_apikey_responses_websockets_v2_enabled": true}},
					{ID: 22, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, GroupIDs: []int64{1, 2}, Extra: map[string]any{"openai_apikey_responses_websockets_v2_enabled": true}},
				}
				svc := &OpenAIGatewayService{accountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}, cache: cache,
					cfg: newSchedulerTestOpenAIWSV2Config(), rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(fmt.Sprint(advanced), "false"),
					concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
				}
				ctx := sessionRouteTestContext(42)
				require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(ctx, groupID, "resp_group_switch", 11, time.Hour))
				selection, decision, err := svc.SelectAccountWithSchedulerForCapability(ctx, &groupID, "resp_group_switch", "conversation", "gpt-5.1", nil,
					OpenAIUpstreamTransportResponsesWebsocketV2, "", false, movable, false)
				require.NoError(t, err)
				require.NotNil(t, selection)
				defer releaseGroupSwitchSelection(selection)
				if movable {
					require.Equal(t, int64(22), selection.Account.ID)
					require.False(t, decision.StickyPreviousHit)
				} else {
					require.Equal(t, int64(11), selection.Account.ID)
					require.True(t, decision.StickyPreviousHit)
				}
			})
		}
	}
}

func TestOpenAIGroupSwitchRetainsProfitAndProxyGates(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		for _, gate := range []string{"profit", "proxy"} {
			t.Run(fmt.Sprintf("advanced=%t/gate=%s", advanced, gate), func(t *testing.T) {
				resetOpenAIAdvancedSchedulerSettingCacheForTest()
				groupID := int64(2)
				cache := newSessionRouteTestCache()
				cache.routes["42:openai:conversation"] = SessionLastRoute{GroupID: 1, AccountID: 11}
				ctx := sessionRouteTestContext(42)
				accounts := []Account{
					{ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, GroupIDs: []int64{1, 2}},
					{ID: 22, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, GroupIDs: []int64{1, 2}},
				}
				svc := &OpenAIGatewayService{accountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}, cache: cache,
					cfg: newSchedulerTestOpenAIWSV2Config(), rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(fmt.Sprint(advanced), "false"),
					concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
				}
				if gate == "profit" {
					ctx = context.WithValue(ctx, ctxkey.Group, profitControlTestGroup(2, 0.5, 0))
					profitControlTestAccountWithRate(&accounts[0], 0.3)
					profitControlTestAccountWithRate(&accounts[1], 0.9)
				} else {
					proxyID := int64(7)
					accounts[1].ProxyID = &proxyID
					svc.getOpenAIProxyStreamCircuit().settings.failureThreshold = 1
					svc.getOpenAIProxyStreamCircuit().recordFailure(openAIProxyStreamCircuitKey{accountID: accounts[1].ID, proxyID: proxyID}, time.Now())
				}
				selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "conversation", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, selection)
				defer releaseGroupSwitchSelection(selection)
				require.Equal(t, int64(11), selection.Account.ID, "avoidance cannot promote an ineligible alternate")
				if gate == "profit" {
					profitControlTestAccountWithRate(&accounts[0], 0.9)
					_, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "conversation", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
					require.ErrorIs(t, err, ErrNoAvailableAccounts, "fallback cannot bypass profit gate")
				}
			})
		}
	}
}

func TestGroupSwitchAdmissionReplacesOnlyAvoidedSticky(t *testing.T) {
	for _, openAI := range []bool{false, true} {
		t.Run(fmt.Sprintf("openai=%t", openAI), func(t *testing.T) {
			cache := newSessionRouteTestCache()
			group := profitControlTestGroup(2, 0.2, 0)
			ctx := context.WithValue(sessionRouteTestContext(42), ctxkey.Group, group)
			gateway := &GatewayService{cache: cache}
			openai := &OpenAIGatewayService{cache: cache}
			sessionKey := "gateway:conversation"
			bind := gateway.BindStickySessionAfterProfitAdmission
			if openAI {
				sessionKey = "openai:conversation"
				ctx = openai.withOpenAIProfitControlGate(ctx, &group.ID)
				bind = openai.BindStickySessionAfterProfitAdmission
			} else {
				group.Platform = PlatformAnthropic
				ctx, _ = WithGatewayTokenRequestPricing(ctx)
				ctx = gateway.withGatewayProfitControlGate(ctx, &group.ID)
			}
			require.True(t, gatewayProfitControlGateActive(ctx))
			cache.routes["42:"+sessionKey] = SessionLastRoute{GroupID: 1, AccountID: 11}
			stickyKey := "conversation"
			if openAI {
				stickyKey = sessionKey
			}
			require.NoError(t, cache.SetSessionAccountID(ctx, 2, stickyKey, 11, time.Hour))
			require.NoError(t, bind(ctx, &group.ID, "conversation", 22))
			bound, err := cache.GetSessionAccountID(ctx, 2, stickyKey)
			require.NoError(t, err)
			require.Equal(t, int64(22), bound)
			route, err := cache.GetSessionLastRoute(ctx, 42, sessionKey)
			require.NoError(t, err)
			require.Equal(t, int64(2), route.GroupID)
			require.Equal(t, int64(22), route.AccountID)
			// A normal profit spillover still preserves a different healthy binding.
			require.NoError(t, bind(ctx, &group.ID, "conversation", 33))
			bound, err = cache.GetSessionAccountID(ctx, 2, stickyKey)
			require.NoError(t, err)
			require.Equal(t, int64(22), bound)
		})
	}
}
