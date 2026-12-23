package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStatelessAccountCreationDefaultsAndManualOptOut(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepseek, PlatformMiniMax} {
		t.Run(platform, func(t *testing.T) {
			a, err := buildAccountForCreate(&CreateAccountInput{Name: "fixture", Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture"}}, nil)
			require.NoError(t, err)
			require.True(t, AutomaticModelSyncEnabled(a))
			require.False(t, a.IsModelSupported("new-model-never-listed"))
			require.NotContains(t, a.Credentials, "model_mapping")
			require.NotContains(t, a.Extra, UpstreamModelSyncSnapshotKey)
			a, err = buildAccountForCreate(&CreateAccountInput{Name: "manual", Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"old": "old"}}}, map[string]any{UpstreamModelSyncEnabledKey: false})
			require.NoError(t, err)
			require.False(t, AutomaticModelSyncEnabled(a))
			require.False(t, a.IsModelSupported("new-model-never-listed"))
			require.True(t, a.IsModelSupported("old"))
		})
	}
}

func TestScheduledCompositeClaimsRequireListedTarget(t *testing.T) {
	a := liveAccount(1, PlatformAnthropic, true)
	require.Equal(t, CompositeClaimNone, CompositeAccountClaimStrength(&a, "alias"))
	require.Equal(t, CompositeClaimNone, CompositeAccountClaimStrength(&a, "claude-future"))
	seedScheduledModels(&a, "custom-target", "claude-future")
	require.Equal(t, CompositeClaimExplicit, CompositeAccountClaimStrength(&a, "alias"))
	require.Equal(t, CompositeClaimExplicit, CompositeAccountClaimStrength(&a, "claude-future"))
	require.Equal(t, CompositeClaimNone, CompositeAccountClaimStrength(&a, "new-unknown-provider-model"))
	require.Equal(t, "custom-target", a.GetMappedModel("alias"))
	require.Equal(t, "new-unknown-provider-model", a.GetMappedModel("new-unknown-provider-model"))
	a.Extra[UpstreamModelSyncEnabledKey] = false
	require.Equal(t, CompositeClaimNone, CompositeAccountClaimStrength(&a, "new-unknown-provider-model"))
}
