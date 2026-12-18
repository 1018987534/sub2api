//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestNativeAnthropicBufferedPreservesUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := `{"id":"msg_fixture","type":"message","model":"gemini-case","content":[],"usage":{"input_tokens":12,"output_tokens":3,"cache_read_input_tokens":7,"cache_creation_input_tokens":11}}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
	result, err := svc.handleNativeAnthropicBufferedResponse(context.Background(), response, c, &Account{ID: 1}, "gemini-case", "gemini-case", "gemini-case", nil, time.Now())
	require.NoError(t, err)
	require.NotNil(t, result)
	require.JSONEq(t, body, rec.Body.String(), "native forwarding must never rewrite usage for a discount")
	// Internal OpenAI usage includes cache in the input total; the response and
	// the explicit cache fields retain the original Anthropic classifications.
	require.Equal(t, 30, result.Usage.InputTokens)
	require.Equal(t, 7, result.Usage.CacheReadInputTokens)
	require.Equal(t, 11, result.Usage.CacheCreationInputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)
}

// Exercise the real billing entry, including account-cost statistics. Routing
// metadata must never invent cache reads; genuine cache reads remain discounted.
func TestRecordUsagePreservesUpstreamClassification(t *testing.T) {
	for _, platform := range []string{PlatformGemini, PlatformAnthropic} {
		for _, cache := range []int{0, 10000} {
			t.Run(fmt.Sprintf("%s/cache=%d", platform, cache), func(t *testing.T) {
				logs := &openAIRecordUsageLogRepoStub{inserted: true}
				svc := newGatewayRecordUsageServiceForTest(logs, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
				svc.billingService = NewBillingService(svc.cfg, &PricingService{pricingData: map[string]*LiteLLMModelPricing{
					"gemini-3.8-flash": {InputCostPerToken: 0.75e-6, OutputCostPerToken: 3.75e-6, CacheReadInputTokenCost: 0.075e-6},
				}})
				svc.resolver = NewModelPricingResolver(nil, svc.billingService)
				group := &Group{ID: 127, Platform: platform, RateMultiplier: 0.4}
				rate := 0.3
				original := ClaudeUsage{InputTokens: 77987, OutputTokens: 6727, CacheReadInputTokens: cache}
				result := &ForwardResult{RequestID: "usage-classification-fixture", Model: "gemini-3.8-flash", UpstreamModel: "gemini-3.8-flash", Usage: original, Duration: time.Second}
				err := svc.RecordUsage(context.Background(), &RecordUsageInput{Result: result, APIKey: &APIKey{ID: 1919, GroupID: &group.ID, Group: group}, User: &User{ID: 800}, Account: &Account{ID: 12542, Platform: platform, Type: AccountTypeAPIKey, RateMultiplier: &rate}})
				require.NoError(t, err)
				require.NotNil(t, logs.lastLog)
				log := logs.lastLog
				base := (77987*0.75 + 6727*3.75 + float64(cache)*0.075) / 1e6
				require.Equal(t, original, result.Usage, "billing must not mutate upstream metering")
				require.Equal(t, 77987, log.InputTokens)
				require.Equal(t, cache, log.CacheReadTokens)
				require.Equal(t, 6727, log.OutputTokens)
				require.InDelta(t, base, log.TotalCost, 1e-10)
				require.InDelta(t, base*.4, log.ActualCost, 1e-10)
				accountBase := log.TotalCost
				if log.AccountStatsCost != nil {
					accountBase = *log.AccountStatsCost
				}
				require.InDelta(t, base*.3, accountBase*rate, 1e-10)
				fmt.Printf("OBSERVED platform=%s input=%d cache=%d output=%d customer=%.11f account=%.11f\n", platform, log.InputTokens, log.CacheReadTokens, log.OutputTokens, log.ActualCost, accountBase*rate)
			})
		}
	}
}
