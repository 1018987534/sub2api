package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
)

const IntelligenceTrafficWindow = 45 * time.Minute

// IntelligenceTrafficCache is optional. No customer sticky keys are read or
// written by the probe, and a cache miss never prevents ordinary scheduling.
type IntelligenceTrafficCache interface {
	AddIntelligenceSuccess(context.Context, IntelligenceScope, IntelligenceSuccess) error
	RecentIntelligenceSuccesses(context.Context, IntelligenceScope) ([]IntelligenceSuccess, error) // newest first
}

type IntelligenceScope struct {
	GroupID         int64
	Model, Protocol string
}

type IntelligenceSuccess struct {
	AccountID int64  `json:"a"`
	At        int64  `json:"t"`
	Session   string `json:"s,omitempty"`
}

func (s *OpenAIGatewayService) RecordIntelligenceSuccess(ctx context.Context, key *APIKey, model, protocol, hash string, accountID int64, result *OpenAIForwardResult) {
	if s == nil || key == nil || key.GroupID == nil || !IntelligenceProtectionGroupEligible(key.Group) || *key.GroupID != key.Group.ID || key.User == nil || key.User.IsAdmin() || accountID <= 0 || result == nil || result.ImageEndpoint || result.ImageCount > 0 || result.ClientDisconnect || !result.SucceededForScheduling() || (result.OpenAIWSMode && result.UpstreamTerminalEvent == "") {
		return
	}
	cache, ok := s.cache.(IntelligenceTrafficCache)
	model = strings.TrimSpace(model)
	if !ok || model == "" || (protocol != "responses" && protocol != "messages" && protocol != "chat_completions") {
		return
	}
	event := IntelligenceSuccess{AccountID: accountID, At: time.Now().Unix()}
	if hash != "" {
		digest := sha256.Sum256([]byte(fmt.Sprintf("%d:%d:%s", key.UserID, key.ID, hash)))
		event.Session = fmt.Sprintf("%x", digest[:16])
	}
	write, cancel := context.WithTimeout(ctx, 75*time.Millisecond)
	defer cancel()
	_ = cache.AddIntelligenceSuccess(write, IntelligenceScope{*key.GroupID, model, protocol}, event)
}

type intelligenceTarget struct {
	accountID           int64
	sessions, successes int
	latest              int64
}

// Count a migrating session only on its latest successful account. A single
// unrelated success must not displace an established route. Anonymous requests
// count as traffic but cannot manufacture extra sessions.
func intelligenceTrafficTarget(events []IntelligenceSuccess, now time.Time) intelligenceTarget {
	owners := make(map[string]int64)
	targets := make(map[int64]intelligenceTarget)
	var best intelligenceTarget
	for _, e := range events {
		if e.AccountID <= 0 || e.At <= now.Add(-IntelligenceTrafficWindow).Unix() || e.At > now.Unix()+5 {
			continue
		}
		t := targets[e.AccountID]
		if e.Session != "" {
			if owner, seen := owners[e.Session]; seen {
				if owner != e.AccountID {
					continue
				}
			} else {
				owners[e.Session] = e.AccountID
				t.sessions++
			}
		}
		t.accountID = e.AccountID
		t.successes++
		if e.At > t.latest {
			t.latest = e.At
		}
		targets[e.AccountID] = t
		if t.successes >= 2 && (t.sessions > best.sessions || t.sessions == best.sessions && (t.successes > best.successes || t.successes == best.successes && t.latest > best.latest)) {
			best = t
		}
	}
	return best
}

func (s *OpenAIGatewayService) intelligenceTarget(ctx context.Context, c intelligence.Config) intelligenceTarget {
	cache, ok := s.cache.(IntelligenceTrafficCache)
	if !ok {
		return intelligenceTarget{}
	}
	read, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	events, err := cache.RecentIntelligenceSuccesses(read, IntelligenceScope{c.GroupID, strings.TrimSpace(c.Model), c.Protocol})
	if err != nil {
		return intelligenceTarget{}
	}
	return intelligenceTrafficTarget(events, time.Now())
}

// Restrict a single normal scheduling pass. Do not opt into the last-resort
// proxy quarantine bypass or wait for capacity on a preferred account.
func (s *OpenAIGatewayService) selectIntelligenceTarget(ctx context.Context, c intelligence.Config, capability OpenAIEndpointCapability, id int64) (*Account, func()) {
	accounts, err := s.listSchedulableAccounts(ctx, &c.GroupID, PlatformOpenAI)
	if err != nil {
		return nil, nil
	}
	excluded := make(map[int64]struct{}, len(accounts))
	found := false
	for i := range accounts {
		a := &accounts[i]
		if a.ID != id {
			excluded[a.ID] = struct{}{}
			continue
		}
		found = a.Platform == PlatformOpenAI && !intelligenceIsolationActive(a, time.Now()) && s.openAIAccountMatchesSchedulingGroup(ctx, a, &c.GroupID)
	}
	if !found {
		return nil, nil
	}
	sel, _, err := s.selectAccountWithSchedulerForGroupSwitch(ctx, &c.GroupID, "", "", c.Model, excluded, OpenAIUpstreamTransportHTTPSSE, capability, "", false, PlatformOpenAI, false, true)
	if sel == nil {
		return nil, nil
	}
	if err == nil && sel.Acquired && sel.Account != nil && sel.Account.ID == id && !intelligenceIsolationActive(sel.Account, time.Now()) {
		account, vetoed, _ := s.ProfitControlVetoLatest(ContextWithSelectionProfitGate(ctx, sel), sel.Account)
		if !vetoed && account != nil && account.ID == id && account.Platform == PlatformOpenAI && !intelligenceIsolationActive(account, time.Now()) && s.openAIAccountMatchesSchedulingGroup(ctx, account, &c.GroupID) {
			return account, sel.ReleaseFunc
		}
	}
	if sel.ReleaseFunc != nil {
		sel.ReleaseFunc()
	}
	return nil, nil
}
