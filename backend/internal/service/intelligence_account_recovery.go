package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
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
	ctx, cancel := context.WithTimeout(context.WithValue(parent, intelligenceRecoveryContextKey{}, true), time.Duration(claim.Config.TimeoutSeconds)*time.Second)
	defer cancel()
	account, slot, reason := s.acquireIntelligenceRecovery(ctx, claim)
	admissionMS := time.Since(start).Milliseconds()
	result := intelligence.Record{Status: "error"}
	if slot != nil {
		if slot.ReleaseFunc != nil {
			defer slot.ReleaseFunc()
		}
		result = s.runIntelligenceFixedAccount(ctx, cancel, account, claim.Config, loader, nil)
	}
	result.AccountID = claim.AccountID
	result.CheckedAt = start.UTC()
	result.DurationMS = time.Since(start).Milliseconds()
	// Only fixed diagnostic codes and counts go to the internal log. A claim's
	// start time ties this record to its history row without logging the lease.
	var retries, questions, httpStatus int
	var code, limit string
	if f := result.Fingerprint; f != nil {
		reason = f.Reason
		questions = len(f.Samples)
		for _, sample := range f.Samples {
			retries += len(sample.Retries)
			code, httpStatus, limit = sample.ErrorCode, sample.HTTPStatus, sample.LimitReason
		}
	}
	slog.Info("intelligence_recovery_probe", "account_id", claim.AccountID, "started_at", claim.StartedAt, "status", result.Status,
		"reason", reason, "error_code", code, "http_status", httpStatus, "limit_reason", limit, "questions", questions, "retries", retries, "admission_ms", admissionMS, "duration_ms", result.DurationMS)
	// Recovery history retains status only, never public samples or billing metrics.
	result.Answer, result.Error, result.Fingerprint = "", "", nil
	return result
}

// A short rate limit or a busy slot at the scheduled instant should not cost
// the account an entire recovery round. Re-read the episode before acquiring
// the slot, without holding it while another request is still using it.
func (s *OpenAIGatewayService) acquireIntelligenceRecovery(ctx context.Context, claim *intelligence.RecoveryClaim) (*Account, *AcquireResult, string) {
	until, err := time.Parse(time.RFC3339Nano, claim.Generation)
	if err != nil || time.Now().Before(until) {
		return nil, nil, "not_due"
	}
	limit := time.Now().Add(intelligenceMaxRetryWait)
	for waits := 0; ; waits++ {
		account, err := s.accountRepo.GetByID(ctx, claim.AccountID)
		if err != nil || account == nil || ctx.Err() != nil {
			return nil, nil, "account_unavailable"
		}
		if account.ID != claim.AccountID || account.Platform != PlatformOpenAI || account.GetExtraString(intelligencePauseUntilKey) != claim.Generation || !intelligenceIsolationActive(account, time.Now()) {
			return nil, nil, "superseded"
		}
		delay, ok := s.intelligenceAdmission(ctx, account, claim.Config.Model, true)
		if !ok {
			return nil, nil, "unschedulable"
		}
		reason := "cooldown"
		if delay == 0 {
			slot, err := s.tryAcquireAccountSlot(ctx, account.ID, account.Concurrency)
			if err != nil || slot == nil {
				return nil, nil, "slot_unavailable"
			}
			if slot.Acquired {
				return account, slot, ""
			}
			reason = "slot_busy"
			delay = intelligenceAdmissionInterval
		}
		if !waitIntelligenceAdmission(ctx, waits, delay, limit) {
			return nil, nil, reason
		}
	}
}

// The trusted internal marker is a context key, never a client-supplied header.
// Normal checks and recovery both keep the original deadline and account slot.
func (s *OpenAIGatewayService) runIntelligenceFixedAccount(ctx context.Context, cancel context.CancelFunc, account *Account, config intelligence.Config, loader intelligence.DubiasLoader, selection *intelligence.DubiasSelection) intelligence.Record {
	// Every sample uses the exact isolated account; no group fallback is possible.
	roundRetriesUsed, question := 0, 0
	return intelligence.RunSelectedDubias(ctx, config, func(sampleCtx context.Context, config intelligence.Config, sample *intelligence.Record) (string, error) {
		question++
		sample.AccountID = account.ID
		path, body, err := intelligence.ProbeRequest(config)
		if err != nil {
			return "", err
		}
		for {
			// Never carry response bytes, headers or a request ID across attempts.
			sample.RequestID, sample.SampleLimitReason = "", ""
			writer := &intelligenceRecoveryWriter{header: make(http.Header), cancel: cancel, probe: intelligenceProbeStream{retries: len(sample.SampleRetries)}}
			attemptStart := time.Now()
			forwarded, err := s.forwardIntelligenceAttempt(sampleCtx, writer, account, config.Protocol, path, body, roundRetriesUsed < intelligenceRoundRetries)
			if err == errIntelligenceStalled || sampleCtx.Err() == context.DeadlineExceeded {
				slog.Info("intelligence_probe_timeout", "account_id", account.ID, "question", question, "attempt", len(sample.SampleRetries)+1,
					"attempt_ms", time.Since(attemptStart).Milliseconds(), "has_text", writer.textBytes > 0, "round_expired", sampleCtx.Err() == context.DeadlineExceeded)
			}
			sample.RequestID = writer.probe.requestID
			if forwarded != nil {
				if id := intelligenceRequestID(forwarded.RequestID); id != "" {
					sample.RequestID = id
				}
			}
			if writer.overflow {
				return "", &intelligence.SampleError{Code: "response_too_large"}
			}
			if sampleCtx.Err() != nil {
				return "", sampleCtx.Err()
			}
			var failure *UpstreamFailoverError
			errors.As(err, &failure)
			if failure != nil {
				if id := intelligenceRequestID(failure.ResponseHeaders.Get("x-request-id")); id != "" {
					sample.RequestID = id
				}
				if failure.transportOutcomeUnknown {
					return "", &intelligence.SampleError{Code: "network_error"}
				}
			}
			// Only the original stream reader can identify an interruption or a transient
			// error after output. Never infer replayability from a generic forward error.
			if probe := &writer.probe; err != nil && probe.code != "" {
				attemptMS := time.Since(attemptStart).Milliseconds()
				sample.SampleLimitReason = probe.limit
				delay, until := probe.retryWindow(failure)
				if roundRetriesUsed >= intelligenceRoundRetries || writer.status >= 400 || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					delay = 0
				}
				waited := s.waitIntelligenceRetry(sampleCtx, account, config.Model, delay, until)
				slog.Info("intelligence_probe_stream_failure", "group_id", config.GroupID, "account_id", account.ID,
					"recovery", selection == nil, "question", question, "attempt", len(sample.SampleRetries)+1,
					"error_code", probe.code, "has_text", writer.textBytes > 0, "retry", waited > 0,
					"wait_ms", waited.Milliseconds(), "attempt_ms", attemptMS, "request_id_hash", intelligenceAttemptTrace(&sample.RequestID))
				if sampleCtx.Err() != nil {
					return "", sampleCtx.Err()
				}
				if waited > 0 {
					roundRetriesUsed++
					sample.SampleRetries = append(sample.SampleRetries, intelligence.DubiasRetry{ErrorCode: probe.code, LimitReason: probe.limit, RequestID: sample.RequestID, DelayMS: waited.Milliseconds()})
					continue
				}
				return "", &intelligence.SampleError{Code: probe.code}
			}
			if err == errIntelligenceStalled && roundRetriesUsed < intelligenceRoundRetries {
				reason := "first_output_timeout"
				if writer.textBytes > 0 {
					reason = "partial_output_timeout"
				}
				waited := s.waitIntelligenceRetry(sampleCtx, account, config.Model, time.Second, time.Time{})
				if waited <= 0 {
					return "", context.DeadlineExceeded
				}
				roundRetriesUsed++
				sample.SampleRetries = append(sample.SampleRetries, intelligence.DubiasRetry{ErrorCode: reason, RequestID: sample.RequestID, DelayMS: waited.Milliseconds()})
				continue
			}
			if failure != nil && failure.StatusCode >= 400 {
				sample.SampleLimitReason = intelligenceLimitReason(failure)
				// Keep the existing guard for unclassified streams and HTTP errors.
				if roundRetriesUsed < intelligenceRoundRetries && !writer.outputStarted && (writer.status == 0 || writer.status == http.StatusOK) {
					delay := intelligenceRetryDelay(failure, len(sample.SampleRetries))
					if waited := s.waitIntelligenceRetry(sampleCtx, account, config.Model, delay, failure.SameAccountRetryDeadline); waited > 0 {
						roundRetriesUsed++
						sample.SampleRetries = append(sample.SampleRetries, intelligence.DubiasRetry{HTTPStatus: failure.StatusCode, RequestID: sample.RequestID, DelayMS: waited.Milliseconds(), LimitReason: sample.SampleLimitReason})
						continue
					}
				}
				return "", &intelligence.SampleError{Code: "http_error", HTTPStatus: failure.StatusCode}
			}
			if writer.status >= 400 {
				return "", &intelligence.SampleError{Code: "http_error", HTTPStatus: writer.status}
			}
			if err != nil || writer.status < 200 || writer.status >= 300 {
				slog.Info("intelligence_probe_unclassified", "group_id", config.GroupID, "account_id", account.ID,
					"recovery", selection == nil, "question", question, "attempt", len(sample.SampleRetries)+1,
					"has_text", writer.textBytes > 0, "writer_status", writer.status, "request_id_hash", intelligenceAttemptTrace(&sample.RequestID))
				return "", &intelligence.SampleError{Code: "request_failed"}
			}
			if writer.stream != nil {
				return writer.stream.Answer()
			}
			return intelligence.ProbeAnswer(bytes.NewReader(writer.body.Bytes()), writer.header.Get("Content-Type"), config.Protocol)
		}
	}, loader, selection)
}

const (
	intelligenceFirstOutputWait = 3 * time.Minute
	intelligenceTextIdleWait    = 4 * time.Minute
	intelligenceRetryReserve    = time.Minute
)

var errIntelligenceStalled = errors.New("intelligence sample stalled before completion")

// Only a synthetic, tool-free probe has this watchdog. It never detaches the
// forwarder, so the current attempt has returned before the next one starts.
func (s *OpenAIGatewayService) forwardIntelligenceAttempt(parent context.Context, writer *intelligenceRecoveryWriter, account *Account, protocol, path string, body []byte, canRetry bool) (*OpenAIForwardResult, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if deadline, ok := parent.Deadline(); canRetry && ok && time.Until(deadline) > intelligenceFirstOutputWait+intelligenceRetryReserve {
		writer.deadline = deadline
		writer.progressTimer = time.AfterFunc(intelligenceFirstOutputWait, cancel)
		defer writer.progressTimer.Stop()
	}
	if protocol == "responses" {
		ctx = context.WithValue(ctx, intelligenceStreamKey{}, &writer.probe)
	}
	c, _ := gin.CreateTestContext(writer)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	c.Request = req
	req.Header.Set("Content-Type", "application/json")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	var forwarded *OpenAIForwardResult
	switch protocol {
	case "responses":
		forwarded, err = s.Forward(ctx, c, account, body)
	case "chat_completions":
		forwarded, err = s.ForwardAsChatCompletions(ctx, c, account, body, "", "")
	case "messages":
		forwarded, err = s.ForwardAsAnthropic(ctx, c, account, body, "", "")
	default:
		return nil, intelligence.ErrInvalid
	}
	// A parent cancellation, rejection, network error or completed response
	// is never a locally timed-out probe, even if it races the watchdog.
	// Only this timer can cancel the child while the parent is still live.
	if ctx.Err() == context.Canceled && parent.Err() == nil && errors.Is(err, context.Canceled) && (writer.status == 0 || writer.status == http.StatusOK) {
		if !writer.outputStarted {
			return forwarded, errIntelligenceStalled
		}
		if writer.stream != nil {
			if _, pending := writer.stream.PendingText(); pending {
				return forwarded, errIntelligenceStalled
			}
		}
	}
	return forwarded, err
}

type intelligenceRecoveryWriter struct {
	probe         intelligenceProbeStream
	progressTimer *time.Timer
	deadline      time.Time
	textBytes     int
	outputStarted bool
	header        http.Header
	body          bytes.Buffer
	stream        *intelligence.ProbeSSE
	status        int
	overflow      bool
	cancel        context.CancelFunc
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
	// Both Responses paths emit comment-only keepalives while the first
	// output is pending. They carry no answer and cannot disable the timer.
	if !w.outputStarted && strings.Contains(w.header.Get("Content-Type"), "text/event-stream") && (bytes.Equal(b, []byte(": keepalive\n\n")) || bytes.Equal(b, []byte(":\n\n"))) {
		return len(b), nil
	}
	if len(b) > 0 {
		w.outputStarted = true
	}
	if w.stream == nil && w.body.Len() == 0 && strings.Contains(w.header.Get("Content-Type"), "text/event-stream") {
		w.stream = &intelligence.ProbeSSE{}
	}
	if w.stream != nil {
		if err := w.stream.Feed(b); err == nil {
			w.trackTextProgress()
			return len(b), nil
		}
	} else if w.body.Len()+len(b) <= intelligence.MaxProbePayloadBytes {
		if w.progressTimer != nil && w.outputStarted {
			w.progressTimer.Stop()
		}
		return w.body.Write(b)
	}
	w.overflow = true
	w.cancel()
	return 0, errors.New("internal recovery response too large")
}

// Only new answer text resets the idle interval. Heartbeats, reasoning events
// and metadata never extend it. The timer callback only cancels the child
// context and never reads or modifies this writer.
func (w *intelligenceRecoveryWriter) trackTextProgress() {
	n, pending := w.stream.PendingText()
	if w.progressTimer == nil {
		w.textBytes = n
		return
	}
	if !pending {
		w.progressTimer.Stop()
		return
	}
	if n == w.textBytes {
		return
	}
	w.textBytes = n
	if w.progressTimer.Stop() && time.Until(w.deadline) > intelligenceTextIdleWait+intelligenceRetryReserve {
		w.progressTimer.Reset(intelligenceTextIdleWait)
	}
}
