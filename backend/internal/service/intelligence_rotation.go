package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

const (
	IntelligenceRotationRetention = 7 * 24 * time.Hour
	IntelligenceCoverageMinutes   = 40
)

// Unlike traffic buckets, the rotation ledger does not split on Admin or effort.
type IntelligenceRotationCache interface {
	IntelligenceRotationState(context.Context, IntelligenceScope) (string, error)
	AdvanceIntelligenceRotation(context.Context, IntelligenceScope, string, string) error
}

type IntelligenceLastCheck struct {
	AccountID int64
	At        time.Time
}
type intelligenceCheckHistory interface {
	IntelligenceLastChecks(context.Context, IntelligenceScope, time.Time) ([]IntelligenceLastCheck, error)
}

type rotationMark struct {
	Round   int64 // last admitted round, or enrollment round if never tested
	Checked int64 // unix milliseconds
	Seen    int64
	Pending bool
}
type rotationLedger struct {
	Round, Previous int64
	Marks           map[int64]rotationMark
}
type intelligenceRotationPlan struct {
	scope    IntelligenceScope
	raw      string
	ledger   rotationLedger
	targets  []intelligenceTarget
	excluded map[int64]struct{}
}

func intelligenceCapability(c intelligence.Config) OpenAIEndpointCapability {
	if c.Protocol == "chat_completions" {
		return OpenAIEndpointCapabilityChatCompletions
	}
	return OpenAIEndpointCapabilityResponses
}

func (s *OpenAIGatewayService) readRotation(ctx context.Context, scope IntelligenceScope, now time.Time) (*intelligenceRotationPlan, error) {
	cache, ok := s.cache.(IntelligenceRotationCache)
	if !ok {
		return nil, errors.New("rotation cache unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	raw, err := cache.IntelligenceRotationState(ctx, scope)
	if err != nil {
		return nil, err
	}
	p := &intelligenceRotationPlan{scope: scope, raw: raw}
	ledger := &p.ledger
	ledger.Marks = make(map[int64]rotationMark)
	since := now.Add(-IntelligenceRotationRetention)
	if raw != "" {
		if err = json.Unmarshal([]byte(raw), ledger); err != nil || ledger.Marks == nil || ledger.Round < 0 {
			return nil, errors.New("invalid rotation ledger")
		}
		for id, m := range ledger.Marks {
			if m.Seen < since.UnixMilli() {
				delete(ledger.Marks, id)
			}
		}
	} else if history, ok := s.accountRepo.(intelligenceCheckHistory); ok {
		checks, err := history.IntelligenceLastChecks(ctx, scope, since)
		if err != nil {
			return nil, err
		}
		for _, v := range checks {
			ledger.Round++
			ledger.Previous = v.AccountID
			ledger.Marks[v.AccountID] = rotationMark{Round: ledger.Round, Checked: v.At.UnixMilli(), Seen: v.At.UnixMilli()}
		}
	}
	return p, nil
}

// A read-only snapshot for both the admin preview and the probe. Busy slots
// are checked only at admission, never acquired when a user opens the tab.
func (s *OpenAIGatewayService) intelligenceTargetsWithRotation(ctx context.Context, c intelligence.Config) (*intelligenceRotationPlan, error) {
	now := time.Now()
	p, err := s.readRotation(ctx, intelligenceScopeFor(c), now)
	if err != nil {
		return nil, err
	}
	activity, err := s.intelligenceTargets(ctx, c)
	if err != nil {
		return nil, err
	}
	ctx = s.withOpenAIProfitControlGate(ctx, &c.GroupID)
	accounts, err := s.listSchedulableAccounts(ctx, &c.GroupID, PlatformOpenAI)
	if err != nil {
		return nil, err
	}
	p.excluded = make(map[int64]struct{}, len(accounts))
	eligible := make(map[int64]string, len(accounts))
	for i := range accounts {
		a := &accounts[i]
		p.excluded[a.ID] = struct{}{}
		if a.ID <= 0 || a.Platform != PlatformOpenAI || !a.matchesSchedulingGroup(&c.GroupID) || intelligenceIsolationActive(a, now) ||
			!s.openAIAccountMatchesSchedulingGroup(ctx, a, &c.GroupID) || !isOpenAICompatibleAccountEligibleForRequest(ctx, a, PlatformOpenAI, c.Model, false, intelligenceCapability(c)) || s.isOpenAIProxyStreamQuarantined(ctx, a) {
			continue
		}
		eligible[a.ID] = a.Name
	}
	for _, t := range activity {
		name, ok := eligible[t.accountID]
		if !ok {
			continue
		}
		t.name = name
		t.activityRank = len(p.targets) + 1
		p.targets = append(p.targets, t)
		delete(eligible, t.accountID)
	}
	// An idle account remains entitled to coverage, even beyond the former top 3.
	for id, name := range eligible {
		p.targets = append(p.targets, intelligenceTarget{accountID: id, name: name})
	}
	p.order(now, c.IntervalMinutes)
	return p, nil
}

// Sort by service history, never by a cursor into a changing leaderboard.
// A bonus is allowed only if scheduling all OTHER accounts in order after it
// still meets their deadlines. With three steady accounts and four slots this
// gives A B A C; four or more accounts leave no spare slot at that cadence.
func (p *intelligenceRotationPlan) order(now time.Time, interval int) {
	q := &p.ledger
	pool := p.targets
	n := len(pool)
	slots := int64(IntelligenceCoverageMinutes / max(1, interval))
	window := int64(max(n, int(slots)))
	var hot int64
	for i := range pool {
		t := &pool[i]
		m, known := q.Marks[t.accountID]
		if !known {
			m.Round = q.Round
		}
		m.Seen = now.UnixMilli()
		q.Marks[t.accountID] = m
		if hot == 0 && t.successes >= 2 && t.activityRank > 0 {
			hot = t.accountID
		}
		switch {
		case n == 1:
			t.reason = "only"
		case t.accountID == q.Previous:
			t.reason = "previous"
		case m.Pending:
			t.reason = "deferred"
		case m.Checked == 0 && t.successes > 0:
			t.reason = "first_active"
		case m.Checked == 0:
			t.reason = "first"
		default:
			t.reason = "oldest"
		}
	}
	sort.Slice(pool, func(i, j int) bool {
		a, b := pool[i], pool[j]
		if a.accountID == q.Previous || b.accountID == q.Previous {
			return a.accountID != q.Previous
		}
		ma, mb := q.Marks[a.accountID], q.Marks[b.accountID]
		dueA, dueB := q.Round+1-ma.Round >= window, q.Round+1-mb.Round >= window
		if dueA != dueB {
			return dueA
		}
		if ma.Pending != mb.Pending {
			return ma.Pending
		}
		if !dueA && (ma.Checked == 0) != (mb.Checked == 0) {
			return ma.Checked == 0
		}
		if ma.Round != mb.Round {
			return ma.Round < mb.Round
		}
		if (a.activityRank > 0) != (b.activityRank > 0) {
			return a.activityRank > 0
		}
		if a.activityRank != b.activityRank {
			return a.activityRank < b.activityRank
		}
		return a.accountID < b.accountID
	})
	if n < 3 || slots <= int64(n) || hot == 0 || hot == q.Previous || pool[0].accountID == hot {
		return
	}
	position := 0
	ahead := int64(1)
	for i, t := range pool {
		if t.accountID == hot {
			position = i
			continue
		}
		m := q.Marks[t.accountID]
		ahead++
		if m.Pending || q.Round+ahead-m.Round > slots {
			return
		}
		// Do not award extra turns after a gap in the runner. Use slots for
		// future deadlines, so small scheduler jitter does not lose a slot.
		if m.Checked > 0 && now.Sub(time.UnixMilli(m.Checked)) >= IntelligenceCoverageMinutes*time.Minute {
			return
		}
	}
	bonus := pool[position]
	bonus.reason = "popular"
	copy(pool[1:position+1], pool[:position])
	pool[0] = bonus
}

func (p *intelligenceRotationPlan) selection(i int) intelligence.DubiasSelection {
	t := p.targets[i]
	source := "scheduler"
	if t.successes >= 2 {
		source = t.audience
	}
	return intelligence.DubiasSelection{Source: source, Audience: t.audience, Reason: t.reason, Sessions: t.sessions, Successes: t.successes,
		ActiveUsers: t.users, ActiveConversations: t.recentSessions, RecentSuccesses: t.recentSuccesses, ActivityRank: t.activityRank,
		RotationPosition: i + 1, RotationSize: len(p.targets)}
}

// A preview, failed admission or busy account must never consume its turn.
func (s *OpenAIGatewayService) commitIntelligenceRotation(ctx context.Context, p *intelligenceRotationPlan, index int) {
	q := &p.ledger
	for _, skipped := range p.targets[:index] {
		m := q.Marks[skipped.accountID]
		m.Pending = true
		q.Marks[skipped.accountID] = m
	}
	q.Round++
	q.Previous = p.targets[index].accountID
	stamp := time.Now().UnixMilli()
	q.Marks[q.Previous] = rotationMark{Round: q.Round, Checked: stamp, Seen: stamp}
	buf, err := json.Marshal(q)
	if err == nil {
		write, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		defer cancel()
		err = s.cache.(IntelligenceRotationCache).AdvanceIntelligenceRotation(write, p.scope, p.raw, string(buf))
	}
	if err != nil {
		slog.Warn("intelligence_rotation_advance_failed", "group_id", p.scope.GroupID, "error", err)
	}
}

// Administrator DTO only: no IDs, credentials, sessions or user digests.
type IntelligenceScheduleEntry struct {
	intelligence.DubiasSelection
	AccountName   string     `json:"account_name"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
}

func (s *OpenAIGatewayService) IntelligenceSchedule(ctx context.Context, c intelligence.Config, group *Group) ([]IntelligenceScheduleEntry, error) {
	if !IntelligenceProtectionGroupEligible(group) || c.GroupID != group.ID || c.Validate() != nil {
		return nil, intelligence.ErrInvalid
	}
	ctx = context.WithValue(ctx, intelligenceRecoveryContextKey{}, true)
	ctx = context.WithValue(ctx, ctxkey.Group, group)
	ctx = WithRequestedReasoningEffort(ctx, c.ReasoningEffort)
	p, err := s.intelligenceTargetsWithRotation(ctx, c)
	if err != nil {
		return nil, err
	}
	rows := make([]IntelligenceScheduleEntry, 0, len(p.targets))
	for i, t := range p.targets {
		row := IntelligenceScheduleEntry{AccountName: t.name, DubiasSelection: p.selection(i)}
		if stamp := p.ledger.Marks[t.accountID].Checked; stamp > 0 {
			at := time.UnixMilli(stamp).UTC()
			row.LastCheckedAt = &at
		}
		rows = append(rows, row)
	}
	return rows, nil
}
