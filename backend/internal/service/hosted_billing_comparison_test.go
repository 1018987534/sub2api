//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMaximumModelBilling_HostedComparisonsPreservePricePriority(t *testing.T) {
	rate := 0.1
	for _, tc := range []struct {
		name, platform, groupPlatform, alias, pattern string
		explicit, wantAlias                           bool
	}{
		{"ordinary OpenAI keeps maximum across mappings", PlatformOpenAI, PlatformOpenAI, "gpt-alias", "", false, true},
		{"ordinary Anthropic keeps maximum across mappings", PlatformAnthropic, PlatformAnthropic, "claude-alias", "", false, true},
		{"hosted alias cannot select global provider price", PlatformOllamaCloud, PlatformComposite, "gpt-alias", "", false, false},
		{"composite wildcard cannot replace concrete price", PlatformOllamaCloud, PlatformComposite, "claude-alias", "*", true, false},
		{"composite explicit alias remains eligible", PlatformOllamaCloud, PlatformComposite, "claude-alias", "claude-alias", true, true},
		{"composite explicit family remains eligible", PlatformZhipu, PlatformComposite, "claude-alias", "claude-*", true, true},
		{"single platform explicit wildcard remains eligible", PlatformZhipu, PlatformZhipu, "claude-alias", "*", true, true},
		{"single platform unpriced Claude stays blocked", PlatformZhipu, PlatformZhipu, "claude-alias", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var price *ResolvedPricing
			if tc.explicit {
				price = &ResolvedPricing{Source: PricingSourceChannel, channelPricing: &ChannelModelPricing{Models: []string{tc.pattern}, InputPrice: &rate}}
			}
			got := filterHostedModelBillingComparisons(&Account{Platform: tc.platform},
				&APIKey{Group: &Group{Platform: tc.groupPlatform}}, "qwen3.5:397b", []string{"qwen3.5:397b", tc.alias},
				func(string) *ResolvedPricing { return price })
			require.Contains(t, got, "qwen3.5:397b")
			if tc.wantAlias {
				require.Contains(t, got, tc.alias)
			} else {
				require.NotContains(t, got, tc.alias)
			}
		})
	}
}
