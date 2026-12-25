package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
)

const IntelligenceTrafficWindow = 45 * time.Minute
const IntelligenceRecentTrafficWindow = 5 * time.Minute

// IntelligenceTrafficCache is optional. No customer sticky keys are read or
// written by the probe, and a cache miss never prevents ordinary scheduling.
type IntelligenceTrafficCache interface {
	AddIntelligenceSuccess(context.Context, IntelligenceScope, IntelligenceSuccess) error
	RecentIntelligenceSuccesses(context.Context, IntelligenceScope) ([]IntelligenceSuccess, error) // newest first
}

type IntelligenceScope struct {
	GroupID         int64
	Model, Protocol string
	Admin           bool // Separate list so administrative traffic never evicts user sessions.
}

type IntelligenceSuccess struct {
	AccountID int64  `json:"a"`
	At        int64  `json:"t"`
	Session   string `json:"s,omitempty"`
	User      string `json:"u,omitempty"`
}

func (s *OpenAIGatewayService) RecordIntelligenceSuccess(ctx context.Context, key *APIKey, model, protocol, hash string, accountID int64, result *OpenAIForwardResult) {
	if s == nil || key == nil || key.GroupID == nil || !IntelligenceProtectionGroupEligible(key.Group) || *key.GroupID != key.Group.ID || key.User == nil || ctx.Value(intelligenceRecoveryContextKey{}) == true || accountID <= 0 || result == nil || result.ImageEndpoint || result.ImageCount > 0 || result.ClientDisconnect || !result.SucceededForScheduling() || (result.OpenAIWSMode && result.UpstreamTerminalEvent == "") {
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
	if key.UserID > 0 {
		userDigest := sha256.Sum256([]byte(fmt.Sprintf("user:%d:%s:%s:%d", *key.GroupID, model, protocol, key.UserID)))
		event.User = fmt.Sprintf("%x", userDigest[:16])
	}
	write, cancel := context.WithTimeout(ctx, 75*time.Millisecond)
	defer cancel()
	_ = cache.AddIntelligenceSuccess(write, IntelligenceScope{GroupID: *key.GroupID, Model: model, Protocol: protocol, Admin: key.User.IsAdmin()}, event)
}

type intelligenceTarget struct {
	accountID                                                   int64
	name, audience, reason                                      string
	sessions, successes, users, recentSessions, recentSuccesses int
	latest                                                      int64
	activityRank                                                int
}

// Events arrive newest first. Moving a session transfers its attribution to
// the latest successful account. Two sessions of one user can legitimately
// be served by two different accounts; each counts that user just once.
func intelligenceTrafficTargets(events []IntelligenceSuccess, now time.Time) []intelligenceTarget {
	owners := make(map[string]int64)
	type accountUser struct {
		account int64
		user    string
	}
	users := make(map[accountUser]bool)
	cutoff, recent := now.Add(-IntelligenceTrafficWindow).Unix(), now.Add(-IntelligenceRecentTrafficWindow).Unix()
	targets := make(map[int64]intelligenceTarget)
	var ranked []intelligenceTarget
	for _, e := range events {
		if e.AccountID <= 0 || e.At <= cutoff || e.At > now.Unix()+5 {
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
				if e.At > recent {
					t.recentSessions++
				}
			}
		}
		t.accountID = e.AccountID
		t.successes++
		if e.At > recent {
			t.recentSuccesses++
			key := accountUser{e.AccountID, e.User}
			if e.User != "" && !users[key] {
				users[key] = true
				t.users++
			}
		}
		if e.At > t.latest {
			t.latest = e.At
		}
		targets[e.AccountID] = t
	}
	for _, t := range targets {
		ranked = append(ranked, t)
	}
	sort.Slice(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.users != b.users {
			return a.users > b.users
		}
		if a.recentSessions != b.recentSessions {
			return a.recentSessions > b.recentSessions
		}
		if a.recentSuccesses != b.recentSuccesses {
			return a.recentSuccesses > b.recentSuccesses
		}
		if a.sessions != b.sessions {
			return a.sessions > b.sessions
		}
		if a.successes != b.successes {
			return a.successes > b.successes
		}
		if a.latest != b.latest {
			return a.latest > b.latest
		}
		return a.accountID < b.accountID
	})
	return ranked
}

func intelligenceScopeFor(c intelligence.Config) IntelligenceScope {
	return IntelligenceScope{GroupID: c.GroupID, Model: strings.TrimSpace(c.Model), Protocol: c.Protocol}
}

// Never add administrative activity to a user's score. A first success is
// visible in the coverage queue, but does not earn bonus probes.
func (s *OpenAIGatewayService) intelligenceTargets(ctx context.Context, c intelligence.Config) ([]intelligenceTarget, error) {
	cache, ok := s.cache.(IntelligenceTrafficCache)
	if !ok {
		return nil, errors.New("intelligence traffic cache unavailable")
	}
	read, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	scope := intelligenceScopeFor(c)
	now := time.Now()
	seen := make(map[int64]bool)
	var result []intelligenceTarget
	for _, source := range []string{"traffic", "admin_traffic"} {
		scope.Admin = source == "admin_traffic"
		events, err := cache.RecentIntelligenceSuccesses(read, scope)
		if err != nil {
			return nil, err
		}
		for _, t := range intelligenceTrafficTargets(events, now) {
			if seen[t.accountID] {
				continue
			}
			seen[t.accountID] = true
			t.audience = source
			result = append(result, t)
		}
	}
	return result, nil
}

// Restrict a single normal scheduling pass. Do not opt into the last-resort
// proxy quarantine bypass or wait for capacity on a preferred account.
func (s *OpenAIGatewayService) selectIntelligenceTarget(ctx context.Context, c intelligence.Config, capability OpenAIEndpointCapability, id int64, excluded map[int64]struct{}) (*Account, func()) {
	delete(excluded, id)
	defer func() { excluded[id] = struct{}{} }()
	sel, _, err := s.selectAccountWithSchedulerForGroupSwitch(ctx, &c.GroupID, "", "", c.Model, excluded, OpenAIUpstreamTransportHTTPSSE, capability, "", false, PlatformOpenAI, false, true)
	if sel == nil {
		return nil, nil
	}
	if err == nil && sel.Acquired && sel.Account != nil && sel.Account.ID == id && !intelligenceIsolationActive(sel.Account, time.Now()) {
		account, vetoed, _ := s.ProfitControlVetoLatest(ContextWithSelectionProfitGate(ctx, sel), sel.Account)
		if !vetoed && account != nil && account.ID == id && account.Platform == PlatformOpenAI && !intelligenceIsolationActive(account, time.Now()) && account.matchesSchedulingGroup(&c.GroupID) && s.openAIAccountMatchesSchedulingGroup(ctx, account, &c.GroupID) {
			return account, sel.ReleaseFunc
		}
	}
	if sel.ReleaseFunc != nil {
		sel.ReleaseFunc()
	}
	return nil, nil
}
