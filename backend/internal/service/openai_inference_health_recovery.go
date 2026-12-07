package service

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/gin-gonic/gin"
)

func (s *OpenAIGatewayService) StartInferenceHealthRecovery() {
	if s == nil || s.accountRepo == nil || s.inferenceHealthStore() == nil {
		return
	}
	s.inferenceRecoveryMu.Lock()
	defer s.inferenceRecoveryMu.Unlock()
	if s.inferenceRecoveryCancel != nil || s.inferenceRecoveryStopped {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.inferenceRecoveryCancel = cancel
	s.inferenceRecoveryDone = make(chan struct{})
	go func() {
		defer close(s.inferenceRecoveryDone)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			s.recoverInferenceHealth(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *OpenAIGatewayService) StopInferenceHealthRecovery() {
	if s == nil {
		return
	}
	s.inferenceRecoveryMu.Lock()
	s.inferenceRecoveryStopped = true
	cancel, done := s.inferenceRecoveryCancel, s.inferenceRecoveryDone
	s.inferenceRecoveryMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (s *OpenAIGatewayService) recoverInferenceHealth(ctx context.Context) {
	store := s.inferenceHealthStore()
	if store == nil || ctx.Err() != nil {
		return
	}
	claimCtx, cancel := context.WithTimeout(ctx, time.Second)
	claims, err := store.ClaimInferenceHealthProbes(claimCtx, 2, 45*time.Second)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("inference_health_claim_failed", "error", err)
		}
		return
	}
	var workers sync.WaitGroup
	for _, claim := range claims {
		workers.Add(1)
		go func(claim InferenceHealthState) {
			defer workers.Done()
			outcome := s.runInferenceHealthProbe(ctx, claim)
			finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer finishCancel()
			state, err := store.CompleteInferenceHealthProbe(finishCtx, claim, outcome)
			if err != nil {
				slog.Warn("inference_health_probe_finish_failed", "account_id", claim.AccountID, "error", err)
				return
			}
			if state.AccountID == 0 {
				return
			}
			if !state.Open {
				s.getOpenAIAccountModelTransientState().recordRecoverySuccess(claim.AccountID, claim.Model)
			}
			slog.Info("inference_health_probe_result", "account_id", claim.AccountID, "model", claim.Model, "protocol", claim.Protocol, "outcome", outcome, "open", state.Open, "recovery_successes", state.RecoverySuccesses, "next_probe_at", state.NextProbeAt)
		}(claim)
	}
	workers.Wait()
}

func (s *OpenAIGatewayService) runInferenceHealthProbe(parent context.Context, claim InferenceHealthState) string {
	parent = context.WithValue(parent, intelligenceRecoveryContextKey{}, true)
	ctx, cancel := context.WithTimeout(context.WithValue(parent, inferenceHealthProbeContextKey{}, true), 25*time.Second)
	defer cancel()
	account, err := s.accountRepo.GetByID(ctx, claim.AccountID)
	if err != nil || account == nil || !isFirstTokenPriorityAccount(account) || !account.IsSchedulable() {
		return "deferred"
	}
	if openAIInferenceModelNotListed(account, claim.Model, claim.Protocol, time.Now()) {
		// Keep the exact incident dormant (the leased completion defers it)
		// without a synthetic success or a new inference request. A relisting
		// or an expired catalog lets the original recovery run again.
		return "model_not_listed"
	}
	slot, err := s.tryAcquireAccountSlot(ctx, account.ID, account.Concurrency)
	if err != nil || slot == nil || !slot.Acquired {
		return "deferred"
	}
	if slot.ReleaseFunc != nil {
		defer slot.ReleaseFunc()
	}
	// The health key already contains the canonical upstream model. An identity
	// mapping prevents aliases from being applied a second time by forwarding.
	copy := *account
	copy.Credentials = make(map[string]any, len(account.Credentials)+1)
	for k, v := range account.Credentials {
		copy.Credentials[k] = v
	}
	copy.Credentials["model_mapping"] = map[string]any{claim.Model: claim.Model}
	payload := map[string]any{"model": claim.Model, "stream": true, "store": false, "input": "Reply with OK.", "max_output_tokens": 1024, "reasoning": map[string]string{"effort": "low"}}
	path := "/v1/responses"
	if claim.Protocol != "responses" {
		delete(payload, "input")
		delete(payload, "store")
		delete(payload, "max_output_tokens")
		delete(payload, "reasoning")
		payload["messages"] = []map[string]string{{"role": "user", "content": "Reply with OK."}}
		payload["max_tokens"] = 256
		if claim.Protocol == "chat_completions" {
			delete(payload, "max_tokens")
			payload["max_completion_tokens"] = 1024
			path = "/v1/chat/completions"
			payload["stream"] = false
		} else {
			path = "/v1/messages"
			payload["stream"] = false
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "deferred"
	}
	writer := &intelligenceRecoveryWriter{header: make(http.Header), cancel: cancel}
	c, _ := gin.CreateTestContext(writer)
	c.Request, err = http.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	if err != nil {
		return "deferred"
	}
	c.Request.Header.Set("Content-Type", "application/json")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	switch claim.Protocol {
	case "responses":
		_, err = s.Forward(ctx, c, &copy, body)
	case "chat_completions":
		_, err = s.ForwardAsChatCompletions(ctx, c, &copy, body, "", "")
	case "messages":
		_, err = s.ForwardAsAnthropic(ctx, c, &copy, body, "", "")
	default:
		return "deferred"
	}
	if parent.Err() != nil {
		return "deferred"
	}
	if err != nil || writer.overflow || ctx.Err() != nil || writer.status < 200 || writer.status >= 300 {
		return "failure"
	}
	answer, err := intelligence.ProbeAnswer(bytes.NewReader(writer.body.Bytes()), writer.header.Get("Content-Type"), claim.Protocol)
	if err != nil || answer == "" {
		return "failure"
	}
	return "success"
}
