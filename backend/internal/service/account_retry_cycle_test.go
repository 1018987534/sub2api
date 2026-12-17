package service

import (
	"context"
	"errors"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAccountRetryCycleSequences(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ids      []int64
		expected []int64
	}{
		{"single", []int64{1}, []int64{1, 1, 1, 1, 1, 1}},
		{"two", []int64{1, 2}, []int64{1, 2, 1, 2, 1, 2}},
		{"three", []int64{1, 2, 3}, []int64{1, 2, 3, 1, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cycle := NewAccountRetryCycle(nil, nil)
			var sequence []int64
			for searches := 0; len(sequence) < len(tc.expected) && searches < 50; searches++ {
				var id int64
				for _, n := range tc.ids {
					if _, bad := cycle.Excluded[n]; !bad {
						id = n
						break
					}
				}
				if id == 0 {
					require.True(t, cycle.RetrySelection(context.Background(), nil, ErrNoAvailableAccounts))
					continue
				}
				sequence = append(sequence, id)
				cycle.RecordFailure(id)
			}
			require.Equal(t, tc.expected, sequence)
		})
	}
}
func TestAccountRetryCyclePreservesHardConstraints(t *testing.T) {
	ctx := context.Background()
	c := NewAccountRetryCycle(nil, nil)
	c.RecordFailure(1)
	c.RecordFailure(2)
	c.RejectAccount(2)
	c.RejectAccount(7)
	require.False(t, c.RetrySelection(ctx, nil, errors.New("database offline")))
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.False(t, c.RetrySelection(canceled, nil, ErrNoAvailableAccounts))
	require.False(t, c.RetrySelection(ctx, &AccountSelectionResult{Account: &Account{ID: 3}}, nil))
	require.True(t, c.RetrySelection(ctx, nil, ErrNoAvailableAccounts))
	require.NotContains(t, c.Excluded, int64(1))
	require.Contains(t, c.Excluded, int64(2))
	require.Contains(t, c.Excluded, int64(7))
	require.False(t, c.RetrySelection(ctx, nil, ErrNoAvailableAccounts), "unavailable pool cannot spin")
}

func TestAccountRetryCycleNeverRecyclesCredentialOrCompatibilityVeto(t *testing.T) {
	for _, stage := range []GatewayFailureStage{GatewayFailureStageAccountAuth, GatewayFailureStageRequestCompatibility} {
		c := NewAccountRetryCycle(nil, nil)
		c.RecordFailure(1, &UpstreamFailoverError{Stage: stage})
		require.False(t, c.RetrySelection(context.Background(), nil, ErrNoAvailableAccounts))
		require.Contains(t, c.Excluded, int64(1))
	}
}

func TestAccountRetryCycleCountTokensDefersResponseUntilSelectionFinishes(t *testing.T) {
	for _, pass := range []bool{false, true} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx := WithAccountRotation(context.Background())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil).WithContext(ctx)
		up := &anthropicHTTPUpstreamRecorder{resp: &http.Response{StatusCode: 502, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{\"error\":{\"message\":\"busy\"}}"))}}
		cfg := &config.Config{}
		svc := &GatewayService{cfg: cfg, httpUpstream: up, rateLimitService: &RateLimitService{}, responseHeaderFilter: compileResponseHeaderFilter(cfg)}
		a := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://api.anthropic.com"}, Extra: map[string]any{"anthropic_passthrough": pass}}
		parsed := &ParsedRequest{Model: "claude-3-5-sonnet-latest", Body: NewRequestBodyRef([]byte("{\"model\":\"claude-3-5-sonnet-latest\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}"))}
		err := svc.ForwardCountTokens(ctx, c, a, parsed)
		var failure *UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, 502, failure.StatusCode)
		require.False(t, c.Writer.Written())
		require.Zero(t, rec.Body.Len())
	}
}
