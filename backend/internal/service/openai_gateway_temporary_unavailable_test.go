//go:build unit

package service

import (
	"errors"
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

const temporaryUnavailableFailedSSE = "event: response.failed\n" +
	`data: {"type":"response.failed","response":{"id":"resp_unavailable","status":"failed","error":{"type":"invalid_request_error","code":null,"message":"The service is temporarily unavailable. Please retry later."}}}` + "\n\n"

func TestOpenAITemporaryUnavailableClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"top_level_error", `{"error":{"type":"invalid_request_error","message":"The service is temporarily unavailable. Please retry later."}}`, true},
		{"response_failed", `{"type":"response.failed","response":{"error":{"type":"invalid_request_error","message":"The service is temporarily unavailable. Please retry later."}}}`, true},
		{"echo_is_not_error", `{"error":{"type":"invalid_request_error","message":"Missing required parameter: instructions"},"echo":"The service is temporarily unavailable. Please retry later."}`, false},
		{"required_parameter", `{"error":{"type":"invalid_request_error","message":"Missing required parameter: instructions"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isOpenAITransientProcessingError(http.StatusBadRequest, "", []byte(tc.body)))
		})
	}
}

func TestOpenAITemporaryUnavailableStreamRetryBoundary(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		name := "native"
		if passthrough {
			name = "passthrough"
		}
		for _, output := range []bool{false, true} {
			phase := "before_output"
			if output {
				phase = "after_output"
			}
			t.Run(name+"/"+phase, func(t *testing.T) {
				gin.SetMode(gin.TestMode)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}}
				stream := "event: response.created\n" + `data: {"type":"response.created","response":{"id":"resp_unavailable"}}` + "\n\n"
				if output {
					stream += `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
				}
				stream += temporaryUnavailableFailedSSE
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}
				account := &Account{ID: 1, Name: "unavailable", Platform: PlatformOpenAI}
				var err error
				if passthrough {
					_, err = svc.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				} else {
					_, err = svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-6.1-sol", "gpt-6.1-sol")
				}
				require.Error(t, err)
				var failover *UpstreamFailoverError
				require.Equal(t, !output, errors.As(err, &failover))
				if !output {
					require.Empty(t, rec.Body.String())
					require.False(t, c.Writer.Written())
				} else {
					require.Contains(t, rec.Body.String(), "partial")
					require.Contains(t, rec.Body.String(), "response.failed")
				}
			})
		}
	}
}
