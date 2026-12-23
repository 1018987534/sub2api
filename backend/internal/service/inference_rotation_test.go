//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const rotationToolError = `{"error":{"type":"invalid_request_error","code":"tool_call_duplicate_result","message":"tool history conflict"}}`

func TestPreoutputRotationBoundaries(t *testing.T) {
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	ctx := WithAccountRotation(c.Request.Context())
	c.Request = c.Request.WithContext(ctx)
	account := newOpenAIUpstreamErrorTestAccount()
	for _, status := range []int{401, 402, 405, 408, 421, 425, 429, 500, 501, 502, 503, 504, 507, 524, 529, 599} {
		require.True(t, shouldRotatePassthrough(ctx, account, status, nil), "status=%d", status)
	}
	for _, body := range []string{rotationToolError, `{"error":{"code":"invalid_encrypted_content"}}`, `{"error":{"code":"unsupported_value"}}`, `{"error":{"code":"no_input_after_filter"}}`, `{"error":{"code":"codex_unsupported_capability"}}`, `{"error":{"type":"validation_error"}}`} {
		rejection := inferenceRejectionFailover(ctx, c, account, 400, nil, []byte(body), true)
		require.True(t, rejection.IsInferenceRejection(), body)
		require.True(t, rejection.ShouldRetryNextAccount())
		require.False(t, rejection.ShouldReportAccountScheduleFailure())
		require.False(t, rejection.RetryableOnSameAccount)
		require.True(t, openAIWSStreamEventShouldFailover(ctx, []byte(body)))
	}
	for _, body := range []string{`{"error":{"code":"cyber_policy"}}`, `{"error":{"code":"invalid_prompt"}}`, `{"error":{"code":"content_filter"}}`, `{"error":{"code":"context_length_exceeded"}}`, `{"error":{"code":"previous_response_not_found"}}`, `{"error":{"code":"invalid_function_parameters"},"echo":` + rotationToolError + `}`} {
		require.Nil(t, inferenceRejectionFailover(ctx, c, account, 400, nil, []byte(body), true), body)
		require.False(t, isInferenceStreamRejection([]byte(body)))
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for _, bound := range []context.Context{context.Background(), WithGeminiCachedContentBound(ctx), canceled} {
		require.Nil(t, inferenceRejectionFailover(bound, c, account, 404, nil, []byte(rotationToolError), false))
		require.Nil(t, inferenceAccountUnavailable(bound, errors.New("unavailable")))
	}
	stop := &UpstreamFailoverError{NextAccountAction: NextAccountStop}
	require.Same(t, stop, inferenceAccountUnavailable(ctx, stop))
	require.Nil(t, inferenceAccountUnavailable(ctx, context.Canceled))
	MarkResponseCommitted(c)
	require.Nil(t, inferenceRejectionFailover(ctx, c, account, 400, nil, []byte(rotationToolError), false))
}

func TestPreoutputRotationJSONAndRawStream(t *testing.T) {
	for _, path := range []string{"native", "passthrough", "chat", "chat_stream", "chat_converted", "chat_converted_stream"} {
		t.Run(path, func(t *testing.T) {
			service := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx := WithAccountRotation(context.Background())
			c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
			account := rawChatCompletionsTestAccount()
			resp := newOpenAIUpstreamErrorResponse(http.StatusOK, rotationToolError)
			if strings.HasSuffix(path, "_stream") {
				resp.Header.Set("Content-Type", "text/event-stream")
				resp.Body = io.NopCloser(strings.NewReader("data: " + rotationToolError + "\n\ndata: [DONE]\n\n"))
			}
			var err error
			switch path {
			case "native":
				_, err = service.handleNonStreamingResponse(ctx, resp, c, account, "m", "m")
			case "passthrough":
				_, err = service.handleNonStreamingResponsePassthrough(ctx, resp, c, account, "m", "m")
			case "chat":
				_, err = service.bufferRawChatCompletions(c, resp, account, "m", "m", "m", nil, nil, time.Now())
			case "chat_stream":
				_, err = service.streamRawChatCompletions(c, resp, account, "m", "m", "m", nil, nil, time.Now(), 20)
			case "chat_converted":
				_, _, err = service.readCCUpstreamJSONResponse(c, resp, account, "m", writeAnthropicError)
			case "chat_converted_stream":
				err = service.scanCCStream(c, resp, account, "m", "test", "", time.Now(), nil).Err
			}
			var failure *UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.True(t, failure.IsInferenceRejection())
			require.False(t, c.Writer.Written())
			require.Nil(t, service.preoutputJSONFailure(c, account, resp, []byte(`{"status":"completed","output":[`+rotationToolError+`]}`), false))
		})
	}
}

func TestPreoutputRotationTypedRejections(t *testing.T) {
	c, _ := newOpenAIUpstreamErrorTestContext(t)
	ctx := WithAccountRotation(c.Request.Context())
	c.Request = c.Request.WithContext(ctx)
	account := newOpenAIUpstreamErrorTestAccount()
	account.Platform = PlatformGrok
	require.Nil(t, inferenceRejectionFailover(ctx, c, account, 400, nil, []byte(`{"error":{"code":"free_usage_exhausted","message":"Free usage exhausted"}}`), false))
	account.Platform = PlatformGemini
	require.Nil(t, inferenceRejectionFailover(ctx, c, account, 400, nil, []byte(`{"error":{"message":"Invalid project resource name"}}`), false))
	reject := &GeminiCachedContentUpstreamError{StatusCode: 404, Body: []byte(`{"error":{"message":"Model not found"}}`)}
	require.True(t, reject.CreationFailover(ctx).IsInferenceRejection())
	require.Nil(t, reject.CreationFailover(WithGeminiCachedContentBound(ctx)))
	reject.Body = []byte(`{"error":{"message":"Cached content not found"}}`)
	require.Nil(t, reject.CreationFailover(ctx))
	require.Nil(t, tokenCountResponseFailure(ctx, c, account, &http.Response{}, []byte(`{"input_tokens":0}`)))
	for _, body := range []string{`{}`, `{"input_tokens":-1}`, `{"input_tokens":1.7}`, `{"input_tokens":"3"}`, `{"error":{"type":"rate_limit_error"}}`, rotationToolError} {
		failure := tokenCountResponseFailure(ctx, c, account, &http.Response{}, []byte(body))
		require.True(t, failure.ShouldRetryNextAccount(), body)
	}
	require.False(t, tokenCountResponseFailure(ctx, c, account, &http.Response{}, []byte(`{"error":{"code":"cyber_policy"}}`)).ShouldRetryNextAccount())
	require.False(t, c.Writer.Written())
}

func TestPreoutputRotationLiveCreate(t *testing.T) {
	ctx := WithAccountRotation(context.Background())
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "test-token", "chatgpt_account_id": "test-account"}}
	for _, tc := range []struct {
		status int
		body   string
		retry  bool
	}{{400, rotationToolError, true}, {200, "v=0", false}, {200, "", false}, {400, `{"error":{"code":"cyber_policy"}}`, false}} {
		up := &anthropicHTTPUpstreamRecorder{resp: newOpenAIUpstreamErrorResponse(tc.status, tc.body)}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: up}
		_, err := svc.createUpstreamLiveCall(ctx, account, &LiveCallRequest{SDP: "v=offer", Session: []byte(`{"model":"gpt-live"}`)}, "test")
		var failure *UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, tc.retry, svc.shouldFailoverLiveCreateError(account, err), tc.body)
	}
}

func TestPreoutputRotationVoice(t *testing.T) {
	account := &Account{ID: 5, Platform: PlatformGrok, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-fixture"}}
	for _, body := range []io.Reader{strings.NewReader(""), io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF))} {
		c, _ := newOpenAIUpstreamErrorTestContext(t)
		ctx := WithAccountRotation(c.Request.Context())
		c.Request = c.Request.WithContext(ctx)
		up := &anthropicHTTPUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(body)}}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: up}
		_, err := svc.ForwardGrokVoice(ctx, c, account, "tts", []byte(`{"text":"hi"}`), "application/json")
		var failure *UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.True(t, failure.ShouldRetryNextAccount())
		require.Equal(t, 502, failure.StatusCode)
		require.False(t, c.Writer.Written())
	}
}

func TestPreoutputRotationAccountConfiguration(t *testing.T) {
	account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "://invalid-url"}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	for _, managed := range []bool{false, true} {
		c, _ := newOpenAIUpstreamErrorTestContext(t)
		ctx := c.Request.Context()
		if managed {
			ctx = WithAccountRotation(ctx)
			c.Request = c.Request.WithContext(ctx)
		}
		_, native := svc.buildUpstreamRequest(ctx, c, account, []byte("{}"), "test", false, "", false)
		_, pass := svc.buildUpstreamRequestOpenAIPassthrough(ctx, c, account, []byte("{}"), "test")
		for _, err := range []error{native, pass} {
			require.Error(t, err)
			var failure *UpstreamFailoverError
			require.Equal(t, managed, errors.As(err, &failure))
			if managed {
				require.True(t, failure.IsCredentialFailure())
				require.True(t, failure.ShouldRetryNextAccount())
			}
		}
		require.False(t, c.Writer.Written())
	}
}
