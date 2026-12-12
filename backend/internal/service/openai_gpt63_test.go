//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGPT63IdentityEffortsAndCompatibility(t *testing.T) {
	const model = "gpt-6.3-astra"
	require.Contains(t, openai.DefaultModelIDs(), model)
	require.Equal(t, "gpt-5.6-sol", openai.DefaultModelIDs()[0])
	for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
		alias := "openai/" + strings.ToUpper(model) + "-" + effort
		require.Equal(t, model, openai.GPT63ModelID(alias))
		require.Equal(t, model, normalizeKnownOpenAICodexModel(alias))
		require.Equal(t, model, normalizeCodexModel(alias))
		require.Equal(t, model, NormalizeOpenAICompatRequestedModel(alias))
		req := &apicompat.AnthropicRequest{Model: alias}
		applyOpenAICompatModelNormalization(req)
		converted, err := apicompat.AnthropicToResponses(req)
		require.NoError(t, err)
		require.Equal(t, effort, converted.Reasoning.Effort)
		chat, err := apicompat.ChatCompletionsToResponses(&apicompat.ChatCompletionsRequest{Model: model, ReasoningEffort: effort})
		require.NoError(t, err)
		require.Equal(t, effort, chat.Reasoning.Effort)
		require.Equal(t, effort, normalizeOpenAIReasoningEffortForModel(effort, model))
	}
	for _, effort := range []string{"none", "minimal", "persistent", "ultra", "invalid"} {
		require.Error(t, openai.ValidateGPT63ReasoningEffort(model, effort))
	}
	for _, invalid := range []string{"gpt-6.3", "gpt-6.3-sol", "gpt-6.3-astra-preview", "gpt-6.3-astra-healthcare"} {
		require.Empty(t, openai.GPT63ModelID(invalid))
		require.Empty(t, normalizeKnownOpenAICodexModel(invalid))
	}
	require.True(t, shouldAutoInjectPromptCacheKeyForCompat(model))
	require.True(t, openai.RequiresResponsesForToolCalls(model))
	require.Contains(t, openai.CodexBaseInstructionsForModel(model), "You are Codex")
	for _, tier := range []string{"ultrafast", "flex"} {
		require.Error(t, validateGPT61CompatRequest([]byte(fmt.Sprintf("{\"service_tier\":%q}", tier)), model))
	}
	require.False(t, openAIModelSupportsUltrafast(model))
	group := &Group{ID: 1, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, ForceOpenAIUltrafast: true}
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	require.Empty(t, openAIGroupForcedServiceTier(ctx, account, model))
	group.ForceOpenAIFast = true
	require.Equal(t, "priority", openAIGroupForcedServiceTier(ctx, account, model))
}

func TestGPT63OfficialCatalogAndAudio(t *testing.T) {
	const model = "gpt-6.3-astra"
	d := newConfiguredCodexModelDescriptor(model)
	require.Equal(t, openai.CodexGPT63AstraMetadata, []byte(d.officialMetadata))
	require.EqualValues(t, 272000, d.ContextWindow)
	require.EqualValues(t, 872000, d.MaxContextWindow)
	body, err := BuildCodexModelsManifest([]string{model})
	require.NoError(t, err)
	m := decodeCodexManifestModels(t, body)[0]
	require.Equal(t, "0.177.0", m["minimal_client_version"])
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}, effortsFromManifestModel(t, m))
	require.Equal(t, "priority", gjson.GetBytes(body, "models.0.service_tiers.0.id").String())
	require.NotContains(t, string(body), "ultrafast")
	for _, kind := range []string{AccountTypeAPIKey, AccountTypeOAuth, AccountTypeSetupToken} {
		a := &Account{ID: 3, Platform: PlatformOpenAI, Type: kind, Credentials: map[string]any{"base_url": "https://api.openai.com"}}
		require.True(t, accountCodexModelSupportsAudioInput(a, model, nil))
		a.Extra = map[string]any{"openai_responses_mode": "force_chat_completions"}
		if kind == AccountTypeAPIKey {
			require.False(t, accountCodexModelSupportsAudioInput(a, model, nil))
		}
	}
	api := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://api.openai.com"}}
	caps := accountCodexToolCapabilities(api, model)
	require.Equal(t, "false", string(caps["use_responses_lite"]))
	require.False(t, bytes.Contains(caps["service_tiers"], []byte("ultrafast")))
	adjusted, err := adjustAPIKeyCodexModelsManifest([]byte("{\"models\":[{\"slug\":\"gpt-6.3-astra\",\"use_responses_lite\":true}]}"), api)
	require.NoError(t, err)
	require.Contains(t, string(adjusted), "\"use_responses_lite\":false")
	svc := &GatewayService{accountRepo: codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{1: {*api}}}}
	body, err = svc.BuildCodexModelsManifestForGroup(context.Background(), &Group{ID: 1, Platform: PlatformOpenAI}, "", []string{model})
	require.NoError(t, err)
	require.Contains(t, decodeCodexManifestModels(t, body)[0]["input_modalities"], "audio")
}

func TestGPT63PersistentNativeFieldsPreserved(t *testing.T) {
	body := []byte("{\"model\":\"gpt-6.3-astra\",\"input\":[{\"role\":\"user\",\"content\":[{\"type\":\"input_audio\",\"audio_data\":\"AAAA\",\"format\":\"wav\"}]}],\"tools\":[{\"type\":\"clock\"},{\"type\":\"video_read\"}],\"reasoning\":{\"experimental\":{\"persistent\":{\"deadline\":\"24h\"}}},\"temperature\":0.5}")
	require.NoError(t, validateGPT61CompatRequest(body, "gpt-6.3-astra"))
	normalized, changed, err := normalizeOpenAIResponsesReasoningMode(body, "gpt-6.3-astra")
	require.NoError(t, err)
	require.True(t, changed)
	require.False(t, gjson.GetBytes(normalized, "temperature").Exists())
	require.Equal(t, "24h", gjson.GetBytes(normalized, "reasoning.experimental.persistent.deadline").String())
	require.False(t, gjson.GetBytes(normalized, "reasoning.effort").Exists())
	var request map[string]any
	require.NoError(t, json.Unmarshal(normalized, &request))
	r := applyCodexOAuthTransformWithOptions(request, codexOAuthTransformOptions{})
	require.NoError(t, r.Error)
	require.Equal(t, "gpt-6.3-astra", r.NormalizedModel)
	wire, err := json.Marshal(request)
	require.NoError(t, err)
	require.Equal(t, "24h", gjson.GetBytes(wire, "reasoning.experimental.persistent.deadline").String())
	require.False(t, gjson.GetBytes(wire, "reasoning.effort").Exists())
	require.Equal(t, "input_audio", gjson.GetBytes(wire, "input.0.content.0.type").String())
	require.Equal(t, "clock", gjson.GetBytes(wire, "tools.0.type").String())
	for _, invalid := range []string{
		"{\"reasoning\":{\"experimental\":{\"persistent\":{\"deadline\":\"1h\"}}}}",
		"{\"reasoning\":{\"effort\":\"high\",\"experimental\":{\"persistent\":{\"deadline\":\"24h\"}}}}",
	} {
		require.Error(t, validateGPT61CompatRequest([]byte(invalid), "gpt-6.3-astra"))
	}
}

func TestGPT63MappedCompatibilityRejectsDisabledAndDropsSampling(t *testing.T) {
	for _, protocol := range []string{"chat", "responses", "messages"} {
		for _, effort := range []string{"none", "minimal"} {
			t.Run(protocol+effort, func(t *testing.T) {
				var body string
				switch protocol {
				case "chat":
					body = fmt.Sprintf("{\"model\":\"public\",\"reasoning_effort\":%q,\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}", effort)
				case "responses":
					body = fmt.Sprintf("{\"model\":\"public\",\"reasoning\":{\"effort\":%q},\"input\":\"hi\"}", effort)
				default:
					body = fmt.Sprintf("{\"model\":\"public\",\"output_config\":{\"effort\":%q},\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}],\"max_tokens\":100}", effort)
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, strings.NewReader(body))
				a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"model_mapping": map[string]any{"public": "gpt-6.3-astra"}}}
				svc := &OpenAIGatewayService{cfg: &config.Config{}}
				var err error
				switch protocol {
				case "chat":
					_, err = svc.forwardAsRawChatCompletions(context.Background(), c, a, []byte(body), "")
				case "responses":
					_, err = svc.forwardResponsesViaRawChatCompletions(context.Background(), c, a, []byte(body), time.Now())
				case "messages":
					_, err = svc.forwardAnthropicViaRawChatCompletions(context.Background(), c, a, []byte(body), "")
				}
				require.ErrorContains(t, err, "does not support reasoning effort")
				require.Equal(t, 400, rec.Code)
			})
		}
	}
	a := passthroughArgsFallbackAccount()
	a.Credentials["model_mapping"] = map[string]any{"public": "gpt-6.3-astra"}
	body := []byte("{\"model\":\"public\",\"input\":\"hi\",\"temperature\":0.2,\"top_p\":0.8,\"reasoning\":{\"effort\":\"max\"}}")
	captured := &httpUpstreamRecorder{err: errors.New("capture")}
	svc := &OpenAIGatewayService{cfg: passthroughArgsTestConfig(), httpUpstream: captured}
	_, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), adaptiveProtocolTestContext("/v1/responses", body), a, body, time.Now())
	require.Error(t, err)
	require.Equal(t, "gpt-6.3-astra", gjson.GetBytes(captured.lastBody, "model").String())
	require.Equal(t, "max", gjson.GetBytes(captured.lastBody, "reasoning_effort").String())
	require.False(t, gjson.GetBytes(captured.lastBody, "temperature").Exists())
}

func TestGPT63PriceSourcesAndPlazaBinding(t *testing.T) {
	raw, err := os.ReadFile("../../resources/model-pricing/model_prices_and_context_window.json")
	require.NoError(t, err)
	for name, p := range map[string]*PricingService{"catalog": newStubPricingServiceFromJSON(t, string(raw)), "missing": {pricingData: map[string]*LiteLLMModelPricing{}}, "fallback": nil} {
		t.Run(name, func(t *testing.T) {
			b := NewBillingService(&config.Config{}, p)
			for _, model := range []string{"gpt-6.3-astra", "gpt-6.3-astra-max"} {
				for _, tier := range []string{"default", "priority"} {
					for _, n := range []int{272000, 272001, 900000} {
						c, err := b.CalculateCostUnified(CostInput{Model: model, ServiceTier: tier, RateMultiplier: .5, LongContextBillingEnabled: boolPtr(true), Tokens: UsageTokens{InputTokens: n - 2000, OutputTokens: 100, CacheReadTokens: 2000}})
						require.NoError(t, err)
						scale := 1.
						if tier == "priority" {
							scale = 2
						}
						input, output, cached := 8e-6, 40e-6, 0.4e-6
						long := n > 272000
						if long {
							input *= 2
							output *= 1.5
							cached *= 2
						}
						require.InDelta(t, (float64(n-2000)*input+100*output+2000*cached)*scale, c.TotalCost, 1e-10)
						require.InDelta(t, c.TotalCost*.5, c.ActualCost, 1e-10)
						require.InDelta(t, 2000*cached*scale, c.CacheReadCost, 1e-12)
						require.Zero(t, c.CacheCreationCost)
						require.Equal(t, long, c.LongContextBillingApplied)
					}
				}
			}
		})
	}
	b := newTestBillingService()
	p := NewCustomModelPlazaService(customPlazaSettingsStub{values: map[string]string{}}, b)
	var c CustomPlazaConfig
	require.NoError(t, json.Unmarshal([]byte("{\"id\":\"gpt-6.3-astra\",\"family\":\"gpt\",\"billing_enabled\":true,\"context_limits\":[],\"fast_multiplier\":2,\"flex_multiplier\":0.5,\"ultrafast_multiplier\":1,\"tiers\":[{\"input\":8,\"output\":40}]}"), &c))
	_, err = p.Configure(context.Background(), c, false)
	require.NoError(t, err)
	resolved, ok, err := b.resolvePlazaBilling(context.Background(), c.ID)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, PricingSourcePlaza, resolved.Source)
	require.Equal(t, 8e-6, resolved.BasePricing.InputPricePerToken)
	require.Zero(t, resolved.BasePricing.CacheReadPricePerToken) // An explicitly free legacy card remains free.
}

func TestGPT63NativeFeaturesCannotFallBackToChat(t *testing.T) {
	a := passthroughArgsFallbackAccount()
	a.Credentials["model_mapping"] = map[string]any{"public": "gpt-6.3-astra"}
	for _, payload := range []string{
		"{\"model\":\"public\",\"input\":\"hi\",\"reasoning\":{\"experimental\":{\"persistent\":{\"deadline\":\"24h\"}}}}",
		"{\"model\":\"public\",\"input\":[{\"role\":\"user\",\"content\":[{\"type\":\"input_audio\",\"audio_data\":\"AAAA\",\"format\":\"wav\"}]}]}",
	} {
		body := []byte(payload)
		captured := &httpUpstreamRecorder{err: errors.New("must not be called")}
		svc := &OpenAIGatewayService{cfg: passthroughArgsTestConfig(), httpUpstream: captured}
		_, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), adaptiveProtocolTestContext("/v1/responses", body), a, body, time.Now())
		require.ErrorContains(t, err, "requires native Responses")
		require.Empty(t, captured.lastBody)
	}
}
