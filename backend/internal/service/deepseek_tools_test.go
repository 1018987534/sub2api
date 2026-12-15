package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func toolJSON(v any) []byte { b, _ := json.Marshal(v); return b }
func toolFile(t *testing.T) ([]byte, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	f, e := w.CreateFormFile("file", "input.wav")
	require.NoError(t, e)
	_, _ = f.Write([]byte("fixture-file"))
	require.NoError(t, w.Close())
	return b.Bytes(), w.FormDataContentType()
}
func TestForwardDeepSeekToolPreservesNativeWire(t *testing.T) {
	for _, endpoint := range []string{"search", "fetch", "ocr", "tts", "asr"} {
		t.Run(endpoint, func(t *testing.T) {
			body := toolJSON(map[string]any{"query": "DeepSeek", "url": "https://example.com", "text": "你好🌍"})
			ct := "application/json"
			if endpoint == "ocr" || endpoint == "asr" {
				body, ct = toolFile(t)
			}
			responses := map[string]any{"search": map[string]any{"results": []any{}}, "fetch": map[string]any{"content": "example"}, "ocr": map[string]any{"page_count": 3, "pages": []any{}}, "asr": map[string]any{"text": "hello", "duration_ms": 1001}}
			response := toolJSON(responses[endpoint])
			rct := "application/json"
			if endpoint == "tts" {
				response = []byte("RIFF-audio-fixture")
				rct = "audio/wav"
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{rct}, "X-Client-Request-Id": []string{"unique-upstream"}}, Body: io.NopCloser(bytes.NewReader(response))}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			a := &Account{ID: 42, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Concurrency: 9999, Credentials: map[string]any{"api_key": "fixture-secret", "base_url": "https://legacy.example", "api_protocol": "adaptive", "api_base_urls": map[string]any{"chat_completions": "https://relay.example/v1"}}}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/v1/tools/"+endpoint, bytes.NewReader(body))
			result, err := svc.ForwardDeepSeekTool(context.Background(), c, a, endpoint, body, ct)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, "https://relay.example/v1/tools/"+endpoint, upstream.lastReq.URL.String())
			require.Equal(t, "Bearer fixture-secret", upstream.lastReq.Header.Get("Authorization"))
			require.Equal(t, ct, upstream.lastReq.Header.Get("Content-Type"))
			require.Equal(t, body, upstream.lastBody)
			require.Equal(t, response, w.Body.Bytes())
			require.Len(t, upstream.requests, 1)
			want := 1
			if endpoint == "ocr" || endpoint == "tts" {
				want = 3
			}
			if endpoint == "asr" {
				want = 2
			}
			require.Equal(t, want, result.DeepSeekToolUsage.Units)
			require.Equal(t, "unique-upstream", result.UpstreamHeaders.Get("X-Client-Request-ID"))
			require.Zero(t, result.Usage.InputTokens)
		})
	}
}
func TestDeepSeekToolUsageRejectsInvalidAndRoundsDuration(t *testing.T) {
	for _, tc := range []struct {
		name string
		ms   int
		want int
	}{{"one", 1, 1}, {"exact", 1000, 1}, {"fraction", 1001, 2}, {"direct_probe", 1400, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			u, e := deepSeekToolUsage("asr", nil, toolJSON(map[string]any{"text": "hello", "duration_ms": tc.ms}), "application/json")
			require.NoError(t, e)
			require.Equal(t, tc.want, u.Units)
		})
	}
	for _, endpoint := range []string{"search", "fetch", "ocr", "tts", "asr"} {
		_, e := deepSeekToolUsage(endpoint, nil, toolJSON(map[string]any{"error": "failed"}), "application/json")
		require.Error(t, e)
	}
	_, e := ValidateDeepSeekToolRequest("ocr", "application/json", []byte("{}"))
	require.Error(t, e)
	_, e = ValidateDeepSeekToolRequest("tts", "application/json", toolJSON(map[string]any{"text": strings.Repeat("a", 20001)}))
	require.Error(t, e)
}
func TestForwardDeepSeekToolErrorIsNotReplayedOrBilled(t *testing.T) {
	upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader("{}"))}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	a := &Account{ID: 1, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", "base_url": "https://relay.example/v1"}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/tools/search", nil)
	result, e := svc.ForwardDeepSeekTool(context.Background(), c, a, "search", toolJSON(map[string]any{"query": "test"}), "application/json")
	require.Error(t, e)
	require.Nil(t, result)
	require.Equal(t, 429, w.Code)
	require.Len(t, upstream.requests, 1)
}
func TestDeepSeekToolExplicitUnitPricing(t *testing.T) {
	for _, tc := range []struct {
		model string
		unit  string
		units int
		price float64
	}{{"deepseek-search", "requests", 1, .005}, {"deepseek-fetch", "requests", 1, .005}, {"deepseek-ocr", "pages", 3, .0015}, {"deepseek-tts", "characters", 11, .00015}, {"deepseek-asr", "seconds", 2, .0001083333}} {
		t.Run(tc.model, func(t *testing.T) {
			g := &Group{ID: 128, Platform: PlatformDeepseek, RateMultiplier: .4, ModelPricing: []ChannelModelPricing{{Platform: PlatformDeepseek, Models: []string{tc.model}, BillingMode: BillingModePerRequest, PerRequestPrice: &tc.price}}}
			key := &APIKey{Group: g, GroupID: &g.ID}
			b := NewBillingService(&config.Config{}, nil)
			svc := &OpenAIGatewayService{billingService: b, resolver: NewModelPricingResolver(nil, b)}
			require.NoError(t, svc.ValidateDeepSeekToolPricing(context.Background(), key, tc.model))
			result := &OpenAIForwardResult{Model: tc.model, DeepSeekToolUsage: &DeepSeekToolUsage{Units: tc.units, Unit: tc.unit}}
			cost, e := svc.calculateOpenAIRecordUsageCost(context.Background(), result, key, []string{tc.model}, .4, .4, .4, .4, UsageTokens{}, "", nil, false, time.Now())
			require.NoError(t, e)
			require.InDelta(t, tc.price*float64(tc.units), cost.TotalCost, 1e-15)
			require.InDelta(t, tc.price*float64(tc.units)*.4, cost.ActualCost, 1e-15)
			require.Equal(t, "per_request", cost.BillingMode)
			require.Error(t, svc.ValidateDeepSeekToolPricing(context.Background(), key, "unpriced-tool"))
		})
	}
}
