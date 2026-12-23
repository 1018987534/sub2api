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

const withheldImage = `{"id":"ig_1","type":"image_generation_call","status":"completed","result":"MOCK_RESULT_ONLY","size":"1536x1024"}`
const retainedText = `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"normal response"}]}`
const mixedImageResponse = `{"id":"resp_test","status":"completed","output":[` + withheldImage + `,` + retainedText + `],"usage":{"input_tokens":50,"input_tokens_details":{"image_tokens":30},"output_tokens":1382,"output_tokens_details":{"image_tokens":1372},"total_tokens":1432},"tool_usage":{"image_gen":{"output_tokens_details":{"image_tokens":1372}},"other":{}}}`
const mixedTerminal = `{"type":"response.completed","response":` + mixedImageResponse + `}`

func TestFilterOpenAIResponsesImageOutput(t *testing.T) {
	for _, data := range []string{
		`{"type":"response.image_generation_call.partial_image","partial_image_b64":"MOCK_RESULT_ONLY"}`,
		`{"type":"response.output_item.added","item":` + withheldImage + `}`,
		`{"type":"response.output_item.done","item":` + withheldImage + `}`,
		`{"type":"image_generation.completed","b64_json":"MOCK_RESULT_ONLY"}`,
	} {
		out, changed, drop := filterOpenAIImageGenerationOutput([]byte(data), "")
		require.True(t, changed)
		require.True(t, drop)
		require.Empty(t, out)
	}
	for _, data := range []string{
		`{"type":"response.completed","response":{"output":[],"usage":{"input_tokens":5,"output_tokens":100,"output_tokens_details":{"image_tokens":90},"total_tokens":105}}}`,
		`{"type":"response.done","response":{"usage":{"input_tokens":5,"output_tokens":100,"output_tokens_details":{"image_tokens":90},"total_tokens":105},"tool_usage":{"image_gen":{"output_tokens_details":{"image_tokens":90}}}}}`,
		`{"type":"response.completed","response":{"output":[` + withheldImage + `],"usage":{"input_tokens":5,"output_tokens":100,"output_tokens_details":{"image_tokens":90},"total_tokens":105},"tool_usage":{"image_gen":{"output_tokens_details":{"image_tokens":90}}}}}`,
	} {
		out, changed, drop := filterOpenAIImageGenerationOutput([]byte(data), "")
		require.True(t, changed)
		require.False(t, drop)
		require.NotContains(t, string(out), "MOCK_RESULT_ONLY")
		require.Equal(t, int64(15), gjson.GetBytes(out, "response.usage.total_tokens").Int())
		usage, ok := extractOpenAIUsageFromJSONBytes(out)
		require.True(t, ok)
		require.Zero(t, usage.ImageOutputTokens)
		require.Equal(t, 10, usage.OutputTokens)
	}
	text := []byte(`{"output":[{"type":"message","content":[{"type":"input_image","image_url":"keep-me"},{"type":"output_text","text":"image_generation_call"}]}]}`)
	out, changed, drop := filterOpenAIImageGenerationOutput(text, "")
	require.False(t, changed || drop)
	require.Equal(t, text, out)
}

func TestOpenAIResponsesGroupImageDelivery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stream := strings.Join([]string{
		"event: response.created\ndata: " + `{"type":"response.created","response":{"id":"resp_test"}}`,
		"event: response.output_item.added\ndata: " + `{"type":"response.output_item.added","output_index":0,"item":{"id":"ig_1","type":"image_generation_call"}}`,
		"event: response.image_generation_call.partial_image\ndata: " + `{"partial_image_b64":"MOCK_RESULT_ONLY"}`,
		"event: response.output_item.done\ndata: " + `{"type":"response.output_item.done","output_index":0,"item":` + withheldImage + `}`,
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
					body := fmt.Sprintf(`{"model":"gpt-6.3-astra","stream":%t,"input":"hello"}`, tc.stream)
					result, err := svc.Forward(context.Background(), c, account, []byte(body))
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, http.StatusOK, rec.Code)
					got := rec.Body.String()
					require.Contains(t, got, "normal response")
					require.Equal(t, 30, result.Usage.ImageInputTokens)
					if allowed {
						require.Contains(t, got, "MOCK_RESULT_ONLY")
						require.Nil(t, result.withheldImages)
						require.Equal(t, 1, result.ImageCount)
						require.Equal(t, 1372, result.Usage.ImageOutputTokens)
						return
					}
					require.NotContains(t, got, "MOCK_RESULT_ONLY")
					require.NotContains(t, got, "image_gen")
					require.NotContains(t, got, "event: response.output_item.")
					require.Contains(t, got, "other")
					if tc.stream {
						require.Contains(t, got, "response.completed")
					}
					require.NotNil(t, result.withheldImages)
					require.Equal(t, 1, result.withheldImages.count)
					require.Equal(t, []string{"1536x1024"}, result.withheldImages.sizes)
					require.Equal(t, 1372, result.withheldImages.usage.ImageOutputTokens)
					require.Zero(t, result.ImageCount)
					require.Zero(t, result.Usage.ImageOutputTokens)
					require.Equal(t, 10, result.Usage.OutputTokens)
				})
			}
		}
	}
}

func TestOpenAIResponsesGroupImageMultiline(t *testing.T) {
	c, _ := newOpenAIImageGenerationControlTestContext(false, "test")
	data := "event: response.output_item.done\ndata: {\n" + `data: "type":"response.output_item.done","item":` + withheldImage + "}\n\ndata: " + mixedTerminal + "\n\ndata: [DONE]\n\n"
	got := string(filterOpenAIResponsesBody(c, nil, []byte(data), true))
	require.NotContains(t, got, "MOCK_RESULT_ONLY")
	require.Contains(t, got, "normal response")
	require.Contains(t, got, "[DONE]")
}

func TestOpenAIResponsesWebSocketPassthroughFiltersDisabledImage(t *testing.T) {
	upstream := newStagedPassthroughConn()
	upstream.Send(`{"type":"response.output_item.added","item":` + withheldImage + `}`)
	upstream.frames <- stagedPassthroughFrame{messageType: coderws.MessageBinary, payload: []byte(`{"type":"response.output_item.done","item":` + withheldImage + `}`)}
	upstream.Send(mixedTerminal)
	conn := &openAIWSPassthroughFirstOutputFrameConn{inner: upstream, filterDisabledImageOutput: true}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	typ, payload, err := conn.ReadFrame(ctx)
	require.NoError(t, err)
	require.Equal(t, coderws.MessageText, typ)
	require.NotContains(t, string(payload), "MOCK_RESULT_ONLY")
	require.Contains(t, string(payload), "normal response")
	require.Equal(t, int64(10), gjson.GetBytes(payload, "response.usage.output_tokens").Int())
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

func TestOpenAIResponsesGroupImageToolBreakdownPreservesText(t *testing.T) {
	var tracker groupImageTracker
	payload := []byte(`{"type":"response.completed","response":{"output":[` + withheldImage + `],"usage":{"input_tokens":5,"output_tokens":10,"total_tokens":15},"tool_usage":{"image_gen":{"output_tokens_details":{"image_tokens":1372}}}}}`)
	out, changed, drop := tracker.filter(payload, "")
	require.True(t, changed)
	require.False(t, drop)
	require.Contains(t, string(out), ImageGenerationPermissionMessage())
	require.NotContains(t, string(out), "MOCK_RESULT_ONLY")
	require.Equal(t, int64(15), gjson.GetBytes(out, "response.usage.total_tokens").Int())
	u, ok := extractOpenAIUsageFromJSONBytes(out)
	require.True(t, ok)
	require.Equal(t, 10, u.OutputTokens)
	require.Zero(t, u.ImageOutputTokens)
	blocked := tracker.take()
	require.NotNil(t, blocked)
	require.Nil(t, tracker.take())
	require.Equal(t, 1372, blocked.usage.ImageOutputTokens)
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	rate, price := 0.1, 0.5
	group := &Group{ID: 79, Platform: PlatformOpenAI, RateMultiplier: 1, ImagePrice2K: &price}
	key := &APIKey{ID: 1, GroupID: &group.ID, Group: group}
	acct := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &rate, Extra: map[string]any{"quota_limit": 20.0}}
	result := &OpenAIForwardResult{Model: "gpt-5.4", RequestID: "test-image-group", Usage: u, withheldImages: blocked}
	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result, APIKey: key, Account: acct, User: &User{ID: 10}})
	require.NoError(t, err)
	want, err := svc.billingService.CalculateCost(result.Model, u.billingUsageTokens(), 1)
	require.NoError(t, err)
	log := usageRepo.lastLog
	require.NotNil(t, log)
	require.Zero(t, log.ImageCount)
	require.Zero(t, log.ImageOutputTokens)
	require.Equal(t, 10, log.OutputTokens)
	require.NotNil(t, log.AccountStatsCost)
	require.InDelta(t, price, *log.AccountStatsCost, 1e-10)
	require.InDelta(t, price*rate, billingRepo.lastCmd.AccountQuotaCost, 1e-10)
	require.InDelta(t, want.ActualCost, billingRepo.lastCmd.BalanceCost, 1e-10)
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
		require.Contains(t, sent, "shell")
		if n == 0 {
			upstream.Send(`{"type":"response.output_item.done","item":` + withheldImage + `}`)
		}
		upstream.Send(terminal)
		msg, err := readPassthroughLifecycleFrame(t, client, 2*time.Second)
		require.NoError(t, err)
		require.Contains(t, string(msg), "normal response")
		require.NotContains(t, string(msg), "MOCK_RESULT_ONLY")
		select {
		case result := <-turns:
			require.NotNil(t, result)
			require.Zero(t, result.ImageCount)
			require.Zero(t, result.Usage.ImageOutputTokens)
			require.Equal(t, 10, result.Usage.OutputTokens)
			if n == 0 {
				require.NotNil(t, result.withheldImages)
				require.Equal(t, 1, result.withheldImages.count)
			} else {
				require.Nil(t, result.withheldImages)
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

func TestOpenAIResponsesGroupImageOnlyStream(t *testing.T) {
	for _, final := range []string{`{"type":"response.completed","response":{"output":[]}}`, `{"type":"response.done","response":{"output":[{"type":"reasoning"}]}}`, `{"type":"response.completed","response":{"id":"resp_empty"}}`} {
		var tracker groupImageTracker
		_, _, drop := tracker.filter([]byte(`{"type":"response.output_item.done","item":`+withheldImage+`}`), "")
		require.True(t, drop)
		got, changed, drop := tracker.filter([]byte(final), "")
		require.True(t, changed)
		require.False(t, drop)
		require.Contains(t, string(got), ImageGenerationPermissionMessage())
		require.False(t, openAIResponsesCompletedEventIsEmpty(got, nil))
	}
	var tracker groupImageTracker
	mixed, _, drop := tracker.filter([]byte(`{"type":"response.output_item.done","item":{"type":"message","content":[{"type":"output_image","image_url":"MOCK_RESULT_ONLY"},{"type":"output_text","text":"normal response"}]}}`), "")
	require.False(t, drop)
	require.NotContains(t, string(mixed), "MOCK_RESULT_ONLY")
	require.Contains(t, string(mixed), "normal response")
	_, _, drop = tracker.filter([]byte(`{"type":"response.content_part.done","part":{"type":"output_image","image_url":"MOCK_RESULT_ONLY"}}`), "")
	require.True(t, drop)
}
