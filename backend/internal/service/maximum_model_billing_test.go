//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Pricing-source selectors establish the baseline, not an exemption from
// comparing the same usage across the actual request/mapping/response chain.
func TestMaximumModelBilling_AllSourcesAndMappingStages(t *testing.T) {
	for _, gateway := range []string{"openai", "general"} {
		for _, source := range []string{"", BillingModelSourceUpstream, BillingModelSourceResponse, BillingModelSourceRequested, BillingModelSourceChannelMapped} {
			for _, scenario := range []string{"response_upgrade", "response_downgrade", "account_mapping_upgrade", "account_mapping_downgrade", "channel_mapping_upgrade", "channel_mapping_downgrade", "unknown_response", "conflicting_response", "conflict_keeps_known_mapping"} {
				t.Run(gateway+"/"+source+"/"+scenario, func(t *testing.T) {
					logs := &openAIRecordUsageLogRepoStub{inserted: true}
					users := &openAIRecordUsageUserRepoStub{}
					openai := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, nil)
					general := newGatewayRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{})
					cheap, expensive := "gpt-5.6-luna", "gpt-5.6-terra"
					if gateway == "general" {
						cheap, expensive = anthropicCheapFixtureModel, anthropicPriceyFixtureModel
					}
					original, mapped, model, upstream, response, want := cheap, cheap, cheap, cheap, expensive, expensive
					conflict := false
					switch scenario {
					case "response_downgrade":
						original, mapped, model, upstream, response = expensive, expensive, expensive, expensive, cheap
					case "account_mapping_upgrade":
						upstream, response = expensive, ""
					case "account_mapping_downgrade":
						original, mapped, model, upstream, response = expensive, expensive, expensive, cheap, ""
					case "channel_mapping_upgrade":
						mapped, model, upstream = expensive, expensive, expensive
					case "channel_mapping_downgrade":
						original, response = expensive, cheap
					case "unknown_response":
						response, want = "unknown-expensive-opus-model-v999", cheap
					case "conflicting_response":
						conflict, want = true, cheap
					case "conflict_keeps_known_mapping":
						upstream, response, conflict = expensive, cheap, true
					}
					channelID := int64(9)
					if source == "" {
						channelID = 0
					}
					fields := ChannelUsageFields{ChannelID: channelID, OriginalModel: original, ChannelMappedModel: mapped, BillingModelSource: source}
					apiKey, user := &APIKey{ID: 501}, &User{ID: 601}
					account := &Account{ID: 701}
					usage := UsageTokens{InputTokens: 100, OutputTokens: 50, CacheReadTokens: 200}
					var err error
					if gateway == "openai" {
						account.Platform = PlatformOpenAI
						err = openai.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
							Result: &OpenAIForwardResult{RequestID: t.Name(), Model: model, UpstreamModel: upstream, UpstreamResponseModel: response,
								UpstreamResponseModelConflict: conflict, Usage: OpenAIUsage{InputTokens: 300, OutputTokens: 50, CacheReadInputTokens: 200}, Duration: time.Second},
							APIKey: apiKey, User: user, Account: account, ChannelUsageFields: fields,
						})
					} else {
						err = general.RecordUsage(context.Background(), &RecordUsageInput{
							Result: &ForwardResult{RequestID: t.Name(), Model: model, UpstreamModel: upstream, UpstreamResponseModel: response,
								UpstreamResponseModelConflict: conflict, Usage: ClaudeUsage{InputTokens: 100, OutputTokens: 50, CacheReadInputTokens: 200}, Duration: time.Second},
							APIKey: apiKey, User: user, Account: account, ChannelUsageFields: fields,
						})
					}
					require.NoError(t, err)
					quote, err := openai.billingService.CalculateCost(want, usage, 1.1)
					require.NoError(t, err)
					require.NotNil(t, logs.lastLog)
					t.Logf("source=%q request=%s mapped=%s sent=%s response=%s cost=%.10f debit=%.10f want=%s", source, original, mapped, upstream, response, logs.lastLog.TotalCost, users.lastAmount, want)
					require.InDelta(t, quote.TotalCost, logs.lastLog.TotalCost, 1e-12)
					require.InDelta(t, quote.ActualCost, logs.lastLog.ActualCost, 1e-12)
					require.InDelta(t, quote.ActualCost, users.lastAmount, 1e-12)
					require.Equal(t, original, logs.lastLog.RequestedModel)
					require.Equal(t, model, logs.lastLog.Model)
					require.Equal(t, upstream, optionalStringValue(logs.lastLog.UpstreamModel))
					require.Equal(t, response, optionalStringValue(logs.lastLog.UpstreamResponseModel))
				})
			}
		}
	}
}

func TestMaximumModelBilling_ProductionSample4384639(t *testing.T) {
	logs, users := &openAIRecordUsageLogRepoStub{inserted: true}, &openAIRecordUsageUserRepoStub{}
	svc := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, nil)
	// Fixed fixture from the loaded production price card, including its >272k
	// ladder; no production API call, key, balance, or historical row is mutated.
	prices := map[string]*LiteLLMModelPricing{}
	for model, input := range map[string]float64{"gpt-5.6-luna": 2e-7, "gpt-5.6-terra": 2e-6} {
		prices[model] = &LiteLLMModelPricing{InputCostPerToken: input, OutputCostPerToken: input * 6,
			LongContextInputTokenThreshold: 272000, LongContextInputCostMultiplier: 2, LongContextOutputCostMultiplier: 1.5,
			LiteLLMProvider: "openai", Mode: "chat"}
	}
	svc.billingService.pricingService = &PricingService{cfg: svc.cfg, pricingData: prices}
	svc.resolver = NewModelPricingResolver(nil, svc.billingService)
	groupID := int64(103)
	apiKey := &APIKey{ID: 129, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformOpenAI, Hydrated: true, RateMultiplier: 0.001, LongContextPricingEnabled: true}}
	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{RequestID: t.Name(), Model: "gpt-5.6-luna", UpstreamResponseModel: "gpt-5.6-terra",
			Usage: OpenAIUsage{InputTokens: 610237, OutputTokens: 3312}, Duration: time.Second},
		APIKey: apiKey, User: &User{ID: 1}, Account: &Account{ID: 12483, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
			Extra: map[string]any{openAILongContextBillingEnabledKey: true}},
	})
	require.NoError(t, err)
	require.NotNil(t, logs.lastLog)
	t.Logf("input=610237 output=3312 source=empty long_context=%t total=%.10f debit=%.10f", logs.lastLog.LongContextBillingApplied, logs.lastLog.TotalCost, users.lastAmount)
	require.InDelta(t, 2.500564, logs.lastLog.TotalCost, 1e-10)
	require.InDelta(t, 0.002500564, logs.lastLog.ActualCost, 1e-12)
	require.InDelta(t, 0.002500564, users.lastAmount, 1e-12)
	require.True(t, logs.lastLog.LongContextBillingApplied)
	require.Equal(t, "gpt-5.6-luna", logs.lastLog.RequestedModel)
	require.Equal(t, "gpt-5.6-terra", optionalStringValue(logs.lastLog.UpstreamResponseModel))
}

func TestMaximumModelBilling_ConfiguredPricesAndSeparateBilling(t *testing.T) {
	for _, gateway := range []string{"openai", "general"} {
		for _, scenario := range []string{"whole_quote_not_componentwise", "cache_bucket_decides_model", "group_baseline_catalog_response", "free_customer", "non_token_baseline", "non_token_candidate", "search_surcharge_once"} {
			t.Run(gateway+"/"+scenario, func(t *testing.T) {
				ctx := context.Background()
				logs, users := &openAIRecordUsageLogRepoStub{inserted: true}, &openAIRecordUsageUserRepoStub{}
				openai := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, nil)
				general := newGatewayRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{})
				openai.resolver = NewModelPricingResolver(nil, openai.billingService)
				general.resolver = NewModelPricingResolver(nil, general.billingService)
				cheap, expensive := "gpt-5.6-luna", "gpt-5.6-terra"
				groupID := int64(103)
				group := &Group{ID: groupID, Platform: PlatformOpenAI, Hydrated: true, RateMultiplier: 0.22}
				apiKey := &APIKey{ID: 129, GroupID: &groupID, Group: group}
				pointer := func(v float64) *float64 { return &v }
				tokens := UsageTokens{InputTokens: 100, OutputTokens: 50}
				model, response, want := cheap, expensive, expensive
				search := 0
				switch scenario {
				case "whole_quote_not_componentwise":
					tokens = UsageTokens{InputTokens: 1000, OutputTokens: 1}
					model, response, want = expensive, cheap, cheap
					group.ModelPricing = []ChannelModelPricing{
						{Models: []string{cheap}, BillingMode: BillingModeToken, InputPrice: pointer(6e-6), OutputPrice: pointer(1e-6)},
						{Models: []string{expensive}, BillingMode: BillingModeToken, InputPrice: pointer(1e-6), OutputPrice: pointer(9e-6)},
					}
				case "cache_bucket_decides_model":
					tokens = UsageTokens{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 100000}
					model, response, want = expensive, cheap, cheap
					group.ModelPricing = []ChannelModelPricing{
						{Models: []string{cheap}, BillingMode: BillingModeToken, InputPrice: pointer(0.2e-6), OutputPrice: pointer(1.2e-6), CacheReadPrice: pointer(0.2e-6)},
						{Models: []string{expensive}, BillingMode: BillingModeToken, InputPrice: pointer(2e-6), OutputPrice: pointer(12e-6), CacheReadPrice: pointer(0.01e-6)},
					}
				case "group_baseline_catalog_response":
					group.ModelPricing = []ChannelModelPricing{{Models: []string{cheap}, BillingMode: BillingModeToken, InputPrice: pointer(1e-9), OutputPrice: pointer(1e-9)}}
				case "free_customer":
					group.RateMultiplier = 0
				case "non_token_baseline":
					tokens.InputTokens = 1000000
					want = cheap
					group.ModelPricing = []ChannelModelPricing{{Models: []string{cheap}, BillingMode: BillingModePerRequest, PerRequestPrice: pointer(0.02)}}
				case "non_token_candidate":
					want = cheap
					group.ModelPricing = []ChannelModelPricing{{Models: []string{expensive}, BillingMode: BillingModePerRequest, PerRequestPrice: pointer(0.02)}}
				case "search_surcharge_once":
					search = 2
				}
				billing, resolver := openai.billingService, openai.resolver
				if gateway == "general" {
					billing, resolver = general.billingService, general.resolver
				}
				quote, err := billing.CalculateCostUnified(CostInput{Ctx: ctx, Model: want, Tokens: tokens, RequestCount: 1,
					GroupID: &groupID, Group: group, RateMultiplier: group.RateMultiplier, Resolver: resolver})
				require.NoError(t, err)
				if search > 0 {
					addon := billing.CalculateSearchCost(search, nil, group.RateMultiplier)
					quote.TotalCost += addon.TotalCost
					quote.ActualCost += addon.ActualCost
				}
				fields := ChannelUsageFields{OriginalModel: model, ChannelMappedModel: model}
				if gateway == "openai" {
					err = openai.RecordUsage(ctx, &OpenAIRecordUsageInput{
						Result: &OpenAIForwardResult{RequestID: t.Name(), Model: model, UpstreamModel: model, UpstreamResponseModel: response,
							SearchCount: search, Usage: OpenAIUsage{InputTokens: tokens.InputTokens + tokens.CacheReadTokens, OutputTokens: tokens.OutputTokens, CacheReadInputTokens: tokens.CacheReadTokens}},
						APIKey: apiKey, User: &User{ID: 1}, Account: &Account{ID: 3, Platform: PlatformOpenAI}, ChannelUsageFields: fields,
					})
				} else {
					err = general.RecordUsage(ctx, &RecordUsageInput{
						Result: &ForwardResult{RequestID: t.Name(), Model: model, UpstreamModel: model, UpstreamResponseModel: response,
							SearchCount: search, Usage: ClaudeUsage{InputTokens: tokens.InputTokens, OutputTokens: tokens.OutputTokens, CacheReadInputTokens: tokens.CacheReadTokens}},
						APIKey: apiKey, User: &User{ID: 1}, Account: &Account{ID: 3}, ChannelUsageFields: fields,
					})
				}
				require.NoError(t, err)
				require.NotNil(t, logs.lastLog)
				require.InDelta(t, quote.TotalCost, logs.lastLog.TotalCost, 1e-12)
				require.InDelta(t, quote.ActualCost, logs.lastLog.ActualCost, 1e-12)
				require.InDelta(t, quote.ActualCost, users.lastAmount, 1e-12)
				if scenario == "whole_quote_not_componentwise" {
					require.InDelta(t, 0.006001, logs.lastLog.TotalCost, 1e-12)
				}
			})
		}
	}
}

func TestMaximumModelBilling_MultipleMappingStages(t *testing.T) {
	for _, stage := range []string{"original", "channel", "account", "response", "billing_override"} {
		t.Run(stage, func(t *testing.T) {
			logs, users := &openAIRecordUsageLogRepoStub{inserted: true}, &openAIRecordUsageUserRepoStub{}
			svc := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, nil)
			original, mapped, sent, response, override := "gpt-5.6-luna", "gpt-5.6-terra", "gpt-5.6-sol", "gpt-5.6-luna", ""
			const maximum = "gpt-6-astra"
			switch stage {
			case "original":
				original = maximum
			case "channel":
				mapped = maximum
			case "account":
				sent = maximum
			case "response":
				response = maximum
			case "billing_override":
				override = maximum
			}
			tokens := UsageTokens{InputTokens: 100, OutputTokens: 50}
			quote, err := svc.billingService.CalculateCost(maximum, tokens, 1.1)
			require.NoError(t, err)
			err = svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
				Result: &OpenAIForwardResult{RequestID: t.Name(), Model: mapped, UpstreamModel: sent, UpstreamResponseModel: response,
					BillingModel: override, Usage: OpenAIUsage{InputTokens: 100, OutputTokens: 50}},
				APIKey: &APIKey{ID: 129}, User: &User{ID: 1}, Account: &Account{ID: 3, Platform: PlatformOpenAI},
				ChannelUsageFields: ChannelUsageFields{OriginalModel: original, ChannelMappedModel: mapped, BillingModelSource: BillingModelSourceRequested},
			})
			require.NoError(t, err)
			require.NotNil(t, logs.lastLog)
			require.InDelta(t, quote.ActualCost, logs.lastLog.ActualCost, 1e-12)
			require.InDelta(t, quote.ActualCost, users.lastAmount, 1e-12)
		})
	}
}
