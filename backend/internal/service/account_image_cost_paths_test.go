//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGatewayRecordUsage_SyncedImageCost(t *testing.T) {
	usage := &openAIRecordUsageLogRepoStub{inserted: true}
	billing := &openAIRecordUsageBillingRepoStub{}
	svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usage, billing, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
	sale, tokenRate, groupID := 0.005, 0.004, int64(85)
	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{RequestID: "gemini-image-cost", Model: "gemini-image", UpstreamModel: "gpt-image-2", ImageCount: 2, ImageInputSize: "2K", ImageEndpoint: true, Duration: time.Second},
		APIKey: &APIKey{ID: 2, GroupID: &groupID, Group: &Group{ID: groupID, ImageRateIndependent: true, ImageRateMultiplier: 1, ImagePrice2K: &sale}},
		User:   &User{ID: 1}, Account: &Account{ID: 3, Platform: PlatformGemini, Type: AccountTypeAPIKey, RateMultiplier: &tokenRate, Extra: map[string]any{UpstreamPaymentFeePercentExtraKey: 1.8, "quota_limit": 10.0}},
	})
	require.NoError(t, err)
	require.InDelta(t, 2.0, *usage.lastLog.AccountStatsCost, 1e-12)
	require.InDelta(t, 0.004072, *usage.lastLog.AccountRateMultiplier, 1e-12)
	require.InDelta(t, 0.01, billing.lastCmd.BalanceCost, 1e-12)
	require.InDelta(t, 0.008144, billing.lastCmd.AccountQuotaCost, 1e-12)
}

func TestSyncedImageRateSurvivesSchedulerHydration(t *testing.T) {
	rate := 0.004
	full := &Account{ID: 1, RateMultiplier: &rate, Extra: map[string]any{UpstreamPaymentFeePercentExtraKey: 1.8}}
	snapshot := NewSchedulerSnapshotService(&snapshotHydrationCache{accounts: map[int64]*Account{1: full}}, nil, nil, nil, nil)
	projected := &Account{ID: 1} // Scheduling metadata intentionally omits cost configuration.
	openAI := &OpenAIGatewayService{schedulerSnapshot: snapshot}
	selection, err := openAI.newSelectionResult(context.Background(), nil, projected, false, nil, nil)
	require.NoError(t, err)
	require.InDelta(t, 0.004072, accountImageCostSnapshot(selection.Account, true).RateMultiplier, 1e-12)
	gateway := &GatewayService{schedulerSnapshot: snapshot}
	selection, err = gateway.newSelectionResult(context.Background(), nil, projected, false, nil, nil)
	require.NoError(t, err)
	require.InDelta(t, 0.004072, accountImageCostSnapshot(selection.Account, true).RateMultiplier, 1e-12)
}

func TestBatchImageSyncedCostSubmissionAndSettlement(t *testing.T) {
	svc, repo, _, _, _ := newTestBatchImagePublicService(true)
	accountRepo := svc.AccountRepo.(*publicBatchImageAccountRepo)
	rate, salePrice, groupID := 0.004, 0.25, int64(7)
	extra := map[string]any{UpstreamPaymentFeePercentExtraKey: 1.8}
	accountRepo.accounts[0].Extra = extra
	accountRepo.accounts[0].RateMultiplier = &rate
	svc.GroupRepo = &publicBatchImageGroupRepo{groups: map[int64]*Group{groupID: {
		ID: groupID, Platform: PlatformGemini, RateMultiplier: 1,
		AllowImageGeneration: true, AllowBatchImageGeneration: true,
		ImagePrice1K: &salePrice, BatchImageDiscountMultiplier: 0.5, BatchImageHoldMultiplier: 0.6,
	}}}
	owner := testBatchImageOwner()
	owner.GroupID = &groupID
	got, err := svc.Submit(context.Background(), owner, validBatchImageSubmitRequest(), "")
	require.NoError(t, err)
	job := repo.jobs[got.ID]
	require.NotNil(t, job.AccountImageCost)
	require.Equal(t, 1.0, job.AccountImageCost.UnitPrice)
	require.InDelta(t, 0.004072, job.AccountImageCost.RateMultiplier, 1e-12)
	sale := job.BillableUnitPrice
	// Rate sync and payment fee edits after submission must leave
	// the stored cost quote and customer debit unchanged.
	extra[UpstreamPaymentFeePercentExtraKey] = 50.0
	rate = 9.0
	accountRepo.accounts[0].RateMultiplier = &rate
	job.Status = BatchImageJobStatusSettling
	job.SuccessCount, job.FailCount = 1, job.ItemCount-1
	usage := &openAIRecordUsageLogRepoStub{inserted: true}
	billing := &fakeBatchImageBillingRepo{}
	settlement := &BatchImageSettlementService{Repo: repo, BillingRepo: billing, UsageLogRepo: usage, Pricing: &fakeBatchImagePricingResolver{unitPrice: 100}}
	result, err := settlement.Settle(context.Background(), job.BatchID)
	require.NoError(t, err)
	require.InDelta(t, sale, result.ActualCost, 1e-12)
	require.InDelta(t, sale, billing.captures[0].ActualAmount, 1e-12)
	require.InDelta(t, 1.0, *usage.lastLog.AccountStatsCost, 1e-12)
	require.InDelta(t, 0.004072, *usage.lastLog.AccountRateMultiplier, 1e-12)
	_, err = settlement.Settle(context.Background(), job.BatchID)
	require.NoError(t, err)
	require.Len(t, billing.captures, 1, "settlement retry must not charge twice")
}

func TestGroupFixedImageCostPricingBranches(t *testing.T) {
	groupID, model, sale := int64(85), "gpt-image-2", 0.005
	for _, tc := range []struct {
		name                                         string
		force, price, modelPrice, token, mixed, want bool
	}{
		{name: "configured image price", price: true, want: true},
		{name: "group per-request model price", modelPrice: true, want: true},
		{name: "force image count over token pricing", force: true, price: true, token: true, want: true},
		{name: "force image count with default price", force: true, token: true, want: true},
		{name: "token price takes precedence", price: true, token: true},
		{name: "mixed token request", force: true, price: true, token: true, mixed: true},
		{name: "mixed per-image request", price: true, mixed: true},
		{name: "nonfixed group default image price"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &Group{ID: groupID, Hydrated: true, ImageCountBilling: tc.force}
			if tc.price {
				group.ImagePrice2K = &sale
			}
			resolver := newOpenAITokenImageChannelPricingResolverForTest(t, groupID, model)
			if tc.modelPrice {
				group.ModelPricing = []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: &sale}}
			}
			gateway := &GatewayService{billingService: resolver.billingService}
			openAI := &OpenAIGatewayService{billingService: resolver.billingService}
			if tc.token || tc.modelPrice {
				gateway.resolver = resolver
				openAI.resolver = resolver
			}
			key := &APIKey{ID: 2, GroupID: &groupID, Group: group}
			result := &ForwardResult{Model: model, ImageCount: 2, ImageSize: "2K", ImageEndpoint: !tc.mixed, Usage: ClaudeUsage{InputTokens: 1000, OutputTokens: 100}}
			openAIResult := &OpenAIForwardResult{Model: model, ImageCount: 2, ImageSize: "2K", ImageEndpoint: !tc.mixed}
			quote := gateway.calculateRecordUsageCost(context.Background(), result, key, model, 1, 1, time.Time{})
			openAIQuote, err := openAI.calculateOpenAIRecordUsageCost(context.Background(), openAIResult, key, []string{model}, 1, 1, 1, 1, UsageTokens{InputTokens: 1000, OutputTokens: 100}, "", nil, false, time.Time{})
			require.NoError(t, err)
			for _, cost := range []*CostBreakdown{quote, openAIQuote} {
				require.NotNil(t, cost)
				log := &UsageLog{ImageCount: 2, BillingMode: &cost.BillingMode}
				rate := 0.004
				account := &Account{RateMultiplier: &rate}
				require.Equal(t, tc.want, applyAccountImageCost(log, account, !tc.mixed, cost))
				if tc.want {
					require.Equal(t, 2.0, *log.AccountStatsCost)
					require.Equal(t, rate, *log.AccountRateMultiplier)
				}
			}
		})
	}
}

func TestBatchImageCostLegacySnapshot(t *testing.T) {
	for _, snapshot := range []*AccountImageCostSnapshot{nil, {UnitPrice: 0.004, RateMultiplier: 1.018}} {
		usage := &openAIRecordUsageLogRepoStub{inserted: true}
		settlement := &BatchImageSettlementService{UsageLogRepo: usage}
		keyID, accountID := int64(2), int64(3)
		job := &BatchImageJob{APIKeyID: &keyID, AccountID: &accountID, SuccessCount: 2, AccountRateMultiplier: 0.004072, AccountImageCost: snapshot}
		settlement.recordUsageLog(context.Background(), job, 0.01, "legacy-image-job", time.Now())
		if snapshot == nil {
			require.Nil(t, usage.lastLog.AccountStatsCost)
			require.Equal(t, 0.004072, *usage.lastLog.AccountRateMultiplier)
		} else {
			require.InDelta(t, 0.008, *usage.lastLog.AccountStatsCost, 1e-12)
			require.Equal(t, 1.018, *usage.lastLog.AccountRateMultiplier)
		}
	}
}
