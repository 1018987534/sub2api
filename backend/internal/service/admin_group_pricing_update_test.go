//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestAdminGroupUnchangedBillingConfigurationCanSaveAutoRate(t *testing.T) {
	ctx := context.Background()
	for _, platform := range []string{PlatformDeepseek, PlatformOpenAI, PlatformAnthropic} {
		t.Run(platform, func(t *testing.T) {
			group := &Group{ID: 114, Name: "DeepSeek", Platform: platform, Status: StatusActive, RateMultiplier: 0.08,
				LongContextPricingEnabled: true, ModelAllowlist: GroupModelAllowlist{Enabled: false, Models: []string{"legacy-model"}}}
			repo := &adminAutoRateRepo{group: group}
			accounts := &pricingAdmissionAdminAccounts{accounts: []Account{{Platform: platform, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"model_mapping": map[string]any{"qwen4-max": "qwen4-max"}}}}}
			svc := &adminServiceImpl{groupRepo: repo, accountRepo: accounts, modelPricingResolver: NewModelPricingResolver(nil, newTestBillingServiceForResolver())}
			// Prove this account has no usable price, as in the reported group.
			require.Equal(t, "MODEL_PRICING_UNAVAILABLE", infraerrors.Reason(svc.validateActiveGroupModelPricing(ctx, group, nil)))
			rate, on, off, margin, buffer, longContext, mapped := 0.08, true, false, 0.25, 0.0, true, ""
			pricing := []ChannelModelPricing{}
			allowlist := GroupModelAllowlist{Enabled: false, Models: []string{}}
			dispatch := OpenAIMessagesDispatchModelConfig{}
			// Mirrors the complete editor payload, including unchanged billing fields.
			updated, err := svc.UpdateGroup(ctx, group.ID, &UpdateGroupInput{
				Name: group.Name, Platform: platform, Status: StatusActive, RateMultiplier: &rate,
				AutoRateEnabled: &on, ProfitMinMargin: &margin, ProfitSafetyBuffer: &buffer,
				ModelAllowlist: &allowlist, ModelPricing: &pricing, LongContextPricingEnabled: &longContext,
				RequireOAuthOnly: &off, DefaultMappedModel: &mapped, MessagesDispatchModelConfig: &dispatch,
			})
			require.NoError(t, err)
			require.True(t, updated.AutoRateEnabled)
			require.Equal(t, 0.25, updated.ProfitMinMargin)
			require.Equal(t, []int64{114}, repo.calls)
		})
	}
}

func TestAdminGroupPricingValidationFollowsConfigurationChanges(t *testing.T) {
	const model = "qwen4-max"
	card := func(model string) []ChannelModelPricing {
		return []ChannelModelPricing{{Models: []string{model}, InputPrice: ptr(1e-6)}}
	}
	tests := []struct {
		name   string
		before func(*Group)
		input  UpdateGroupInput
		reject bool
	}{
		{name: "rename", input: UpdateGroupInput{Name: "renamed"}},
		{name: "manual multiplier", input: UpdateGroupInput{RateMultiplier: ptr(0.09)}},
		{name: "profit configuration", input: UpdateGroupInput{ProfitMinMargin: ptr(0.25), ProfitSafetyBuffer: ptr(0.02)}},
		{name: "inactive draft", before: func(g *Group) { g.Status = StatusDisabled }, input: UpdateGroupInput{ModelAllowlist: &GroupModelAllowlist{Enabled: true, Models: []string{model}}}},
		{name: "activation", before: func(g *Group) { g.Status = StatusDisabled }, input: UpdateGroupInput{Status: StatusActive}, reject: true},
		{name: "free to paid", before: func(g *Group) { g.RateMultiplier = 0 }, input: UpdateGroupInput{RateMultiplier: ptr(0.08)}, reject: true},
		{name: "platform changed", before: func(g *Group) { g.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{model}} }, input: UpdateGroupInput{Platform: PlatformDeepseek}, reject: true},
		{name: "long context", input: UpdateGroupInput{LongContextPricingEnabled: ptr(false)}, reject: true},
		{name: "allowlist enabled", input: UpdateGroupInput{ModelAllowlist: &GroupModelAllowlist{Enabled: true, Models: []string{model}}}, reject: true},
		{name: "allowlist disabled", before: func(g *Group) { g.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4"}} }, input: UpdateGroupInput{ModelAllowlist: &GroupModelAllowlist{}}, reject: true},
		{name: "allowlist expanded", before: func(g *Group) { g.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4"}} }, input: UpdateGroupInput{ModelAllowlist: &GroupModelAllowlist{Enabled: true, Models: []string{"gpt-5.4", model}}}, reject: true},
		{name: "API key accounts exposed", before: func(g *Group) { g.RequireOAuthOnly = true }, input: UpdateGroupInput{RequireOAuthOnly: ptr(false)}, reject: true},
		{name: "default model changed", input: UpdateGroupInput{DefaultMappedModel: ptr("gpt-5.4")}, reject: true},
		{name: "dispatch model changed", input: UpdateGroupInput{MessagesDispatchModelConfig: &OpenAIMessagesDispatchModelConfig{OpusMappedModel: "gpt-5.4"}}, reject: true},
		{name: "price removed", before: func(g *Group) { g.ModelPricing = card(model) }, input: UpdateGroupInput{ModelPricing: ptr([]ChannelModelPricing{})}, reject: true},
		{name: "price cleared", before: func(g *Group) { g.ModelPricing = card(model) }, input: UpdateGroupInput{ModelPricing: ptr([]ChannelModelPricing{{Models: []string{model}}})}, reject: true},
		{name: "real price added", input: UpdateGroupInput{ModelPricing: ptr(card(model))}},
		{name: "account bindings replaced", input: UpdateGroupInput{CopyAccountsFromGroupIDs: []int64{7}}, reject: true},
		{name: "equivalent allowlist", before: func(g *Group) { g.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{model, "*"}} }, input: UpdateGroupInput{ModelAllowlist: &GroupModelAllowlist{Enabled: true, Models: []string{"*", " QWEN4-MAX "}}}},
		{name: "equivalent dispatch", before: func(g *Group) {
			g.MessagesDispatchModelConfig = OpenAIMessagesDispatchModelConfig{OpusMappedModel: " gpt-5.4 "}
		}, input: UpdateGroupInput{MessagesDispatchModelConfig: &OpenAIMessagesDispatchModelConfig{OpusMappedModel: "gpt-5.4", ExactModelMappings: map[string]string{}}}},
		{name: "equivalent price representation", before: func(g *Group) {
			g.ModelPricing = card("gpt-5.4")
			g.ModelPricing[0].ID, g.ModelPricing[0].ChannelID = 3, 7
			g.ModelPricing[0].CreatedAt = time.Now()
		}, input: UpdateGroupInput{ModelPricing: ptr([]ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"gpt-5.4"}, BillingMode: BillingModeToken, InputPrice: ptr(1e-6), Intervals: []PricingInterval{}, ReasoningEffortMultipliers: map[string]float64{}}})}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			group := &Group{ID: 114, Name: "OpenAI", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 0.08, LongContextPricingEnabled: true}
			if tt.before != nil {
				tt.before(group)
			}
			repo := &groupRepoStubForAdmin{getByID: group, getByIDByID: map[int64]*Group{114: group, 7: {ID: 7, Platform: PlatformOpenAI}},
				getAccountIDsByGroupIDsFn: func([]int64) ([]int64, error) { return []int64{1}, nil }}
			accounts := &pricingAdmissionAdminAccounts{accounts: []Account{{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"model_mapping": map[string]any{model: model}}}}}
			svc := &adminServiceImpl{groupRepo: repo, accountRepo: accounts, modelPricingResolver: NewModelPricingResolver(nil, newTestBillingServiceForResolver())}
			original := *group
			_, err := svc.UpdateGroup(context.Background(), group.ID, &tt.input)
			if tt.reject {
				require.Equal(t, "MODEL_PRICING_UNAVAILABLE", infraerrors.Reason(err))
				require.Nil(t, repo.updated, "genuine pricing changes must fail before persistence")
				require.Equal(t, original, *group, "a rejected edit must not mutate the stored configuration")
			} else {
				require.NoError(t, err)
				require.NotNil(t, repo.updated)
			}
		})
	}
}
