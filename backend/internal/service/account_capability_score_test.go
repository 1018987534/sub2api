package service

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type capabilityScoreTestRepo struct {
	SettingRepository
	mu       sync.Mutex
	values   map[string]string
	writes   int
	conflict bool
	err      error
}

func (r *capabilityScoreTestRepo) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return "", r.err
	}
	v, ok := r.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}
func (r *capabilityScoreTestRepo) GetValuesByPrefixes(_ context.Context, prefixes ...string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	result := map[string]string{}
	for k, v := range r.values {
		for _, p := range prefixes {
			if strings.HasPrefix(k, p) {
				result[k] = v
			}
		}
	}
	return result, nil
}
func (r *capabilityScoreTestRepo) CompareAndSetValue(_ context.Context, key string, before, after *string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return false, r.err
	}
	if r.conflict {
		return false, nil
	}
	current, exists := r.values[key]
	if (before == nil && exists) || (before != nil && (!exists || *before != current)) {
		return false, nil
	}
	if after != nil {
		if r.values == nil {
			r.values = map[string]string{}
		}
		r.values[key] = *after
	} else {
		delete(r.values, key)
	}
	r.writes++
	return true, nil
}

type capabilityScoreTestUsage map[int64]*UsageLog

func (r capabilityScoreTestUsage) GetCapabilityScoreUsage(_ context.Context, id int64) (*UsageLog, error) {
	value, ok := r[id]
	if !ok {
		return nil, errors.New("usage unavailable")
	}
	return value, nil
}
func capabilityFixture(date string, account, usageID int64) (CapabilityScoreDay, capabilityScoreTestUsage) {
	start, _ := capabilityDate(date)
	dimensions := map[string]*float64{}
	for k, v := range capabilityScoreWeights {
		value := v
		dimensions[k] = &value
	}
	sample := CapabilityScoreSample{UsageID: usageID, ThreadID: "t3-thread-1", MessageID: "reply-1", ActualModel: "gpt-6.1-sol", TaskType: "coding", Dimensions: dimensions, Rationale: "Reproduced the fault and checked the changed behavior."}
	day := CapabilityScoreDay{Rubric: CapabilityScoreRubric, Date: date, WindowStart: start, WindowEnd: start.Add(20 * time.Hour), Coverage: CapabilityScoreCoverage{CandidateTasks: 1, ReviewedTasks: 1, AssociatedCalls: 1, TotalReplies: 1, ReviewedReplies: 1, Complete: true}, Accounts: []CapabilityScoreAccount{{AccountID: account, ScheduledCalls: 1, ScheduledUsageID: usageID, Assessment: "Coding evidence reviewed; not an IQ measurement.", Samples: []CapabilityScoreSample{sample}}}}
	usage := capabilityScoreTestUsage{usageID: &UsageLog{ID: usageID, UserID: 7, AccountID: account, Model: "gpt-6.1-sol", RequestedModel: "gpt-6.1-sol", CreatedAt: start.Add(time.Hour)}}
	return day, usage
}

func TestCapabilityScoreDimensionsAndNotApplicable(t *testing.T) {
	day, _ := capabilityFixture("2026-12-29", 42, 1)
	sample := day.Accounts[0].Samples[0]
	score, err := CapabilitySampleScore(sample)
	require.NoError(t, err)
	require.Equal(t, 100.0, score)
	sample.Dimensions["tools"] = nil
	score, err = CapabilitySampleScore(sample)
	require.NoError(t, err)
	require.Equal(t, 100.0, score)
	zero := 0.0
	sample.Dimensions["understanding"] = &zero
	score, err = CapabilitySampleScore(sample)
	require.NoError(t, err)
	require.InDelta(t, 75.0/85*100, score, 0.00001)
	for _, v := range []float64{-1, 11, math.NaN(), math.Inf(1)} {
		v := v
		sample.Dimensions["understanding"] = &v
		_, err = CapabilitySampleScore(sample)
		require.Error(t, err)
	}
	for k := range sample.Dimensions {
		sample.Dimensions[k] = nil
	}
	_, err = CapabilitySampleScore(sample)
	require.Error(t, err)
	delete(sample.Dimensions, "tools")
	_, err = CapabilitySampleScore(sample)
	require.Error(t, err)
}

func TestCapabilityScoreDailyIdempotencyCorrectionAndSharedReadback(t *testing.T) {
	ctx := context.Background()
	repo := &capabilityScoreTestRepo{}
	svc := NewSettingService(repo, nil)
	day, usage := capabilityFixture("2026-12-29", 42, 1)
	absent, err := svc.GetCapabilityScoreDay(ctx, 7, day.Date)
	require.NoError(t, err)
	require.Nil(t, absent.Day)
	require.Equal(t, "absent", absent.Revision)
	saved, err := svc.SaveCapabilityScoreDay(ctx, 7, day, "absent", usage)
	require.NoError(t, err)
	require.Len(t, saved.Revision, 64)
	read, err := NewSettingService(repo, nil).GetCapabilityScoreDay(ctx, 7, day.Date)
	require.NoError(t, err)
	require.Equal(t, saved.Revision, read.Revision)
	replay, err := svc.SaveCapabilityScoreDay(ctx, 7, day, "absent", usage)
	require.NoError(t, err)
	require.Equal(t, saved.Revision, replay.Revision)
	require.Equal(t, 1, repo.writes)
	zero := 0.0
	day.Accounts[0].Samples[0].Dimensions["understanding"] = &zero
	_, err = svc.SaveCapabilityScoreDay(ctx, 7, day, "absent", usage)
	require.Error(t, err)
	require.Equal(t, 1, repo.writes)
	saved, err = svc.SaveCapabilityScoreDay(ctx, 7, day, saved.Revision, usage)
	require.NoError(t, err)
	rows, err := svc.AccountCapabilityScoreSummaries(ctx, 7)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, 1, rows[0].ScoredDays)
	require.Equal(t, 90.0, *rows[0].AverageScore)
	other, err := svc.AccountCapabilityScoreSummaries(ctx, 8)
	require.NoError(t, err)
	require.Empty(t, other)
	day.WindowEnd = day.WindowStart.Add(24 * time.Hour)
	full, err := svc.SaveCapabilityScoreDay(ctx, 7, day, saved.Revision, usage)
	require.NoError(t, err)
	day.WindowEnd = day.WindowStart.Add(20 * time.Hour)
	_, err = svc.SaveCapabilityScoreDay(ctx, 7, day, full.Revision, usage)
	require.ErrorContains(t, err, "shorter")
}

func TestCapabilityScoreAverageUsesEqualDaysNotTrafficAndKeepsUnknownNull(t *testing.T) {
	ctx := context.Background()
	svc := NewSettingService(&capabilityScoreTestRepo{}, nil)
	day, usage := capabilityFixture("2026-12-28", 42, 1)
	_, err := svc.SaveCapabilityScoreDay(ctx, 7, day, "absent", usage)
	require.NoError(t, err)
	day, usage = capabilityFixture("2026-12-29", 42, 2)
	for k := range day.Accounts[0].Samples[0].Dimensions {
		zero := 0.0
		day.Accounts[0].Samples[0].Dimensions[k] = &zero
	}
	for _, id := range []int64{3, 4} {
		sample := day.Accounts[0].Samples[0]
		sample.UsageID = id
		sample.MessageID = "reply-" + time.Unix(id, 0).Format(time.RFC3339)
		day.Accounts[0].Samples = append(day.Accounts[0].Samples, sample)
		row := *usage[2]
		row.ID = id
		usage[id] = &row
	}
	day.Accounts[0].ScheduledCalls = 3
	day.Coverage.AssociatedCalls = 3
	day.Coverage.ReviewedReplies = 3
	day.Coverage.TotalReplies = 3
	_, err = svc.SaveCapabilityScoreDay(ctx, 7, day, "absent", usage)
	require.NoError(t, err)
	rows, err := svc.AccountCapabilityScoreSummaries(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, 50.0, *rows[0].AverageScore)
	require.Equal(t, 0.0, *rows[0].DailyScore)
	require.Equal(t, 2, rows[0].ScoredDays)
	require.Equal(t, 4, rows[0].ReviewedSamples)
	day, usage = capabilityFixture("2026-12-30", 42, 5)
	day.Accounts[0].Samples = nil
	day.Coverage.ReviewedReplies = 0
	day.Coverage.Complete = false
	_, err = svc.SaveCapabilityScoreDay(ctx, 7, day, "absent", usage)
	require.NoError(t, err)
	rows, err = svc.AccountCapabilityScoreSummaries(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, 50.0, *rows[0].AverageScore)
	require.Nil(t, rows[0].DailyScore)
	require.Equal(t, "2026-12-30", rows[0].LatestDate)
}

func TestCapabilityScoreRejectsUnscheduledWrongOwnerModelWindowAndDuplicates(t *testing.T) {
	tests := map[string]func(*CapabilityScoreDay, capabilityScoreTestUsage){
		"unscheduled":   func(d *CapabilityScoreDay, _ capabilityScoreTestUsage) { d.Accounts[0].ScheduledCalls = 0 },
		"no proof":      func(d *CapabilityScoreDay, _ capabilityScoreTestUsage) { d.Accounts[0].ScheduledUsageID = 0 },
		"wrong owner":   func(_ *CapabilityScoreDay, u capabilityScoreTestUsage) { u[1].UserID = 8 },
		"wrong account": func(_ *CapabilityScoreDay, u capabilityScoreTestUsage) { u[1].AccountID = 99 },
		"end exclusive": func(d *CapabilityScoreDay, u capabilityScoreTestUsage) { u[1].CreatedAt = d.WindowEnd },
		"before start": func(d *CapabilityScoreDay, u capabilityScoreTestUsage) {
			u[1].CreatedAt = d.WindowStart.Add(-time.Second)
		},
		"wrong model": func(d *CapabilityScoreDay, _ capabilityScoreTestUsage) {
			d.Accounts[0].Samples[0].ActualModel = "gpt-6-luna"
		},
		"response wins": func(_ *CapabilityScoreDay, u capabilityScoreTestUsage) {
			m := "gpt-6.3-astra"
			u[1].UpstreamResponseModel = &m
		},
		"duplicate usage": func(d *CapabilityScoreDay, _ capabilityScoreTestUsage) {
			a := &d.Accounts[0]
			a.Samples = append(a.Samples, a.Samples[0])
			a.ScheduledCalls = 2
			d.Coverage.AssociatedCalls = 2
		},
		"duplicate account": func(d *CapabilityScoreDay, _ capabilityScoreTestUsage) {
			d.Accounts = append(d.Accounts, d.Accounts[0])
		},
		"fake complete": func(d *CapabilityScoreDay, _ capabilityScoreTestUsage) { d.Coverage.UnassociatedCalls = 1 },
		"auxiliary": func(d *CapabilityScoreDay, _ capabilityScoreTestUsage) {
			d.Accounts[0].Samples[0].TaskType = "auxiliary"
		},
		"wrong rubric": func(d *CapabilityScoreDay, _ capabilityScoreTestUsage) { d.Rubric = "iq-default-100" },
	}
	for name, modify := range tests {
		t.Run(name, func(t *testing.T) {
			repo := &capabilityScoreTestRepo{}
			svc := NewSettingService(repo, nil)
			day, usage := capabilityFixture("2026-12-29", 42, 1)
			modify(&day, usage)
			_, err := svc.SaveCapabilityScoreDay(context.Background(), 7, day, "absent", usage)
			require.Error(t, err)
			require.Equal(t, 0, repo.writes)
		})
	}
}

func TestCapabilityScoreCASConflictAndCorruptStorageAreNotSuccess(t *testing.T) {
	repo := &capabilityScoreTestRepo{conflict: true}
	svc := NewSettingService(repo, nil)
	day, usage := capabilityFixture("2026-12-29", 42, 1)
	_, err := svc.SaveCapabilityScoreDay(context.Background(), 7, day, "absent", usage)
	require.Error(t, err)
	require.Zero(t, repo.writes)
	repo.conflict = false
	repo.err = errors.New("offline")
	_, err = svc.AccountCapabilityScoreSummaries(context.Background(), 7)
	require.ErrorContains(t, err, "offline")
	repo.err = nil
	repo.values = map[string]string{capabilityOwnerPrefix(7) + day.Date: "not-json"}
	_, err = svc.GetCapabilityScoreDay(context.Background(), 7, day.Date)
	require.Error(t, err)
	_, err = svc.AccountCapabilityScoreSummaries(context.Background(), 7)
	require.Error(t, err)
	var nilService *SettingService
	_, err = nilService.AccountCapabilityScoreSummaries(context.Background(), 7)
	require.Error(t, err)
}
