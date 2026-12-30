//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestScheduledOpenAIModelSyncDirectoryControlsSelectionAndFallback(t *testing.T) {
	a := liveAccount(1, PlatformOpenAI, true)
	a.Extra["openai_passthrough"] = true
	a.Credentials["model_mapping"] = map[string]any{"gpt-6-luna": "gpt-6.1-sol"}
	seedScheduledModels(&a, "gpt-6.1-sol")
	repo := &liveModelsRepo{accounts: []Account{a}, groups: map[int64]int64{1: 9}}
	settings := newRuntimeSettingRepoStub()
	settings.values[SettingKeyOpenAIModelFallbackEnabled] = "true"
	svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig(), settingService: NewSettingService(settings, testConfig())}
	groupID := int64(9)
	require.False(t, a.IsModelSupported("gpt-6-luna"), "passthrough sends Luna unchanged, so an ignored alias must not admit the account")
	require.True(t, a.IsModelSupported("gpt-6.1-sol"))
	mapping, _ := svc.ResolveOpenAITextModelMapping(context.Background(), &groupID, "gpt-6-luna", PlatformOpenAI, false)
	require.Equal(t, "gpt-6.1-sol", mapping.MappedModel)
	require.True(t, mapping.Mapped)
	chatContext := WithOpenAIModelSupportCapability(context.Background(), OpenAIEndpointCapabilityChatCompletions)
	chatMapping, _ := svc.ResolveOpenAITextModelMapping(chatContext, &groupID, "gpt-6-luna", PlatformOpenAI, false)
	require.False(t, chatMapping.Mapped, "the same group's cached Responses diagnosis must not override a working Chat alias")
	require.Equal(t, "gpt-6-luna", chatMapping.MappedModel)
	responsesContext := WithOpenAIModelRoutingCapability(chatContext, OpenAIEndpointCapabilityResponses)
	responsesMapping, _ := svc.ResolveOpenAITextModelMapping(responsesContext, &groupID, "gpt-6-luna", PlatformOpenAI, false)
	require.True(t, responsesMapping.Mapped, "the actual Responses passthrough model is absent even though a Chat-compatible alias exists")
	require.Equal(t, "gpt-6.1-sol", responsesMapping.MappedModel)
	// A real supporting peer preserves the requested model. An unsupported
	// passthrough account remains excluded, even in that same group.
	peer := liveAccount(2, PlatformOpenAI, true)
	seedScheduledModels(&peer, "gpt-6-luna")
	repo.accounts = append(repo.accounts, peer)
	repo.groups[2] = 10
	other := int64(10)
	mapping, _ = svc.ResolveOpenAITextModelMapping(context.Background(), &other, "gpt-6-luna", PlatformOpenAI, false)
	require.Equal(t, "gpt-6-luna", mapping.MappedModel)
	require.False(t, mapping.Mapped)
	require.False(t, repo.accounts[0].IsModelSupported("gpt-6-luna"))
}

func TestOpenAIModelRoutingCapabilityOverridesMinimumEndpointCapability(t *testing.T) {
	a := liveAccount(1, PlatformOpenAI, true)
	a.Extra["openai_passthrough"] = true
	a.Credentials["model_mapping"] = map[string]any{"gpt-6-luna": "gpt-6.1-sol"}
	seedScheduledModels(&a, "gpt-6.1-sol")
	minimumChat := WithOpenAIModelSupportCapability(context.Background(), OpenAIEndpointCapabilityChatCompletions)
	require.True(t, supportsOpenAIRequestModelForCapability(&a, "gpt-6-luna", false, openAIModelSupportCapability(minimumChat)))
	actualResponses := WithOpenAIModelRoutingCapability(minimumChat, OpenAIEndpointCapabilityResponses)
	require.False(t, supportsOpenAIRequestModelForCapability(&a, "gpt-6-luna", false, openAIModelSupportCapability(actualResponses)))
	require.True(t, supportsOpenAIRequestModelForCapability(&a, "gpt-6.1-sol", false, openAIModelSupportCapability(actualResponses)))
}

func TestScheduledOpenAIModelSyncPersistenceRefreshFailureAndIdentity(t *testing.T) {
	a := liveAccount(1, PlatformOpenAI, true)
	repo := &liveModelsRepo{accounts: []Account{a}, groups: map[int64]int64{1: 9}}
	calls := 0
	_, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) {
		calls++
		if calls == 2 {
			return nil, nil, errors.New("private response body")
		}
		if calls == 3 {
			return nil, nil, nil
		}
		return []string{"gpt-6.1-sol", " gpt-6.1-sol ", "gpt-6.2-sol"}, nil, nil
	})
	defer syncer.Stop()
	require.False(t, a.IsModelSupported("gpt-6.1-sol"), "a new account must first obtain a valid directory")
	snapshot, err := syncer.Sync(context.Background(), 1, true)
	require.NoError(t, err)
	require.Equal(t, 2, snapshot.ModelCount)
	require.WithinDuration(t, time.Now().Add(5*time.Minute), snapshot.NextSyncAt, 2*time.Second)
	after, err := repo.GetByID(context.Background(), 1)
	require.NoError(t, err)
	require.Equal(t, a.Credentials, after.Credentials, "scheduled sync never replaces credentials or aliases")
	require.True(t, after.IsModelSupported("gpt-6.1-sol"))
	for _, mutate := range []func(*Account){
		func(a *Account) { a.Credentials["base_url"] = "https://changed.invalid" },
		func(a *Account) { id := int64(55); a.ProxyID = &id },
		func(a *Account) {
			a.Credentials["header_override_enabled"] = true
			a.Credentials["header_overrides"] = map[string]any{"X-Tenant": "new-tenant"}
		},
	} {
		changed := cloneLiveAccount(*after)
		mutate(&changed)
		require.False(t, changed.IsModelSupported("gpt-6.1-sol"), "changed discovery routes must not reuse old support evidence")
	}
	for range 2 {
		_, err = syncer.Sync(context.Background(), 1, false)
		require.Error(t, err)
		failed, _ := repo.GetByID(context.Background(), 1)
		require.True(t, failed.IsModelSupported("gpt-6.1-sol"))
		require.Equal(t, "failed", modelSyncSnapshot(failed).Status)
		require.NotContains(t, modelSyncSnapshot(failed).Error, "private")
		require.Equal(t, snapshot.LastSuccessAt, modelSyncSnapshot(failed).LastSuccessAt)
	}
	after.Credentials["api_key"] = "rotated-key"
	require.False(t, after.IsModelSupported("gpt-6.1-sol"), "old key evidence cannot admit a new route")
	_, err = syncer.Sync(context.Background(), 1, false)
	require.NoError(t, err, "Sync now is supported while GPT periodic sync is enabled")
	require.Equal(t, 4, repo.writes)
}

func TestScheduledOpenAIModelSyncListingIsLocalAndAliasesMatchForward(t *testing.T) {
	a := liveAccount(1, PlatformOpenAI, true)
	a.Credentials["model_mapping"] = map[string]any{"alias": "gpt-6.1-sol"}
	seedScheduledModels(&a, "gpt-6.1-sol")
	repo := &liveModelsRepo{accounts: []Account{a}, groups: map[int64]int64{1: 9}}
	calls := 0
	gateway, syncer := liveGateway(repo, func(context.Context, *Account) ([]string, []string, error) { calls++; return nil, nil, nil })
	defer syncer.Stop()
	groupID := int64(9)
	for range 2 {
		require.Equal(t, []string{"alias", "gpt-6.1-sol"}, gateway.GetAvailableModels(context.Background(), &groupID, PlatformOpenAI))
	}
	require.Zero(t, calls, "client model listing must not poll the provider")
	require.Zero(t, repo.writes)
	require.True(t, a.IsModelSupported("alias"))
	a.Extra["openai_passthrough"] = true
	require.False(t, a.IsModelSupported("alias"))
	a.Credentials["compact_model_mapping"] = map[string]any{"alias": "gpt-6.1-sol"}
	require.True(t, supportsOpenAIRequestModel(&a, "alias", true))
	require.False(t, supportsOpenAIRequestModel(&a, "alias", false))
	public := PublicModelSyncSnapshot(modelSyncSnapshot(&a)).(UpstreamModelSyncSnapshot)
	require.Nil(t, public.ScheduledCatalog)
	NormalizeAutomaticModelState(&a)
	require.NotNil(t, modelSyncSnapshot(&a).ScheduledCatalog, "ordinary edits must preserve the managed directory")
}

func TestScheduledOpenAIModelSyncHydratesOldOwnerMetadataBeforeSelection(t *testing.T) {
	full := liveAccount(1, PlatformOpenAI, true)
	full.Extra["openai_passthrough"] = true
	seedScheduledModels(&full, "gpt-6.1-sol")
	oldMetadata := cloneLiveAccount(full)
	delete(oldMetadata.Extra, UpstreamModelSyncSnapshotKey)
	cache := &snapshotHydrationCache{snapshot: []*Account{&oldMetadata}, accounts: map[int64]*Account{1: &full}}
	snapshot := NewSchedulerSnapshotService(cache, nil, nil, nil, testConfig())
	groupID := int64(9)
	accounts, _, err := snapshot.ListSchedulableAccounts(context.Background(), &groupID, PlatformOpenAI, false)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	require.True(t, accounts[0].IsModelSupported("gpt-6.1-sol"))
	require.False(t, accounts[0].IsModelSupported("gpt-6-luna"))
	require.NotContains(t, oldMetadata.Extra, UpstreamModelSyncSnapshotKey, "the shared old metadata is immutable")
}

func TestScheduledModelHydrationRejectsChangedDirectory(t *testing.T) {
	a := liveAccount(2, PlatformDeepseek, true)
	seedScheduledModels(&a, "deepseek-flash")
	newer := cloneLiveAccount(a)
	cache := &snapshotHydrationCache{accounts: map[int64]*Account{2: &newer}}
	snapshot := NewSchedulerSnapshotService(cache, nil, nil, nil, testConfig())
	_, err := snapshot.hydrateSelectedAccount(context.Background(), nil, &a)
	require.NoError(t, err)
	seedScheduledModels(&newer, "deepseek-search")
	_, err = snapshot.hydrateSelectedAccount(context.Background(), nil, &a)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
}
