package intelligence

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

type CredentialResolver func(context.Context, Config) (string, error)
type Prober interface {
	Run(context.Context, Config) Record
}

type ProbeFunc func(context.Context, Config) Record

func (f ProbeFunc) Run(ctx context.Context, c Config) Record { return f(ctx, c) }

// Endpoints are supplied by the host bridge from deployment configuration or
// administrator-owned routing origins, never from a probe's user input.
// Redirects remain forbidden so credentials stay on the selected origin.
type HTTPProbe struct {
	Endpoint        string
	ResolveEndpoint func(context.Context, Config) (string, error)
	Resolve         CredentialResolver
	Client          *http.Client
	LoadDubias      DubiasLoader
}

func (p *HTTPProbe) Run(parent context.Context, c Config) Record {
	return RunDubias(parent, c, p.request, p.LoadDubias)
}

func (p *HTTPProbe) request(ctx context.Context, c Config, record *Record) (string, error) {
	endpoint := p.Endpoint
	if p.ResolveEndpoint != nil {
		var err error
		endpoint, err = p.ResolveEndpoint(ctx, c)
		if err != nil || strings.TrimSpace(endpoint) == "" {
			return "", &SampleError{Code: "endpoint_unavailable"}
		}
	}
	key, err := p.Resolve(ctx, c)
	if err != nil || strings.TrimSpace(key) == "" {
		return "", &SampleError{Code: "credential_unavailable"}
	}
	path, raw, err := ProbeRequest(c)
	if err != nil {
		return "", &SampleError{Code: "request_invalid"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return "", &SampleError{Code: "request_invalid"}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	// Checks are independent samples, even when their saved payload is identical.
	// Keep gateway failover within this request, without inheriting a prior run's failures.
	req.Header.Set("session-id", uuid.NewString())
	if c.Protocol == "messages" {
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	client := p.Client
	if client == nil {
		client = &http.Client{}
	}
	safeClient := *client
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := safeClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &SampleError{Code: "network_error"}
	}
	defer res.Body.Close()
	if id := strings.TrimSpace(res.Header.Get("X-Client-Request-ID")); len(id) > 0 && len(id) <= 128 {
		record.RequestID = "client:" + id
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", &SampleError{Code: "http_error", HTTPStatus: res.StatusCode}
	}
	answer, err := ProbeAnswer(res.Body, res.Header.Get("Content-Type"), c.Protocol)
	if err != nil {
		return "", &SampleError{Code: "response_invalid"}
	}
	return strings.ReplaceAll(answer, key, "[REDACTED]"), nil
}

// ProbeRequest shares the saved protocol, model, prompt and effort between
// public monitor checks and fixed-account internal recovery checks.
func ProbeRequest(c Config) (string, []byte, error) {
	payload := map[string]any{"model": c.Model}
	prompt := c.Prompt
	path := "/v1/responses"
	switch c.Protocol {
	case "responses":
		payload["input"] = prompt
		payload["stream"] = true
		payload["store"] = false
		if c.ReasoningEffort != "none" {
			payload["reasoning"] = map[string]string{"effort": c.ReasoningEffort}
		}
	case "chat_completions":
		path = "/v1/chat/completions"
		payload["messages"] = []map[string]string{{"role": "user", "content": prompt}}
		payload["stream"] = false
		if c.ReasoningEffort != "none" {
			payload["reasoning_effort"] = c.ReasoningEffort
		}
	case "messages":
		path = "/v1/messages"
		payload["messages"] = []map[string]string{{"role": "user", "content": prompt}}
		payload["max_tokens"] = 8192
		if c.ReasoningEffort == "none" {
			payload["thinking"] = map[string]string{"type": "disabled"}
		} else {
			payload["thinking"] = map[string]string{"type": "adaptive"}
			payload["output_config"] = map[string]string{"effort": c.ReasoningEffort}
		}
	default:
		return "", nil, ErrInvalid
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", nil, errors.New("无法编码检测请求")
	}
	return path, raw, nil
}

func ProbeAnswer(body io.Reader, contentType, protocol string) (string, error) {
	const maxBytes = 2 * 1024 * 1024
	reader := io.LimitReader(body, maxBytes+1)
	var answer string
	var err error
	if strings.Contains(contentType, "text/event-stream") {
		answer, err = parseSSE(reader, maxBytes)
	} else {
		var data []byte
		data, err = io.ReadAll(reader)
		if len(data) > maxBytes {
			return "", errors.New("检测响应过大")
		}
		if err == nil {
			answer, err = parseJSON(data, protocol)
		}
	}
	if err != nil {
		return "", errors.New("检测响应不完整、为空或格式无效")
	}
	if len(answer) > 65536 {
		return "", errors.New("检测回答超过存储上限")
	}
	return answer, nil
}

func responseText(raw json.RawMessage) (string, error) {
	var data struct {
		Status string `json:"status"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", err
	}
	if data.Status != "completed" {
		return "", errors.New("incomplete response")
	}
	var parts []string
	for _, o := range data.Output {
		if o.Type == "message" {
			for _, c := range o.Content {
				if c.Type == "output_text" {
					parts = append(parts, c.Text)
				}
			}
		}
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if text == "" {
		return "", errors.New("empty response")
	}
	return text, nil
}

func parseJSON(raw []byte, protocol string) (string, error) {
	if protocol == "responses" {
		return responseText(raw)
	}
	var data struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", err
	}
	var text string
	if protocol == "chat_completions" && len(data.Choices) > 0 && data.Choices[0].FinishReason == "stop" {
		text = data.Choices[0].Message.Content
	}
	if protocol == "messages" && (data.StopReason == "end_turn" || data.StopReason == "stop_sequence") {
		for _, c := range data.Content {
			if c.Type == "text" {
				text += c.Text
			}
		}
	}
	if strings.TrimSpace(text) == "" {
		return "", errors.New("empty or incomplete response")
	}
	return text, nil
}

func parseSSE(reader io.Reader, maxBytes int) (string, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maxBytes)
	var data []string
	total := 0
	consume := func() (string, bool, error) {
		if len(data) == 0 {
			return "", false, nil
		}
		raw := strings.Join(data, "\n")
		data = nil
		if raw == "[DONE]" {
			return "", false, nil
		}
		var event struct {
			Type     string          `json:"type"`
			Response json.RawMessage `json:"response"`
		}
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return "", false, err
		}
		if event.Type == "response.completed" {
			a, e := responseText(event.Response)
			return a, true, e
		}
		if event.Type == "response.failed" || event.Type == "response.incomplete" || event.Type == "error" {
			return "", false, errors.New("failed stream")
		}
		return "", false, nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		total += len(line) + 1
		if total > maxBytes {
			return "", errors.New("oversized stream")
		}
		if line == "" {
			a, done, err := consume()
			if done || err != nil {
				return a, err
			}
		} else if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	a, done, err := consume()
	if done || err != nil {
		return a, err
	}
	return "", errors.New("missing completed event")
}
