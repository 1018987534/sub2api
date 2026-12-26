//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newOpenAIModelFallbackTestService(t *testing.T, mapping map[string]any) (*OpenAIGatewayService, *runtimeSettingRepoStub, int64) {
	t.Helper()
	repo, groupID := newCountingModelAvailabilityRepo()
	repo.accounts[0].Credentials["model_mapping"] = mapping
	settings := newRuntimeSettingRepoStub()
	settings.values[SettingKeyOpenAIModelFallbackEnabled] = "true"
	return &OpenAIGatewayService{accountRepo: repo, cfg: testConfig(), settingService: NewSettingService(settings, testConfig())}, settings, groupID
}

func TestOpenAIModelFallbackConfiguredSupport(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mapping map[string]any
		enabled bool
		want    string
	}{
		{"missing maps", map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"}, true, "gpt-6.1-sol"},
		{"exact preserved", map[string]any{"gpt-6-luna": "gpt-6-luna"}, true, "gpt-6-luna"},
		{"alias preserved", map[string]any{"gpt-6-luna": "gpt-6.1-sol"}, true, "gpt-6-luna"},
		{"wildcard preserved", map[string]any{"gpt-*": "gpt-6.1-sol"}, true, "gpt-6-luna"},
		{"allow all preserved", nil, true, "gpt-6-luna"},
		{"disabled preserved", map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"}, false, "gpt-6-luna"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, settings, groupID := newOpenAIModelFallbackTestService(t, tc.mapping)
			if !tc.enabled {
				settings.values[SettingKeyOpenAIModelFallbackEnabled] = "false"
			}
			got, restricted := svc.ResolveOpenAITextModelMapping(context.Background(), &groupID, "gpt-6-luna", PlatformOpenAI, false)
			require.False(t, restricted)
			require.Equal(t, tc.want, got.MappedModel)
			require.Equal(t, tc.want != "gpt-6-luna", got.Mapped)
		})
	}
}

func TestOpenAIModelFallbackTemporaryStateAndGroupIsolation(t *testing.T) {
	svc, _, groupID := newOpenAIModelFallbackTestService(t, map[string]any{"gpt-6-luna": "gpt-6-luna"})
	repo := svc.accountRepo.(*countingModelAvailabilityRepo)
	until := time.Now().Add(time.Hour)
	repo.accounts[0].RateLimitResetAt = &until
	repo.accounts[0].TempUnschedulableUntil = &until
	repo.accounts[0].OverloadUntil = &until
	got, _ := svc.ResolveOpenAITextModelMapping(context.Background(), &groupID, "gpt-6-luna", PlatformOpenAI, false)
	require.False(t, got.Mapped, "cooldown must not change model support")
	other := groupID + 1
	got, _ = svc.ResolveOpenAITextModelMapping(context.Background(), &other, "gpt-6-luna", PlatformOpenAI, false)
	require.Equal(t, DefaultOpenAIModelFallbackModel, got.MappedModel, "another group's support is irrelevant")
	for _, platform := range []string{PlatformGrok, PlatformDeepseek, PlatformKimi} {
		got, _ = svc.ResolveOpenAITextModelMapping(context.Background(), &other, "gpt-6-luna", platform, false)
		require.False(t, got.Mapped, "only GPT routing uses this setting")
	}
	got, _ = svc.ResolveOpenAITextModelMapping(WithCompositeCandidatePlatforms(context.Background(), []string{PlatformOpenAI, PlatformKimi}), &other, "gpt-6-luna", PlatformOpenAI, false)
	require.False(t, got.Mapped, "a mixed pool owns its own model routing")
	got, _ = svc.ResolveOpenAITextModelMapping(context.Background(), &other, "gpt-image-1", PlatformOpenAI, false)
	require.False(t, got.Mapped, "image models must retain their endpoint capability")
}

func TestOpenAIModelFallbackUsesOfficialMappingAndCustomTarget(t *testing.T) {
	svc, settings, groupID := newOpenAIModelFallbackTestService(t, map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"})
	settings.values[SettingKeyOpenAIModelFallbackModel] = " custom-gpt-model "
	base := ChannelMappingResult{ChannelID: 7, MappedModel: "gpt-6-luna", Mapped: true, BillingModelSource: BillingModelSourceRequested}
	got, applied := svc.ApplyOpenAIModelFallback(context.Background(), &groupID, base.MappedModel, PlatformOpenAI, false, base)
	require.True(t, applied)
	require.Equal(t, "custom-gpt-model", got.MappedModel)
	require.Equal(t, base.ChannelID, got.ChannelID)
	require.Equal(t, base.BillingModelSource, got.BillingModelSource)
	require.JSONEq(t, `{"model":"custom-gpt-model","input":"hello"}`, string(ReplaceModelInBody([]byte(`{"model":"gpt-6-luna","input":"hello"}`), got.MappedModel)))
	require.Equal(t, "gpt-6-luna→custom-gpt-model", got.BuildModelMappingChain("gpt-6-luna", "custom-gpt-model"))
	got, applied = svc.ApplyOpenAIModelFallback(context.Background(), &groupID, "custom-gpt-model", PlatformOpenAI, false, got)
	require.False(t, applied, "the fallback target is not mapped recursively")
}

func TestOpenAIModelFallbackPreservesCompactAndStatefulRoutes(t *testing.T) {
	svc, _, groupID := newOpenAIModelFallbackTestService(t, map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"})
	base := ChannelMappingResult{MappedModel: "gpt-6-luna"}
	got, applied := svc.ApplyOpenAIModelFallback(context.Background(), &groupID, base.MappedModel, PlatformOpenAI, true, base)
	require.False(t, applied, "compact requests keep their existing model contract")
	require.Equal(t, base, got)
	ctx := WithOpenAIModelFallbackDisabled(context.Background())
	got, applied = svc.ApplyOpenAIModelFallback(ctx, &groupID, base.MappedModel, PlatformOpenAI, false, base)
	require.False(t, applied, "stateful and feature-specific Responses routes keep their model contract")
	require.Equal(t, base, got)
}

func TestOpenAIModelFallbackLookupFailurePreservesOriginal(t *testing.T) {
	svc, settings, groupID := newOpenAIModelFallbackTestService(t, nil)
	svc.accountRepo.(*countingModelAvailabilityRepo).err = errors.New("database unavailable")
	got, _ := svc.ResolveOpenAITextModelMapping(context.Background(), &groupID, "gpt-6-luna", PlatformOpenAI, false)
	require.False(t, got.Mapped)
	settings.getValueFn = nil
	var missing *SettingService
	enabled, target := missing.GetOpenAIModelFallback(context.Background())
	require.False(t, enabled)
	require.Equal(t, DefaultOpenAIModelFallbackModel, target)
}

func TestOpenAIModelFallbackAutomaticFollowRequiresSyncedSupport(t *testing.T) {
	svc, _, groupID := newOpenAIModelFallbackTestService(t, map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"})
	account := &svc.accountRepo.(*countingModelAvailabilityRepo).accounts[0]
	account.Type = AccountTypeAPIKey
	account.Extra = map[string]any{UpstreamModelSyncEnabledKey: true}
	got, _ := svc.ResolveOpenAITextModelMapping(context.Background(), &groupID, "gpt-6-luna", PlatformOpenAI, false)
	require.True(t, got.Mapped, "GPT automatic accounts no longer claim every nonempty model")
	require.Equal(t, DefaultOpenAIModelFallbackModel, got.MappedModel)
}

func TestOpenAIModelFallbackMapsAnyMissingGPTFromFreshDirectory(t *testing.T) {
	svc, _, groupID := newOpenAIModelFallbackTestService(t, map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"})
	account := &svc.accountRepo.(*countingModelAvailabilityRepo).accounts[0]
	account.Type = AccountTypeAPIKey
	account.Credentials["api_key"] = "fixture-only"
	account.Credentials["base_url"] = "https://supplier.invalid"
	account.Extra = map[string]any{UpstreamModelSyncEnabledKey: true}
	seedScheduledModels(account, DefaultOpenAIModelFallbackModel)
	responses := WithOpenAIModelRoutingCapability(context.Background(), OpenAIEndpointCapabilityResponses)

	got, _ := svc.ResolveOpenAITextModelMapping(responses, &groupID, "gpt-6.3-astra", PlatformOpenAI, false)
	require.True(t, got.Mapped)
	require.Equal(t, DefaultOpenAIModelFallbackModel, got.MappedModel)

	got, _ = svc.ResolveOpenAITextModelMapping(responses, &groupID, "claude-opus-5-6", PlatformOpenAI, false)
	require.False(t, got.Mapped, "non-GPT models must not use the GPT fallback")
	require.Equal(t, "claude-opus-5-6", got.MappedModel)
}

func TestOpenAIModelFallbackAutomaticDirectoriesOverrideOAuthDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name       string
		models     []string
		peerModels []string
		want       string
	}{
		{"missing GPT without alias", []string{"gpt-6.1-sol"}, nil, "gpt-6.1-sol"},
		{"listed GPT retained", []string{"gpt-6-luna", "gpt-6.1-sol"}, nil, "gpt-6-luna"},
		{"another directory lists GPT", []string{"gpt-6.1-sol"}, []string{"gpt-6-luna"}, "gpt-6-luna"},
		{"fallback absent", []string{"gpt-6.2-sol"}, nil, "gpt-6-luna"},
		{"empty directory is not evidence", nil, nil, "gpt-6-luna"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, gid := newOpenAIModelFallbackTestService(t, map[string]any{"gpt-6-luna": "gpt-6-luna"})
			repo := svc.accountRepo.(*countingModelAvailabilityRepo)
			a := liveAccount(2, PlatformOpenAI, true)
			a.Extra["openai_passthrough"] = true
			a.AccountGroups = []AccountGroup{{GroupID: gid}}
			seedScheduledModels(&a, tc.models...)
			repo.accounts = append(repo.accounts, a)
			if tc.peerModels != nil {
				peer := liveAccount(3, PlatformOpenAI, true)
				peer.Extra["openai_passthrough"] = true
				peer.AccountGroups = []AccountGroup{{GroupID: gid}}
				seedScheduledModels(&peer, tc.peerModels...)
				repo.accounts = append(repo.accounts, peer)
			}
			for _, capability := range []OpenAIEndpointCapability{OpenAIEndpointCapabilityResponses, OpenAIEndpointCapabilityChatCompletions} {
				ctx := WithOpenAIModelRoutingCapability(context.Background(), capability)
				for range 2 {
					got, _ := svc.ResolveOpenAITextModelMapping(ctx, &gid, "gpt-6-luna", PlatformOpenAI, false)
					require.Equal(t, tc.want, got.MappedModel)
				}
			}
			require.EqualValues(t, 2, repo.calls.Load(), "each routing capability should load only once within the diagnosis cache TTL")
		})
	}
}

func TestOpenAIModelFallbackTargetUsesExactModelName(t *testing.T) {
	svc, _, groupID := newOpenAIModelFallbackTestService(t, map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"})
	got, _ := svc.ResolveOpenAITextModelMapping(context.Background(), &groupID, "GPT-6.1-SOL", PlatformOpenAI, false)
	require.Equal(t, "gpt-6.1-sol", got.MappedModel)
	require.True(t, got.Mapped)
}

func TestOpenAIModelFallbackSettingsRefreshAndCache(t *testing.T) {
	svc, repo, _ := newOpenAIModelFallbackTestService(t, nil)
	enabled, target := svc.settingService.GetOpenAIModelFallback(context.Background())
	require.True(t, enabled)
	require.Equal(t, DefaultOpenAIModelFallbackModel, target)
	for i := 0; i < 5; i++ {
		svc.settingService.GetOpenAIModelFallback(context.Background())
	}
	require.Equal(t, 1, repo.getMultipleCalls)
	svc.settingService.refreshCachedSettings(&SystemSettings{OpenAIModelFallbackEnabled: true, OpenAIModelFallbackModel: " gpt-6.2-astra "})
	enabled, target = svc.settingService.GetOpenAIModelFallback(context.Background())
	require.True(t, enabled)
	require.Equal(t, "gpt-6.2-astra", target)
	svc.settingService.refreshCachedSettings(&SystemSettings{})
	enabled, target = svc.settingService.GetOpenAIModelFallback(context.Background())
	require.False(t, enabled)
	require.Equal(t, DefaultOpenAIModelFallbackModel, target)
}
