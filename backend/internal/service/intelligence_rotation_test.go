package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/intelligence"
	"github.com/stretchr/testify/require"
)

func rotationFixture(n int) (*OpenAIGatewayService, *Group, *trafficTestCache) {
	group := &Group{ID: 79, Name: "不降智-fixture", Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1}
	repo := &intelligenceProtectionRepo{}
	for i := 1; i <= n; i++ {
		repo.accounts = append(repo.accounts, Account{ID: int64(i), Name: string(rune(64 + i)), Priority: i, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{79, 80}, Groups: []*Group{group}, Credentials: map[string]any{"api_key": "sk-fixed-fixture", "base_url": "https://fixed.example.com"}, Extra: map[string]any{"use_responses_api": true}})
	}
	cache := &trafficTestCache{hits: map[IntelligenceScope][]IntelligenceSuccess{}}
	return &OpenAIGatewayService{cfg: &config.Config{}, cache: cache, accountRepo: repo}, group, cache
}

func rotationHits(cache *trafficTestCache, scope IntelligenceScope, ids ...int64) {
	cache.hits[scope] = nil
	for rank, id := range ids {
		for i := 0; i <= len(ids)-rank; i++ {
			k := fmt.Sprintf("%d:%d", id, i)
			cache.hits[scope] = append(cache.hits[scope], IntelligenceSuccess{AccountID: id, At: time.Now().Unix(), Session: "s" + k, User: "u" + k})
		}
	}
}

func TestIntelligenceRotationCadence(t *testing.T) {
	for _, tt := range []struct {
		n, interval int
		want        string
	}{
		{1, 10, "AAAA"}, {2, 10, "ABABAB"}, {3, 10, "ABACABACABAC"}, {4, 10, "ABCDABCD"}, {5, 10, "ABCDEABCDE"}, {8, 10, "ABCDEFGHABCDEFGH"},
		{3, 15, "ABCABC"}, {4, 5, "ABACADABACAD"}, {3, 60, "ABCABC"},
	} {
		t.Run(fmt.Sprintf("%d-every-%d", tt.n, tt.interval), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, g, cache := rotationFixture(tt.n)
				cfg := intelligence.DefaultConfig(g.ID)
				cfg.IntervalMinutes = tt.interval
				var ids []int64
				for i := 1; i <= tt.n; i++ {
					ids = append(ids, int64(i))
				}
				var got string
				for range tt.want {
					rotationHits(cache, intelligenceScopeFor(cfg), ids...)
					p, err := s.intelligenceTargetsWithRotation(t.Context(), cfg)
					require.NoError(t, err)
					require.Len(t, p.targets, tt.n)
					got += p.targets[0].name
					s.commitIntelligenceRotation(t.Context(), p, 0)
					time.Sleep(time.Duration(tt.interval) * time.Minute)
				}
				t.Logf("pool=%d interval=%d order=%s", tt.n, tt.interval, got)
				require.Equal(t, tt.want, got)
			})
		})
	}
}

func TestIntelligenceRotationBusyKeepsPlaceAndLocksThree(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		resetOpenAIAdvancedSchedulerSettingCacheForTest()
		t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
		s, g, cache := rotationFixture(3)
		c := intelligence.DefaultConfig(g.ID)
		c.ReasoningEffort = "low"
		rotationHits(cache, intelligenceScopeFor(c), 1, 2)
		slots := map[int64]bool{1: false}
		var released []int64
		s.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: slots, releasedIDs: &released})
		upstream := &fixedFingerprintUpstream{}
		s.httpUpstream = upstream
		probe := func() intelligence.Record {
			return s.runIntelligenceCheck(t.Context(), c, g, func(context.Context) (intelligence.DubiasScorer, error) { return fixedFingerprintScorer{"normal"}, nil })
		}
		rows, err := s.IntelligenceSchedule(t.Context(), c, g)
		require.NoError(t, err)
		require.Len(t, rows, 3)
		require.Equal(t, "A", rows[0].AccountName)
		require.Empty(t, cache.rotation)
		require.Empty(t, upstream.ids)
		first := probe()
		require.EqualValues(t, 2, first.AccountID)
		sel := intelligence.DecodeDubias(first.Answer).Selection
		require.Equal(t, 1, sel.Skipped)
		require.Equal(t, 2, sel.RotationPosition)
		require.Equal(t, 3, sel.RotationSize)
		delete(slots, 1)
		rows, err = s.IntelligenceSchedule(t.Context(), c, g)
		require.NoError(t, err)
		require.Equal(t, "A", rows[0].AccountName)
		require.Equal(t, "deferred", rows[0].Reason)
		require.Nil(t, rows[0].LastCheckedAt)
		require.NotNil(t, rows[2].LastCheckedAt)
		raw, err := json.Marshal(rows)
		require.NoError(t, err)
		for _, field := range []string{"account_id", "user_id", "session_id", "sk-fixed", "fixed.example", "s1:0", "u1:0"} {
			require.NotContains(t, string(raw), field)
		}
		require.EqualValues(t, 1, probe().AccountID)
		require.EqualValues(t, 3, probe().AccountID)
		require.Equal(t, []int64{2, 2, 2, 1, 1, 1, 3, 3, 3}, upstream.ids)
		require.Equal(t, []int64{2, 1, 3}, released)
	})
}

func TestIntelligenceRotationScopesRestartAndAudience(t *testing.T) {
	s, g, cache := rotationFixture(3)
	c := intelligence.DefaultConfig(g.ID)
	scope := intelligenceScopeFor(c)
	rotationHits(cache, scope, 2, 1)
	p, err := s.intelligenceTargetsWithRotation(t.Context(), c)
	require.NoError(t, err)
	require.EqualValues(t, 2, p.targets[0].accountID)
	s.commitIntelligenceRotation(t.Context(), p, 0)
	restarted, _, _ := rotationFixture(3)
	restarted.cache = cache
	for _, kind := range []string{"group", "model", "protocol", "effort"} {
		other := c
		switch kind {
		case "group":
			other.GroupID++
		case "model":
			other.Model = "gpt-6.1-sol"
		case "protocol":
			other.Protocol = "chat_completions"
		case "effort":
			other.ReasoningEffort = "low"
		}
		ledger, err := restarted.readRotation(t.Context(), intelligenceScopeFor(other), time.Now())
		require.NoError(t, err)
		hits, err := restarted.intelligenceTargets(t.Context(), other)
		require.NoError(t, err)
		if kind == "effort" {
			require.EqualValues(t, 2, ledger.ledger.Previous)
			require.Len(t, hits, 2)
		} else {
			require.Zero(t, ledger.ledger.Previous)
			require.Empty(t, hits)
		}
	}
	other := c
	other.GroupID++
	rotationHits(cache, intelligenceScopeFor(other), 2, 3, 1)
	p, err = restarted.intelligenceTargetsWithRotation(t.Context(), other)
	require.NoError(t, err)
	require.EqualValues(t, 2, p.targets[0].accountID)
	delete(cache.hits, scope)
	scope.Admin = true
	rotationHits(cache, scope, 2, 3, 1)
	p, err = restarted.intelligenceTargetsWithRotation(t.Context(), c)
	require.NoError(t, err)
	require.EqualValues(t, 3, p.targets[0].accountID)
	require.Equal(t, "admin_traffic", p.selection(0).Source)
	s.commitIntelligenceRotation(t.Context(), p, 0)
	require.Len(t, cache.rotation, 1)
}

func TestIntelligenceRotationFairWhenRanksChangeAndIdle(t *testing.T) {
	s, g, cache := rotationFixture(8)
	c := intelligence.DefaultConfig(g.ID)
	last := map[int64]int{}
	for i := 1; i <= 64; i++ {
		rotationHits(cache, intelligenceScopeFor(c), int64(i%4+1), int64((i+1)%4+1))
		p, err := s.intelligenceTargetsWithRotation(t.Context(), c)
		require.NoError(t, err)
		require.Len(t, p.targets, 8)
		id := p.targets[0].accountID
		require.NotEqual(t, id, p.ledger.Previous)
		last[id] = i
		for j := int64(1); j <= 8; j++ {
			require.Less(t, i-last[j], 8)
		}
		s.commitIntelligenceRotation(t.Context(), p, 0)
	}
}

func TestIntelligenceRotationEligibleOnlyAndSingleHit(t *testing.T) {
	s, g, cache := rotationFixture(7)
	c := intelligence.DefaultConfig(g.ID)
	a := s.accountRepo.(*intelligenceProtectionRepo).accounts
	a[3].GroupIDs = []int64{80}
	a[3].Groups = nil
	a[4].Extra[intelligenceRecoveryRequiredKey] = true
	a[5].Schedulable = false
	until := time.Now().Add(time.Hour)
	a[6].TempUnschedulableUntil = &until
	k := intelligenceScopeFor(c)
	cache.hits[k] = []IntelligenceSuccess{{AccountID: 3, At: time.Now().Unix(), User: "only"}}
	for _, want := range []int64{3, 1, 2, 3} {
		p, err := s.intelligenceTargetsWithRotation(t.Context(), c)
		require.NoError(t, err)
		require.Len(t, p.targets, 3)
		require.Equal(t, want, p.targets[0].accountID)
		require.NotEqual(t, "popular", p.selection(0).Reason)
		s.commitIntelligenceRotation(t.Context(), p, 0)
	}
}

type rotationSeedRepo struct {
	*intelligenceProtectionRepo
	checks []IntelligenceLastCheck
	reads  int
}

func (r *rotationSeedRepo) IntelligenceLastChecks(context.Context, IntelligenceScope, time.Time) ([]IntelligenceLastCheck, error) {
	r.reads++
	return r.checks, nil
}
func TestIntelligenceRotationColdHistoryAndLongPause(t *testing.T) {
	s, g, cache := rotationFixture(3)
	c := intelligence.DefaultConfig(g.ID)
	ctx := t.Context()
	now := time.Now()
	r := &rotationSeedRepo{intelligenceProtectionRepo: s.accountRepo.(*intelligenceProtectionRepo), checks: []IntelligenceLastCheck{{2, now.Add(-time.Hour)}, {1, now.Add(-20 * time.Minute)}, {3, now.Add(-10 * time.Minute)}}}
	s.accountRepo = r
	rotationHits(cache, intelligenceScopeFor(c), 1, 2, 3)
	p, err := s.intelligenceTargetsWithRotation(ctx, c)
	require.NoError(t, err)
	require.EqualValues(t, 2, p.targets[0].accountID)
	s.commitIntelligenceRotation(ctx, p, 0)
	items, err := s.IntelligenceSchedule(ctx, c, g)
	require.NoError(t, err)
	require.Equal(t, 1, r.reads)
	require.Len(t, items, 3)
	require.Equal(t, "B", items[2].AccountName)
	require.NotNil(t, items[0].LastCheckedAt)
}
