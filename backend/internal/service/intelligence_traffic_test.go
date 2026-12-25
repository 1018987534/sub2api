package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/stretchr/testify/require"
)

type trafficTestCache struct {
	schedulerTestGatewayCache
	hits     map[IntelligenceScope][]IntelligenceSuccess
	rotation map[IntelligenceScope]string
	err      error
}

func (c *trafficTestCache) AddIntelligenceSuccess(_ context.Context, k IntelligenceScope, e IntelligenceSuccess) error {
	if c.hits == nil {
		c.hits = map[IntelligenceScope][]IntelligenceSuccess{}
	}
	c.hits[k] = append([]IntelligenceSuccess{e}, c.hits[k]...)
	return c.err
}
func (c *trafficTestCache) RecentIntelligenceSuccesses(_ context.Context, k IntelligenceScope) ([]IntelligenceSuccess, error) {
	return c.hits[k], c.err
}
func (c *trafficTestCache) IntelligenceRotationState(_ context.Context, k IntelligenceScope) (string, error) {
	return c.rotation[k], c.err
}
func (c *trafficTestCache) AdvanceIntelligenceRotation(_ context.Context, k IntelligenceScope, prev, next string) error {
	if c.rotation == nil {
		c.rotation = make(map[IntelligenceScope]string)
	}
	if c.rotation[k] != prev {
		return errors.New("rotation_conflict")
	}
	c.rotation[k] = next
	return nil
}

func TestIntelligenceTrafficSuccessScope(t *testing.T) {
	cache := &trafficTestCache{}
	s := &OpenAIGatewayService{cache: cache}
	group := &Group{ID: 79, Name: "不降智", Platform: PlatformOpenAI, Status: StatusActive}
	c := intelligence.DefaultConfig(group.ID)
	key := &APIKey{ID: 33, UserID: 22, User: &User{Role: RoleUser}, Group: group, GroupID: &group.ID}
	ctx := context.Background()
	record := func(r *OpenAIForwardResult) {
		s.RecordIntelligenceSuccess(ctx, key, c.Model, c.Protocol, "do-not-store-session", 2, r)
	}
	for _, r := range []*OpenAIForwardResult{nil, {ClientDisconnect: true}, {ImageCount: 1}, {ImageEndpoint: true}, {OpenAIWSMode: true}, {OpenAIWSMode: true, UpstreamTerminalEvent: "response.failed"}} {
		record(r)
	}
	key.User.Role = RoleAdmin
	s.RecordIntelligenceSuccess(context.WithValue(ctx, intelligenceRecoveryContextKey{}, true), key, c.Model, c.Protocol, "internal", 2, &OpenAIForwardResult{})
	key.User.Role = RoleUser
	group.Status = "disabled"
	record(&OpenAIForwardResult{})
	group.Status = StatusActive
	require.Empty(t, cache.hits)
	record(&OpenAIForwardResult{})
	targets, err := s.intelligenceTargets(ctx, c)
	require.NoError(t, err)
	require.Equal(t, "traffic", targets[0].audience)
	require.Equal(t, int64(2), targets[0].accountID)
	record(&OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.completed"})
	targets, err = s.intelligenceTargets(ctx, c)
	require.NoError(t, err)
	require.Equal(t, "traffic", targets[0].audience)
	require.Equal(t, int64(2), targets[0].accountID)
	require.NotContains(t, cache.hits[IntelligenceScope{GroupID: group.ID, Model: c.Model, Protocol: c.Protocol}][0].Session, "do-not-store-session")
	for _, field := range []string{"group", "protocol", "model"} {
		other := c
		switch field {
		case "group":
			other.GroupID++
		case "protocol":
			other.Protocol = "messages"
		case "model":
			other.Model += "-other"
		}
		otherTargets, _ := s.intelligenceTargets(ctx, other)
		require.Empty(t, otherTargets)
	}
	key.ID++
	record(&OpenAIForwardResult{})
	targets, _ = s.intelligenceTargets(ctx, c)
	require.Equal(t, 2, targets[0].sessions)
	require.Empty(t, cache.sessionBindings)
}

func TestIntelligenceTrafficMigration(t *testing.T) {
	now := time.Now()
	n := now.Unix()
	a := IntelligenceSuccess{AccountID: 1, At: n - 3, Session: "conversation"}
	b := IntelligenceSuccess{AccountID: 2, At: n - 1, Session: "conversation"}
	occasional := IntelligenceSuccess{AccountID: 1, At: n, Session: "other"}
	require.Equal(t, int64(2), intelligenceTrafficTargets([]IntelligenceSuccess{occasional, b, b, a, a, a, a}, now)[0].accountID)
	require.Equal(t, int64(2), intelligenceTrafficTargets([]IntelligenceSuccess{b, a, a, a}, now)[0].accountID)
	require.Empty(t, intelligenceTrafficTargets([]IntelligenceSuccess{b, b}, now.Add(IntelligenceTrafficWindow)))
	anon := IntelligenceSuccess{AccountID: 2, At: n}
	target := intelligenceTrafficTargets([]IntelligenceSuccess{anon, anon}, now)[0]
	require.Equal(t, int64(2), target.accountID)
	require.Zero(t, target.sessions)
	require.Equal(t, int64(1), intelligenceTrafficTargets([]IntelligenceSuccess{b, b, b, {AccountID: 1, At: n, Session: "one"}, {AccountID: 1, At: n, Session: "two"}}, now)[0].accountID)
}

func TestIntelligenceTrafficFollowsServedAccount(t *testing.T) {
	for _, mode := range []string{"served", "unavailable", "busy", "isolated", "cooldown", "cache_error", "expired", "single", "admin", "user_first", "second_choice"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				resetOpenAIAdvancedSchedulerSettingCacheForTest()
				t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
				group := Group{ID: 79, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
				c := intelligence.DefaultConfig(group.ID)
				c.ReasoningEffort = "low"
				key := &APIKey{ID: 33, UserID: 22, User: &User{Role: RoleUser}, Group: &group, GroupID: &group.ID}
				accounts := []Account{}
				for _, id := range []int64{1, 2} {
					accounts = append(accounts, Account{ID: id, Priority: int(id), Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{79}, Groups: []*Group{&group}, Credentials: map[string]any{"api_key": "sk-fixed-fixture", "base_url": "https://fixed.example.com"}, Extra: map[string]any{"use_responses_api": true}})
				}
				cache := &trafficTestCache{}
				upstream := &fixedFingerprintUpstream{}
				released := []int64{}
				slots := map[int64]bool{}
				repo := &intelligenceProtectionRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}}
				s := &OpenAIGatewayService{cfg: &config.Config{}, cache: cache, accountRepo: repo, httpUpstream: upstream, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{releasedIDs: &released, acquireResults: slots})}
				ctx := context.Background()
				record := func(id int64, session string) {
					s.RecordIntelligenceSuccess(ctx, key, c.Model, c.Protocol, session, id, &OpenAIForwardResult{})
				}
				if mode == "admin" {
					key.User.Role = RoleAdmin
				}
				record(1, "moved")
				record(1, "moved")
				record(1, "moved")
				s.RecordIntelligenceSuccess(ctx, key, c.Model, c.Protocol, "moved", 1, &OpenAIForwardResult{OpenAIWSMode: true, UpstreamTerminalEvent: "response.failed"})
				record(2, "moved")
				if mode != "single" {
					record(2, "moved")
				}
				record(1, "occasional")
				want := int64(1)
				switch mode {
				case "user_first":
					key.User.Role = RoleAdmin
					for _, session := range []string{"a", "b", "c", "d"} {
						record(1, session)
					}
					want = 2
				case "second_choice":
					record(1, "occasional")
					record(2, "more")
					slots[2] = false
				case "served", "admin":
					want = 2
				case "unavailable":
					repo.accounts = accounts[:1]
				case "busy":
					slots[2] = false
				case "isolated":
					accounts[1].Extra[intelligenceRecoveryRequiredKey] = true
				case "cooldown":
					until := time.Now().Add(time.Hour)
					accounts[1].TempUnschedulableUntil = &until
				case "cache_error":
					cache.err = errors.New("read failed")
				case "expired":
					time.Sleep(IntelligenceTrafficWindow)
				}
				r := s.runIntelligenceCheck(ctx, c, &group, func(context.Context) (intelligence.DubiasScorer, error) { return fixedFingerprintScorer{"normal"}, nil })
				require.Equal(t, "normal", r.Status, r.Error)
				require.Equal(t, want, r.AccountID)
				selected := intelligence.DecodeDubias(r.Answer).Selection
				require.NotNil(t, selected)
				switch mode {
				case "admin":
					require.Equal(t, "admin_traffic", selected.Source)
				case "served", "user_first", "second_choice":
					require.Equal(t, "traffic", selected.Source)
				default:
					require.Equal(t, "scheduler", selected.Source)
				}
				require.Equal(t, []int64{want, want, want}, upstream.ids)
				require.Equal(t, []int64{want}, released)
				require.Empty(t, cache.sessionBindings)
			})
		})
	}
}

func TestIntelligenceTrafficSeparateUsersPerAccount(t *testing.T) {
	now := time.Now()
	ts := now.Unix()
	events := []IntelligenceSuccess{
		{AccountID: 2, At: ts, Session: "moved", User: "same"},
		{AccountID: 1, At: ts, Session: "one", User: "same"},
		{AccountID: 1, At: ts, Session: "two", User: "same"},
		{AccountID: 2, At: ts, Session: "three", User: "other"},
		{AccountID: 1, At: ts - 1, Session: "moved", User: "same"},
		{AccountID: 3, At: ts - 300, Session: "old", User: "old"},
	}
	for i := range 5 {
		events = append(events, IntelligenceSuccess{AccountID: 1, At: ts - 2, Session: fmt.Sprint(i), User: "same"})
	}
	got := intelligenceTrafficTargets(events, now)
	require.Len(t, got, 3)
	require.Equal(t, int64(2), got[0].accountID)
	require.Equal(t, 2, got[0].users)
	require.Equal(t, 1, got[1].users)
	require.Equal(t, 7, got[1].recentSessions)
	require.Zero(t, got[2].users)
	require.Equal(t, 1, got[2].sessions)
}
