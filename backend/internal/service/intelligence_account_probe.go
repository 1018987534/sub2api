package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

// RunIntelligenceCheck is an internal control-plane probe, not a public bypass.
// The caller validates its configured administrator key and group. Selection
// applies the usual model/group/health rules once, then retains that account's
// concurrency slot for the complete three-sample fingerprint. Transient request
// retries stay within the same slot and cannot mix different accounts' output.
func (s *OpenAIGatewayService) RunIntelligenceCheck(parent context.Context, config intelligence.Config, group *Group) intelligence.Record {
	if !hasIntelligencePlatformTransport(parent) {
		return intelligence.Record{GroupID: config.GroupID, CheckedAt: time.Now().UTC(), Status: "error", Error: "fixed_account_configuration_unavailable"}
	}
	return s.runIntelligenceCheck(parent, config, group, nil)
}

func (s *OpenAIGatewayService) runIntelligenceCheck(parent context.Context, config intelligence.Config, group *Group, loader intelligence.DubiasLoader) intelligence.Record {
	start := time.Now()
	failed := func(reason string) intelligence.Record {
		return intelligence.Record{GroupID: config.GroupID, CheckedAt: start.UTC(), Status: "error", Error: reason, DurationMS: time.Since(start).Milliseconds()}
	}
	if s == nil || group == nil || group.ID != config.GroupID || !IntelligenceProtectionGroupEligible(group) || config.Validate() != nil {
		return failed("fixed_account_configuration_unavailable")
	}
	ctx, cancel := context.WithTimeout(context.WithValue(parent, intelligenceRecoveryContextKey{}, true), time.Duration(config.TimeoutSeconds)*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, ctxkey.Group, group)
	ctx = WithRequestedReasoningEffort(ctx, config.ReasoningEffort)
	capability := intelligenceCapability(config)
	limit := start.Add(intelligenceMaxRetryWait)
	var account *Account
	var selectionInfo *intelligence.DubiasSelection
	var preferredID int64
	// Re-run normal admission only until the first slot is acquired. The rest
	// of the round is pinned to that single account, even after a rejection.
	for waits := 0; ; waits++ {
		if ctx.Err() != nil {
			return failed("fixed_account_selection_unavailable")
		}
		plan, planErr := s.intelligenceTargetsWithRotation(ctx, config)
		selectionInfo = &intelligence.DubiasSelection{Source: "scheduler", Reason: "fallback"}
		preferredID = 0
		if planErr == nil {
			for i, target := range plan.targets {
				if ctx.Err() != nil || (i > 0 && !time.Now().Before(limit)) {
					break
				}
				if i == 0 {
					preferredID = target.accountID
				}
				var release func()
				account, release = s.selectIntelligenceTarget(ctx, config, capability, target.accountID, plan.excluded)
				if account == nil {
					continue
				}
				if release != nil {
					defer release()
				}
				info := plan.selection(i)
				info.Skipped = i
				selectionInfo = &info
				s.commitIntelligenceRotation(ctx, plan, i)
				break
			}
		} else if waits == 0 {
			slog.Warn("intelligence_rotation_unavailable", "group_id", config.GroupID, "error", planErr)
		}
		if account != nil {
			break
		}
		selection, _, err := s.SelectAccountWithSchedulerForCapability(ctx, &config.GroupID, "", "", config.Model, nil, OpenAIUpstreamTransportHTTPSSE, capability, false, false, true)
		if err != nil || selection == nil || selection.Account == nil || !selection.Acquired {
			if selection != nil && selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			busy := err == nil && selection != nil && selection.Account != nil && !selection.Acquired
			if (busy || errors.Is(err, ErrNoAvailableAccounts)) && waitIntelligenceAdmission(ctx, waits, intelligenceAdmissionInterval, limit) {
				continue
			}
			if busy {
				return failed("fixed_account_busy")
			}
			return failed("fixed_account_selection_unavailable")
		}
		if selection.ReleaseFunc != nil {
			defer selection.ReleaseFunc()
		}
		var vetoed bool
		account, vetoed, _ = s.ProfitControlVetoLatest(ContextWithSelectionProfitGate(ctx, selection), selection.Account)
		if vetoed || account == nil || !account.matchesSchedulingGroup(&config.GroupID) || intelligenceIsolationActive(account, time.Now()) || s.isOpenAIProxyStreamQuarantined(ctx, account) {
			return failed("fixed_account_admission_rejected")
		}
		if account.Platform != PlatformOpenAI {
			return failed("fixed_account_platform_unsupported")
		}
		if plan != nil {
			for i, t := range plan.targets {
				if t.accountID == account.ID {
					info := plan.selection(i)
					info.Reason = "fallback"
					selectionInfo = &info
					s.commitIntelligenceRotation(ctx, plan, i)
					break
				}
			}
		}
		break
	}
	slog.Info("intelligence_probe_selected", "group_id", config.GroupID, "probe_id", config.ProbeID, "source", selectionInfo.Source, "account_id", account.ID, "preferred_id", preferredID, "sessions", selectionInfo.Sessions, "successes", selectionInfo.Successes)
	result := s.runIntelligenceFixedAccount(ctx, cancel, account, config, loader, selectionInfo)
	// Only this trusted group adapter owns an account. Preserve the failed sample
	// and the lack of a fingerprint verdict, but count it for standby protection.
	if parent.Err() == nil && failedIntelligenceSample(result, account.ID) {
		result.Status = "degraded"
	}
	result.AccountID = account.ID
	result.CheckedAt = start.UTC()
	result.DurationMS = time.Since(start).Milliseconds()
	return result
}

func failedIntelligenceSample(r intelligence.Record, id int64) bool {
	if c := r.Candy; c != nil {
		if id <= 0 || r.Status != "error" || c.Reason != "sample_failed" || c.Sample.AccountID != id {
			return false
		}
		switch c.Sample.ErrorCode {
		case "http_error", "network_error", "response_invalid", "response_too_large", "request_failed", "timeout", "stream_limited", "stream_temporary", "stream_interrupted", "stream_rejected", "stream_invalid_request", "stream_failed":
			return true
		}
		return false
	}
	f := r.Fingerprint
	if id <= 0 || r.Status != "error" || f == nil || f.Reason != "sample_failed" || len(f.Samples) == 0 {
		return false
	}
	for _, sample := range f.Samples {
		if sample.AccountID != id {
			return false
		}
	}
	switch f.Samples[len(f.Samples)-1].ErrorCode {
	case "http_error", "network_error", "response_invalid", "response_too_large", "request_failed", "timeout",
		"stream_limited", "stream_temporary", "stream_interrupted", "stream_rejected", "stream_invalid_request", "stream_failed":
		return true
	}
	return false
}
