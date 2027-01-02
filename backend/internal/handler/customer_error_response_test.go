//go:build unit

package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"testing"
)

func TestCustomerStreamingErrorDoesNotExposeSource(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
		h := &OpenAIGatewayHandler{}
		h.handleStreamingAwareErrorWithCode(c, 502, "upstream_error", "upstream_unavailable", "MDKJ upstream https://mdkj.lol failed", stream, false)
		for _, term := range []string{"upstream", "MDKJ", "mdkj.lol"} {
			require.NotContains(t, w.Body.String(), term)
		}
		require.Contains(t, w.Body.String(), "service could not complete")
		if stream {
			require.Contains(t, w.Body.String(), "response.failed")
		} else {
			require.Equal(t, 502, w.Code)
		}
	}
}

func TestCustomerAnthropicStreamingErrorDoesNotExposeSource(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, stream := range []bool{false, true} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
		h := &OpenAIGatewayHandler{}
		h.anthropicStreamingAwareErrorWithCode(c, 502, "upstream_error", "upstream_unavailable", "MDKJ upstream https://mdkj.lol failed", stream)
		for _, term := range []string{"upstream", "MDKJ", "mdkj.lol"} {
			require.NotContains(t, w.Body.String(), term)
		}
		require.Contains(t, w.Body.String(), "api_error")
		require.Contains(t, w.Body.String(), "service_error")
		require.Contains(t, w.Body.String(), "service could not complete")
		if stream {
			require.Contains(t, w.Body.String(), "event: error")
		} else {
			require.Equal(t, 502, w.Code)
		}
	}
}
