package service

import (
	"context"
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
	capability := OpenAIEndpointCapabilityResponses
	if config.Protocol == "chat_completions" {
		capability = OpenAIEndpointCapabilityChatCompletions
	}
	target := s.intelligenceTarget(ctx, config)
	var account *Account
	var release func()
	source := "scheduler"
	if target.accountID > 0 {
		account, release = s.selectIntelligenceTarget(ctx, config, capability, target.accountID)
	}
	if account != nil {
		source = "traffic"
	} else {
		selection, _, err := s.SelectAccountWithSchedulerForCapability(ctx, &config.GroupID, "", "", config.Model, nil, OpenAIUpstreamTransportHTTPSSE, capability, false, false, true)
		if err != nil || selection == nil || selection.Account == nil {
			return failed("fixed_account_selection_unavailable")
		}
		if selection.ReleaseFunc != nil {
			defer selection.ReleaseFunc()
		}
		if !selection.Acquired {
			return failed("fixed_account_busy")
		}
		var vetoed bool
		account, vetoed, _ = s.ProfitControlVetoLatest(ContextWithSelectionProfitGate(ctx, selection), selection.Account)
		if vetoed || account == nil {
			return failed("fixed_account_admission_rejected")
		}
		if account.Platform != PlatformOpenAI {
			return failed("fixed_account_platform_unsupported")
		}
	}
	if release != nil {
		defer release()
	}
	slog.Info("intelligence_probe_selected", "group_id", config.GroupID, "probe_id", config.ProbeID, "source", source, "account_id", account.ID, "preferred_id", target.accountID, "sessions", target.sessions, "successes", target.successes)
	result := s.runIntelligenceFixedAccount(ctx, cancel, account, config, loader)
	result.AccountID = account.ID
	result.CheckedAt = start.UTC()
	result.DurationMS = time.Since(start).Milliseconds()
	return result
}
