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
	return RunSelectedDetection(parent, c, p.request, p.LoadDubias, nil)
}

func (p *HTTPProbe) request(ctx context.Context, c Config, record *Record) (string, error) {
	path, raw, err := ProbeRequest(c)
	if err != nil {
		return "", &SampleError{Code: "request_invalid"}
	}
	req, err := p.NewRequest(ctx, c, path, raw)
	if err != nil {
		return "", err
	}
	res, err := p.Do(req)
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
		return "", err
	}
	key := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	return strings.ReplaceAll(answer, key, "[REDACTED]"), nil
}

// NewRequest carries the configured platform key through the ordinary API
// authentication and billing middleware. A probe never uses a supplier key.
func (p *HTTPProbe) NewRequest(ctx context.Context, c Config, path string, raw []byte) (*http.Request, error) {
	endpoint := p.Endpoint
	if p.ResolveEndpoint != nil {
		var err error
		endpoint, err = p.ResolveEndpoint(ctx, c)
		if err != nil || strings.TrimSpace(endpoint) == "" {
			return nil, &SampleError{Code: "endpoint_unavailable"}
		}
	}
	key, err := p.Resolve(ctx, c)
	if err != nil || strings.TrimSpace(key) == "" {
		return nil, &SampleError{Code: "credential_unavailable"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return nil, &SampleError{Code: "request_invalid"}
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
	return req, nil
}

func (p *HTTPProbe) Do(req *http.Request) (*http.Response, error) {
	client := p.Client
	if client == nil {
		client = &http.Client{}
	}
	safeClient := *client
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return safeClient.Do(req)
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

// MaxProbePayloadBytes limits one JSON response or one SSE event. Intermediate
// events are discarded as they arrive, even when a stream spans many MiB.
const MaxProbePayloadBytes = 2 << 20

func ProbeAnswer(body io.Reader, contentType, protocol string) (string, error) {
	if strings.Contains(contentType, "text/event-stream") {
		return parseSSE(body, MaxProbePayloadBytes)
	}
	data, err := io.ReadAll(io.LimitReader(body, MaxProbePayloadBytes+1))
	if len(data) > MaxProbePayloadBytes {
		return "", &SampleError{Code: "response_too_large"}
	}
	if err != nil {
		return "", &SampleError{Code: "response_invalid"}
	}
	return checkedAnswer(parseJSON(data, protocol))
}

func checkedAnswer(answer string, err error) (string, error) {
	if err != nil {
		return "", &SampleError{Code: "response_invalid"}
	}
	return answer, nil
}

var errEmptyCompleted = errors.New("completed response has no message text")

func responseText(raw json.RawMessage) (string, error) {
	var data struct {
		Status string `json:"status"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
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
				switch c.Type {
				case "output_text":
					parts = append(parts, c.Text)
				case "refusal":
					parts = append(parts, c.Refusal)
				}
			}
		}
	}
	text := strings.Join(parts, "\n")
	if strings.TrimSpace(text) == "" {
		return "", errEmptyCompleted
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
				Refusal string `json:"refusal"`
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
		if strings.TrimSpace(text) == "" {
			text = data.Choices[0].Message.Refusal
		}
	}
	if protocol == "messages" && (data.StopReason == "end_turn" || data.StopReason == "stop_sequence" || data.StopReason == "refusal") {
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

// ProbeSSE consumes Responses chunks without retaining the whole stream. Only
// a completed response supplies an answer. Deltas alone never imply success.
type ProbeSSE struct {
	line, data []byte
	deltas     strings.Builder
	overflow   bool
	refused    bool
	answer     string
	err        error
}

// PendingText reports the size of the incomplete visible answer and whether
// a local stall timer may still cancel this synthetic attempt. Refusals,
// errors and completed replies must never be replaced by a subsequent try.
func (s *ProbeSSE) PendingText() (int, bool) {
	return s.deltas.Len(), s.err == nil && s.answer == "" && !s.overflow && !s.refused
}

// Feed handles arbitrary chunk boundaries, including inside CRLF and UTF-8.
// A malformed event is terminal. Report it at Answer, after HTTP forwarding
// has finished, so it cannot change the gateway's retry decisions.
func (s *ProbeSSE) Feed(chunk []byte) error {
	for len(chunk) > 0 && s.answer == "" && s.err == nil {
		line, rest, complete := bytes.Cut(chunk, []byte{'\n'})
		if len(s.data)+len(s.line)+len(line) > MaxProbePayloadBytes {
			s.err = &SampleError{Code: "response_too_large"}
			return s.err
		}
		s.line = append(s.line, line...)
		if !complete {
			break
		}
		s.addLine(s.line)
		s.line = s.line[:0]
		chunk = rest
	}
	return nil
}

func (s *ProbeSSE) addLine(line []byte) {
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(line) == 0 {
		s.consume()
	} else if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
		s.data = append(s.data, bytes.TrimPrefix(data, []byte{' '})...)
		s.data = append(s.data, '\n')
	}
}

func (s *ProbeSSE) consume() {
	if len(s.data) == 0 {
		return
	}
	raw := bytes.TrimSpace(s.data)
	s.data = s.data[:0]
	if bytes.Equal(raw, []byte("[DONE]")) {
		s.err = &SampleError{Code: "response_invalid"}
		return
	}
	var event struct {
		Type     string          `json:"type"`
		Response json.RawMessage `json:"response"`
		Delta    json.RawMessage `json:"delta"`
	}
	if json.Unmarshal(raw, &event) != nil {
		s.err = &SampleError{Code: "response_invalid"}
		return
	}
	switch event.Type {
	case "response.refusal.done":
		s.refused = true
	case "response.output_text.delta", "response.refusal.delta":
		if event.Type == "response.refusal.delta" {
			s.refused = true
		}
		// Some streams omit the message from a successful terminal event.
		// Keep only visible text, never reasoning, tool arguments or errors.
		var delta string
		if json.Unmarshal(event.Delta, &delta) != nil {
			s.err = &SampleError{Code: "response_invalid"}
		} else if s.deltas.Len()+len(delta) > MaxProbePayloadBytes {
			s.overflow = true
			s.deltas.Reset()
		} else if !s.overflow {
			s.deltas.WriteString(delta)
		}
	case "response.completed", "response.done":
		text, err := responseText(event.Response)
		if errors.Is(err, errEmptyCompleted) {
			if s.overflow {
				s.err = &SampleError{Code: "response_too_large"}
				return
			}
			if strings.TrimSpace(s.deltas.String()) != "" {
				text, err = s.deltas.String(), nil
			}
		}
		s.answer, s.err = checkedAnswer(text, err)
	case "response.failed", "response.incomplete", "response.cancelled", "response.canceled", "error":
		s.err = &SampleError{Code: "response_invalid"}
	}
}

// Answer flushes the last event even if it ended at EOF without a blank line.
func (s *ProbeSSE) Answer() (string, error) {
	if s.err == nil && s.answer == "" {
		if len(s.line) > 0 {
			s.addLine(s.line)
			s.line = nil
		}
		s.consume()
	}
	if s.err == nil && s.answer == "" {
		s.err = &SampleError{Code: "response_invalid"}
	}
	return s.answer, s.err
}

func parseSSE(reader io.Reader, maxBytes int) (string, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maxBytes+1)
	var stream ProbeSSE
	for scanner.Scan() {
		if len(stream.data)+len(scanner.Bytes()) > maxBytes {
			return "", &SampleError{Code: "response_too_large"}
		}
		stream.addLine(scanner.Bytes())
		if stream.answer != "" || stream.err != nil {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return "", &SampleError{Code: "response_too_large"}
		}
		return "", &SampleError{Code: "response_invalid"}
	}
	return stream.Answer()
}
