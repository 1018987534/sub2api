//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIModelFallbackRetryGuardsAndSingleAttempt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		model   string
		path    string
		extra   string
		status  int
		message string
		cancel  bool
		written bool
		want    bool
	}{
		{name: "missing GPT", model: "gpt-6-luna", status: 404, want: true},
		{name: "arbitrary GPT", model: "gpt-future", status: 400, want: true},
		{name: "non GPT", model: "claude-opus-5-6", status: 404},
		{name: "image model", model: "gpt-image-2", status: 404},
		{name: "continuation", model: "gpt-6-luna", status: 404, extra: ",\"previous_response_id\":\"resp_prior\""},
		{name: "image tool", model: "gpt-6-luna", status: 404, extra: ",\"tools\":[{\"type\":\"image_generation\"}]"},
		{name: "compact", model: "gpt-6-luna", path: "/v1/responses/compact", status: 404},
		{name: "not an availability error", model: "gpt-6-luna", status: 400, message: "Missing input parameter"},
		{name: "capacity", model: "gpt-6-luna", status: 429},
		{name: "server error", model: "gpt-6-luna", status: 500},
		{name: "cancelled", model: "gpt-6-luna", status: 404, cancel: true},
		{name: "already output", model: "gpt-6-luna", status: 404, written: true},
		{name: "invalid target effort", model: "gpt-6-luna", status: 404, extra: ",\"reasoning\":{\"effort\":\"none\"}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := newOpenAIModelFallbackTestService(t, map[string]any{"gpt-6.1-sol": "gpt-6.1-sol"})
			a := &svc.accountRepo.(*countingModelAvailabilityRepo).accounts[0]
			path := tc.path
			if path == "" {
				path = "/v1/responses"
			}
			body := []byte("{\"model\":\"" + tc.model + "\",\"input\":\"hello\"" + tc.extra + "}")
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
			ctx, cancel := context.WithCancel(c.Request.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			if tc.written {
				_, err := c.Writer.Write([]byte("output"))
				require.NoError(t, err)
			}
			message := tc.message
			if message == "" {
				message = "Model " + tc.model + " is not available for this group"
			}
			retryBody, model, retry := svc.prepareOpenAIConfiguredFallbackRetry(ctx, c, a, body, tc.status, message, nil, false)
			require.Equal(t, tc.want, retry)
			if !tc.want {
				require.Equal(t, body, retryBody)
				return
			}
			require.Equal(t, "gpt-6.1-sol", model)
			require.Equal(t, "hello", gjson.GetBytes(retryBody, "input").String())
			require.Equal(t, "gpt-6.1-sol", gjson.GetBytes(retryBody, "model").String())
			_, _, retry = svc.prepareOpenAIConfiguredFallbackRetry(ctx, c, a, body, tc.status, message, nil, false)
			require.False(t, retry, "the same request cannot retry the configured fallback twice")
		})
	}
}
