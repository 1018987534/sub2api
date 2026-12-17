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
	base := ChannelMappingResult{ChannelID: 7, MappedModel: "not-supported", Mapped: true, BillingModelSource: BillingModelSourceRequested}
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
