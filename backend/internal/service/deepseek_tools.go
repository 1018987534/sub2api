package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// DeepSeekToolUsage records native tool units, not language-model tokens.
// OCR is billed per page, TTS per Unicode character, ASR per started second.
type DeepSeekToolUsage struct {
	Units int
	Unit  string
}

func DeepSeekToolModel(endpoint string) string {
	switch endpoint {
	case "search", "fetch", "ocr", "tts", "asr":
		return "deepseek-" + endpoint
	}
	return ""
}

// ValidateDeepSeekToolRequest validates the native schema without rewriting file
// bytes or accepting a client-selected billing model unrelated to the endpoint.
// It returns the query/text used by the existing content-audit coordinator.
func ValidateDeepSeekToolRequest(endpoint, contentType string, body []byte) (string, error) {
	if DeepSeekToolModel(endpoint) == "" {
		return "", fmt.Errorf("unsupported DeepSeek tool")
	}
	if endpoint == "ocr" || endpoint == "asr" {
		media, params, err := mime.ParseMediaType(contentType)
		if err != nil || media != "multipart/form-data" || params["boundary"] == "" {
			return "", fmt.Errorf("multipart file is required")
		}
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		found := false
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", fmt.Errorf("invalid multipart body")
			}
			if part.FormName() == "file" && part.FileName() != "" {
				one := make([]byte, 1)
				n, _ := part.Read(one)
				found = found || n > 0
			}
			_ = part.Close()
		}
		if !found {
			return "", fmt.Errorf("non-empty file is required")
		}
		return "", nil
	}
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return "", fmt.Errorf("JSON object is required")
	}
	field := "query"
	if endpoint == "fetch" {
		field = "url"
	}
	if endpoint == "tts" {
		field = "text"
	}
	v := gjson.GetBytes(body, field)
	if v.Type != gjson.String || strings.TrimSpace(v.String()) == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	if endpoint == "tts" && utf8.RuneCountInString(v.String()) > 20000 {
		return "", fmt.Errorf("text exceeds 20000 characters")
	}
	return v.String(), nil
}

func deepSeekToolUsage(endpoint string, requestBody, responseBody []byte, contentType string) (*DeepSeekToolUsage, error) {
	if endpoint == "tts" {
		// Native TTS returns audio, never a text completion. Do not bill a JSON error
		// or empty body presented as HTTP 200.
		if len(responseBody) == 0 || !strings.HasPrefix(strings.ToLower(contentType), "audio/") {
			return nil, fmt.Errorf("DeepSeek TTS returned no audio")
		}
		return &DeepSeekToolUsage{Units: utf8.RuneCountInString(gjson.GetBytes(requestBody, "text").String()), Unit: "characters"}, nil
	}
	if !gjson.ValidBytes(responseBody) || gjson.GetBytes(responseBody, "error").Exists() {
		return nil, fmt.Errorf("DeepSeek tool returned an invalid result")
	}
	units, unit := 1, "requests"
	switch endpoint {
	case "search":
		if !gjson.GetBytes(responseBody, "results").IsArray() {
			return nil, fmt.Errorf("DeepSeek search returned no results array")
		}
	case "fetch":
		if gjson.GetBytes(responseBody, "content").Type != gjson.String {
			return nil, fmt.Errorf("DeepSeek fetch returned no content")
		}
	case "ocr":
		n := gjson.GetBytes(responseBody, "page_count").Float()
		if n <= 0 || n != math.Trunc(n) || n > 100000 {
			return nil, fmt.Errorf("DeepSeek OCR returned invalid page count")
		}
		units, unit = int(n), "pages"
	case "asr":
		n := gjson.GetBytes(responseBody, "duration_ms").Float()
		if n <= 0 || n > 86400000 || gjson.GetBytes(responseBody, "text").Type != gjson.String {
			return nil, fmt.Errorf("DeepSeek ASR returned invalid duration or transcript")
		}
		units, unit = int(math.Ceil(n/1000)), "seconds"
	default:
		return nil, fmt.Errorf("unsupported DeepSeek tool")
	}
	return &DeepSeekToolUsage{Units: units, Unit: unit}, nil
}

// ForwardDeepSeekTool preserves the native JSON/multipart request and binary or
// JSON response. It performs exactly one upstream attempt: an ambiguous paid
// operation is never transparently replayed through another account.
func (s *OpenAIGatewayService) ForwardDeepSeekTool(ctx context.Context, c *gin.Context, account *Account, endpoint string, body []byte, contentType string) (*OpenAIForwardResult, error) {
	model := DeepSeekToolModel(endpoint)
	if s == nil || c == nil || account == nil || account.Platform != PlatformDeepseek || account.Type != AccountTypeAPIKey || model == "" {
		return nil, fmt.Errorf("DeepSeek API key account and supported tool are required")
	}
	if _, err := ValidateDeepSeekToolRequest(endpoint, contentType, body); err != nil {
		return nil, err
	}
	base := account.GetCredential("base_url")
	if account.IsAdaptiveAPIProtocol() {
		base = account.GetCNProtocolBaseURL(APIProtocolChatCompletions)
	}
	if strings.TrimSpace(base) == "" {
		base = "https://api.deepseek.com"
	}
	base, err := s.validateUpstreamBaseURL(base)
	if err != nil {
		return nil, err
	}
	token, _, err := s.getRequestCredential(ctx, c, account)
	if err != nil {
		return nil, err
	}
	upstreamCtx, release := detachUpstreamContext(ctx)
	defer release()
	target := strings.TrimRight(base, "/") + "/tools/" + endpoint
	req, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json, audio/*")
	account.ApplyHeaderOverrides(ctx, req.Header)
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	SetOpsUpstreamModel(c, model)
	started := time.Now()
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	defer resp.Body.Close()
	data, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Request-scoped tool failures do not establish global credential failure.
		writeGrokMediaResponse(c, resp, data, s.responseHeaderFilter)
		return nil, fmt.Errorf("DeepSeek %s returned HTTP %d", endpoint, resp.StatusCode)
	}
	units, err := deepSeekToolUsage(endpoint, body, data, resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	result := &OpenAIForwardResult{RequestID: firstNonEmpty(resp.Header.Get("x-request-id"), resp.Header.Get("x-client-request-id")), UpstreamHeaders: resp.Header.Clone(), Model: model, UpstreamModel: model, UpstreamEndpoint: "/tools/" + endpoint, Duration: time.Since(started), DeepSeekToolUsage: units}
	// OCR has separate diagnostic token usage. Its upstream monetary bill uses
	// page units and zero token buckets, so tool billing deliberately keeps zero.
	writeGrokMediaResponse(c, resp, data, s.responseHeaderFilter)
	return result, nil
}

// ValidateDeepSeekToolPricing refuses new native tool I/O without an explicit
// per-unit card. This is scoped to these endpoints, not global model admission.
func (s *OpenAIGatewayService) ValidateDeepSeekToolPricing(ctx context.Context, key *APIKey, model string) error {
	if s == nil {
		return fmt.Errorf("tool pricing unavailable")
	}
	resolved := s.resolveOpenAIChannelPricing(ctx, model, key)
	if resolved == nil || resolved.Mode != BillingModePerRequest {
		return fmt.Errorf("tool unit pricing unavailable")
	}
	if resolved.channelPricing != nil && !hasConfiguredUnitPrice(resolved.channelPricing.PerRequestPrice) {
		return fmt.Errorf("tool unit price unavailable")
	}
	return nil
}
