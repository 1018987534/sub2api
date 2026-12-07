package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const modelCapability503 = `{"error":{"code":"model_not_found","type":"new_api_error","message":"No available channel for model gpt-5.6-luna in group fixture (distributor)"}}`

func TestInferenceHealthModelCapabilityTransaction(t *testing.T) {
	ctx := context.Background()
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
		"model_mapping": map[string]any{"public-alias": "gpt-5.6-luna", "gpt-5.6-luna": "wrong-double-map", "other": "other"},
	}}
	cache := &modelCapabilityHealthCache{
		inferenceHealthTestCache: inferenceHealthTestCache{states: map[int64][]InferenceHealthState{}},
		seen:                     map[InferenceHealthKey]map[string]bool{},
	}
	limiter := NewRateLimitService(transientCooldownAccountRepo{}, nil, &config.Config{}, nil, nil)
	limiter.firstTokenLatencyStatsCache = cache
	gateway := &OpenAIGatewayService{rateLimitService: limiter}
	const upstreamModel = "gpt-5.6-luna"
	key := InferenceHealthKey{AccountID: account.ID, Model: upstreamModel, Protocol: "responses"}
	send := func(status int, body string, protocol string, ginCtx *gin.Context) {
		t.Helper()
		respBody := []byte(body)
		disable := gateway.handleOpenAIAccountUpstreamError(ctx, account, status, nil, respBody, upstreamModel)
		require.False(t, disable)
		failure := newOpenAIUpstreamFailoverError(status, nil, respBody, extractUpstreamErrorMessage(respBody), false)
		require.Equal(t, status, failure.StatusCode)
		require.True(t, failure.ShouldRetryNextAccount())
		gateway.observeInferenceHealth(ctx, ginCtx, account, "public-alias", protocol, nil, failure)
	}
	for range 3 {
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		send(503, modelCapability503, "responses", ginCtx)
	}
	sharedOpen := cache.get(key).Open
	localCooldown := gateway.isOpenAIAccountModelRuntimeBlocked(account, "public-alias")
	accountBlocked := gateway.isOpenAIAccountRuntimeBlocked(account)
	otherSchedule := !gateway.isOpenAIAccountRequestRuntimeBlocked(account, "other", false) &&
		!gateway.inferenceHealthBlocked(ctx, account, OpenAIAccountScheduleRequest{RequestedModel: "other", RequiredCapability: OpenAIEndpointCapabilityResponses})
	chatBlocked := gateway.inferenceHealthBlocked(ctx, account, OpenAIAccountScheduleRequest{RequestedModel: "public-alias", RequiredCapability: OpenAIEndpointCapabilityChatCompletions})
	fmt.Printf("capability_503 shared_streak=%d shared_open=%t local_cooldown=%t account_blocked=%t other_model_eligible=%t chat_shared_blocked=%t failover=true\n",
		cache.get(key).FailureStreak, sharedOpen, localCooldown, accountBlocked, otherSchedule, chatBlocked)
	require.Zero(t, cache.get(key).FailureStreak)
	require.False(t, sharedOpen)
	require.False(t, localCooldown)
	require.False(t, accountBlocked)
	require.True(t, otherSchedule)
	require.False(t, chatBlocked)

	ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	for range 2 {
		send(502, `{"error":{"message":"bad gateway"}}`, "responses", ginCtx)
	}
	require.Equal(t, 1, cache.get(key).FailureStreak, "one request's internal retries are deduplicated")
	for range 2 {
		ginCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		send(502, `{"error":{"message":"bad gateway"}}`, "responses", ginCtx)
	}
	realFailure := cache.get(key)
	require.True(t, realFailure.Open)
	require.Equal(t, 3, realFailure.FailureStreak)
	ginCtx, _ = gin.CreateTestContext(httptest.NewRecorder())
	send(503, modelCapability503, "responses", ginCtx)
	require.Equal(t, realFailure, cache.get(key), "a capability error is neither a failure nor a recovery success")
	fmt.Println("real_502 shared_streak=3 shared_open=true duplicate_counted_once=true capability_kept_real_state=true")
}

type modelCapabilityHealthCache struct {
	inferenceHealthTestCache
	seen map[InferenceHealthKey]map[string]bool
}

func (c *modelCapabilityHealthCache) get(key InferenceHealthKey) InferenceHealthState {
	for _, state := range c.states[key.AccountID] {
		if state.InferenceHealthKey == key {
			return state
		}
	}
	return InferenceHealthState{}
}

func (c *modelCapabilityHealthCache) RecordInferenceFailure(_ context.Context, key InferenceHealthKey, id string, status int, _ time.Duration) (InferenceHealthState, error) {
	if c.seen[key] == nil {
		c.seen[key] = map[string]bool{}
	}
	state := c.get(key)
	if c.seen[key][id] {
		return state, nil
	}
	c.seen[key][id] = true
	state.InferenceHealthKey = key
	state.StatusCode = status
	state.FailureStreak++
	state.Open = state.FailureStreak >= 3
	for i := range c.states[key.AccountID] {
		if c.states[key.AccountID][i].InferenceHealthKey == key {
			c.states[key.AccountID][i] = state
			return state, nil
		}
	}
	c.states[key.AccountID] = append(c.states[key.AccountID], state)
	return state, nil
}

func TestInferenceHealthModelCapabilityVariants(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       bool
	}{
		{"structured_missing", modelCapability503, 503, false},
		{"mixed_case", `{"ERROR":{"Code":" MODEL_NOT_SUPPORTED ","Param":"MODEL"}}`, 503, false},
		{"response_failed_type", `{"type":"response.failed","response":{"error":{"type":"UNSUPPORTED_MODEL"}}}`, 502, false},
		{"quoted_envelope", `{"error":{"code":"upstream_error","message":"{\"error\":{\"code\":\"model_not_found\"}}"}}`, 503, false},
		{"explicit_message", `{"error":{"message":"The model 'demo-123' does not exist or you do not have access to it."}}`, 503, false},
		{"unknown_provider", `{"detail":"Unknown provider for model demo-123"}`, 503, false},
		{"unconfigured_channel", `{"error":{"message":"No channel is configured for model demo-123"}}`, 503, false},
		{"explicit_but_temporary", `{"error":{"code":"model_not_found","message":"No available channel for model demo-123; all providers are temporarily overloaded"}}`, 503, true},
		{"unavailable_channel", `{"error":{"code":"no_available_channel","message":"No available channel for model demo-123 in group fixture"}}`, 503, true},
		{"disabled_channel_capacity", `{"error":{"code":"model_not_available","message":"No available channel for model demo-123: all channels are busy"}}`, 503, true},
		{"overloaded", `{"error":{"code":"server_is_overloaded","message":"Upstream overloaded, please retry later"}}`, 503, true},
		{"service_unavailable", `{"error":{"message":"Service unavailable"}}`, 503, true},
		{"bad_gateway", `{"error":{"message":"Bad gateway"}}`, 502, true},
		{"cloudflare", `{"error":{"code":"model_not_found"}}`, 524, true},
		{"non_model_parameter", `{"error":{"code":"model_not_found","param":"metadata","message":"Model not found"}}`, 503, true},
		{"echoed_input", `{"error":{"message":"upstream failed","input":{"error":{"code":"model_not_found"}}}}`, 503, true},
		{"non_assertive_message", `{"error":{"message":"Unexpected backend failure handling a model not found exception"}}`, 503, true},
		{"invalid_envelope", `{"error":{"code":"model_not_found"}} trailing unrelated text`, 503, true},
		{"ordinary_bad_request", `{"error":{"message":"Invalid input"}}`, http.StatusBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := &UpstreamFailoverError{StatusCode: tc.status, ResponseBody: []byte(tc.body)}
			_, _, got := classifyOpenAIInferenceHealthFailure(fmt.Errorf("relay: %w", err))
			require.Equal(t, tc.want, got)
			if tc.status >= 500 {
				require.Equal(t, tc.want, shouldCooldownOpenAITransientUpstreamError(tc.status, []byte(tc.body)))
				_, _, poolBreaker := classifyOpenAIAPIKeyHealthFailure(err)
				require.Equal(t, tc.want, poolBreaker)
			}
		})
	}
}
