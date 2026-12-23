package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const geminiPreoutputPreludeLimit = 1 << 20

type geminiReplayResponseBody struct {
	io.Reader
	io.Closer
}

type geminiPreoutputReaderFunc func([]byte) (int, error)

func (f geminiPreoutputReaderFunc) Read(p []byte) (int, error) { return f(p) }

// prepareGeminiUpstreamResponse checks 2xx bodies before a renderer commits
// output. Recoverable errors enter the existing HTTP error-policy path. Healthy
// bytes, including read-ahead and signatures, are replayed unchanged. Once a
// semantic result starts, the renderer owns the stream and replay is forbidden.
func prepareGeminiUpstreamResponse(ctx context.Context, resp *http.Response, stream bool, cfg *config.Config) (*http.Response, error) {
	if resp == nil || resp.Body == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	body := resp.Body
	if err := ctx.Err(); err != nil {
		_ = body.Close()
		return nil, err
	}
	stopCancellation := context.AfterFunc(ctx, func() { _ = body.Close() })
	defer stopCancellation()
	var prefix bytes.Buffer
	var mu sync.Mutex
	var timer *time.Timer
	done, timedOut := false, false
	interval := time.Duration(0)
	if cfg != nil && cfg.Gateway.StreamDataIntervalTimeout > 0 {
		interval = time.Duration(cfg.Gateway.StreamDataIntervalTimeout) * time.Second
		timer = time.AfterFunc(interval, func() {
			mu.Lock()
			if done {
				mu.Unlock()
				return
			}
			timedOut = true
			mu.Unlock()
			_ = body.Close()
		})
	}
	stop := func() bool {
		mu.Lock()
		defer mu.Unlock()
		done = true
		if timer != nil {
			timer.Stop()
		}
		return timedOut
	}
	defer stop()
	reader := geminiPreoutputReaderFunc(func(p []byte) (int, error) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n, err := body.Read(p)
		if n > 0 {
			_, _ = prefix.Write(p[:n])
			mu.Lock()
			if timer != nil && !done && !timedOut {
				timer.Reset(interval)
			}
			mu.Unlock()
		}
		return n, err
	})
	readFailure := func(err error) (*http.Response, error) {
		_ = body.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if stop() {
			return nil, errors.New("Gemini upstream read timeout before output")
		}
		return nil, err
	}
	replay := func() (*http.Response, error) {
		if stop() {
			return readFailure(errors.New("Gemini upstream read timeout before output"))
		}
		resp.Body = &geminiReplayResponseBody{Reader: io.MultiReader(bytes.NewReader(prefix.Bytes()), body), Closer: body}
		return resp, nil
	}
	promote := func(sig geminiResponseSignal) (*http.Response, error) {
		if stop() {
			return readFailure(errors.New("Gemini upstream read timeout before output"))
		}
		_ = body.Close()
		payload := []byte(sig.Detail)
		if !gjson.ValidBytes(payload) {
			payload, _ = json.Marshal(map[string]any{"error": map[string]any{
				"code": sig.Status, "message": sig.Message, "status": sig.Reason,
			}})
		}
		clone := *resp
		clone.StatusCode = sig.Status
		clone.Status = http.StatusText(sig.Status)
		clone.Header = resp.Header.Clone()
		clone.Header.Set("Content-Type", "application/json")
		clone.Header.Del("Content-Length")
		clone.ContentLength = int64(len(payload))
		clone.Body = io.NopCloser(bytes.NewReader(payload))
		return &clone, nil
	}
	empty := func() (*http.Response, error) {
		return promote(geminiResponseSignal{Kind: geminiSignalAbnormalStop, Status: http.StatusBadGateway,
			Reason: geminiSignalEmptyResponseReason, Message: "Gemini upstream returned no response content before output"})
	}
	inspect := func(payload []byte) (geminiResponseSignal, bool, bool) {
		if sig, ok := detectGeminiResponseSignalInBody(payload); ok {
			if sig.Kind == geminiSignalError && (geminiResponseStatusCanFailover(sig.Status) || (AccountRotationPreferred(ctx) && !geminiCachedContentBoundFromContext(ctx) && inferenceCompatibilityRejection(sig.Status, payload))) {
				return sig, true, false
			}
			// Request errors and content policy decisions retain their response.
			return sig, false, true
		}
		return geminiResponseSignal{}, false, geminiPayloadHasOutputOrTerminal(payload)
	}
	if !stream {
		payload, err := io.ReadAll(io.LimitReader(reader, geminiPreoutputPreludeLimit+1))
		if err != nil {
			return readFailure(err)
		}
		// Preserve large image/document bodies under the existing renderer limit.
		if len(payload) > geminiPreoutputPreludeLimit {
			return replay()
		}
		if sig, failed, complete := inspect(payload); failed {
			return promote(sig)
		} else if complete || (len(bytes.TrimSpace(payload)) > 0 && !gjson.ValidBytes(payload)) {
			return replay()
		}
		return empty()
	}
	lines := newBoundedSSELineReader(reader, cfg)
	var data bytes.Buffer
	var fallback geminiSSEFallbackBody
	sawData := false
	for {
		line, err := lines.ReadLineString()
		if err != nil && !errors.Is(err, io.EOF) {
			return readFailure(err)
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "data:") {
			sawData = true
			payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if payload == "[DONE]" {
				return empty()
			}
			if data.Len() > 0 {
				_ = data.WriteByte('\n')
			}
			_, _ = data.WriteString(payload)
			if gjson.ValidBytes(data.Bytes()) {
				if sig, failed, complete := inspect(data.Bytes()); failed {
					return promote(sig)
				} else if complete {
					return replay()
				}
				data.Reset()
			}
		} else if trimmed == "" {
			data.Reset()
		} else if !sawData {
			// A server may return one large JSON object to a streaming request.
			// Inspect the complete bounded line before the smaller fallback cap.
			if gjson.Valid(trimmed) {
				if sig, failed, complete := inspect([]byte(trimmed)); failed {
					return promote(sig)
				} else if complete {
					return replay()
				}
			}
			fallback.AddLine(trimmed)
		}
		if errors.Is(err, io.EOF) {
			if !sawData {
				if sig, failed, complete := inspect(fallback.Bytes()); failed {
					return promote(sig)
				} else if complete {
					return replay()
				}
			}
			return empty()
		}
		if prefix.Len() > geminiPreoutputPreludeLimit {
			return empty()
		}
	}
}

func geminiResponseStatusCanFailover(status int) bool {
	return retryableInferenceStatus(status)
}

func isGeminiEmptyPreoutputError(body []byte) bool {
	return gjson.GetBytes(body, "error.status").String() == geminiSignalEmptyResponseReason
}

func (s *AntigravityGatewayService) prepareAntigravityPreoutputResponse(ctx context.Context, c *gin.Context, account *Account, resp *http.Response) (*http.Response, error) {
	if resp == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp, nil
	}
	var cfg *config.Config
	if s.settingService != nil {
		cfg = s.settingService.cfg
	}
	inspectionCtx, cancel := context.WithTimeout(ctx, s.antigravityCompatPreContentMaxWait())
	defer cancel()
	prepared, err := prepareGeminiUpstreamResponse(inspectionCtx, resp, true, cfg)
	if err == nil && prepared.StatusCode < 400 {
		return prepared, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	status := http.StatusBadGateway
	var body []byte
	if err == nil {
		status = prepared.StatusCode
		body = s.readUpstreamErrorBody(prepared)
		_ = prepared.Body.Close()
	} else {
		body, _ = json.Marshal(map[string]any{"error": map[string]any{"code": status, "message": sanitizeUpstreamErrorMessage(err.Error()), "status": "UNAVAILABLE"}})
	}
	if failure := inferenceRejectionFailover(ctx, c, account, status, resp.Header, body, false); failure != nil {
		return nil, failure
	}
	message := sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(body))
	setOpsUpstreamError(c, status, message, s.getUpstreamErrorDetail(body))
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: account.ID, AccountName: account.Name,
		Platform: account.Platform, UpstreamStatusCode: status, Kind: "failover", Message: message})
	return nil, &UpstreamFailoverError{StatusCode: status, ResponseBody: body, ResponseHeaders: resp.Header,
		RetryableOnSameAccount: isGeminiEmptyPreoutputError(body)}
}

// Aggregated responses have not reached the client, even when upstream content
// was already collected. Streaming callers instead record the failure and stop
// without replaying content that may contain tool actions.
func (s *AntigravityGatewayService) antigravityInBandFailure(c *gin.Context, resp *http.Response, payload []byte, stream bool, accounts []*Account) error {
	sig, ok := detectGeminiResponseSignal(payload)
	if !ok || sig.Kind != geminiSignalError {
		return nil
	}
	var account *Account
	if len(accounts) > 0 {
		account = accounts[0]
	}
	var cfg *config.Config
	if s.settingService != nil {
		cfg = s.settingService.cfg
	}
	if stream {
		markGeminiResponseSignal(c, account, sig, true, resp.Header.Get("x-request-id"), cfg)
		return nil
	}
	if c != nil && c.Request != nil {
		if failure := inferenceRejectionFailover(c.Request.Context(), c, account, sig.Status, resp.Header, payload, false); failure != nil {
			return failure
		}
	}
	if geminiResponseStatusCanFailover(sig.Status) {
		setOpsUpstreamError(c, sig.Status, sanitizeUpstreamErrorMessage(sig.Message), s.getUpstreamErrorDetail(payload))
		event := OpsUpstreamErrorEvent{Platform: PlatformAntigravity, UpstreamStatusCode: sig.Status,
			UpstreamRequestID: resp.Header.Get("x-request-id"), Kind: "failover", Message: sanitizeUpstreamErrorMessage(sig.Message)}
		if account != nil {
			event.AccountID, event.AccountName = account.ID, account.Name
		}
		appendOpsUpstreamError(c, event)
		return &UpstreamFailoverError{StatusCode: sig.Status, ResponseBody: payload, ResponseHeaders: resp.Header.Clone()}
	}
	return errors.New("upstream generation failed")
}

func (s *GeminiMessagesCompatService) markGeminiConvertedStreamFailure(c *gin.Context, resp *http.Response, sig geminiResponseSignal, accounts []*Account) {
	var account *Account
	if len(accounts) > 0 {
		account = accounts[0]
	}
	requestID := resp.Header.Get("x-request-id")
	if requestID == "" {
		requestID = resp.Header.Get("x-goog-request-id")
	}
	s.markGeminiResponseSignal(c, account, sig, true, requestID)
}

// A non-streaming client has received no output while an upstream SSE response
// is collected. A later error must therefore fail over before rendering or
// storing a seemingly successful partial response.
func (s *GeminiMessagesCompatService) geminiCollectedResponseFailover(ctx context.Context, c *gin.Context, account *Account, requestID string, sig geminiResponseSignal) *UpstreamFailoverError {
	if sig.Kind != geminiSignalError {
		return nil
	}
	body := []byte(sig.Detail)
	if !gjson.ValidBytes(body) {
		body, _ = json.Marshal(map[string]any{"error": map[string]any{"code": sig.Status, "message": sig.Message, "status": sig.Reason}})
	}
	if !geminiResponseStatusCanFailover(sig.Status) {
		return inferenceRejectionFailover(ctx, c, account, sig.Status, http.Header{"X-Request-Id": {requestID}}, body, false)
	}
	if isGeminiBoundCacheUpstreamPassthrough(ctx, account, sig.Status) {
		return s.boundCacheUpstreamPassthroughError(c, account, sig.Status, body, requestID)
	}
	return s.skippedErrorPolicyFailoverError(c, account, sig.Status, body, requestID)
}

// Whitespace, counters, IDs and heartbeats alone are not semantic output.
func geminiPayloadHasOutputOrTerminal(payload []byte) bool {
	if !gjson.ValidBytes(payload) {
		return false
	}
	var inspect func(gjson.Result) bool
	inspect = func(item gjson.Result) bool {
		if item.IsArray() {
			for _, child := range item.Array() {
				if inspect(child) {
					return true
				}
			}
			return false
		}
		if inner := item.Get("response"); inner.IsObject() {
			return inspect(inner)
		}
		for _, candidate := range item.Get("candidates").Array() {
			if strings.TrimSpace(candidate.Get("finishReason").String()) != "" {
				return true
			}
			for _, part := range candidate.Get("content.parts").Array() {
				if strings.TrimSpace(part.Get("text").String()) != "" || part.Get("thoughtSignature").String() != "" {
					return true
				}
				for _, key := range []string{"functionCall", "functionResponse", "inlineData", "fileData", "executableCode", "codeExecutionResult"} {
					if value := part.Get(key); value.Exists() && value.Type != gjson.Null {
						return true
					}
				}
			}
		}
		return false
	}
	return inspect(gjson.ParseBytes(payload))
}
