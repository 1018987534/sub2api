package service

import (
	"context"
	"sort"
	"time"
)

func (s *RateLimitService) annotateInferenceHealth(ctx context.Context, metrics []AccountFirstTokenLatencyMetric, accounts map[int64]*Account) error {
	store := s.inferenceHealthStore()
	if store == nil {
		return nil
	}
	ids := make([]int64, 0, len(metrics))
	for _, m := range metrics {
		ids = append(ids, m.AccountID)
	}
	states, err := store.GetInferenceHealth(ctx, ids)
	if err != nil {
		return err
	}
	now := time.Now()
	for i := range metrics {
		account := accounts[metrics[i].AccountID]
		for _, state := range states[metrics[i].AccountID] {
			if !openAIInferenceModelNotListed(account, state.Model, state.Protocol, now) {
				metrics[i].InferenceHealth = append(metrics[i].InferenceHealth, state)
			}
		}
		sort.Slice(metrics[i].InferenceHealth, func(a, b int) bool {
			l, r := metrics[i].InferenceHealth[a], metrics[i].InferenceHealth[b]
			if l.Model != r.Model {
				return l.Model < r.Model
			}
			return l.Protocol < r.Protocol
		})
		for _, state := range metrics[i].InferenceHealth {
			if state.Blocks(now) {
				metrics[i].InferenceUnhealthy = true
			}
			if !state.LastSuccessAt.IsZero() && (metrics[i].InferenceLastSuccessAt == nil || state.LastSuccessAt.After(*metrics[i].InferenceLastSuccessAt)) {
				stamp := state.LastSuccessAt
				metrics[i].InferenceLastSuccessAt = &stamp
			}
		}
	}
	// The dashboard has no per-user request constraints. Report the exact models
	// lacking a healthy normal alternative under the same displayed group filters.
	for i := range metrics {
		for j := range metrics[i].Groups {
			group := &metrics[i].Groups[j]
			if !group.IntelligenceBlocked || group.CostEffectivenessEnabled {
				continue
			}
			if accounts[metrics[i].AccountID] == nil {
				continue
			}
			seen := map[string]bool{}
			for _, other := range metrics {
				if other.AccountID == metrics[i].AccountID {
					continue
				}
				belongs := false
				for _, g := range other.Groups {
					if g.GroupID == group.GroupID && !g.IntelligenceBlocked {
						belongs = true
					}
				}
				if !belongs {
					continue
				}
				for _, state := range other.InferenceHealth {
					if !state.Blocks(now) || seen[state.Model] || !supportsOpenAIRequestModel(accounts[metrics[i].AccountID], state.Model, false) ||
						openAIInferenceModelNotListed(accounts[metrics[i].AccountID], state.Model, state.Protocol, now) {
						continue
					}
					ownBlocked := false
					for _, own := range metrics[i].InferenceHealth {
						if own.Model == state.Model && own.Protocol == state.Protocol && own.Blocks(now) {
							ownBlocked = true
						}
					}
					if ownBlocked {
						continue
					}
					healthy := false
					for _, candidate := range metrics {
						if candidate.AccountID == metrics[i].AccountID {
							continue
						}
						member := false
						for _, g := range candidate.Groups {
							if g.GroupID == group.GroupID && !g.IntelligenceBlocked {
								member = true
							}
						}
						account := accounts[candidate.AccountID]
						if !member || account == nil || !account.IsSchedulable() || !supportsOpenAIRequestModel(account, state.Model, false) ||
							openAIInferenceModelNotListed(account, state.Model, state.Protocol, now) {
							continue
						}
						blocked := false
						for _, health := range candidate.InferenceHealth {
							if health.Model == state.Model && health.Protocol == state.Protocol && health.Blocks(now) {
								blocked = true
							}
						}
						if !blocked {
							healthy = true
							break
						}
					}
					if !healthy {
						seen[state.Model] = true
						group.FallbackModels = append(group.FallbackModels, state.Model)
					}
				}
			}
			sort.Strings(group.FallbackModels)
			group.IntelligenceFallback = len(group.FallbackModels) > 0
		}
	}
	return nil
}
