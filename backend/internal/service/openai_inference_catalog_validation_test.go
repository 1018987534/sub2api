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

func TestInferenceCatalogAbsenceUsesActualModelAndBoundFreshEvidence(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		mutate func(*Account)
		want   bool
	}{
		{name: "no_alias", want: true},
		{name: "identity_mapping", want: true, mutate: func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"fixture-absent": "fixture-absent"} }},
		{name: "unlisted_alias_target", want: true, mutate: func(a *Account) { a.Credentials["model_mapping"] = map[string]any{"fixture-absent": "also-absent"} }},
		{name: "listed_case_variant", mutate: func(a *Account) {
			a.Extra[UpstreamModelSyncSnapshotKey].(map[string]any)["inference_catalog"].(map[string]any)["models"] = []string{"FIXTURE-ABSENT", "fixture-listed"}
		}},
		{name: "credential_changed", mutate: func(a *Account) { a.Credentials["api_key"] = "changed" }},
		{name: "base_changed", mutate: func(a *Account) { a.Credentials["base_url"] = "https://changed.example" }},
		{name: "explicit_filter", mutate: func(a *Account) { a.Extra["openai_passthrough_model_filter"] = true }},
		{name: "manual_model_set", mutate: func(a *Account) { a.Extra[UpstreamModelSyncEnabledKey] = false }},
		{name: "protocol_changed", mutate: func(a *Account) { a.Extra["openai_responses_mode"] = "force_chat_completions" }},
		{name: "header_changed", mutate: func(a *Account) { a.Credentials["header_override_enabled"] = true }},
		{name: "proxy_changed", mutate: func(a *Account) { id := int64(2); a.ProxyID = &id }},
		{name: "parent_changed", mutate: func(a *Account) { id := int64(2); a.ParentAccountID = &id }},
		{name: "stale", mutate: func(a *Account) {
			a.Extra[UpstreamModelSyncSnapshotKey].(map[string]any)["last_success_at"] = now.Add(-33 * time.Minute)
		}},
		{name: "future", mutate: func(a *Account) {
			a.Extra[UpstreamModelSyncSnapshotKey].(map[string]any)["last_success_at"] = now.Add(time.Minute)
		}},
		{name: "failed_refresh", mutate: func(a *Account) { a.Extra[UpstreamModelSyncSnapshotKey].(map[string]any)["status"] = "failed" }},
		{name: "no_catalog", mutate: func(a *Account) { delete(a.Extra, UpstreamModelSyncSnapshotKey) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &Account{ID: 8, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://example.com"}, Extra: map[string]any{"openai_passthrough": true, "openai_responses_mode": "force_responses", UpstreamModelSyncEnabledKey: true}}
			a.Extra[UpstreamModelSyncSnapshotKey] = map[string]any{"status": "ok", "last_success_at": now, "inference_catalog": map[string]any{"binding": openAIInferenceCatalogBinding(a), "models": []string{"fixture-listed"}}}
			if tc.mutate != nil {
				tc.mutate(a)
			}
			require.Equal(t, tc.want, openAIRequestModelNotListed(a, "fixture-absent", false, OpenAIEndpointCapabilityResponses))
			require.False(t, openAIInferenceModelNotListed(a, "fixture-absent", "chat_completions", now), "a Responses snapshot must not dismiss another protocol's health key")
			require.False(t, openAIRequestModelNotListed(a, "gpt-image-2", false, OpenAIEndpointCapabilityResponses), "image route keeps its independent capability contract")
		})
	}
}

func TestInferenceCatalogRequestMappingMatchesResponsesBridge(t *testing.T) {
	now := time.Now()
	for _, target := range []string{"fixture-listed", "fixture-absent"} {
		t.Run(target, func(t *testing.T) {
			a := &Account{ID: 8, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://example.com", "model_mapping": map[string]any{"public-fixture": target}}, Extra: map[string]any{"openai_passthrough": true, "openai_responses_mode": "force_responses", UpstreamModelSyncEnabledKey: true}}
			a.Extra[UpstreamModelSyncSnapshotKey] = UpstreamModelSyncSnapshot{Status: "ok", LastSuccessAt: &now, InferenceCatalog: &OpenAIInferenceCatalog{Binding: openAIInferenceCatalogBinding(a), Models: []string{"fixture-listed"}}}
			require.True(t, openAIRequestModelNotListed(a, "public-fixture", false, OpenAIEndpointCapabilityResponses), "raw Responses retains the unlisted public name")
			require.Equal(t, target == "fixture-absent", openAIRequestModelNotListed(a, "public-fixture", false, OpenAIEndpointCapabilityChatCompletions), "Chat/Messages bridge checks its actually mapped Responses model")
		})
	}
}

func TestInferenceCatalogProjectionAndDormantIncidents(t *testing.T) {
	now := time.Now()
	a := &Account{ID: 8, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://example.com"}, Extra: map[string]any{"openai_passthrough": true, "openai_responses_mode": "force_responses", UpstreamModelSyncEnabledKey: true}}
	a.Status, a.Schedulable = StatusActive, true
	a.Extra[UpstreamModelSyncSnapshotKey] = UpstreamModelSyncSnapshot{Status: "ok", LastSuccessAt: &now, InferenceCatalog: &OpenAIInferenceCatalog{Binding: openAIInferenceCatalogBinding(a), Models: []string{"fixture-listed"}}}
	metadata := &Account{ID: a.ID, Platform: a.Platform, Type: a.Type, Credentials: map[string]any{}, Extra: map[string]any{"openai_passthrough": true, "openai_responses_mode": "force_responses"}}
	metadata.SetSchedulerInferenceCatalog(a, now)
	require.True(t, openAIRequestModelNotListed(metadata, "fixture-absent", false, OpenAIEndpointCapabilityResponses))
	require.False(t, openAIInferenceModelNotListed(metadata, "fixture-absent", "responses", now.Add(33*time.Minute)))
	key := InferenceHealthKey{AccountID: a.ID, Model: "fixture-absent", Protocol: "responses"}
	claim := InferenceHealthState{InferenceHealthKey: key, FailureStreak: 4, Open: true, Generation: "original"}
	cache := &modelCapabilityHealthCache{inferenceHealthTestCache: inferenceHealthTestCache{states: map[int64][]InferenceHealthState{a.ID: {claim}}}, seen: map[InferenceHealthKey]map[string]bool{}}
	rate := &RateLimitService{firstTokenLatencyStatsCache: cache}
	s := &OpenAIGatewayService{rateLimitService: rate}
	for range 3 {
		s.getOpenAIAccountModelTransientState().recordFailure(a.ID, key.Model, now)
	}
	require.False(t, s.inferenceHealthBlocked(context.Background(), a, OpenAIAccountScheduleRequest{RequestedModel: key.Model, RequiredCapability: OpenAIEndpointCapabilityResponses}))
	require.False(t, s.isOpenAIAccountModelRuntimeBlocked(a, key.Model), "old local cooldown is inapplicable without deleting it")
	require.Equal(t, claim, cache.get(key))
	require.True(t, s.getOpenAIAccountModelTransientState().isBlocked(a.ID, key.Model, now))
	a.Credentials["api_key"] = "rotated"
	metadata.SetSchedulerInferenceCatalog(a, now)
	require.Nil(t, metadata.SchedulerInferenceCatalog, "reprojection cannot retain stale positive trust")
	require.True(t, s.inferenceHealthBlocked(context.Background(), a, OpenAIAccountScheduleRequest{RequestedModel: key.Model, RequiredCapability: OpenAIEndpointCapabilityResponses}), "unknown capability restores existing real protection")
	require.True(t, s.isOpenAIAccountModelRuntimeBlocked(a, key.Model))
	require.Equal(t, claim, cache.get(key))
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
	accountSnapshot := a.Extra[UpstreamModelSyncSnapshotKey].(UpstreamModelSyncSnapshot)
	accountSnapshot.Status = "failed"
	a.Extra[UpstreamModelSyncSnapshotKey] = accountSnapshot
	require.False(t, s.inferenceHealthBlocked(ctx, a, chat), "catalog freshness cannot change the actual bridge model")
	s.observeInferenceHealth(ctx, c, a, alias, "chat_completions", nil, &UpstreamFailoverError{StatusCode: 502, ResponseBody: []byte(`{"error":{"message":"bad gateway"}}`)})
	require.Equal(t, 3, cache.get(rawKey).FailureStreak)
}
