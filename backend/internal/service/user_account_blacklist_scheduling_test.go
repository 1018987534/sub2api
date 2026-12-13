//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

// The literal context key lets this same regression run against the pristine
// implementation as well as the candidate, without changing its inputs.
func blacklistTestContext(ids ...int64) context.Context {
	return context.WithValue(sessionRouteTestContext(42), ctxkey.Key("ctx_user_blocked_account_ids"), ids)
}

func TestUserAccountBlacklistGateway(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformGemini, PlatformAntigravity} {
		for _, loadBatch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/loadBatch=%t", platform, loadBatch), func(t *testing.T) {
				groupID := int64(1)
				cache := newSessionRouteTestCache()
				accountType := AccountTypeOAuth
				if platform == PlatformAnthropic {
					accountType = AccountTypeAPIKey
				}
				repo := &mockAccountRepoForPlatform{accounts: []Account{
					{ID: 11, Platform: platform, Type: accountType, Status: StatusActive, Schedulable: true, Concurrency: 5, Priority: 0, GroupIDs: []int64{1}},
					{ID: 22, Platform: platform, Type: accountType, Status: StatusActive, Schedulable: true, Concurrency: 5, Priority: 10, GroupIDs: []int64{1}},
				}, accountsByID: map[int64]*Account{}}
				for i := range repo.accounts {
					repo.accounts[i].AccountGroups = []AccountGroup{{AccountID: repo.accounts[i].ID, GroupID: 1}}
					repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
				}
				cfg := testConfig()
				cfg.Gateway.Scheduling.LoadBatchEnabled = loadBatch
				groups := &mockGroupRepoForGateway{groups: map[int64]*Group{1: {ID: 1, Platform: platform, Status: StatusActive, Hydrated: true}}}
				svc := &GatewayService{accountRepo: repo, groupRepo: groups, cache: cache, cfg: cfg, concurrencyService: NewConcurrencyService(&mockConcurrencyCache{})}
				model := "gemini-2.5-pro"
				if platform == PlatformAnthropic {
					model = "claude-sonnet-4-6"
				}
				require.NoError(t, svc.BindStickySession(context.Background(), &groupID, "blocked-session", 11))
				for _, tc := range []struct {
					name string
					ctx  context.Context
					want int64
				}{
					{"bound-user", blacklistTestContext(11), 22},
					{"other-user", sessionRouteTestContext(43), 11},
					{"cleared", blacklistTestContext(), 11},
				} {
					t.Run(tc.name, func(t *testing.T) {
						require.NoError(t, svc.BindStickySession(context.Background(), &groupID, "blocked-session", 11))
						selection, err := svc.SelectAccountWithLoadAwareness(tc.ctx, &groupID, "blocked-session", model, nil, "", 42)
						require.NoError(t, err)
						defer releaseGroupSwitchSelection(selection)
						t.Logf("selected=%d expected=%d", selection.Account.ID, tc.want)
						require.Equal(t, tc.want, selection.Account.ID)
					})
				}
				_, err := svc.SelectAccountWithLoadAwareness(blacklistTestContext(11, 22), &groupID, "blocked-session", model, nil, "", 42)
				require.ErrorIs(t, err, ErrNoAvailableAccounts)
				account, err := svc.SelectAccountForModelWithExclusions(blacklistTestContext(11), &groupID, "blocked-session", model, nil)
				require.NoError(t, err)
				require.Equal(t, int64(22), account.ID)
				require.True(t, repo.accounts[0].Schedulable, "global account state stays intact")
			})
		}
	}
}

func TestUserAccountBlacklistOpenAI(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		t.Run(fmt.Sprint(advanced), func(t *testing.T) {
			resetOpenAIAdvancedSchedulerSettingCacheForTest()
			groupID := int64(1)
			accounts := []Account{
				{ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, Priority: 0, GroupIDs: []int64{1}},
				{ID: 22, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 5, Priority: 10, GroupIDs: []int64{1}},
			}
			svc := &OpenAIGatewayService{accountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}}, cache: newSessionRouteTestCache(),
				cfg: newSchedulerTestOpenAIWSV2Config(), rateLimitService: newOpenAIAdvancedSchedulerRateLimitService(fmt.Sprint(advanced), "false"),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{}),
			}
			require.NoError(t, svc.BindStickySession(context.Background(), &groupID, "blocked-session", 11))
			selection, _, err := svc.SelectAccountWithScheduler(blacklistTestContext(11), &groupID, "", "blocked-session", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			defer releaseGroupSwitchSelection(selection)
			t.Logf("bound-user selected=%d expected=22", selection.Account.ID)
			require.Equal(t, int64(22), selection.Account.ID)
			_, _, err = svc.SelectAccountWithScheduler(blacklistTestContext(11, 22), &groupID, "", "blocked-session", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			account, err := svc.SelectAccountForTokenCount(blacklistTestContext(11), &groupID, "blocked-session", "gpt-5.1", "", PlatformOpenAI)
			require.NoError(t, err)
			require.Equal(t, int64(22), account.ID)
			require.NoError(t, svc.BindStickySession(context.Background(), &groupID, "other-user-session", 11))
			other, _, err := svc.SelectAccountWithScheduler(sessionRouteTestContext(43), &groupID, "", "other-user-session", "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			defer releaseGroupSwitchSelection(other)
			require.Equal(t, int64(11), other.Account.ID)
		})
	}
}

func TestUserAccountBlacklistPinnedModels(t *testing.T) {
	accounts := []Account{
		{ID: 11, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true},
		{ID: 22, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true},
	}
	svc := &OpenAIGatewayService{accountRepo: splitCodexModelsAccountRepo{all: map[int64][]Account{1: accounts}}}
	group := &Group{ID: 1, Platform: PlatformOpenAI, CodexModelsManifestConfig: GroupCodexModelsManifestConfig{Enabled: true, AccountIDs: []int64{11, 22}}}
	fetch := func(_ context.Context, account *Account) (*OpenAIModelsResponse, error) {
		require.Equal(t, int64(22), account.ID)
		return &OpenAIModelsResponse{Body: []byte(`{"models":[]}`)}, nil
	}
	results, err := svc.fetchPinnedOpenAIModels(blacklistTestContext(11), group, fetch)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Equal(t, int64(22), results[0].account.ID)
	_, err = svc.fetchPinnedOpenAIModels(blacklistTestContext(11, 22), group, fetch)
	require.ErrorIs(t, err, ErrNoPinnedCodexModelsAccounts)
}

func TestUserAccountBlacklistProtocolEdges(t *testing.T) {
	groupID := int64(1)
	t.Run("previous response binding", func(t *testing.T) {
		svc := &OpenAIGatewayService{cfg: newSchedulerTestOpenAIWSV2Config()}
		require.NoError(t, svc.getOpenAIWSStateStore().BindResponseAccount(context.Background(), groupID, "resp_blocked", 11, time.Hour))
		selection, err := svc.SelectAccountByPreviousResponseID(blacklistTestContext(11), &groupID, "resp_blocked", "gpt-5.1", nil, false)
		require.NoError(t, err)
		require.Nil(t, selection)
	})
	t.Run("image scheduling", func(t *testing.T) {
		account := Account{ID: 11, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 5, GroupIDs: []int64{1}}
		svc := &OpenAIGatewayService{accountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: []Account{account}}}, cfg: newSchedulerTestOpenAIWSV2Config()}
		selection, _, err := svc.SelectAccountWithSchedulerForImages(blacklistTestContext(11), &groupID, "", "gpt-image-1", nil, OpenAIImagesCapabilityNative)
		require.Error(t, err)
		require.Nil(t, selection)
	})
	t.Run("Gemini models endpoint", func(t *testing.T) {
		svc := newGeminiModelsEndpointsTestService([]Account{{ID: 11, Platform: PlatformGemini, Type: AccountTypeAPIKey}, {ID: 22, Platform: PlatformGemini, Type: AccountTypeAPIKey}}, nil)
		a, err := svc.SelectAccountForModelsEndpoints(blacklistTestContext(11), &groupID)
		require.NoError(t, err)
		require.Equal(t, int64(22), a.ID)
		_, err = svc.SelectAccountForModelsEndpoints(blacklistTestContext(11, 22), &groupID)
		require.Error(t, err)
	})
	t.Run("Gemini message compatibility", func(t *testing.T) {
		accounts := []Account{{ID: 11, Platform: PlatformGemini, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}, {ID: 22, Platform: PlatformGemini, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}}
		svc := &GeminiMessagesCompatService{accountRepo: &mockAccountRepoForGemini{accounts: accounts}, cfg: testConfig()}
		a, err := svc.SelectAccountForModelWithExclusions(blacklistTestContext(11), nil, "", "gemini-2.5-pro", nil)
		require.NoError(t, err)
		require.Equal(t, int64(22), a.ID)
	})
	t.Run("batch image selection follows official behavior", func(t *testing.T) {
		svc, _, _, _, _ := newTestBatchImagePublicService(true)
		svc.AccountRepo = &publicBatchImageAccountRepo{accounts: []Account{testBatchImageAccount(11, AccountTypeAPIKey), testBatchImageAccount(22, AccountTypeAPIKey)}}
		_, a, err := svc.selectProviderAndAccount(blacklistTestContext(11), testBatchImageOwner(), BatchImageProviderGeminiAPI, "gemini-2.5-flash-image")
		require.NoError(t, err)
		require.Equal(t, int64(11), a.ID)
		_, a, err = svc.selectProviderAndAccount(blacklistTestContext(11, 22), testBatchImageOwner(), BatchImageProviderGeminiAPI, "gemini-2.5-flash-image")
		require.NoError(t, err)
		require.Equal(t, int64(11), a.ID)
	})
	t.Run("bound video never calls blocked account", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		selection, _, err := svc.SelectMediaVideoRequestAccount(blacklistTestContext(11), &groupID, "session", 11, "grok-imagine-video", PlatformGrok)
		require.ErrorIs(t, err, ErrNoAvailableAccounts)
		require.Nil(t, selection)
	})
}
