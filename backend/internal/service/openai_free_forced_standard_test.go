package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func freeForcedOpenAITestGroup() *Group {
	return &Group{ID: 123, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true,
		RateMultiplier: 0.5, ForceOpenAIUltrafast: true, FreeOpenAIFast: true}
}

func TestOpenAIFreeForcedStandardContract(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo,
		&openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.resolver = NewModelPricingResolver(nil, svc.billingService)
	inputPrice, outputPrice, cacheReadPrice := 2e-6, 10e-6, 0.1e-6
	group := freeForcedOpenAITestGroup()
	group.ModelPricing = []ChannelModelPricing{{Models: []string{"gpt-6.1-sol"}, BillingMode: BillingModeToken,
		InputPrice: &inputPrice, OutputPrice: &outputPrice, CacheReadPrice: &cacheReadPrice}}
	accountMultiplier := 0.2
	account := &Account{ID: 12530, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &accountMultiplier,
		Extra: map[string]any{"quota_limit": 20.0}}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	body, err := svc.applyOpenAIFastPolicyToBody(ctx, account, "gpt-6.1-sol", []byte(
		`{"model":"gpt-6.1-sol","input":"test","service_tier":"default"}`))
	require.NoError(t, err)
	err = svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{RequestID: "free-forced-standard-contract", Model: "gpt-6.1-sol",
			ServiceTier: extractOpenAIServiceTierFromBody(body), UpstreamResponseServiceTier: "priority",
			Usage: OpenAIUsage{InputTokens: 100000, OutputTokens: 1000}, Duration: time.Second},
		APIKey: &APIKey{ID: 129, GroupID: &group.ID, Group: group}, User: &User{ID: 1}, Account: account,
	})
	require.NoError(t, err)
	log := usageRepo.lastLog
	require.NotNil(t, log)
	fmt.Printf("FREE_FORCED_STANDARD outbound=%q display=%q base_cost=%.9f customer_debit=%.9f account_quota=%.9f\n",
		gjson.GetBytes(body, "service_tier").String(), optionalStringValue(log.ServiceTier), log.TotalCost,
		billingRepo.lastCmd.BalanceCost, billingRepo.lastCmd.AccountQuotaCost)
	require.False(t, gjson.GetBytes(body, "service_tier").Exists(), "upstream must use the ordinary request without a paid tier")
	require.Equal(t, OpenAIFastTierUltrafast, optionalStringValue(log.ServiceTier))
	require.InDelta(t, 0.21, log.TotalCost, 1e-10)
	require.InDelta(t, 0.105, log.ActualCost, 1e-10)
	require.InDelta(t, 0.105, billingRepo.lastCmd.BalanceCost, 1e-10)
	require.InDelta(t, 0.042, billingRepo.lastCmd.AccountQuotaCost, 1e-10)
}

func TestOpenAIFreeForcedStandardHTTPAndWS(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	for _, action := range []string{BetaPolicyActionPass, BetaPolicyActionFilter, OpenAIFastPolicyActionForcePriority, BetaPolicyActionBlock} {
		for _, incoming := range []string{"", ",\"service_tier\":\"default\"", ",\"service_tier\":\"ultrafast\"", ",\"service_tier\":\"flex\""} {
			t.Run(action+incoming, func(t *testing.T) {
				group := freeForcedOpenAITestGroup()
				ctx := context.WithValue(context.Background(), ctxkey.Group, group)
				settings := &OpenAIFastPolicySettings{Rules: []OpenAIFastPolicyRule{{ServiceTier: OpenAIFastTierUltrafast, Action: action, Scope: "all"}}}
				svc := newOpenAIGatewayServiceWithSettings(t, settings)
				body := []byte(`{"model":"gpt-6.1-sol","input":"keep"` + incoming + `}`)
				frame := []byte(`{"type":"response.create","model":"gpt-6.1-sol","event_id":"keep","input":"keep"` + incoming + `}`)
				out, err := svc.applyOpenAIFastPolicyToBody(ctx, account, "gpt-6.1-sol", body)
				ws, blocked, wsErr := svc.applyOpenAIFastPolicyToWSResponseCreate(ctx, account, "gpt-6.1-sol", frame)
				require.NoError(t, wsErr)
				if action == BetaPolicyActionBlock {
					require.Error(t, err)
					require.NotNil(t, blocked)
					return
				}
				require.NoError(t, err)
				require.Nil(t, blocked)
				require.False(t, gjson.GetBytes(out, "service_tier").Exists())
				require.False(t, gjson.GetBytes(ws, "service_tier").Exists())
				require.Equal(t, "keep", gjson.GetBytes(out, "input").String())
				require.Equal(t, "keep", gjson.GetBytes(ws, "event_id").String())
			})
		}
	}
}

func TestOpenAIFreeForcedStandardForwardUsesOrdinaryWireRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, action := range []string{BetaPolicyActionPass, BetaPolicyActionFilter, OpenAIFastPolicyActionForcePriority, BetaPolicyActionBlock} {
			t.Run(fmt.Sprintf("passthrough=%v/policy=%s", passthrough, action), func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(nil))
				c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
				upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK,
					Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n"))}}
				svc := newOpenAIGatewayServiceWithSettings(t, &OpenAIFastPolicySettings{Rules: []OpenAIFastPolicyRule{{ServiceTier: OpenAIFastTierUltrafast, Action: action, Scope: "all"}}})
				svc.cfg = &config.Config{}
				svc.httpUpstream = upstream
				account := &Account{ID: 123, Name: "test", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
					Credentials: map[string]any{"access_token": "fixture", "chatgpt_account_id": "fixture"},
					Extra:       map[string]any{"openai_passthrough": passthrough, "openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModeOff},
					Status:      StatusActive, Schedulable: true, RateMultiplier: f64p(1)}
				ctx := context.WithValue(context.Background(), ctxkey.Group, freeForcedOpenAITestGroup())
				result, err := svc.Forward(ctx, c, account, []byte(`{"model":"gpt-6.1-sol","stream":true,"instructions":"test","input":"hi","service_tier":"ultrafast"}`))
				if action == BetaPolicyActionBlock {
					require.Error(t, err)
					require.Empty(t, upstream.requests, "a global block must not send a request")
					return
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				require.NotEmpty(t, upstream.lastBody)
				require.False(t, gjson.GetBytes(upstream.lastBody, "service_tier").Exists(), string(upstream.lastBody))
				require.Nil(t, result.ServiceTier, "forward result retains the real wire tier, not a display label")
			})
		}
	}
}

func TestOpenAIFreeForcedStandardConfigurationBoundaries(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	for _, tc := range []struct {
		name    string
		group   *Group
		model   string
		account *Account
		want    string
	}{
		{"configured free ultrafast", freeForcedOpenAITestGroup(), "gpt-6.1-sol", account, OpenAIFastTierUltrafast},
		{"no group", nil, "gpt-6.1-sol", account, ""},
		{"paid forced ultrafast", &Group{ID: 1, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, ForceOpenAIUltrafast: true}, "gpt-6.1-sol", account, ""},
		{"free without force", &Group{ID: 1, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, FreeOpenAIFast: true}, "gpt-6.1-sol", account, ""},
		{"unsupported model", freeForcedOpenAITestGroup(), "gpt-5.6-sol", account, ""},
		{"other platform", freeForcedOpenAITestGroup(), "gpt-6.1-sol", &Account{Platform: PlatformAnthropic}, ""},
		{"unhydrated group", &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, ForceOpenAIUltrafast: true, FreeOpenAIFast: true}, "gpt-6.1-sol", account, ""},
		{"forced fast fallback", &Group{ID: 1, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, ForceOpenAIFast: true, FreeOpenAIFast: true}, "gpt-5.6-sol", account, OpenAIFastTierPriority},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), ctxkey.Group, tc.group)
			require.Equal(t, tc.want, openAIGroupFreeForcedDisplayTier(ctx, tc.account, tc.model))
		})
	}
}

func TestOpenAIFreeForcedStandardDoesNotChangeOtherModesOrWSEvents(t *testing.T) {
	svc := newOpenAIGatewayServiceWithSettings(t, DefaultOpenAIFastPolicySettings())
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	for _, tc := range []struct {
		name  string
		group *Group
		want  string
	}{
		{"paid forced", &Group{ID: 1, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, ForceOpenAIUltrafast: true}, OpenAIFastTierUltrafast},
		{"free only", &Group{ID: 1, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, FreeOpenAIFast: true}, OpenAIFastTierPriority},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), ctxkey.Group, tc.group)
			out, err := svc.applyOpenAIFastPolicyToBody(ctx, account, "gpt-6.1-sol", []byte(`{"model":"gpt-6.1-sol","service_tier":"priority"}`))
			require.NoError(t, err)
			require.Equal(t, tc.want, gjson.GetBytes(out, "service_tier").String())
		})
	}
	ctx := context.WithValue(context.Background(), ctxkey.Group, freeForcedOpenAITestGroup())
	for _, frame := range []string{`{"type":"response.cancel","service_tier":"ultrafast"}`, `{"type":"conversation.item.create","service_tier":"ultrafast"}`, `{"service_tier":"ultrafast"}`} {
		out, blocked, err := svc.applyOpenAIFastPolicyToWSResponseCreate(ctx, account, "gpt-6.1-sol", []byte(frame))
		require.NoError(t, err)
		require.Nil(t, blocked)
		require.Equal(t, frame, string(out))
	}
}

func TestOpenAIFreeForcedStandardClearsDuplicateOrEscapedTier(t *testing.T) {
	svc := newOpenAIGatewayServiceWithSettings(t, DefaultOpenAIFastPolicySettings())
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	ctx := context.WithValue(context.Background(), ctxkey.Group, freeForcedOpenAITestGroup())
	escaped := string(rune(92)) + "u005f"
	for _, fields := range []string{`"service_tier":"priority","service_tier":"ultrafast"`, `"service` + escaped + `tier":"ultrafast"`} {
		for _, ws := range []bool{false, true} {
			body := []byte(`{"model":"gpt-6.1-sol","input":"keep",` + fields + `}`)
			if ws {
				body = []byte(`{"type":"response.create","model":"gpt-6.1-sol","input":"keep",` + fields + `}`)
			}
			original := append([]byte(nil), body...)
			var out []byte
			var err error
			if ws {
				var blocked *OpenAIFastBlockedError
				out, blocked, err = svc.applyOpenAIFastPolicyToWSResponseCreate(ctx, account, "gpt-6.1-sol", body)
				require.Nil(t, blocked)
			} else {
				out, err = svc.applyOpenAIFastPolicyToBody(ctx, account, "gpt-6.1-sol", body)
			}
			require.NoError(t, err)
			require.Equal(t, original, body, "input bytes must not be modified")
			require.False(t, gjson.GetBytes(out, "service_tier").Exists(), string(out))
		}
	}
}
