package service

import (
	"context"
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

func TestVerifiedInferenceCatalogRequiresCompleteStandardList(t *testing.T) {
	for _, body := range []string{
		`{"data":[{"id":"sol"}],"has_more":true}`,
		`{"data":[{"id":"sol"}],"next_page_token":"cursor"}`,
		`{"data":[{"id":"sol"},{"unexpected":"luna"}]}`,
		`{"data":[{"id":"sol"},{"id":"gpt-*"}]}`,
		`{"data":[{"id":"sol"}],"error":{"type":"api_error"}}`,
		`{"models":[{"id":"sol"}]}`,
		`{"data":[]}`,
	} {
		require.Empty(t, verifiedOpenAIInferenceCatalogModels([]byte(body)), body)
	}
	require.Equal(t, []string{"sol", "LUNA"}, verifiedOpenAIInferenceCatalogModels([]byte(`{"object":"list","data":[{"id":"sol"},{"id":"LUNA"}]}`)))
}

func TestInferenceCatalogKeepsMappedChatAndOtherProtocolIndependent(t *testing.T) {
	const alias, target = "fixture-luna", "gpt-6.1-sol"
	now := time.Now()
	a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://example.com", "model_mapping": map[string]any{alias: target}},
		Extra:       map[string]any{"openai_passthrough": true, "openai_responses_mode": "force_responses", UpstreamModelSyncEnabledKey: true}}
	a.Extra[UpstreamModelSyncSnapshotKey] = UpstreamModelSyncSnapshot{Status: "ok", LastSuccessAt: &now,
		InferenceCatalog: &OpenAIInferenceCatalog{Binding: openAIInferenceCatalogBinding(a), Models: []string{target}}}
	metadata := &Account{ID: a.ID, Platform: a.Platform, Type: a.Type,
		Credentials: map[string]any{"model_mapping": a.Credentials["model_mapping"]}, Extra: map[string]any{"openai_passthrough": true}}
	metadata.SetSchedulerInferenceCatalog(a, now)
	require.True(t, openAIRequestModelNotListed(metadata, alias, false, OpenAIEndpointCapabilityResponses))
	require.False(t, openAIInferenceModelNotListed(a, alias, "chat_completions", now))

	rawKey := InferenceHealthKey{AccountID: a.ID, Model: alias, Protocol: "responses"}
	mappedKey := InferenceHealthKey{AccountID: a.ID, Model: target, Protocol: "responses"}
	cache := &modelCapabilityHealthCache{inferenceHealthTestCache: inferenceHealthTestCache{states: map[int64][]InferenceHealthState{
		a.ID: {{InferenceHealthKey: rawKey, FailureStreak: 3, Open: true}},
	}}, seen: map[InferenceHealthKey]map[string]bool{}}
	upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 502, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"bad gateway"}}`))}}
	limiter := NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
	limiter.firstTokenLatencyStatsCache = cache
	s := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: limiter}
	ctx := context.Background()
	chat := OpenAIAccountScheduleRequest{RequestedModel: alias, RequiredCapability: OpenAIEndpointCapabilityChatCompletions}
	require.False(t, s.inferenceHealthBlocked(ctx, a, chat))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	request := []byte(`{"model":"fixture-luna","messages":[{"role":"user","content":"fixture"}]}`)
	_, err := s.ForwardAsChatCompletions(ctx, c, a, request, "", "")
	require.Error(t, err)
	require.NotNil(t, upstream.lastReq)
	actual, err := io.ReadAll(upstream.lastReq.Body)
	require.NoError(t, err)
	require.Contains(t, string(actual), `"model":"gpt-6.1-sol"`)
	require.Equal(t, 3, cache.get(rawKey).FailureStreak)
	require.Equal(t, 1, cache.get(mappedKey).FailureStreak)
}
