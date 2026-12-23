package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const generatedImageFixture = `{"id":"ig_1","type":"image_generation_call","status":"completed","result":"MOCK_RESULT_ONLY","size":"1536x1024"}`
const retainedText = `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"normal response"}]}`
const mixedImageResponse = `{"id":"resp_test","status":"completed","output":[` + generatedImageFixture + `,` + retainedText + `],"usage":{"input_tokens":50,"input_tokens_details":{"image_tokens":30},"output_tokens":1382,"output_tokens_details":{"image_tokens":1372},"total_tokens":1432},"tool_usage":{"image_gen":{"output_tokens_details":{"image_tokens":1372}},"other":{}}}`
const mixedTerminal = `{"type":"response.completed","response":` + mixedImageResponse + `}`

func TestOpenAIResponsesGroupImagePreservesDeliveredUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stream := strings.Join([]string{
		"event: response.created\ndata: " + `{"type":"response.created","response":{"id":"resp_test"}}`,
		"event: response.output_item.added\ndata: " + `{"type":"response.output_item.added","output_index":0,"item":{"id":"ig_1","type":"image_generation_call"}}`,
		"event: response.image_generation_call.partial_image\ndata: " + `{"partial_image_b64":"MOCK_RESULT_ONLY"}`,
		"event: response.output_item.done\ndata: " + `{"type":"response.output_item.done","output_index":0,"item":` + generatedImageFixture + `}`,
		"event: response.completed\ndata: " + mixedTerminal,
	}, "\n\n") + "\n\n"
	for _, tc := range []struct {
		name, contentType, body string
		stream                  bool
	}{
		{"json", "application/json", mixedImageResponse, false}, {"buffered", "text/event-stream", stream, false}, {"stream", "text/event-stream", stream, true},
	} {
		for _, pass := range []bool{false, true} {
			for _, allowed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/passthrough=%t/allowed=%t", tc.name, pass, allowed), func(t *testing.T) {
					upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{tc.contentType}}, Body: io.NopCloser(strings.NewReader(tc.body))}}
					svc := newOpenAIImageGenerationControlTestService(upstream)
					c, rec := newOpenAIImageGenerationControlTestContext(allowed, "codex_cli_rs/0.179.0")
					account := newOpenAIImageGenerationControlTestAccount()
					account.Extra = map[string]any{"openai_passthrough": pass}
					body := fmt.Sprintf(`{"model":"gpt-6.3-astra","stream":%t,"input":"hello","tools":[{"type":"function","name":"image_gen__imagegen"},{"type":"function","name":"shell"}]}`, tc.stream)
					result, err := svc.Forward(context.Background(), c, account, []byte(body))
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, http.StatusOK, rec.Code)
					if !allowed {
						require.NotContains(t, string(upstream.lastBody), "image_gen")
						require.Contains(t, string(upstream.lastBody), "shell")
					}
					got := rec.Body.String()
					require.Contains(t, got, "normal response")
					require.Equal(t, 30, result.Usage.ImageInputTokens)
					// Permission is enforced on the outbound request. An already produced
					// image must retain its original content and billing for either group.
					require.Contains(t, got, "MOCK_RESULT_ONLY")
					require.Equal(t, 1, result.ImageCount)
					require.Equal(t, 1372, result.Usage.ImageOutputTokens)
					if tc.stream {
						require.Contains(t, got, "response.image_generation_call.partial_image")
						require.Contains(t, got, "response.completed")
					}

				})
			}
		}
	}
}

func TestOpenAIResponsesGroupImageToolPolicy(t *testing.T) {
	for _, body := range []string{`{"type":"response.create","tools":[{"type":"image_generation"}]}`, `{"type":"session.update","session":{"tools":[{"type":"image_generation"}]}}`, `{"type":"response.create","model":"gpt-image-2"}`} {
		_, err := enforceDisabledImageWSRequest([]byte(body), "gpt-5.5")
		require.ErrorContains(t, err, ImageGenerationPermissionMessage())
	}
	for _, body := range []string{
		`{"type":"response.create","tools":[{"type":"namespace","name":"image_gen"},{"type":"function","name":"shell"}],"input":[{"type":"additional_tools","tools":[{"type":"function","name":"image_gen.imagegen"}]}]}`,
		`{"type":"session.update","session":{"tools":[{"type":"function","function":{"name":"image_gen__imagegen"}},{"type":"function","name":"shell"}]}}`,
	} {
		out, err := enforceDisabledImageWSRequest([]byte(body), "gpt-5.5")
		require.NoError(t, err)
		require.NotContains(t, string(out), "image_gen")
		require.Contains(t, string(out), "shell")
	}
}

func TestOpenAIResponsesGroupImageMultiTurnWebSocket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	upstream := newStagedPassthroughConn()
	turns := make(chan *OpenAIForwardResult, 3)
	server, serverErr := startPassthroughLifecycleServerWithHooks(t, ctx, newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream), passthroughLifecycleAccount(), func(c *gin.Context) *OpenAIWSIngressHooks {
		c.Set("api_key", &APIKey{Group: &Group{ID: 79, AllowImageGeneration: false}})
		return &OpenAIWSIngressHooks{AfterTurn: func(_ int, r *OpenAIForwardResult, _ error) { turns <- r }}
	})
	defer server.Close()
	const passive = `{"type":"response.create","model":"gpt-5.1","tools":[{"type":"namespace","name":"image_gen"},{"type":"function","name":"shell"}]}`
	client := dialPassthroughLifecycleClientWithPayload(t, server, passive)
	defer client.CloseNow()
	for n, terminal := range []string{mixedTerminal, `{"type":"response.completed","response":{"id":"resp_second","output":[` + retainedText + `],"usage":{"input_tokens":1,"output_tokens":10}}}`} {
		if n != 0 {
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(passive)))
		}
		sent := string(requirePassthroughUpstreamWrite(t, upstream, 2*time.Second))
		require.NotContains(t, sent, "image_gen")
		require.Equal(t, "shell", gjson.Get(sent, "tools.0.name").String())
		upstream.Send(terminal)
		msg, err := readPassthroughLifecycleFrame(t, client, 2*time.Second)
		require.NoError(t, err)
		require.Contains(t, string(msg), "normal response")
		require.Equal(t, n == 0, strings.Contains(string(msg), "MOCK_RESULT_ONLY"))
		select {
		case result := <-turns:
			require.NotNil(t, result)
			if n == 0 {
				// WS passthrough reports token usage from the terminal frame.
				require.Equal(t, 1382, result.Usage.OutputTokens)
				require.Equal(t, 1372, result.Usage.ImageOutputTokens)
			} else {
				require.Zero(t, result.ImageCount)
				require.Zero(t, result.Usage.ImageOutputTokens)
				require.Equal(t, 10, result.Usage.OutputTokens)
			}
		case <-ctx.Done():
			t.Fatal("turn was not recorded")
		}
	}
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","tools":[{"type":"image_generation"}]}`)))
	select {
	case err := <-serverErr:
		require.ErrorContains(t, err, ImageGenerationPermissionMessage())
	case <-upstream.writes:
		t.Fatal("image request reached the model")
	case <-ctx.Done():
		t.Fatal("expected policy rejection")
	}
}
