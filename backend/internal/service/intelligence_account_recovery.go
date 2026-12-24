package service

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/gin-gonic/gin"
)

type intelligenceRecoveryContextKey struct{}

// RunIntelligenceRecovery bypasses group selection, billing and monitoring
// handlers, but reuses the exact account's authentication, proxy and protocol
// forwarding. There is no fallback to another account and no latency recording.
func (s *OpenAIGatewayService) RunIntelligenceRecovery(parent context.Context, claim *intelligence.RecoveryClaim) intelligence.Record {
	return s.runIntelligenceRecovery(parent, claim, nil)
}

func (s *OpenAIGatewayService) runIntelligenceRecovery(parent context.Context, claim *intelligence.RecoveryClaim, loader intelligence.DubiasLoader) intelligence.Record {
	start := time.Now()
	r := intelligence.Record{AccountID: claim.AccountID, CheckedAt: start.UTC(), Status: "error"}
	ctx, cancel := context.WithTimeout(context.WithValue(parent, intelligenceRecoveryContextKey{}, true), time.Duration(claim.Config.TimeoutSeconds)*time.Second)
	defer cancel()
	account, err := s.accountRepo.GetByID(ctx, claim.AccountID)
	if err != nil || account == nil || account.Platform != PlatformOpenAI ||
		account.GetExtraString(intelligencePauseUntilKey) != claim.Generation || !intelligenceIsolationActive(account, start) {
		return r
	}
	until, err := time.Parse(time.RFC3339Nano, claim.Generation)
	if err != nil || start.Before(until) {
		return r
	}
	// Only the legacy intelligence block may be ignored. Disabled, expired,
	// throttled and unrelated cooldown accounts remain untouched.
	copy := *account
	if strings.HasPrefix(copy.TempUnschedulableReason, "intelligence:") {
		copy.TempUnschedulableUntil = nil
	}
	if !copy.IsSchedulable() {
		return r
	}
	slot, err := s.tryAcquireAccountSlot(ctx, account.ID, account.Concurrency)
	if err != nil || slot == nil || !slot.Acquired {
		return r
	}
	if slot.ReleaseFunc != nil {
		defer slot.ReleaseFunc()
	}
	result := s.runIntelligenceFixedAccount(ctx, cancel, account, claim.Config, loader, nil)
	result.AccountID = claim.AccountID
	// Recovery history retains status only, never public samples or billing metrics.
	result.Answer, result.Error, result.Fingerprint = "", "", nil
	return result
}

// The trusted internal marker is a context key, never a client-supplied header.
// Normal checks and recovery both keep the original deadline and account slot.
func (s *OpenAIGatewayService) runIntelligenceFixedAccount(ctx context.Context, cancel context.CancelFunc, account *Account, config intelligence.Config, loader intelligence.DubiasLoader, selection *intelligence.DubiasSelection) intelligence.Record {
	// Every sample uses the exact isolated account; no group fallback is possible.
	roundRetriesUsed := 0
	return intelligence.RunSelectedDubias(ctx, config, func(sampleCtx context.Context, config intelligence.Config, sample *intelligence.Record) (string, error) {
		sample.AccountID = account.ID
		path, body, err := intelligence.ProbeRequest(config)
		if err != nil {
			return "", err
		}
		for {
			// Never carry response bytes, headers or a request ID across attempts.
			sample.RequestID, sample.SampleLimitReason = "", ""
			writer := &intelligenceRecoveryWriter{header: make(http.Header), cancel: cancel}
			c, _ := gin.CreateTestContext(writer)
			c.Request, err = http.NewRequestWithContext(sampleCtx, http.MethodPost, path, bytes.NewReader(body))
			if err != nil {
				return "", err
			}
			c.Request.Header.Set("Content-Type", "application/json")
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			var forwarded *OpenAIForwardResult
			switch config.Protocol {
			case "responses":
				forwarded, err = s.Forward(sampleCtx, c, account, body)
			case "chat_completions":
				forwarded, err = s.ForwardAsChatCompletions(sampleCtx, c, account, body, "", "")
			case "messages":
				forwarded, err = s.ForwardAsAnthropic(sampleCtx, c, account, body, "", "")
			default:
				return "", intelligence.ErrInvalid
			}
			if forwarded != nil && len(forwarded.RequestID) <= 128 {
				sample.RequestID = forwarded.RequestID
			}
			if writer.overflow {
				return "", &intelligence.SampleError{Code: "response_too_large"}
			}
			if sampleCtx.Err() != nil {
				return "", sampleCtx.Err()
			}
			var failure *UpstreamFailoverError
			if errors.As(err, &failure) && failure != nil {
				if id := strings.TrimSpace(failure.ResponseHeaders.Get("x-request-id")); len(id) > 0 && len(id) <= 128 {
					sample.RequestID = id
				}
				if failure.transportOutcomeUnknown {
					return "", &intelligence.SampleError{Code: "network_error"}
				}
				if failure.StatusCode >= 400 {
					sample.SampleLimitReason = intelligenceLimitReason(failure)
					// Only an explicit HTTP rejection before any output is safe to repeat.
					// Local 502s, partially written streams and unknown outcomes are terminal.
					if roundRetriesUsed < intelligenceRoundRetries && writer.status == 0 && writer.body.Len() == 0 {
						delay := intelligenceRetryDelay(failure, len(sample.SampleRetries))
						if waited := s.waitIntelligenceRetry(sampleCtx, account, config.Model, delay, failure.SameAccountRetryDeadline); waited > 0 {
							roundRetriesUsed++
							sample.SampleRetries = append(sample.SampleRetries, intelligence.DubiasRetry{HTTPStatus: failure.StatusCode, RequestID: sample.RequestID, DelayMS: waited.Milliseconds(), LimitReason: sample.SampleLimitReason})
							continue
						}
					}
					return "", &intelligence.SampleError{Code: "http_error", HTTPStatus: failure.StatusCode}
				}
			}
			if writer.status >= 400 {
				return "", &intelligence.SampleError{Code: "http_error", HTTPStatus: writer.status}
			}
			if err != nil || writer.status < 200 || writer.status >= 300 {
				return "", &intelligence.SampleError{Code: "request_failed"}
			}
			if writer.stream != nil {
				return writer.stream.Answer()
			}
			return intelligence.ProbeAnswer(bytes.NewReader(writer.body.Bytes()), writer.header.Get("Content-Type"), config.Protocol)
		}
	}, loader, selection)
}

type intelligenceRecoveryWriter struct {
	header   http.Header
	body     bytes.Buffer
	stream   *intelligence.ProbeSSE
	status   int
	overflow bool
	cancel   context.CancelFunc
}

func (w *intelligenceRecoveryWriter) Header() http.Header { return w.header }
func (w *intelligenceRecoveryWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *intelligenceRecoveryWriter) Flush() {}
func (w *intelligenceRecoveryWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.stream == nil && w.body.Len() == 0 && strings.Contains(w.header.Get("Content-Type"), "text/event-stream") {
		w.stream = &intelligence.ProbeSSE{}
	}
	if w.stream != nil {
		if err := w.stream.Feed(b); err == nil {
			return len(b), nil
		}
	} else if w.body.Len()+len(b) <= intelligence.MaxProbePayloadBytes {
		return w.body.Write(b)
	}
	w.overflow = true
	w.cancel()
	return 0, errors.New("internal recovery response too large")
}
