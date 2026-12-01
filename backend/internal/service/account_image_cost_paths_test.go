//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGatewayRecordUsage_IndependentImageCost(t *testing.T) {
	usage := &openAIRecordUsageLogRepoStub{inserted: true}
	billing := &openAIRecordUsageBillingRepoStub{}
	svc := newGatewayRecordUsageServiceWithBillingRepoForTest(usage, billing, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
	sale, tokenRate, groupID := 0.005, 0.004, int64(85)
	err := svc.RecordUsage(context.Background(), &RecordUsageInput{
		Result: &ForwardResult{RequestID: "gemini-image-cost", Model: "gemini-image", UpstreamModel: "gpt-image-2", ImageCount: 2, ImageInputSize: "2K", Duration: time.Second},
		APIKey: &APIKey{ID: 2, GroupID: &groupID, Group: &Group{ID: groupID, ImageRateIndependent: true, ImageRateMultiplier: 1, ImagePrice2K: &sale}},
		User:   &User{ID: 1}, Account: &Account{ID: 3, Platform: PlatformGemini, Type: AccountTypeAPIKey, RateMultiplier: &tokenRate, Extra: imageCostExtraForTest()},
	})
	require.NoError(t, err)
	require.InDelta(t, 4.0, *usage.lastLog.AccountStatsCost, 1e-12)
	require.InDelta(t, 0.004, *usage.lastLog.AccountRateMultiplier, 1e-12)
	require.InDelta(t, 0.01, billing.lastCmd.BalanceCost, 1e-12)
}

func TestImageCostConfigurationSurvivesSchedulerHydration(t *testing.T) {
	full := &Account{ID: 1, Extra: imageCostExtraForTest()}
	snapshot := NewSchedulerSnapshotService(&snapshotHydrationCache{accounts: map[int64]*Account{1: full}}, nil, nil, nil, nil)
	projected := &Account{ID: 1} // Scheduling metadata intentionally omits cost configuration.
	openAI := &OpenAIGatewayService{schedulerSnapshot: snapshot}
	hydrated, err := openAI.hydrateSelectedAccount(context.Background(), projected)
	require.NoError(t, err)
	require.Equal(t, 1.0, accountImageCostSnapshot(hydrated, "gpt-image-2", "1K").UnitPrice)
	gateway := &GatewayService{schedulerSnapshot: snapshot}
	hydrated, err = gateway.hydrateSelectedAccount(context.Background(), projected)
	require.NoError(t, err)
	require.Equal(t, 2.0, accountImageCostSnapshot(hydrated, "gpt-image-2", "2K").UnitPrice)
}

func TestBatchImageIndependentCostSubmissionAndSettlement(t *testing.T) {
	svc, repo, _, _, _ := newTestBatchImagePublicService(true)
	accountRepo := svc.AccountRepo.(*publicBatchImageAccountRepo)
	extra := imageCostExtraForTest()
	extra[AccountImageCostPricingExtraKey].([]any)[0].(map[string]any)["model"] = "*"
	extra[UpstreamPaymentFeePercentExtraKey] = 1.8
	accountRepo.accounts[0].Extra = extra
	got, err := svc.Submit(context.Background(), testBatchImageOwner(), validBatchImageSubmitRequest(), "")
	require.NoError(t, err)
	job := repo.jobs[got.ID]
	require.NotNil(t, job.AccountImageCost)
	require.Equal(t, 1.0, job.AccountImageCost.UnitPrice)
	require.InDelta(t, 0.004072, job.AccountImageCost.RateMultiplier, 1e-12)
	sale := job.BillableUnitPrice
	// Both upstream price edits and token-probe sync after submission must leave
	// the stored cost quote and customer debit unchanged.
	extra[AccountImageCostPricingExtraKey].([]any)[0].(map[string]any)["price_1k"] = 999.0
	extra[UpstreamPaymentFeePercentExtraKey] = 50.0
	rate := 9.0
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
